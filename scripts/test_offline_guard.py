#!/usr/bin/env python3
"""Tests for scripts/offline_guard.py. No test here leaves this machine."""

import os
import subprocess
import sys
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "offline_guard.py"

FETCH = """
import sys, urllib.request
try:
    urllib.request.urlopen(sys.argv[1], timeout=5)
except Exception:
    pass
"""

LOOPBACK = """
import http.server, threading, urllib.request

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Length", "2")
        self.end_headers()
        self.wfile.write(b"ok")
    def log_message(self, *args):
        pass

server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
threading.Thread(target=server.serve_forever, daemon=True).start()
with urllib.request.urlopen("http://127.0.0.1:%d/" % server.server_port, timeout=5) as response:
    print("loopback", response.status)
"""


class OfflineGuardTests(unittest.TestCase):
    def guard(self, *command, env=None):
        return subprocess.run(
            [sys.executable, str(SCRIPT), "--", *command],
            capture_output=True, text=True, timeout=60, env=env if env is not None else os.environ.copy(),
        )

    def test_quiet_command_passes(self):
        result = self.guard(sys.executable, "-c", "print('ok')")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ok", result.stdout)

    def test_command_exit_status_is_kept(self):
        result = self.guard(sys.executable, "-c", "import sys; sys.exit(7)")
        self.assertEqual(result.returncode, 7, result.stderr)

    def test_plain_request_to_another_host_fails_the_run(self):
        result = self.guard(sys.executable, "-c", FETCH, "http://provider.invalid/session?key=private-value")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("GET provider.invalid", result.stderr)
        self.assertNotIn("private-value", result.stdout + result.stderr)

    def test_encrypted_request_to_another_host_fails_the_run(self):
        result = self.guard(sys.executable, "-c", FETCH, "https://provider.invalid/session")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("CONNECT provider.invalid:443", result.stderr)

    def test_loopback_requests_are_allowed(self):
        result = self.guard(sys.executable, "-c", LOOPBACK)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("loopback 200", result.stdout)

    def test_live_test_switch_is_removed(self):
        env = dict(os.environ, GOFI_LIVE_TESTS="1")
        result = self.guard(sys.executable, "-c", "import os; print(os.environ.get('GOFI_LIVE_TESTS', 'unset'))", env=env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("unset", result.stdout)

    def test_missing_command_is_a_usage_error(self):
        result = subprocess.run([sys.executable, str(SCRIPT)], capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("usage", result.stderr.lower())


if __name__ == "__main__":
    unittest.main()
