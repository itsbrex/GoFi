#!/usr/bin/env python3
"""Run a command and fail if it tries to reach any host other than this machine.

    offline_guard.py -- go test ./...

The command runs with the HTTP and HTTPS proxy settings pointed at a local
tripwire. The tripwire records each request and refuses it, so nothing leaves
this machine. Loopback traffic is not proxied, so local test servers work.
GOFI_LIVE_TESTS is removed from the command's environment.

Exit status: the command's own status when no request was attempted, 1 when at
least one was, 2 for a usage error. Only the method and host of an attempt are
printed, never a path, query or header.
"""

import os
import socketserver
import subprocess
import sys
import threading
from urllib.parse import urlsplit


class Tripwire(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True

    def __init__(self):
        super().__init__(("127.0.0.1", 0), Recorder)
        self.attempts = []
        self.lock = threading.Lock()


class Recorder(socketserver.StreamRequestHandler):
    def handle(self):
        self.connection.settimeout(5)
        try:
            request_line = self.rfile.readline(8192).decode("latin-1").strip()
        except OSError:
            request_line = ""
        with self.server.lock:
            self.server.attempts.append(describe(request_line))
        try:
            self.wfile.write(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
        except OSError:
            pass


def describe(request_line):
    """Reduce a proxy request line to "METHOD host", dropping everything that could hold a credential."""
    parts = request_line.split()
    if len(parts) < 2:
        return "UNKNOWN (unreadable request)"
    method, target = parts[0].upper(), parts[1]
    if method == "CONNECT":
        return "CONNECT " + target
    return "%s %s" % (method, urlsplit(target).netloc or "(no host)")


def guarded_environment(port):
    env = os.environ.copy()
    env.pop("GOFI_LIVE_TESTS", None)
    proxy = "http://127.0.0.1:%d" % port
    for name in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"):
        env[name] = env[name.lower()] = proxy
    env["NO_PROXY"] = env["no_proxy"] = "127.0.0.1,localhost,::1"
    return env


def main(argv):
    if len(argv) < 2 or argv[0] != "--":
        print("usage: offline_guard.py -- COMMAND [ARGUMENT...]", file=sys.stderr)
        return 2
    with Tripwire() as tripwire:
        threading.Thread(target=tripwire.serve_forever, daemon=True).start()
        try:
            status = subprocess.call(argv[1:], env=guarded_environment(tripwire.server_address[1]))
        finally:
            tripwire.shutdown()
        attempts = sorted(tripwire.attempts)
    if not attempts:
        return status
    print("offline guard: %d request(s) to other hosts were attempted and refused:" % len(attempts), file=sys.stderr)
    for attempt in dict.fromkeys(attempts):
        print("  %s (x%d)" % (attempt, attempts.count(attempt)), file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
