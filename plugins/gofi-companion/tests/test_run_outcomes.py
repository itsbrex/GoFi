"""Offline tests for the 1.3.0 download wrapper: outcomes, budget, verdict cache."""
import importlib.util
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]


def load(name, relative):
    spec = importlib.util.spec_from_file_location(name, ROOT / relative)
    result = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(result)
    return result


auth = load("outcome_auth_module", "skills/gofi-auth/scripts/gofi_auth.py")
run = load("outcome_run_module", "skills/gofi-track/scripts/gofi_run.py")
TOKEN = "b" * 192
NEW = {"result_json": True}
TRACK = "https://www.deezer.com/track/1"
PLAYLIST = "https://www.deezer.com/playlist/1"
SPOTIFY = "https://open.spotify.com/track/abc"


class Fixture(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.out = self.root / "output"
        self.result = self.root / "result.json"
        self.verdict = self.root / "auth-verdict.json"
        self.commands = []
        self.prepared = []

    def tearDown(self):
        self.tmp.cleanup()

    def prepare(self, code=0, report=None):
        def fake(repo, **kwargs):
            self.prepared.append(kwargs)
            body = report or {"deezer": {"status": "authenticated", "recovery": "none", "lossless": True},
                              "spotify": {"status": "not_requested"}}
            return body, {"DEEZER_ARL": TOKEN}, code
        return fake

    def gofi(self, exit_code, tracks=(), *, write=True, extra=None, also=None):
        """A fake gofi: writes the --result-json document and returns exit_code."""
        def fake(command, **kwargs):
            self.commands.append(list(command))
            if also:
                also(command, kwargs)
            if write and "--result-json" in command:
                target = Path(command[command.index("--result-json") + 1])
                document = {"schema": 1, "source": command[2], "exit_code": exit_code,
                            "status": "ok" if exit_code == 0 else "failed", "tracks": list(tracks)}
                document.update(extra or {})
                target.write_text(json.dumps(document))
            return SimpleNamespace(returncode=exit_code, stdout="private provider output")
        return fake

    def track(self, outcome, name="a.flac", **more):
        path = self.out / name
        if outcome in ("downloaded", "exists", "linked", "format_fallback"):
            self.out.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b"fLaCfixture")
            return {"title": "T", "artist": "A", "outcome": outcome, "path": str(path), **more}
        return {"title": "T", "artist": "A", "outcome": outcome, **more}

    def go(self, url, runner, *, prepare=None, verifier=None, **more):
        return run.run_download(
            self.root, url, self.out, prepare=prepare or self.prepare(), runner=runner,
            verifier=verifier or (lambda p: {"path": str(p), "status": "verified", "sha256": "0" * 64}),
            capabilities=more.pop("capabilities", NEW), result_json=self.result, **more)


