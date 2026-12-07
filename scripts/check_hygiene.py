#!/usr/bin/env python3
"""Fail when the repository tracks secrets, transcripts, oversized files or compiled binaries.

    check_hygiene.py                  scan every tracked file in the working tree
    check_hygiene.py --range A..B     scan every file version the commits in A..B added or changed
    check_hygiene.py --patterns FILE  add private rules, one "label=regex" per line, kept outside the repository

A finding names the file, the line and the rule. Matched text is never printed.
Exit status: 0 clean, 1 findings, 2 the scan itself could not run.
"""

import argparse
import re
import subprocess
import sys
from pathlib import Path

MAX_BYTES = 1024 * 1024

# Existing assets that are allowed to exceed MAX_BYTES. Add a path here only in a reviewed change.
ALLOWED_LARGE_FILES = frozenset({"plugins/gofi-companion/assets/brand-cover.png"})

TRANSCRIPT_PATH = re.compile(
    r"(^|/)(chat-logs?|transcripts?|session-history|\.specstory|\.remember|\.playwright-mcp|\.superpowers)(/|$)"
    r"|(^|/)\.(claude|codex)/(projects|sessions|plans)(/|$)"
    r"|(^|/)chat-log[^/]*\.md$",
    re.IGNORECASE,
)
ENV_FILE = re.compile(r"(^|/)[^/]*\.env$")

SECRET_RULES = [
    ("deezer-session", re.compile(r"(?<![0-9A-Fa-f])[0-9A-Fa-f]{192}(?![0-9A-Fa-f])")),
    ("private-key", re.compile(r"-----BEGIN (?:[A-Z]+ )*PRIVATE KEY-----")),
    ("github-token", re.compile(r"\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{50,})")),
    ("aws-access-key", re.compile(r"\bAKIA[0-9A-Z]{16}\b")),
    ("slack-token", re.compile(r"\bxox[abprs]-[A-Za-z0-9-]{20,}")),
    ("api-key", re.compile(r"\bsk-[A-Za-z0-9_-]{32,}")),
    ("json-web-token", re.compile(r"\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}")),
]

# A name that says "this holds a credential", assigned a literal value.
SECRET_NAME = re.compile(r"secret|token|password|passwd|api_?key|(?:^|_)arl(?:_|$)|Arl(?![a-z])|ARL(?![a-z])", re.IGNORECASE)
ENV_ASSIGNMENT = re.compile(r"^\s*(?:export\s+)?([A-Z][A-Z0-9_]*)\s*=\s*[\"']?([^\s\"'#]+)")
QUOTED_ASSIGNMENT = re.compile(r"\b([A-Za-z0-9_]+)[\"']?\s*(?::=|=|:)\s*[\"']([^\"']+)[\"']")
LITERAL_VALUE = re.compile(r"[A-Za-z0-9_\-+/=.~]{16,}")
PLACEHOLDER_WORDS = (
    "your", "example", "sample", "placeholder", "changeme", "dummy", "fake", "test", "fixture", "mock",
    "redacted", "token", "secret", "password", "refresh", "access", "value", "expired", "valid", "stale",
)

BINARY_MAGIC = (b"\x7fELF", b"\xcf\xfa\xed\xfe", b"\xce\xfa\xed\xfe", b"\xfe\xed\xfa\xcf", b"\xfe\xed\xfa\xce", b"\xca\xfe\xba\xbe")


class ScanError(Exception):
    """The scan could not run. Never report this as a clean result."""


def looks_like_a_real_secret(value):
    if not LITERAL_VALUE.fullmatch(value):
        return False
    if not (any(c.isdigit() for c in value) and any(c.isalpha() for c in value)):
        return False
    lowered = value.lower()
    return not any(word in lowered for word in PLACEHOLDER_WORDS)


def assigned_secret(line):
    assignments = list(QUOTED_ASSIGNMENT.finditer(line))
    env_style = ENV_ASSIGNMENT.match(line)
    if env_style:
        assignments.append(env_style)
    return any(SECRET_NAME.search(m.group(1)) and looks_like_a_real_secret(m.group(2)) for m in assignments)


