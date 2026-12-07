#!/usr/bin/env python3
"""Run GoFi with auth preflight; report what happened to every requested track."""
from __future__ import annotations

import argparse
import importlib.util
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
import time
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import urlsplit

sys.dont_write_bytecode = True
SKILLS = Path(__file__).resolve().parents[2]
BUDGET_SECONDS = 7200
VERDICT_SECONDS = 600
PRESENT = ("downloaded", "linked", "exists", "format_fallback")
# GoFi exit codes (docs: `gofi download --result-json`). Only 12, 13 and 14 are retried.
RETRY_CODES = {12: "network", 13: "rate_limited", 14: "provider_error"}
PERMANENT_TRACK_OUTCOMES = {"not_found": "not_found", "format_unavailable": "format_unavailable",
                            "license": "account_cannot_stream", "geo_blocked": "geo_blocked"}


def module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    loaded = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(loaded)
    return loaded


auth = module("gofi_auth", SKILLS / "gofi-auth/scripts/gofi_auth.py")
audio = module("verify_audio", SKILLS / "gofi-verify-library/scripts/verify_audio.py")


def parse_url(value):
    parsed = urlsplit(value)
    if parsed.scheme != "https" or parsed.username or parsed.password or parsed.port not in (None, 443):
        raise ValueError("Use an HTTPS Spotify or Deezer URL without credentials.")
    if parsed.hostname == "open.spotify.com":
        match = re.fullmatch(r"/(?:intl-[a-z]{2}/)?(track|album|playlist)/([A-Za-z0-9]+)", parsed.path)
        service = "spotify"
    elif parsed.hostname in ("www.deezer.com", "deezer.com"):
        match = re.fullmatch(r"/(?:[a-z]{2}/)?(track|album|playlist)/(\d+)", parsed.path)
        service = "deezer"
    else:
        match, service = None, None
    if not match:
        raise ValueError("Unsupported source URL.")
    # Tracking parameters are unnecessary for GoFi; keep credentials out of URLs.
    return service, match[1], f"https://{parsed.hostname}{parsed.path}"


def snapshot(root):
    result = {}
    if root.exists():
        for path in root.rglob("*"):
            if path.suffix.lower() not in (".flac", ".mp3"):
                continue
            try:
                info = path.lstat()
                result[str(path)] = (info.st_size, info.st_mtime_ns, os.readlink(path) if path.is_symlink() else "")
            except OSError:
                continue
    return result


def detect_capabilities(repo, env, inspector=subprocess.run):
    """Read what this GoFi build supports from its help text. Makes no provider request."""
    try:
        shown = inspector([str(Path(repo) / "gofi"), "download", "--help"], cwd=repo, env=env,
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=15, check=False)
        return {"result_json": "--result-json" in (shown.stdout or "")}
    except (OSError, subprocess.SubprocessError):
        return {"result_json": False}


