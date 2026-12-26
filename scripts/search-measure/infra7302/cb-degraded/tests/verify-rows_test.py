#!/usr/bin/env python3
import contextlib
import importlib.util
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("verify_rows", Path(__file__).with_name("verify-rows.py"))
verify_rows = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verify_rows)

CLONE = (
    "    fixture_test.go:42: storetest: "
    "dispatch_test_run_0123456789abcdef_0123456789abcdef cloned from "
    "dispatch_template_run_0123456789abcdef_fedcba9876543210 in 69ms"
)
ANSWER = '    fixture_test.go:42: a document search of FFAR answered degraded "", want "meaning_partial"'


class FailureRecordsTest(unittest.TestCase):
    def parse(self, body):
        with tempfile.TemporaryDirectory(prefix="a46-parser-") as temporary:
            directory = Path(temporary)
            shard = directory / "api_test"
            shard.mkdir()
            (shard / "test.log").write_text(body)
            return verify_rows.logs(directory)

    def messages(self, entry):
        return ["\n".join(text for _, _, text in record) for record in entry["assertions"]]

    def test_clone_diagnostic_is_not_an_assertion_beside_a_framed_failure(self):
        entries = self.parse(
            "\x16=== RUN   TestRows\n" + CLONE + "\n\x0f" + ANSWER + "\x0e\n"
            "\x16--- FAIL: TestRows (0.01s)\n"
        )
        self.assertEqual(self.messages(entries["TestRows"]), [ANSWER])
        self.assertTrue(verify_rows.status(entries["TestRows"], "FAIL"))

    def test_a_framed_error_at_the_clone_source_line_is_not_ignored(self):
        extra = "    fixture_test.go:42: seed drop a pass index: ERROR: missing index (SQLSTATE 42704)"
        entries = self.parse(
            "=== RUN   TestRows\n" + CLONE + "\n\x0f" + ANSWER + "\x0e\n\x0f" + extra + "\x0e\n"
            "--- FAIL: TestRows (0.01s)\n"
        )
        self.assertEqual(self.messages(entries["TestRows"]), [ANSWER, extra])

    def test_even_exact_clone_text_is_an_assertion_when_error_framed(self):
        entries = self.parse("=== RUN   TestRows\n\x0f" + CLONE + "\x0e\n--- FAIL: TestRows (0.01s)\n")
        self.assertEqual(self.messages(entries["TestRows"]), [CLONE])

    def test_clone_owned_by_failed_parent_is_ordinary_in_a_framed_log(self):
        entries = self.parse(
            "=== RUN   TestRows\n" + CLONE + "\n=== RUN   TestRows/child\n\x0f" + ANSWER + "\x0e\n"
            "--- FAIL: TestRows/child (0.01s)\n--- FAIL: TestRows (0.01s)\n"
        )
        self.assertEqual(self.messages(entries["TestRows"]), [])
        self.assertEqual(self.messages(entries["TestRows/child"]), [ANSWER])

    def test_unknown_diagnostic_at_the_same_line_is_not_ignored(self):
        extra = CLONE + " but cleanup failed"
        entries = self.parse(
            "=== RUN   TestRows\n\x0f" + ANSWER + "\x0e\n" + extra + "\n--- FAIL: TestRows (0.01s)\n"
        )
        self.assertEqual(self.messages(entries["TestRows"]), [ANSWER, extra])

    def test_multiline_failure_keeps_its_continuations_and_line_numbers(self):
        first = "    fixture_test.go:42: a document search of FFAR answered"
        entries = self.parse(
            "=== RUN   TestRows\n\x0f" + first + "\n        [actual]\n    want\n        [expected]\x0e\n"
            "--- FAIL: TestRows (0.01s)\n"
        )
        records = entries["TestRows"]["assertions"]
        self.assertEqual(len(records), 1)
        self.assertEqual([number for _, number, _ in records[0]], [2, 3, 4, 5])
        self.assertEqual(self.messages(entries["TestRows"]), [first + "\n        [actual]\n    want\n        [expected]"])

    def test_parallel_test_ownership_keeps_failure_spans_separate(self):
        entries = self.parse(
            "=== RUN   TestRows/one\n=== PAUSE TestRows/one\n=== NAME  \n"
            "=== RUN   TestRows/two\n=== CONT  TestRows/one\n\x0f" + ANSWER + "\n"
            "=== NAME  TestRows/two\n\x0f    fixture_test.go:42: shutdown failed\x0e\n"
            "=== NAME  TestRows/one\n    expected rows\x0e\n"
            "--- FAIL: TestRows/one (0.01s)\n--- FAIL: TestRows/two (0.01s)\n"
        )
        self.assertEqual(self.messages(entries["TestRows/one"]), [ANSWER + "\n    expected rows"])
        self.assertEqual(self.messages(entries["TestRows/two"]), ["    fixture_test.go:42: shutdown failed"])
        self.assertNotIn("", entries)

    def test_unframed_failures_stay_conservative(self):
        for extra in (
            "seed fixture: ERROR: missing index (SQLSTATE 42704)",
            "search failed: ERROR: statement timeout (SQLSTATE 57014)",
            "testwait: gave up waiting for the barrier",
            "testwait: gave up waiting for the server's shutdown",
        ):
            with self.subTest(extra=extra):
                line = "    fixture_test.go:42: " + extra
                entries = self.parse("=== RUN   TestRows\n" + line + "\n--- FAIL: TestRows (0.01s)\n")
                self.assertEqual(self.messages(entries["TestRows"]), [line])

    def test_unframed_extra_failure_is_kept_beside_framed_failure(self):
        extra = "    fixture_test.go:42: testwait: gave up waiting for shutdown"
        entries = self.parse(
            "=== RUN   TestRows\n\x0f" + ANSWER + "\x0e\n" + extra + "\n--- FAIL: TestRows (0.01s)\n"
        )
        self.assertEqual(self.messages(entries["TestRows"]), [ANSWER, extra])

    def test_clone_without_failure_framing_stays_fail_closed(self):
        entries = self.parse("=== RUN   TestRows\n" + CLONE + "\n--- FAIL: TestRows (0.01s)\n")
        self.assertEqual(self.messages(entries["TestRows"]), [CLONE])

    def test_escaped_markers_are_content_not_failure_boundaries(self):
        message = ANSWER + " literal \x1b\x0f and \x1b\x0e and \x1b\x1b"
        entries = self.parse("=== RUN   TestRows\n\x0f" + message + "\x0e\n--- FAIL: TestRows (0.01s)\n")
        self.assertEqual(self.messages(entries["TestRows"]), [message])

    def test_incomplete_or_unowned_failure_framing_is_refused(self):
        for body in (
            "=== RUN   TestRows\n\x0f" + ANSWER + "\n--- FAIL: TestRows (0.01s)\n",
            "=== RUN   TestRows\n" + ANSWER + "\x0e\n--- FAIL: TestRows (0.01s)\n",
            "=== RUN   TestRows\n\x0f" + ANSWER + "\n\x0f" + ANSWER + "\x0e\n",
            "=== RUN   TestRows\n=== NAME  \n\x0f" + ANSWER + "\x0e\n",
        ):
            with self.subTest(body=body), self.assertRaises(ValueError):
                self.parse(body)