class OutcomeTable(Fixture):
    def test_new_track_is_verified(self):
        report, code = self.go(TRACK, self.gofi(0, [self.track("downloaded")]))
        self.assertEqual((report["outcome"]["state"], report["status"], code), ("verified", "verified_new_files", 0))
        self.assertIn("--result-json", self.commands[0])
        self.assertNotIn("private provider output", json.dumps(report))

    def test_existing_track_is_verified_existing(self):
        for outcome in ("exists", "linked"):
            with self.subTest(outcome=outcome):
                report, code = self.go(TRACK, self.gofi(0, [self.track(outcome)]))
                self.assertEqual((report["outcome"]["state"], report["status"], code),
                                 ("verified_existing", "verified_existing", 0))
                self.assertFalse(report["existing_files_counted_as_new"])
                self.assertEqual(len(report["files"]), 1)

    def test_existing_file_that_fails_verification_needs_review(self):
        report, code = self.go(TRACK, self.gofi(0, [self.track("exists")]),
                               verifier=lambda p: {"path": str(p), "status": "corrupt_audio"})
        self.assertEqual((report["outcome"]["state"], code), ("needs_review", 21))

    def test_files_that_no_decoder_could_check_say_so(self):
        # A Mac without the flac program reads the files but cannot decode them.
        unchecked = lambda p: {"path": str(p), "status": "metadata_verified", "decoder_test": "unavailable"}
        report, code = self.go(TRACK, self.gofi(0, [self.track("downloaded")]), verifier=unchecked)
        self.assertEqual((report["outcome"], code), ({"state": "needs_review", "reason": "decoder_missing"}, 21))
        # One broken file beside it is still a failed check, not a missing tool.
        answers = iter([unchecked, lambda p: {"path": str(p), "status": "corrupt_audio", "decoder_test": "failed"}])
        report, _ = self.go(PLAYLIST, self.gofi(0, [self.track("downloaded"), self.track("downloaded", name="b.flac")]),
                            verifier=lambda p: next(answers)(p))
        self.assertEqual(report["outcome"], {"state": "needs_review", "reason": "verification_failed"})
        # Files that were read but not decoded for another reason are not passed off as a missing tool.
        report, _ = self.go(TRACK, self.gofi(0, [self.track("downloaded")]),
                            verifier=lambda p: {"path": str(p), "status": "metadata_verified", "decoder_test": "not_run"})
        self.assertEqual(report["outcome"], {"state": "needs_review", "reason": "verification_failed"})
        # A track whose file was never named is a failed check, whatever the decoder.
        report, _ = self.go(PLAYLIST, self.gofi(0, [self.track("downloaded"), self.track("downloaded", name="b.flac", path="")]),
                            verifier=unchecked)
        self.assertEqual(report["outcome"], {"state": "needs_review", "reason": "verification_failed"})

    def test_fallback_format_is_never_verified(self):
        report, _ = self.go(TRACK, self.gofi(0, [self.track("format_fallback", name="a.mp3")]))
        self.assertEqual(report["outcome"], {"state": "needs_review", "reason": "quality_fallback"})

    def test_exit_codes_map_to_states(self):
        table = [
            (10, {"provider": "deezer"}, {"state": "needs_auth", "provider": "deezer", "reason": "auth_required"}),
            (10, {"provider": "spotify"}, {"state": "needs_auth", "provider": "spotify", "reason": "auth_required"}),
            (11, {}, {"state": "failed", "reason": "account_cannot_stream"}),
            (12, {}, {"state": "retry", "reason": "network", "code": 12}),
            (13, {"provider": "deezer", "retry_after_at": "2030-01-01T00:00:00Z"},
             {"state": "retry", "reason": "rate_limited", "code": 13, "provider": "deezer",
              "retry_after_at": "2030-01-01T00:00:00Z"}),
            (14, {}, {"state": "retry", "reason": "provider_error", "code": 14}),
            (15, {}, {"state": "failed", "reason": "configuration"}),
            (20, {"reason": "disk_full"}, {"state": "interrupted", "reason": "disk_full"}),
            (20, {}, {"state": "interrupted", "reason": "interrupted"}),
            (130, {}, {"state": "interrupted", "reason": "stopped"}),
            (21, {}, {"state": "needs_review", "reason": "partial"}),
        ]
        for exit_code, extra, expected in table:
            with self.subTest(exit_code=exit_code, extra=extra):
                self.verdict.unlink(missing_ok=True)
                report, code = self.go(TRACK, self.gofi(exit_code, [self.track("transient")], extra=extra),
                                       recover=False)
                self.assertEqual(report["outcome"], expected)
                self.assertNotEqual(code, 0)

    def test_single_track_permanent_causes_fail(self):
        for outcome, reason in (("not_found", "not_found"), ("format_unavailable", "format_unavailable"),
                                ("license", "account_cannot_stream"), ("geo_blocked", "geo_blocked")):
            with self.subTest(outcome=outcome):
                report, _ = self.go(TRACK, self.gofi(1, [self.track(outcome)]))
                self.assertEqual(report["outcome"], {"state": "failed", "reason": reason})

    def test_unknown_failures_need_review_not_failed(self):
        for outcome in ("failed", "broken_existing"):
            with self.subTest(outcome=outcome):
                report, _ = self.go(TRACK, self.gofi(1, [self.track(outcome)]))
                self.assertEqual(report["outcome"], {"state": "needs_review", "reason": outcome})

    def test_complete_collection_is_verified_with_counts(self):
        tracks = [self.track("downloaded", "a.flac"), self.track("exists", "b.flac")]
        report, code = self.go(PLAYLIST, self.gofi(0, tracks))
        self.assertEqual((report["outcome"]["state"], code), ("verified", 0))
        self.assertTrue(report["collection_complete"])
        self.assertEqual(report["tracks"], {"requested": 2, "present": 2, "outcomes": {"downloaded": 1, "exists": 1}})

    def test_collection_of_existing_files_is_verified_existing(self):
        report, _ = self.go(PLAYLIST, self.gofi(0, [self.track("exists", "a.flac"), self.track("linked", "b.flac")]))
        self.assertEqual(report["outcome"]["state"], "verified_existing")

    def test_missing_result_document_is_not_success(self):
        report, code = self.go(TRACK, self.gofi(0, write=False))
        self.assertEqual((report["outcome"], code), ({"state": "needs_review", "reason": "no_result"}, 21))

    def test_stale_result_document_is_not_read(self):
        # An earlier run left a result that says "downloaded". This run writes none.
        self.result.write_text(json.dumps({"schema": 1, "exit_code": 0, "tracks": [self.track("downloaded")]}))
        report, code = self.go(TRACK, self.gofi(0, write=False))
        self.assertEqual((report["outcome"], code), ({"state": "needs_review", "reason": "no_result"}, 21))
        self.assertEqual(report["files"], [])

    def test_result_of_another_schema_is_not_trusted(self):
        report, code = self.go(TRACK, self.gofi(0, [self.track("downloaded")], extra={"schema": 2}))
        self.assertEqual((report["outcome"], code), ({"state": "needs_review", "reason": "no_result"}, 21))

    def test_preflight_codes_map_to_states(self):
        spotify_down = {"deezer": {"status": "authenticated"}, "spotify": {"status": "reauth_required"}}
        table = [(10, None, {"state": "needs_auth", "provider": "deezer", "reason": "auth_required"}),
                 (10, spotify_down, {"state": "needs_auth", "provider": "spotify", "reason": "auth_required"}),
                 (11, None, {"state": "failed", "reason": "account_cannot_stream"}),
                 (12, None, {"state": "retry", "reason": "network", "code": 12, "provider": "deezer"}),
                 (13, None, {"state": "retry", "reason": "rate_limited", "code": 13, "provider": "deezer"}),
                 (14, None, {"state": "retry", "reason": "provider_error", "code": 14, "provider": "deezer"}),
                 (15, None, {"state": "failed", "reason": "configuration"})]
        for code, body, expected in table:
            with self.subTest(code=code):
                runner = Mock(side_effect=AssertionError("Must not download"))
                report, exit_code = self.go(TRACK, runner, prepare=self.prepare(code, body))
                self.assertEqual((report["status"], report["outcome"], exit_code), ("preflight_blocked", expected, code))

    def test_old_build_keeps_text_scan(self):
        def runner(command, **kwargs):
            self.commands.append(command)
            return SimpleNamespace(returncode=1, stdout="NEED_API_AUTH_REQUIRED")
        report, _ = self.go(TRACK, runner, capabilities={"result_json": False})
        self.assertNotIn("--result-json", self.commands[0])
        self.assertEqual(report["outcome"]["state"], "needs_auth")

    def test_capabilities_are_read_from_help(self):
        inspector = Mock(return_value=SimpleNamespace(returncode=0, stdout="--result-json string"))
        self.assertEqual(run.detect_capabilities(self.root, {}, inspector), {"result_json": True})
        self.assertEqual(inspector.call_args.args[0][1:], ["download", "--help"])
        self.assertEqual(run.detect_capabilities(self.root, {}, Mock(side_effect=OSError())), {"result_json": False})