def is_compiled_binary(data):
    return data[:4] in BINARY_MAGIC or (data[:2] == b"MZ" and b"\x00" in data[:64])


def scan_file(path, data, extra_rules):
    """Return (line, rule) pairs for one file version. Line 0 means the whole file."""
    findings = []
    if TRANSCRIPT_PATH.search(path):
        findings.append((0, "transcript-path"))
    if ENV_FILE.search(path):
        findings.append((0, "env-file"))
    if len(data) > MAX_BYTES and path not in ALLOWED_LARGE_FILES:
        findings.append((0, "large-file"))
    if is_compiled_binary(data):
        findings.append((0, "compiled-binary"))
    if b"\x00" in data[:8192]:
        return findings
    for number, line in enumerate(data.decode("latin-1").splitlines(), start=1):
        for rule, pattern in SECRET_RULES:
            if pattern.search(line):
                findings.append((number, rule))
        if assigned_secret(line):
            findings.append((number, "assigned-secret"))
        for rule, pattern in extra_rules:
            if pattern.search(line):
                findings.append((number, rule))
    return findings


def git(*args):
    result = subprocess.run(["git", *args], capture_output=True)
    if result.returncode != 0:
        raise ScanError("git %s failed: %s" % (" ".join(args), result.stderr.decode("utf-8", "replace").strip()))
    return result.stdout


def names(output):
    return [name.decode("utf-8", "surrogateescape") for name in output.split(b"\x00") if name]


def working_tree_findings(extra_rules):
    for path in names(git("ls-files", "-z")):
        file = Path(path)
        if file.is_symlink() or not file.is_file():
            continue
        for line, rule in scan_file(path, file.read_bytes(), extra_rules):
            yield "", path, line, rule


def range_findings(revision_range, extra_rules):
    for commit in git("rev-list", "--reverse", revision_range).decode().split():
        changed = git("diff-tree", "-r", "-m", "--root", "--no-commit-id", "--no-renames", "--name-only", "-z", "--diff-filter=AM", commit)
        for path in dict.fromkeys(names(changed)):
            kind = git("cat-file", "-t", "%s:%s" % (commit, path)).decode().strip()
            if kind != "blob":
                continue
            data = git("cat-file", "blob", "%s:%s" % (commit, path))
            for line, rule in scan_file(path, data, extra_rules):
                yield commit[:12] + ":", path, line, rule


def load_patterns(path):
    try:
        text = Path(path).read_text()
    except OSError as error:
        raise ScanError("cannot read patterns file %s: %s" % (path, error.strerror))
    rules = []
    for raw in text.splitlines():
        entry = raw.strip()
        if not entry or entry.startswith("#"):
            continue
        label, separator, expression = entry.partition("=")
        if not separator or not label.strip() or not expression:
            raise ScanError("patterns file %s: expected label=regex" % path)
        try:
            rules.append((label.strip(), re.compile(expression)))
        except re.error as error:
            raise ScanError("patterns file %s: rule %s is not a valid regex: %s" % (path, label.strip(), error))
    return rules


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--range", dest="revision_range", metavar="A..B")
    parser.add_argument("--patterns", metavar="FILE")
    args = parser.parse_args(argv)
    try:
        extra_rules = load_patterns(args.patterns) if args.patterns else []
        if args.revision_range:
            found = list(range_findings(args.revision_range, extra_rules))
        else:
            found = list(working_tree_findings(extra_rules))
    except ScanError as error:
        print("check_hygiene: " + str(error), file=sys.stderr)
        return 2
    for where, path, line, rule in found:
        location = "%s%s:%d" % (where, path, line) if line else where + path
        print("%s: %s" % (location, rule))
    if found:
        print("check_hygiene: %d finding(s). Matched text is not shown; open the file at the line." % len(found), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
