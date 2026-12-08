"""Exercise build/install behavior using a disposable repository and executable."""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest

SCRIPT = Path(__file__).with_name("dev-build-watch.py")
spec = importlib.util.spec_from_file_location("watcher", SCRIPT)
watcher = importlib.util.module_from_spec(spec)
spec.loader.exec_module(watcher)


class BuildWatcherTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.state = self.root / "state"
        self.target = self.root / "bin/gofi"
        (self.repo / "main.go").write_text("version one\n")
        (self.repo / "Makefile").write_text(
            "build-cli:\n\t@! grep -q FAIL main.go\n"
            "\t@printf '#!/bin/sh\\nexit 0\\n' > $(NEW_BINARY_NAME)\n"
            "\t@chmod +x $(NEW_BINARY_NAME)\n\t@echo built >> builds\n")

    def build(self):
        return watcher.ensure_current(self.repo, self.target, self.state, "/fixture/go")

    def test_source_changes_rebuild_but_unchanged_source_does_not(self):
        self.assertEqual(self.build(), 0)
        self.assertEqual(self.build(), 0)
        self.assertEqual((self.repo / "builds").read_text().count("built"), 1)
        (self.repo / "main.go").write_text("version two\n")
        self.assertEqual(self.build(), 0)
        self.assertEqual((self.repo / "builds").read_text().count("built"), 2)
        self.assertEqual(self.target.resolve(), (self.repo / "gofi").resolve())

    def test_failed_build_retains_working_binary_and_is_not_retried_unchanged(self):
        self.build()
        old = watcher.binary_stamp(self.target)
        (self.repo / "main.go").write_text("FAIL\n")
        self.assertNotEqual(self.build(), 0)
        self.assertNotEqual(self.build(), 0)
        self.assertEqual(watcher.binary_stamp(self.target), old)
        self.assertEqual(json.loads((self.state / "build.json").read_text())["status"], "failed")

    def test_link_repaired_without_rebuild(self):
        self.build()
        self.target.unlink()
        self.target.write_text("old global executable")
        self.assertEqual(self.build(), 0)
        self.assertTrue(self.target.is_symlink())
        self.assertEqual((self.repo / "builds").read_text().count("built"), 1)
        self.assertEqual(len(list(self.state.glob("previous-global-*"))), 1)

    def test_watch_process_detects_change(self):
        process = subprocess.Popen([sys.executable, str(SCRIPT), "--repo", str(self.repo),
                                    "--target", str(self.target), "--state-dir", str(self.state),
                                    "--go", "/fixture/go", "--watch", "--interval", "1"],
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.addCleanup(lambda: process.wait(timeout=5))
        self.addCleanup(process.terminate)
        for expected in (1, 2):
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                builds = self.repo / "builds"
                if builds.exists() and builds.read_text().count("built") >= expected:
                    break
                time.sleep(0.05)
            else:
                self.fail("watch process did not build changed source")
            (self.repo / "main.go").write_text("version " + str(expected + 1))


if __name__ == "__main__":
    unittest.main()