class Recovery(Fixture):
    def test_auth_failure_mid_run_gets_exactly_one_recovery(self):
        self.verdict.write_text(json.dumps({"at": 1000, "deezer": {"recovery": "none", "lossless": True}}))
        (self.root / ".env").write_text("DEEZER_ARL=" + TOKEN + "\n")
        answers = iter([10, 0])
        tracks = [self.track("downloaded")]

        def runner(command, **kwargs):
            self.commands.append(command)
            code = next(answers)
            Path(command[command.index("--result-json") + 1]).write_text(json.dumps(
                {"schema": 1, "exit_code": code, "provider": "deezer", "tracks": tracks if code == 0 else []}))
            return SimpleNamespace(returncode=code, stdout="")
        report, code = self.go(TRACK, runner, verdict_path=self.verdict, wall=lambda: 1060)
        self.assertEqual((report["outcome"]["state"], code), ("verified", 0))
        self.assertEqual(len(self.commands), 2)
        self.assertEqual(len(self.prepared), 1)
        self.assertTrue(self.prepared[0]["refresh"])
        self.assertEqual(report["recovery_attempts"], 1)

    def test_a_second_auth_failure_is_not_recovered_again(self):
        self.verdict.write_text(json.dumps({"at": 1000, "deezer": {"recovery": "none", "lossless": True}}))
        (self.root / ".env").write_text("DEEZER_ARL=" + TOKEN + "\n")
        report, code = self.go(TRACK, self.gofi(10, extra={"provider": "deezer"}), verdict_path=self.verdict, wall=lambda: 1060)
        self.assertEqual((len(self.commands), len(self.prepared), report["recovery_attempts"]), (2, 1, 1))
        self.assertEqual((report["outcome"]["state"], code), ("needs_auth", 10))
        self.assertFalse(self.verdict.exists())

    def test_only_one_recovery_per_run_also_when_the_other_provider_fails_next(self):
        self.verdict.write_text(json.dumps({"at": 1000, "deezer": {"recovery": "none", "lossless": True}}))
        (self.root / ".env").write_text("DEEZER_ARL=" + TOKEN + "\n")
        providers = ["deezer", "spotify", "spotify"]

        def runner(command, **kwargs):
            self.commands.append(command)
            Path(command[command.index("--result-json") + 1]).write_text(json.dumps(
                {"schema": 1, "exit_code": 10, "provider": providers[len(self.commands) - 1], "tracks": []}))
            return SimpleNamespace(returncode=10, stdout="")
        report, code = self.go(SPOTIFY, runner, verdict_path=self.verdict, wall=lambda: 1060)
        self.assertEqual((len(self.commands), len(self.prepared), report["recovery_attempts"]), (2, 1, 1))
        self.assertEqual((report["outcome"], code),
                         ({"state": "needs_auth", "provider": "spotify", "reason": "auth_required"}, 10))

    def test_failed_recovery_reports_needs_auth_and_clears_verdict(self):
        self.verdict.write_text(json.dumps({"at": 1000, "deezer": {"recovery": "none", "lossless": True}}))
        (self.root / ".env").write_text("DEEZER_ARL=" + TOKEN + "\n")
        report, code = self.go(TRACK, self.gofi(10, extra={"provider": "deezer"}),
                               prepare=self.prepare(10, {"deezer": {"status": "invalid"}, "spotify": {"status": "not_requested"}}),
                               verdict_path=self.verdict, wall=lambda: 1060)
        self.assertEqual((report["outcome"]["state"], code), ("needs_auth", 10))
        self.assertEqual(len(self.commands), 1)
        self.assertFalse(self.verdict.exists())

    def test_fresh_preflight_is_not_recovered_twice(self):
        report, _ = self.go(TRACK, self.gofi(10, extra={"provider": "deezer"}))
        self.assertEqual(len(self.commands), 1)
        self.assertEqual(len(self.prepared), 1)
        self.assertEqual(report["outcome"]["state"], "needs_auth")

    def test_spotify_sign_in_is_refreshed_once_on_demand(self):
        answers = iter([10, 0])
        tracks = [self.track("downloaded")]

        def runner(command, **kwargs):
            self.commands.append(command)
            code = next(answers)
            Path(command[command.index("--result-json") + 1]).write_text(json.dumps(
                {"schema": 1, "exit_code": code, "provider": "spotify", "tracks": tracks if code == 0 else []}))
            return SimpleNamespace(returncode=code, stdout="")
        report, _ = self.go(SPOTIFY, runner)
        self.assertEqual(report["outcome"]["state"], "verified")
        self.assertEqual([call.get("spotify") for call in self.prepared], [False, True])


