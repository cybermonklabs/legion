import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1] / "inputs/step1-m9/scoped-controls"
API = "TestEveryStoredReadAnswersQOfItsReader"
REFS = "TestGoingRunsBacklinkCountDistinguishesPersonScope"
PACKAGE = "github.com/sjawhar/envoy/internal/dispatch/"


def event(package, action, test=None, output=None):
    value = {"Action": action, "Package": PACKAGE + package}
    if test is not None:
        value["Test"] = test
    if output is not None:
        value["Output"] = output
    return value


def fixture(control):
    expected = {
        API + "/first-frame": [
            "the first frame of BRK-1 as a answers 3, want its Q, 4 (Q(NULL) = 2): off by -1",
            "the first frame of BRK-1 as person-scoped answers 3, want its Q, 4 (Q(NULL) = 2): off by -1",
        ]
    }
    if control == "omit-scoped":
        expected[API + "/sql-reader-person-scope"] = [
            "the SQL stored reader as person-scoped answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"
        ]
        for name, path in (
            ("v1-no-form", "/api/v1/issues/BRK-1"),
            ("v1-stored-or-live", "/api/v1/issues/BRK-1?referenced_by_count=stored_or_live"),
            ("v1-stored", "/api/v1/issues/BRK-1?referenced_by_count=stored"),
            ("v2-count", "/api/v2/issues/BRK-1?include=referenced_by_count"),
        ):
            expected[API + "/" + name] = [
                f"GET {path} as {reader} answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"
                for reader in ("a", "person-scoped")
            ]
    if control == "omit-credential":
        expected = {
            API + "/" + name: [message]
            for name, message in (
                ("first-frame", "the first frame of BRK-1 as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
                ("v1-no-form", "GET /api/v1/issues/BRK-1 as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
                ("v1-stored-or-live", "GET /api/v1/issues/BRK-1?referenced_by_count=stored_or_live as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
                ("v1-stored", "GET /api/v1/issues/BRK-1?referenced_by_count=stored as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
                ("v2-count", "GET /api/v2/issues/BRK-1?include=referenced_by_count as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
            )
        }
    api = [event("api", "start"), event("api", "run", API)]
    for test, messages in expected.items():
        api.append(event("api", "run", test))
        api.extend(event("api", "output", test, f"    backlink_read_parts_test.go:421: {message}\n") for message in messages)
        api.append(event("api", "fail", test))
    passed = []
    if control != "recorded-frame":
        passed.append(API + "/one-read-of-the-count")
    if control == "omit-credential":
        passed.append(API + "/sql-reader-person-scope")
    for test in passed:
        api.extend((event("api", "run", test), event("api", "pass", test)))
    api.extend((event("api", "fail", API), event("api", "fail")))
    refs = [event("refs", "start"), event("refs", "run", REFS)]
    for name in ("scoped", "unscoped"):
        test = REFS + "/" + name
        refs.append(event("refs", "run", test))
        if name == "scoped" and control == "omit-scoped":
            refs.append(event("refs", "output", test, "    backlink_parts_test.go:433: stored count = {Count:0 Stored:true} (<nil>), want 1 stored\n"))
        refs.append(event("refs", "fail" if name == "scoped" and control == "omit-scoped" else "pass", test))
    action = "fail" if control == "omit-scoped" else "pass"
    refs.extend((event("refs", action, REFS), event("refs", action)))
    return {"api": api, "refs": refs}


class JudgeControlsTest(unittest.TestCase):
    def judge(self, control, events, statuses=None):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name, values in events.items():
                (root / f"{name}.jsonl").write_text("".join((json.dumps(value) if isinstance(value, dict) else value) + "\n" for value in values))
                status = 0 if name == "refs" and control != "omit-scoped" else 1
                (root / f"{name}.status").write_text(str((statuses or {}).get(name, status)) + "\n")
            result = subprocess.run([sys.executable, "-B", str(ROOT / "judge-control.py"), control, directory], text=True, capture_output=True)
            return result.returncode, result.stdout + result.stderr

    def test_complete_synthetic_events_match(self):
        for control in ("omit-credential", "omit-scoped", "recorded-frame"):
            with self.subTest(control=control):
                code, output = self.judge(control, fixture(control))
                self.assertEqual(code, 0, output)
                self.assertIn("status=MATCH", output)

    def test_duplicate_expected_failure_is_rejected(self):
        for control in ("omit-credential", "omit-scoped", "recorded-frame"):
            with self.subTest(control=control):
                values = fixture(control)
                values["api"].append(event("api", "fail", API + "/first-frame"))
                self.assertNotEqual(self.judge(control, values)[0], 0)

    def test_missing_expected_failure_is_rejected(self):
        values = fixture("omit-scoped")
        values["api"] = [value for value in values["api"] if not (value["Action"] == "fail" and value.get("Test") == API + "/v1-stored")]
        self.assertNotEqual(self.judge("omit-scoped", values)[0], 0)

    def test_duplicate_diagnostic_is_rejected(self):
        values = fixture("omit-scoped")
        values["refs"].append(next(value for value in values["refs"] if value["Action"] == "output"))
        self.assertNotEqual(self.judge("omit-scoped", values)[0], 0)

    def test_unscoped_pass_is_required(self):
        for control in ("omit-credential", "omit-scoped", "recorded-frame"):
            with self.subTest(control=control):
                values = fixture(control)
                values["refs"] = [value for value in values["refs"] if not (value["Action"] == "pass" and value.get("Test") == REFS + "/unscoped")]
                self.assertNotEqual(self.judge(control, values)[0], 0)

    def test_extra_diagnostic_is_rejected(self):
        values = fixture("recorded-frame")
        values["api"].append(event("api", "output", API + "/first-frame", "    other_test.go:1: unrelated failure\n"))
        self.assertNotEqual(self.judge("recorded-frame", values)[0], 0)

    def test_wrong_exit_is_rejected(self):
        self.assertNotEqual(self.judge("omit-scoped", fixture("omit-scoped"), {"api": 0})[0], 0)

    def test_skip_is_rejected(self):
        values = fixture("omit-scoped")
        values["api"].append(event("api", "skip", API + "/unexpected"))
        self.assertNotEqual(self.judge("omit-scoped", values)[0], 0)

    def test_extra_scoped_failure_rejects_credential_only_control(self):
        values = fixture("omit-credential")
        values["api"].append(event("api", "output", API + "/v1-no-form", "    backlink_read_parts_test.go:421: GET /api/v1/issues/BRK-1 as a answers 3, want its Q, 4 (Q(NULL) = 2): off by -1\n"))
        self.assertNotEqual(self.judge("omit-credential", values)[0], 0)

    def test_untouched_refs_must_pass_for_recorded_frame(self):
        values = fixture("recorded-frame")
        values["refs"].append(event("refs", "fail", REFS + "/scoped"))
        self.assertNotEqual(self.judge("recorded-frame", values)[0], 0)

    def test_dependency_download_stderr_is_not_a_test_diagnostic(self):
        values = fixture("omit-scoped")
        values["api"].insert(0, "go: downloading example.com/dependency v1.0.0")
        code, output = self.judge("omit-scoped", values)
        self.assertEqual(code, 0, output)

    def test_successful_database_clone_log_is_not_a_failure_diagnostic(self):
        for control in ("omit-credential", "omit-scoped", "recorded-frame"):
            with self.subTest(control=control):
                values = fixture(control)
                for package, test, filename in (("api", API, "backlink_read_parts_test.go"), ("refs", REFS, "backlink_parts_test.go")):
                    values[package].append(event(package, "output", test, f"    {filename}:42: storetest: dispatch_test_run_abcd_1234 cloned from dispatch_shared_v1_5678_90ab in 58ms\n"))
                code, output = self.judge(control, values)
                self.assertEqual(code, 0, output)

    def test_database_failure_log_is_not_ignored(self):
        values = fixture("omit-scoped")
        values["api"].append(event("api", "output", API, "    backlink_read_parts_test.go:42: storetest: could not clone database\n"))
        self.assertNotEqual(self.judge("omit-scoped", values)[0], 0)

    def test_build_failure_is_rejected(self):
        values = fixture("omit-scoped")
        values["api"].append({"Action": "build-fail", "ImportPath": PACKAGE + "api"})
        self.assertNotEqual(self.judge("omit-scoped", values)[0], 0)

    def test_unknown_mutation_is_rejected(self):
        self.assertNotEqual(self.judge("unknown", fixture("omit-scoped"))[0], 0)


if __name__ == "__main__":
    unittest.main()
