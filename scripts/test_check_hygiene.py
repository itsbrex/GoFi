#!/usr/bin/env python3
"""Tests for scripts/check_hygiene.py.

Every fake secret is assembled at run time, so this file never contains a
literal value the checker would flag.
"""

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "check_hygiene.py"

FAKE_SESSION = "a1b2c3d4" * 24  # 192 hexadecimal characters
FAKE_GITHUB_TOKEN = "gh" + "p_" + "A1b2C3d4E5" * 4
FAKE_PRIVATE_KEY = "-----BEGIN " + "RSA PRIVATE KEY-----\nMIIB\n-----END " + "RSA PRIVATE KEY-----\n"
FAKE_CREDENTIAL = "0f1e2d3c4b5a6978" * 2
SECRET_KEY_NAME = "SPOTIFY_CLIENT_" + "SECRET"


class Repo:
    """A throwaway Git repository that ignores the developer's own Git setup."""

    def __init__(self, root):
        self.root = Path(root)
        self.root.mkdir(parents=True)
        self.env = {
            "PATH": os.environ["PATH"],
            "HOME": str(self.root),
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_AUTHOR_NAME": "Test",
            "GIT_AUTHOR_EMAIL": "test@example.invalid",
            "GIT_COMMITTER_NAME": "Test",
            "GIT_COMMITTER_EMAIL": "test@example.invalid",
        }
        self.git("init", "--quiet", "--initial-branch=main")
        self.write("README.md", "# Sample\n")
        self.commit("start")

    def git(self, *args):
        result = subprocess.run(
            ["git", "-C", str(self.root), *args], env=self.env, check=True, capture_output=True, text=True
        )
        return result.stdout.strip()

    def write(self, relative, content):
        path = self.root / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        if isinstance(content, bytes):
            path.write_bytes(content)
        else:
            path.write_text(content)
        return path

    def commit(self, message):
        self.git("add", "--all", "--force")
        self.git("commit", "--quiet", "--message", message)
        return self.git("rev-parse", "HEAD")

    def check(self, *args):
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args], cwd=self.root, env=self.env, capture_output=True, text=True
        )


class HygieneCase(unittest.TestCase):
    def setUp(self):
        self._temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self._temporary.cleanup)
        self.repo = Repo(Path(self._temporary.name) / "repo")

    def assert_clean(self, result):
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def assert_finding(self, result, path, rule):
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        matching = [line for line in result.stdout.splitlines() if path in line and line.endswith(rule)]
        self.assertTrue(matching, "no '%s' finding for %s in:\n%s" % (rule, path, result.stdout))