class VerdictCache(Fixture):
    def setUp(self):
        super().setUp()
        (self.root / ".env").write_text("DEEZER_ARL=" + TOKEN + "\n")

    def test_authenticated_verdict_is_written_private(self):
        self.go(TRACK, self.gofi(0, [self.track("downloaded")]), verdict_path=self.verdict, wall=lambda: 5000)
        saved = json.loads(self.verdict.read_text())
        self.assertEqual(saved["at"], 5000)
        self.assertEqual(self.verdict.stat().st_mode & 0o777, 0o600)
        self.assertNotIn(TOKEN, self.verdict.read_text())

    def test_fresh_verdict_skips_every_probe(self):
        self.verdict.write_text(json.dumps({"at": 5000, "deezer": {"recovery": "none", "lossless": True}}))
        report, code = self.go(SPOTIFY, self.gofi(0, [self.track("downloaded")]), verdict_path=self.verdict,
                               prepare=Mock(side_effect=AssertionError("no probe while the verdict is fresh")),
                               wall=lambda: 5000 + 599, environ={})
        self.assertEqual((code, report["preflight"]), (0, "cached"))

    def test_stale_or_future_verdict_is_ignored(self):
        for at in (5000 - 601, 5000 + 5):
            with self.subTest(at=at):
                self.prepared.clear()
                self.verdict.write_text(json.dumps({"at": at, "deezer": {"recovery": "none", "lossless": True}}))
                report, _ = self.go(TRACK, self.gofi(0, [self.track("downloaded")]), verdict_path=self.verdict,
                                    wall=lambda: 5000)
                self.assertEqual((len(self.prepared), report["preflight"]), (1, "probed"))

    def test_verdict_without_lossless_is_not_reused(self):
        self.verdict.write_text(json.dumps({"at": 5000, "deezer": {"recovery": "none", "lossless": None}}))
        self.go(TRACK, self.gofi(0, [self.track("downloaded")]), verdict_path=self.verdict, wall=lambda: 5001)
        self.assertEqual(len(self.prepared), 1)

    def test_cached_run_uses_the_saved_file_when_it_was_the_valid_source(self):
        seen = {}
        self.verdict.write_text(json.dumps({"at": 5000, "deezer": {"recovery": "repo_env", "lossless": True}}))
        runner = self.gofi(0, [self.track("downloaded")], also=lambda command, kwargs: seen.update(kwargs["env"]))
        self.go(TRACK, runner, verdict_path=self.verdict, wall=lambda: 5001, environ={"DEEZER_ARL": "a" * 185})
        self.assertEqual(seen["DEEZER_ARL"], TOKEN)

    def test_blocked_preflight_writes_no_verdict(self):
        self.go(TRACK, Mock(), prepare=self.prepare(12), verdict_path=self.verdict)
        self.assertFalse(self.verdict.exists())