def keep_awake(pid, *, platform=sys.platform, popen=subprocess.Popen, exists=os.path.exists):
    """Stop idle sleep while process `pid` lives. Returns a function that ends it early.

    caffeinate watches the wrapper instead of wrapping GoFi, so a timeout still
    signals GoFi itself and never leaves it running without a parent.
    """
    tool = "/usr/bin/caffeinate"
    if platform != "darwin" or not exists(tool):
        return lambda: None
    try:
        child = popen([tool, "-i", "-w", str(pid)], stdin=subprocess.DEVNULL,
                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    except OSError:
        return lambda: None

    def release():
        try:
            child.terminate()
        except OSError:
            pass
    return release


_ACTIVE = {"child": None}


def run_gofi(command, *, timeout, cwd=None, env=None, **_ignored):
    """Run GoFi; on timeout ask it to stop cleanly before forcing it."""
    child = subprocess.Popen(command, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    _ACTIVE["child"] = child
    try:
        output, _ = child.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        child.terminate()  # SIGTERM: GoFi finishes no new track and leaves no partial file.
        try:
            child.communicate(timeout=20)
        except subprocess.TimeoutExpired:
            child.kill()
            child.communicate()
        raise
    finally:
        _ACTIVE["child"] = None
    return subprocess.CompletedProcess(command, child.returncode, output)


def _stop(_signum, _frame):
    child = _ACTIVE["child"]
    if child is not None and child.poll() is None:
        child.terminate()


def read_verdict(path, now):
    """Return a saved `authenticated` verdict that is under ten minutes old, else None."""
    if not path:
        return None
    try:
        path = Path(path)
        if path.is_symlink() or path.stat().st_size > 4096:
            return None
        saved = json.loads(path.read_text())
        age = now - saved["at"]
        if not 0 <= age < VERDICT_SECONDS or saved["deezer"].get("lossless") is not True:
            return None
        return saved
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        return None


def write_verdict(path, report, now):
    """Save that sign-in worked. Holds no credential."""
    if not path:
        return
    deezer = report.get("deezer", {})
    data = {"at": now, "deezer": {"recovery": deezer.get("recovery", "none"), "lossless": deezer.get("lossless")}}
    path = Path(path)
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        fd, name = tempfile.mkstemp(prefix=".verdict-", dir=path.parent)
        with os.fdopen(fd, "w") as handle:
            os.fchmod(handle.fileno(), 0o600)
            handle.write(json.dumps(data))
        os.replace(name, path)
    except OSError:
        pass  # The cache is an optimization; the next job simply probes again.


def clear_verdict(path):
    if path:
        try:
            Path(path).unlink()
        except OSError:
            pass


def iso(seconds):
    return datetime.fromtimestamp(seconds, timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def preflight_outcome(code, report):
    spotify = report.get("spotify", {}).get("status", "not_requested")
    provider = "spotify" if spotify not in ("not_requested", "authenticated") else "deezer"
    if code == 10:
        return {"state": "needs_auth", "provider": provider, "reason": "auth_required"}
    if code == 11:
        return {"state": "failed", "reason": "account_cannot_stream"}
    if code in RETRY_CODES:
        return {"state": "retry", "reason": RETRY_CODES[code], "code": code, "provider": provider}
    return {"state": "failed", "reason": "configuration"}


def read_result(path):
    try:
        if Path(path).stat().st_size > 64 * 1024 * 1024:
            return None
        document = json.loads(Path(path).read_text())
        if not isinstance(document, dict) or document.get("schema") != 1 or not isinstance(document.get("tracks"), list):
            return None
        return document
    except (OSError, ValueError):
        return None


def result_outcome(kind, code, document, files):
    """Map GoFi's exit code and per-track results to one job state."""
    document = document or {}
    tracks = [t for t in document.get("tracks", []) if isinstance(t, dict)]
    if code == 10:
        return {"state": "needs_auth", "provider": document.get("provider") or "deezer", "reason": "auth_required"}
    if code == 11:
        return {"state": "failed", "reason": "account_cannot_stream"}
    if code in RETRY_CODES:
        outcome = {"state": "retry", "reason": RETRY_CODES[code], "code": code}
        for key in ("provider", "retry_after_at"):
            if isinstance(document.get(key), str) and document[key]:
                outcome[key] = document[key]
        return outcome
    if code == 15:
        return {"state": "failed", "reason": "configuration"}
    if code == 20:
        return {"state": "interrupted", "reason": document.get("reason") or "interrupted"}
    if code == 130:
        return {"state": "interrupted", "reason": "stopped"}
    if code == 21:
        return {"state": "needs_review", "reason": "partial"}
    if not document:
        return {"state": "needs_review", "reason": "no_result"}
    if code != 0:
        if kind == "track" and len(tracks) == 1:
            outcome = tracks[0].get("outcome", "failed")
            if outcome in PERMANENT_TRACK_OUTCOMES:
                return {"state": "failed", "reason": PERMANENT_TRACK_OUTCOMES[outcome]}
            return {"state": "needs_review", "reason": str(outcome)}
        return {"state": "needs_review", "reason": "failed"}
    if not tracks or any(t.get("outcome") not in PRESENT for t in tracks):
        return {"state": "needs_review", "reason": "no_tracks" if not tracks else "partial"}
    if any(t.get("outcome") == "format_fallback" for t in tracks):
        return {"state": "needs_review", "reason": "quality_fallback"}
    if any(f["status"] == "not_verified" for f in files):
        return {"state": "interrupted", "reason": "budget_exhausted"}
    # Every file was read and nothing is wrong with it, but this Mac has no
    # decoder to play it through: a missing tool, not a failed check.
    undecoded = [f for f in files if f["status"] == "metadata_verified" and f.get("decoder_test") == "unavailable"]
    if undecoded and len(files) == len(tracks) and all(f["status"] == "verified" or f in undecoded for f in files):
        return {"state": "needs_review", "reason": "decoder_missing"}
    if len(files) != len(tracks) or any(f["status"] != "verified" for f in files):
        return {"state": "needs_review", "reason": "verification_failed"}
    return {"state": "verified" if any(t["outcome"] == "downloaded" for t in tracks) else "verified_existing"}


def exit_for(outcome):
    state = outcome["state"]
    if state in ("verified", "verified_existing"):
        return 0
    if state == "needs_auth":
        return 10
    if state == "retry":
        return outcome["code"]
    if state == "interrupted":
        return 20
    if state == "failed":
        return {"account_cannot_stream": 11, "configuration": 15}.get(outcome["reason"], 21)
    return 21


def run_download(repo, url, output, *, concurrency=2, search_dirs=(), prepare=auth.prepare,
                 runner=subprocess.run, verifier=audio.verify, capabilities=None, result_json=None,
                 verdict_path=None, budget=BUDGET_SECONDS, clock=time.monotonic, wall=time.time,
                 recover=True, environ=None, sidecar=None):
    service, kind, normalized = parse_url(url)
    repo, output = Path(repo).expanduser().resolve(), Path(output).expanduser().absolute()
    if concurrency not in range(1, 11):
        raise ValueError("Concurrency must be from 1 to 10.")
    deadline = clock() + budget  # One budget: preflight, download and verification.
    started = clock()
    base = {"source": normalized, "kind": kind, "requested_quality": 9}

    verdict = read_verdict(verdict_path, wall())
    supports = capabilities
    if verdict:
        env = auth.cached_env(repo, verdict, environ)
        report = {"deezer": {"status": "authenticated", "cached": True, **verdict["deezer"]},
                  "spotify": {"status": "not_requested"}}
        probed = set()
    else:
        if supports is None:
            supports = detect_capabilities(repo, None)
        # A build with typed exit codes reports a Spotify sign-in problem by
        # itself (exit 10), so no extra Spotify request is made up front.
        report, env, code = prepare(repo, refresh=True, spotify=service == "spotify" and not supports["result_json"],
                                    require_lossless=True)
        if code:
            outcome = preflight_outcome(code, report)
            if outcome["state"] == "needs_auth":
                clear_verdict(verdict_path)
            return {**base, "status": "preflight_blocked", "auth": report, "outcome": outcome, "preflight": "probed"}, code
        write_verdict(verdict_path, report, wall())
        probed = {"deezer"} | ({"spotify"} if report.get("spotify", {}).get("status") == "authenticated" else set())
    if supports is None:
        supports = detect_capabilities(repo, env)
    preflight = "cached" if verdict else "probed"
    timings = {"preflight_seconds": round(clock() - started, 3)}

    def interrupted(reason="budget_exhausted"):
        return {**base, "status": "download_interrupted", "auth": report, "preflight": preflight, "timings": timings,
                "outcome": {"state": "interrupted", "reason": reason},
                "reason": "Inspect partial files before a bounded retry."}, 20

    output.mkdir(parents=True, exist_ok=True)
    before = snapshot(output) if not supports["result_json"] else {}
    command = [str(repo / "gofi"), "download", normalized, "-q", "9", "-c", str(concurrency), "-o", str(output)]
    for directory in search_dirs:
        command.extend(["--symlink-search-dir", str(Path(directory).expanduser().absolute())])
    temporary = None
    if supports["result_json"]:
        if result_json is None:
            temporary = tempfile.TemporaryDirectory(prefix="gofi-result-")
            result_json = Path(temporary.name) / "result.json"
        command.extend(["--result-json", str(result_json)])
    release = sidecar() if sidecar else (lambda: None)
    recoveries = 0
    try:
        while True:
            remaining = deadline - clock()
            if remaining <= 0:
                return interrupted()
            if supports["result_json"]:
                Path(result_json).unlink(missing_ok=True)  # Never read an earlier run's result.
            timings.setdefault("gofi_started_at", iso(wall()))
            began = clock()
            try:
                completed = runner(command, cwd=repo, env=env, stdout=subprocess.PIPE,
                                   stderr=subprocess.STDOUT, text=True, timeout=remaining, check=False)
            except (OSError, subprocess.TimeoutExpired):
                return interrupted()
            timings["gofi_seconds"] = round(clock() - began, 3)
            document = read_result(result_json) if supports["result_json"] else None
            provider = (document or {}).get("provider") or "deezer"
            if not (supports["result_json"] and completed.returncode == 10 and recover
                    and recoveries == 0 and provider not in probed):
                break
            # Exactly one recovery for the first auth-class failure of this run.
            recoveries += 1
            clear_verdict(verdict_path)
            report, env, code = prepare(repo, refresh=True, spotify=provider == "spotify", require_lossless=True)
            preflight = "probed"
            if code:
                return {**base, "status": "preflight_blocked", "auth": report, "preflight": preflight,
                        "timings": timings, "recovery_attempts": recoveries,
                        "outcome": preflight_outcome(code, report)}, code
            write_verdict(verdict_path, report, wall())
            probed |= {"deezer", provider}
    finally:
        release()
        if temporary:
            temporary.cleanup()

    if supports["result_json"]:
        tracks = [t for t in (document or {}).get("tracks", []) if isinstance(t, dict)]
        files = []
        for track in tracks:
            if track.get("outcome") not in PRESENT or not track.get("path"):
                continue
            if clock() >= deadline:
                files.append({"path": track["path"], "status": "not_verified", "reason": "budget_exhausted"})
                continue
            files.append({**verifier(Path(track["path"])), "outcome": track["outcome"]})
        outcome = result_outcome(kind, completed.returncode, document, files)
        counts = {}
        for track in tracks:
            counts[str(track.get("outcome"))] = counts.get(str(track.get("outcome")), 0) + 1
        summary = {"requested": len(tracks), "present": sum(1 for t in tracks if t.get("outcome") in PRESENT),
                   "outcomes": counts}
        warnings = sorted(label for label in counts if label not in ("downloaded", "linked", "exists"))
        complete = None if kind == "track" else outcome["state"] in ("verified", "verified_existing")
    else:
        # Older builds: compare the folder and scan the text for known words.
        after = snapshot(output)
        changed = [Path(path) for path in sorted(after) if after[path] != before.get(path)]
        files = [verifier(path) for path in changed]
        success = completed.returncode == 0 and files and all(f["status"] == "verified" for f in files)
        lower = completed.stdout.lower()
        warnings = [label for pattern, label in (
            ("formatunavailable", "format_unavailable"), ("wronglicense", "account_capability"),
            ("need_api_auth_required", "authentication_expired_during_run"),
            ("fallback", "quality_fallback_reported"), ("failed", "gofi_reported_failure")) if pattern in lower]
        if "authentication_expired_during_run" in warnings:
            outcome = {"state": "needs_auth", "provider": "deezer", "reason": "auth_required"}
        elif success and not warnings and kind == "track":
            outcome = {"state": "verified"}
        elif success and not warnings:
            outcome = {"state": "needs_review", "reason": "collection_reconciliation"}
        else:
            outcome = {"state": "needs_review", "reason": "unverified"}
        summary, complete = None, False if kind != "track" else None

    if outcome["state"] == "needs_auth":
        clear_verdict(verdict_path)
    status = {"verified": "verified_new_files", "verified_existing": "verified_existing"}.get(outcome["state"], "needs_review")
    if kind != "track" and outcome["state"] == "verified":
        status = "verified_collection"
    if outcome.get("reason") == "collection_reconciliation":
        status = "needs_collection_reconciliation"
    if outcome["state"] == "interrupted":
        status = "download_interrupted"
    code = 21 if outcome.get("reason") in ("collection_reconciliation", "unverified") else exit_for(outcome)
    # Raw GoFi output is deliberately not emitted; it may contain provider data.
    return {**base, "status": status, "outcome": outcome, "gofi_exit_code": completed.returncode,
            "result_json": supports["result_json"], "auth": report, "preflight": preflight,
            "recovery_attempts": recoveries, "files": files, "tracks": summary, "warnings": warnings,
            "timings": timings, "existing_files_counted_as_new": False, "collection_complete": complete}, code


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("url")
    parser.add_argument("--repo", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--concurrency", type=int, default=2)
    parser.add_argument("--symlink-search-dir", action="append", default=[])
    parser.add_argument("--result-json", type=Path, help="Where GoFi writes its per-track result")
    parser.add_argument("--auth-verdict", type=Path, help="Private cache of a recent successful sign-in check")
    parser.add_argument("--budget-seconds", type=int, default=BUDGET_SECONDS)
    args = parser.parse_args()
    os.umask(0o077)
    for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(number, _stop)
    try:
        if args.budget_seconds < 1:
            raise ValueError("Budget must be positive.")
        report, code = run_download(args.repo, args.url, args.output, concurrency=args.concurrency,
                                    search_dirs=args.symlink_search_dir, runner=run_gofi,
                                    result_json=args.result_json, verdict_path=args.auth_verdict,
                                    budget=args.budget_seconds, sidecar=lambda: keep_awake(os.getpid()))
    except (auth.AuthError, ValueError, OSError):
        report, code = {"status": "configuration_error", "outcome": {"state": "failed", "reason": "configuration"},
                        "reason": "Check explicit repository, output, URL and credential configuration."}, 15
    print(json.dumps(report, indent=2, sort_keys=True))
    return code


if __name__ == "__main__":
    sys.exit(main())