class WorkingTreeTests(HygieneCase):
    def test_clean_repository_passes(self):
        self.assert_clean(self.repo.check())

    def test_session_value_fails_and_is_not_printed(self):
        self.repo.write("notes.md", "first line\nsession " + FAKE_SESSION + "\n")
        self.repo.commit("add notes")
        result = self.repo.check()
        self.assert_finding(result, "notes.md:2", "deezer-session")
        self.assertNotIn(FAKE_SESSION, result.stdout + result.stderr)

    def test_private_key_fails(self):
        self.repo.write("deploy/key.pem", FAKE_PRIVATE_KEY)
        self.repo.commit("add key")
        self.assert_finding(self.repo.check(), "deploy/key.pem:1", "private-key")

    def test_github_token_fails(self):
        self.repo.write("ci.sh", "#!/bin/sh\ncurl -H 'Authorization: token " + FAKE_GITHUB_TOKEN + "' x\n")
        self.repo.commit("add script")
        self.assert_finding(self.repo.check(), "ci.sh:2", "github-token")

    def test_assigned_secret_fails(self):
        self.repo.write("deploy/settings.conf", "PORT=8080\n" + SECRET_KEY_NAME + "=" + FAKE_CREDENTIAL + "\n")
        self.repo.commit("add settings")
        result = self.repo.check()
        self.assert_finding(result, "deploy/settings.conf:2", "assigned-secret")
        self.assertNotIn(FAKE_CREDENTIAL, result.stdout + result.stderr)

    def test_quoted_secret_in_code_fails(self):
        self.repo.write("config.go", 'package x\n\nvar clientSecret = "' + FAKE_CREDENTIAL + '"\n')
        self.repo.commit("add code")
        self.assert_finding(self.repo.check(), "config.go:3", "assigned-secret")

    def test_placeholders_and_references_pass(self):
        self.repo.write(
            ".env.example",
            "DEEZER_ARL=your_deezer_arl_token_goes_here_1234\n" + SECRET_KEY_NAME + "=your_spotify_client_secret_0000\n",
        )
        self.repo.write("run.sh", '#!/bin/sh\nGOFI_TOKEN="${GOFI_TOKEN:-}"\nAPI_TOKEN=$(read_token_from_keychain_1)\n')
        self.repo.write("ci.yml", "env:\n  DEEZER_ARL: ${{ secrets.DEEZER_ARL }}\n")
        self.repo.write("app.js", "const access_token = response.access_token_value_2;\n")
        self.repo.write("auth_test.go", 'package x\n\nvar refreshToken = "refresh-token-fixture-000001"\n')
        self.repo.commit("add examples")
        self.assert_clean(self.repo.check())

    def test_tracked_env_file_fails(self):
        self.repo.write(".env", "LOG_LEVEL=debug\n")
        self.repo.write("deploy/prod.env", "LOG_LEVEL=info\n")
        self.repo.commit("add env files")
        result = self.repo.check()
        self.assert_finding(result, ".env", "env-file")
        self.assert_finding(result, "deploy/prod.env", "env-file")

    def test_file_over_one_megabyte_fails(self):
        self.repo.write("media/big.txt", "x" * (1024 * 1024 + 1))
        self.repo.write("media/limit.txt", "x" * (1024 * 1024))
        self.repo.commit("add media")
        result = self.repo.check()
        self.assert_finding(result, "media/big.txt", "large-file")
        self.assertNotIn("media/limit.txt", result.stdout)

    def test_allow_listed_large_file_passes(self):
        self.repo.write("plugins/gofi-companion/assets/brand-cover.png", b"\x89PNG\r\n\x1a\n" + b"\x01" * (1024 * 1024 + 1))
        self.repo.commit("add cover")
        self.assert_clean(self.repo.check())

    def test_transcript_paths_fail(self):
        paths = [
            "chat-logs/chat-log1.md",
            ".specstory/history/2026-01-01.md",
            ".remember/now.md",
            "docs/transcripts/session.txt",
            ".claude/plans/private-plan.md",
            ".codex/sessions/rollout.jsonl",
            ".playwright-mcp/page.yml",
        ]
        for path in paths:
            self.repo.write(path, "text\n")
        self.repo.commit("add transcripts")
        result = self.repo.check()
        for path in paths:
            with self.subTest(path=path):
                self.assert_finding(result, path, "transcript-path")

    def test_ordinary_documentation_paths_pass(self):
        self.repo.write("docs/plans/README.md", "plans\n")
        self.repo.write(".claude/commands/verify.md", "verify\n")
        self.repo.write("internal/chat/history.go", "package chat\n")
        self.repo.commit("add docs")
        self.assert_clean(self.repo.check())

    def test_compiled_binaries_fail(self):
        self.repo.write("gofi", b"\xcf\xfa\xed\xfe" + b"\x00" * 64)
        self.repo.write("bin/tool", b"\x7fELF" + b"\x00" * 64)
        self.repo.write("bin/tool.exe", b"MZ\x90\x00" + b"\x00" * 64)
        self.repo.commit("add binaries")
        result = self.repo.check()
        for path in ("gofi", "bin/tool", "bin/tool.exe"):
            with self.subTest(path=path):
                self.assert_finding(result, path, "compiled-binary")

    def test_untracked_files_are_ignored(self):
        self.repo.write("scratch.txt", FAKE_SESSION + "\n")
        self.assert_clean(self.repo.check())


class RangeTests(HygieneCase):
    def test_range_catches_a_secret_removed_by_a_later_commit(self):
        base = self.repo.git("rev-parse", "HEAD")
        self.repo.write("leak.txt", FAKE_SESSION + "\n")
        leaked = self.repo.commit("add leak")
        (self.repo.root / "leak.txt").unlink()
        self.repo.commit("remove leak")
        self.assert_clean(self.repo.check())
        result = self.repo.check("--range", base + "..HEAD")
        self.assert_finding(result, leaked[:12] + ":leak.txt:1", "deezer-session")
        self.assertNotIn(FAKE_SESSION, result.stdout + result.stderr)

    def test_range_passes_for_clean_commits(self):
        base = self.repo.git("rev-parse", "HEAD")
        self.repo.write("feature.go", "package feature\n")
        self.repo.commit("add feature")
        self.assert_clean(self.repo.check("--range", base + "..HEAD"))

    def test_range_checks_paths_and_sizes(self):
        base = self.repo.git("rev-parse", "HEAD")
        self.repo.write("chat-logs/one.md", "text\n")
        self.repo.write("big.bin", b"\x01" * (1024 * 1024 + 1))
        self.repo.commit("add private files")
        result = self.repo.check("--range", base + "..HEAD")
        self.assert_finding(result, "chat-logs/one.md", "transcript-path")
        self.assert_finding(result, "big.bin", "large-file")

    def test_unknown_range_is_an_error_not_a_pass(self):
        result = self.repo.check("--range", "no-such-ref..HEAD")
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("no-such-ref", result.stderr)


class PrivatePatternTests(HygieneCase):
    def test_private_pattern_fails_and_hides_the_match(self):
        patterns = Path(self._temporary.name) / "private-patterns.txt"
        patterns.write_text("# kept outside the repository\nowner-host=build-box-[0-9]+\\.internal\n")
        self.repo.write("docs/setup.md", "Connect to build-box-42.internal first.\n")
        self.repo.commit("add setup notes")
        self.assert_clean(self.repo.check())
        result = self.repo.check("--patterns", str(patterns))
        self.assert_finding(result, "docs/setup.md:1", "owner-host")
        self.assertNotIn("build-box-42", result.stdout + result.stderr)

    def test_missing_pattern_file_is_an_error(self):
        result = self.repo.check("--patterns", str(Path(self._temporary.name) / "absent.txt"))
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("absent.txt", result.stderr)


if __name__ == "__main__":
    unittest.main()