class Budget(Fixture):
    def test_one_budget_covers_preflight_download_and_verification(self):
        now = [0.0]
        seen = {}

        def prepare(repo, **kwargs):
            now[0] += 100
            return {"deezer": {"status": "authenticated", "lossless": True}}, {}, 0

        def also(command, kwargs):
            seen["timeout"] = kwargs["timeout"]
            now[0] += 500

        def slow(path):
            now[0] += 400
            return {"path": str(path), "status": "verified"}
        tracks = [self.track("downloaded", "a.flac"), self.track("downloaded", "b.flac"), self.track("downloaded", "c.flac")]
        report, code = self.go(PLAYLIST, self.gofi(0, tracks, also=also), prepare=prepare, verifier=slow,
                               budget=1100, clock=lambda: now[0])
        self.assertEqual(seen["timeout"], 1000)
        self.assertEqual([f["status"] for f in report["files"]], ["verified", "verified", "not_verified"])
        self.assertEqual(report["outcome"], {"state": "interrupted", "reason": "budget_exhausted"})
        self.assertEqual(code, 20)

    def test_download_timeout_is_interrupted_and_kept(self):
        def runner(command, **kwargs):
            raise subprocess.TimeoutExpired(command, kwargs["timeout"])
        report, code = self.go(TRACK, runner)
        self.assertEqual((report["status"], report["outcome"], code),
                         ("download_interrupted", {"state": "interrupted", "reason": "budget_exhausted"}, 20))

    def test_no_time_left_after_preflight_starts_nothing(self):
        now = [0.0]

        def prepare(repo, **kwargs):
            now[0] += 50
            return {"deezer": {"status": "authenticated", "lossless": True}}, {}, 0
        runner = Mock(side_effect=AssertionError("budget is spent"))
        report, _ = self.go(TRACK, runner, prepare=prepare, budget=50, clock=lambda: now[0])
        self.assertEqual(report["outcome"], {"state": "interrupted", "reason": "budget_exhausted"})


class StopGofi(unittest.TestCase):
    def test_a_timeout_asks_gofi_to_stop_and_waits_for_it(self):
        # The stand-in for GoFi notes that it was asked to stop, then leaves.
        script = "trap 'echo asked > \"$0\"; exit 0' TERM; while :; do sleep 0.05; done"
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "asked"
            with self.assertRaises(subprocess.TimeoutExpired):
                run.run_gofi(["/bin/sh", "-c", script, str(marker)], timeout=0.5)
            self.assertEqual(marker.read_text().strip(), "asked")
        self.assertIsNone(run._ACTIVE["child"])