class CollectorVerdictTest(unittest.TestCase):
    def evaluate(self, extra="", witness=ANSWER, failure="FAIL", selection=None,
                 control_roots=("TestRows",), mutate=None):
        with tempfile.TemporaryDirectory(prefix="a46-collector-") as temporary:
            root = Path(temporary)
            out, harness = root / "out", root / "harness"
            out.mkdir()
            harness.mkdir()
            head, mutant, tree = "a" * 40, "b" * 40, "c" * 40
            names = ["TestRows"] + [f"TestOther{at}" for at in range(6)]
            (harness / "names.txt").write_text("".join(f"{name}\tbehavior\n" for name in names))
            (harness / "controls.tsv").write_text("".join(
                f"control.patch\tx\tmissing mark\t{name}\tanswered degraded\n" for name in control_roots
            ))
            (harness / "rows.tsv").write_text("".join(
                f'control.patch\t{name}\t1\t_test[.]go:[0-9]+: a document search of FFAR answered degraded "", want "meaning_partial"\n'
                for name in dict.fromkeys(control_roots)
            ))
            label = "//packages/envoy/internal/dispatch/api:api_test"
            (out / "targets.txt").write_text(label + "\n")
            (out / "steps.tsv").write_text("deal\texit 0\tcommand\ncontrol-control\texit 3\tcommand\n")
            for step in ("positive", "control-control"):
                shard = out / step / "api_test"
                shard.mkdir(parents=True)
                (out / step / "targets.txt").write_text(label + "\n")
                outputs = shard / "test.outputs"
                outputs.mkdir()
                (outputs / "shard-tests.txt").write_text("\n".join(names) + "\n")
                lines = []
                executed = dict.fromkeys(control_roots) if step == "control-control" and selection == "affected" else names
                for name in executed:
                    lines.append(f"=== RUN   {name}\n")
                    if step == "control-control" and name in control_roots:
                        lines.append(CLONE + "\n" + witness + "\n" + extra)
                        lines.append(f"--- {failure}: {name} (0.01s)\n")
                    else:
                        lines.append(f"--- PASS: {name} (0.01s)\n")
                (shard / "test.log").write_text("".join(lines))
            directory = out / "control-control"
            for filename, text in {
                "raw.exit": "3\n", "restore.exit": "0\n", "mutation.commit": mutant + "\n",
                "mutation.tree": tree + "\n", "mutation.commit-object.txt": f"tree {tree}\nparent {head}\n",
                "mutation.pack": "retained object", "mutation.diff": "retained diff",
            }.items():
                (directory / filename).write_text(text)
            (out / "control-control.log").write_text(label + " FAILED\n")
            if mutate is not None:
                mutate(out, harness)
            argv = ["verify-rows.py", str(out), head, str(harness)]
            if selection is not None:
                argv.append(f"--control-selection={selection}")
            with patch.object(sys, "argv", argv), contextlib.redirect_stdout(io.StringIO()):
                result = verify_rows.main()
            return result, json.loads((out / "rows.json").read_text())

    def test_ordinary_clone_does_not_reject_a_prescribed_framed_witness(self):
        result, rows = self.evaluate(witness="\x0f" + ANSWER + "\x0e")
        self.assertEqual(result, 0)
        self.assertEqual(rows["errors"], [])
        self.assertTrue(rows["witnesses"][0]["held"])

    def test_genuine_extra_failures_keep_the_control_failed(self):
        for selection in ("all", "affected"):
            for message in (
                "seed fixture: ERROR: missing index (SQLSTATE 42704)",
                "search failed: ERROR: statement timeout (SQLSTATE 57014)",
                "testwait: gave up waiting for the barrier",
                "testwait: gave up waiting for the server's shutdown",
            ):
                for framed in (False, True):
                    with self.subTest(selection=selection, message=message, framed=framed):
                        extra = "    fixture_test.go:42: " + message
                        if framed:
                            extra = "\x0f" + extra + "\x0e"
                        result, rows = self.evaluate(
                            selection=selection, extra=extra + "\n", witness="\x0f" + ANSWER + "\x0e",
                        )
                        self.assertEqual(result, 1)
                        self.assertTrue(rows["witnesses"][0]["held"])
                        self.assertTrue(any("unrelated assertion failure" in error for error in rows["errors"]))

    def test_an_ordinary_log_cannot_supply_the_prescribed_assertion(self):
        result, rows = self.evaluate(witness=ANSWER, extra="\x0f    fixture_test.go:42: shutdown failed\x0e\n")
        self.assertEqual(result, 1)
        self.assertFalse(rows["witnesses"][0]["held"])

    def test_a_witness_without_its_own_fail_is_not_held(self):
        result, rows = self.evaluate(witness="\x0f" + ANSWER + "\x0e", failure="PASS")
        self.assertEqual(result, 1)
        self.assertFalse(rows["witnesses"][0]["held"])

    def test_affected_only_execution_is_accepted(self):
        result, rows = self.evaluate(
            selection="affected", control_roots=("TestRows", "TestOther0", "TestRows"),
            witness="\x0f" + ANSWER + "\x0e",
        )
        self.assertEqual(result, 0)
        self.assertEqual(rows["errors"], [])
        self.assertEqual({row["test"] for row in rows["witnesses"]}, {"TestRows", "TestOther0"})
        self.assertTrue(all(row["held"] for row in rows["witnesses"]))

    def test_every_distinct_affected_root_is_required(self):
        def mutate(out, harness):
            log = out / "control-control/api_test/test.log"
            log.write_text(log.read_text().split("=== RUN   TestOther0\n")[0])
        result, rows = self.evaluate(
            selection="affected", control_roots=("TestRows", "TestOther0"),
            witness="\x0f" + ANSWER + "\x0e", mutate=mutate,
        )
        self.assertEqual(result, 1)
        self.assertTrue(any("TestOther0 did not run and finish exactly once" in error for error in rows["errors"]))
        self.assertEqual([row["held"] for row in rows["witnesses"]], [True, False])

    def test_all_initial_positive_roots_remain_required_in_each_mode(self):
        for selection in ("all", "affected"):
            with self.subTest(selection=selection):
                def mutate(out, harness):
                    log = out / "positive/api_test/test.log"
                    log.write_text(log.read_text().replace("=== RUN   TestOther5\n--- PASS: TestOther5 (0.01s)\n", ""))
                result, rows = self.evaluate(selection=selection, witness="\x0f" + ANSWER + "\x0e", mutate=mutate)
                self.assertEqual(result, 1)
                self.assertTrue(any("positive: TestOther5 needs its own single RUN and PASS" in error for error in rows["errors"]))

    def test_affected_root_must_run_and_finish_exactly_once(self):
        for body in (
            "",
            "--- FAIL: TestRows (0.01s)\n",
            "=== RUN   TestRows\n",
            "=== RUN   TestRows\n--- SKIP: TestRows (0.01s)\n",
            "=== RUN   TestRows\n=== RUN   TestRows\n\x0f" + ANSWER + "\x0e\n--- FAIL: TestRows (0.01s)\n",
            "=== RUN   TestRows\n\x0f" + ANSWER + "\x0e\n--- FAIL: TestRows (0.01s)\n--- FAIL: TestRows (0.01s)\n",
        ):
            with self.subTest(body=body):
                def mutate(out, harness):
                    (out / "control-control/api_test/test.log").write_text(body)
                result, rows = self.evaluate(selection="affected", mutate=mutate)
                self.assertEqual(result, 1)
                self.assertTrue(any("TestRows did not run and finish exactly once" in error for error in rows["errors"]))
                self.assertFalse(rows["witnesses"][0]["held"])

    def test_unaffected_or_unknown_execution_is_rejected_without_dropping_failures(self):
        for root in ("TestOther0", "TestUnknown"):
            for ending in ("PASS", "FAIL"):
                with self.subTest(root=root, ending=ending):
                    def mutate(out, harness):
                        log = out / "control-control/api_test/test.log"
                        extra = "\x0f    fixture_test.go:42: shutdown failed\x0e\n" if ending == "FAIL" else ""
                        log.write_text(log.read_text() + f"=== RUN   {root}\n" + extra + f"--- {ending}: {root} (0.01s)\n")
                    result, rows = self.evaluate(
                        selection="affected", witness="\x0f" + ANSWER + "\x0e", mutate=mutate,
                    )
                    self.assertEqual(result, 1)
                    self.assertTrue(rows["witnesses"][0]["held"])
                    self.assertTrue(any(f"unexpected test {root}" in error for error in rows["errors"]))
                    if ending == "FAIL":
                        self.assertTrue(any(f"{root} also has an unrelated assertion failure" in error for error in rows["errors"]))

    def test_affected_descendant_requires_its_own_run_and_terminal_result(self):
        for body in (
            "=== RUN   TestRows/extra\n",
            "--- PASS: TestRows/extra (0.01s)\n",
            "=== RUN   TestRows/extra\n--- SKIP: TestRows/extra (0.01s)\n",
            "=== RUN   TestRows/extra\n=== RUN   TestRows/extra\n--- PASS: TestRows/extra (0.01s)\n",
        ):
            with self.subTest(body=body):
                def mutate(out, harness):
                    log = out / "control-control/api_test/test.log"
                    log.write_text(log.read_text() + body)
                result, rows = self.evaluate(selection="affected", witness="\x0f" + ANSWER + "\x0e", mutate=mutate)
                self.assertEqual(result, 1)
                self.assertTrue(any("result for TestRows/extra" in error for error in rows["errors"]))

    def test_prescribed_affected_subrow_cannot_be_missing_or_skip_its_own_assertion(self):
        for child in (
            "",
            "=== RUN   TestRows/child\n--- SKIP: TestRows/child (0.01s)\n",
            "=== RUN   TestRows/child\n--- PASS: TestRows/child (0.01s)\n",
            "=== RUN   TestRows/child\n--- FAIL: TestRows/child (0.01s)\n",
            "=== RUN   TestRows/child\n\x0f" + ANSWER + "\x0e\n--- FAIL: TestRows/child (0.01s)\n",
        ):
            with self.subTest(child=child):
                def mutate(out, harness):
                    rows = harness / "rows.tsv"
                    rows.write_text(rows.read_text().replace("\tTestRows\t", "\tTestRows/child$\t"))
                    positive = out / "positive/api_test/test.log"
                    positive.write_text(positive.read_text() + "=== RUN   TestRows/child\n--- PASS: TestRows/child (0.01s)\n")
                    (out / "control-control/api_test/test.log").write_text(
                        "=== RUN   TestRows\n" + child + "=== NAME  TestRows\n\x0f" + ANSWER + "\x0e\n--- FAIL: TestRows (0.01s)\n"
                    )
                result, rows = self.evaluate(selection="affected", mutate=mutate)
                held = "\x0f" in child
                self.assertEqual(result, 0 if held else 1)
                self.assertEqual(rows["witnesses"][0]["test"], "TestRows/child")
                self.assertEqual(rows["witnesses"][0]["held"], held)

    def test_unselected_shard_needs_its_own_empty_diagnostic_census_and_failed_status(self):
        diagnostic = (
            "database_skips=UNKNOWN\n"
            "database-skips.sh: the report /tmp/report holds no test of github.com/sjawhar/envoy/internal/dispatch/api "
            "that passed or failed, so no skip was counted\n"
        )
        for defect in (None, "diagnostic", "ordinary text", "other package", "census", "selected census", "status", "passed", "wrong shard"):
            with self.subTest(defect=defect):
                def mutate(out, harness):
                    label = "//packages/envoy/internal/dispatch/api:api_test_shard_2"
                    (out / "targets.txt").write_text("//packages/envoy/internal/dispatch/api:api_test\n" + label + "\n")
                    (out / "control-control/targets.txt").write_text("//packages/envoy/internal/dispatch/api:api_test\n" + label + "\n")
                    shard = out / "control-control/api_test_shard_2"
                    (shard / "test.outputs").mkdir(parents=True)
                    text = diagnostic
                    if defect == "diagnostic":
                        text = "database_skips=UNKNOWN\n"
                    elif defect == "ordinary text":
                        text = "ordinary output: " + diagnostic.splitlines()[1] + "\n"
                    elif defect == "other package":
                        text = diagnostic.replace("/internal/dispatch/api", "/internal/dispatch/store")
                    elif defect == "wrong shard":
                        text = ""
                        log = out / "control-control/api_test/test.log"
                        log.write_text(log.read_text() + diagnostic)
                    (shard / "test.log").write_text(text)
                    if defect != "census":
                        census = "TestRows\n" if defect == "selected census" else "TestOther0\n"
                        (shard / "test.outputs/shard-tests.txt").write_text(census)
                    command = out / "control-control.log"
                    if defect != "status":
                        command.write_text(command.read_text() + label + (" PASSED\n" if defect == "passed" else " FAILED\n"))
                result, rows = self.evaluate(selection="affected", witness="\x0f" + ANSWER + "\x0e", mutate=mutate)
                self.assertEqual(result, 0 if defect is None else 1)
                self.assertTrue(rows["witnesses"][0]["held"])
                self.assertEqual(bool(rows["errors"]), defect is not None)

    def test_unexecuted_universe_targets_need_no_logs_or_verdict(self):
        def mutate(out, harness):
            path = out / "targets.txt"
            path.write_text(path.read_text() + "//packages/envoy/internal/dispatch/api:api_test_shard_2\n")
        result, rows = self.evaluate(selection="affected", witness="\x0f" + ANSWER + "\x0e", mutate=mutate)
        self.assertEqual(result, 0)
        self.assertEqual(rows["errors"], [])

    def test_missing_duplicate_and_unknown_executed_manifests_are_refused(self):
        for defect in ("missing", "duplicate", "unknown", "empty"):
            with self.subTest(defect=defect):
                def mutate(out, harness):
                    path = out / "control-control/targets.txt"
                    if defect == "missing":
                        path.unlink()
                    elif defect == "duplicate":
                        path.write_text(path.read_text() * 2)
                    elif defect == "unknown":
                        path.write_text("//packages/envoy/internal/dispatch/api:api_test_shard_99\n")
                    else:
                        path.write_text("")
                with self.assertRaises((OSError, ValueError)):
                    self.evaluate(selection="affected", witness="\x0f" + ANSWER + "\x0e", mutate=mutate)

    def test_retained_unrequested_target_does_not_disappear(self):
        def mutate(out, harness):
            shard = out / "control-control/api_test_shard_2"
            shard.mkdir()
            (shard / "test.log").write_text("=== RUN   TestUnknown\n--- FAIL: TestUnknown (0.01s)\n")
        result, rows = self.evaluate(selection="affected", witness="\x0f" + ANSWER + "\x0e", mutate=mutate)
        self.assertEqual(result, 1)
        self.assertTrue(any("outside its executed-target manifest" in error for error in rows["errors"]))

    def test_legacy_all_mode_does_not_infer_affected_from_missing_results(self):
        for selection in (None, "all"):
            with self.subTest(selection=selection):
                def mutate(out, harness):
                    log = out / "control-control/api_test/test.log"
                    log.write_text(log.read_text().replace("=== RUN   TestOther5\n--- PASS: TestOther5 (0.01s)\n", ""))
                result, rows = self.evaluate(selection=selection, witness="\x0f" + ANSWER + "\x0e", mutate=mutate)
                self.assertEqual(result, 1)
                self.assertTrue(rows["witnesses"][0]["held"])
                self.assertTrue(any("TestOther5 did not run and finish exactly once" in error for error in rows["errors"]))

    def test_explicit_all_mode_accepts_complete_legacy_execution(self):
        result, rows = self.evaluate(selection="all", witness="\x0f" + ANSWER + "\x0e")
        self.assertEqual(result, 0)
        self.assertEqual(rows["errors"], [])

    def test_control_and_witness_root_sets_must_agree(self):
        for defect in ("unknown control", "descendant control", "unselected witness", "unwitnessed control"):
            with self.subTest(defect=defect):
                def mutate(out, harness):
                    controls, rows = harness / "controls.tsv", harness / "rows.tsv"
                    if defect in {"unknown control", "descendant control"}:
                        name = "TestUnknown" if defect == "unknown control" else "TestRows/child"
                        controls.write_text(controls.read_text().replace("\tTestRows\t", f"\t{name}\t"))
                    elif defect == "unselected witness":
                        rows.write_text(rows.read_text().replace("\tTestRows\t", "\tTestOther0\t"))
                    else:
                        controls.write_text(controls.read_text() + "control.patch\tx\tmissing mark\tTestOther0\tanswered degraded\n")
                with self.assertRaises(ValueError):
                    self.evaluate(selection="affected", mutate=mutate)

    def test_unknown_control_selection_is_rejected(self):
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as error:
            self.evaluate(selection="unknown")
        self.assertEqual(error.exception.code, 2)


if __name__ == "__main__":
    unittest.main()