class KeepAwake(Fixture):
    def test_sidecar_watches_this_process_and_is_stopped(self):
        started = []
        child = Mock()

        def popen(command, **kwargs):
            started.append(command)
            return child
        handle = run.keep_awake(4242, platform="darwin", popen=popen, exists=lambda p: True)
        self.assertEqual(started, [["/usr/bin/caffeinate", "-i", "-w", "4242"]])
        handle()
        child.terminate.assert_called_once()

    def test_no_sidecar_off_the_mac_or_without_the_tool(self):
        popen = Mock(side_effect=AssertionError("must not start"))
        run.keep_awake(1, platform="linux", popen=popen, exists=lambda p: True)()
        run.keep_awake(1, platform="darwin", popen=popen, exists=lambda p: False)()

    def test_download_runs_inside_the_keep_awake_window(self):
        order = []
        runner = self.gofi(0, [self.track("downloaded")], also=lambda c, k: order.append("gofi"))
        self.go(TRACK, runner, sidecar=lambda: (order.append("awake"), lambda: order.append("released"))[1])
        self.assertEqual(order, ["awake", "gofi", "released"])


class Timings(Fixture):
    def test_report_says_when_gofi_started(self):
        report, _ = self.go(TRACK, self.gofi(0, [self.track("downloaded")]), wall=lambda: 1700000000.5)
        self.assertEqual(report["timings"]["gofi_started_at"], "2023-11-14T22:13:20.500Z")


class AuthCommand(unittest.TestCase):
    def state(self, code, text=""):
        runner = Mock(return_value=SimpleNamespace(returncode=code, stdout=text))
        return auth.command_state("gofi", ["auth", "spotify", "--check"], ".", {}, runner)

    def test_exit_codes_decide_before_any_text(self):
        table = {10: "reauth_required", 11: "capability_required", 12: "transport_error",
                 13: "rate_limited", 14: "provider_error", 15: "configuration_error"}
        for code, status in table.items():
            with self.subTest(code=code):
                self.assertEqual(self.state(code, "invalid_grant timeout 403")["status"], status)

    def test_unknown_text_is_not_a_sign_in_problem(self):
        state = self.state(1, "write: bad file descriptor")
        self.assertEqual(state, {"status": "provider_error", "reason": "unclassified_command_failure"})

    def test_old_build_text_still_recognized(self):
        self.assertEqual(self.state(1, "oauth2: invalid_grant")["status"], "reauth_required")
        self.assertEqual(self.state(1, "dial tcp: no such host")["status"], "transport_error")


class EnvFilePairing(unittest.TestCase):
    def test_new_build_saves_the_session_to_a_private_temp_file(self):
        calls = []

        def runner(command, *, cwd, env, **kwargs):
            calls.append(list(command))
            self.assertNotIn("GOFI_ENV_FILE", env)
            if command[-1] == "--help":
                return SimpleNamespace(returncode=0, stdout="--force --env-file string")
            target = Path(command[command.index("--env-file") + 1])
            self.assertNotIn("DEEZER_ARL", env)
            self.assertEqual(target.parent, Path(cwd))
            target.write_text("DEEZER_ARL=" + TOKEN + "\n")
            return SimpleNamespace(returncode=0, stdout="private")
        token, state = auth.browser_candidate(
            "gofi", {"DEEZER_ARL": "a" * 185, "GOFI_ENV_FILE": "/elsewhere/.env"}, runner)
        self.assertEqual((token, state["status"]), (TOKEN, "authenticated"))
        self.assertEqual(calls[0][1:], ["auth", "deezer", "--help"])
        self.assertEqual(calls[1][1:4], ["auth", "deezer", "--force"])

    def test_old_build_keeps_the_isolated_folder(self):
        def runner(command, *, cwd, env, **kwargs):
            # An old build would save straight to the file this names, unchecked.
            self.assertNotIn("GOFI_ENV_FILE", env)
            if command[-1] == "--help":
                return SimpleNamespace(returncode=0, stdout="--force")
            self.assertNotIn("--env-file", command)
            (Path(cwd) / ".env").write_text("DEEZER_ARL=" + TOKEN)
            return SimpleNamespace(returncode=0, stdout="")
        self.assertEqual(auth.browser_candidate("gofi", {"GOFI_ENV_FILE": "/elsewhere/.env"}, runner)[0], TOKEN)


if __name__ == "__main__":
    unittest.main()
