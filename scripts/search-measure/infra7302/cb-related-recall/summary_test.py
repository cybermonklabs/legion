import importlib.util
from pathlib import Path
import unittest


spec = importlib.util.spec_from_file_location("recall_summary", Path(__file__).with_name("summary.py"))
summary = importlib.util.module_from_spec(spec)
spec.loader.exec_module(summary)

TEST = "TestRelatedRecallOnDuplicates"
RESULT = (
    "    related_recall_measure_test.go:970: recall result on the load "
    "{Corpus:example Issues:3 Versions:3 SearchItems:6 Queued:0 Text:example SearchRows:example}: "
    "of the 2 pairs whose target is open, the check's keyword query lists 2, "
    "main's ranking 2, the old 40-word OR query 1\n"
)
FLOOR = "    related_recall_measure_test.go:975: the check's keyword query lists the target for 0 of the 2 pairs whose target is open, under the floor of example\n"
COUNT = "    related_recall_measure_test.go:980: main's ranking lists the target for 1 of the 2 pairs whose target is open, want DISPATCH_RECALL_MAIN_COUNT's 2, the count the floor's ratio was fitted to\n"
COUNT_RESULT = RESULT.replace("main's ranking 2,", "main's ranking 1,")


def log(body=RESULT, outcome="PASS"):
    return (
        f"=== RUN   {TEST}\n=== PAUSE {TEST}\n=== CONT  {TEST}\n"
        + body
        + f"--- {outcome}: {TEST} (1.00s)\n{outcome}\n"
    )


class SummaryTests(unittest.TestCase):
    def test_reads_counts_and_exact_passing_case(self):
        result = summary.inspect(log(), 0, TEST, "")
        self.assertEqual(result["verdict"], "PASS")
        self.assertEqual(result["counts"], {"open_pairs": 2, "head": 2, "main": 2, "old": 1})

    def test_frames_and_parallel_name_switches_keep_ownership(self):
        text = log().replace(
            RESULT,
            "=== NAME  TestUnrelated\n    other_test.go:1: under the floor of unrelated\n"
            + f"=== NAME  {TEST}\n" + RESULT,
        )
        framed = "\x16" + text.replace("\n", "\r\n\x16")
        result = summary.inspect(framed, 0, TEST, "")
        self.assertEqual(result["verdict"], "PASS")
        self.assertEqual(result["floor_lines"], 0)

    def test_no_skip_is_accepted(self):
        result = summary.inspect(log() + "--- SKIP: TestOther (0.00s)\n", 0, TEST, "")
        self.assertEqual(result["verdict"], "FAIL")
        self.assertEqual(result["skips"], 1)

    def test_result_from_another_test_cannot_prove_run(self):
        result = summary.inspect(log(f"=== NAME  TestOther\n{RESULT}"), 0, TEST, "")
        self.assertEqual(result["verdict"], "FAIL")
        self.assertEqual(result["result_lines"], 0)

    def test_recency_requires_only_its_floor_failure(self):
        pair = '    related_recall_measure_test.go:794: EX-2 "duplicate of" EX-1, forward: query EX-2, target EX-1 [open] (4 terms): details\n'
        result = summary.inspect(log(pair + RESULT + FLOOR, "FAIL"), 1, TEST, "recency")
        self.assertEqual(result["control_outcome"], "caught")
        self.assertEqual(result["verdict"], "FAIL")
        for body in (RESULT + COUNT + FLOOR, RESULT + COUNT, RESULT):
            with self.subTest(body=body):
                result = summary.inspect(log(body, "FAIL"), 1, TEST, "recency")
                self.assertEqual(result["control_outcome"], "inconclusive")

    def test_omitted_markdown_requires_actual_main_count_failure(self):
        result = summary.inspect(log(COUNT_RESULT + COUNT, "FAIL"), 1, TEST, "omit-target-markdown")
        self.assertEqual(result["control_outcome"], "caught")
        self.assertEqual(result["verdict"], "FAIL")
        self.assertEqual(result["main_count_failure"], {"actual": 1, "open_pairs": 2, "expected": 2})
        for body, outcome, status in ((RESULT, "PASS", 0), (RESULT + FLOOR, "FAIL", 1)):
            with self.subTest(body=body):
                result = summary.inspect(log(body, outcome), status, TEST, "omit-target-markdown")
                self.assertEqual(result["control_outcome"], "inconclusive")

    def test_extra_assertion_or_process_failure_invalidates_control(self):
        for extra in (
            "    store_test.go:20: another assertion failed\n",
            "panic: unrelated failure\n",
            "FAIL: undeclared content writes\n",
            "    related_recall_measure_test.go:364: drop dispatch_recall_example: failed\n",
            "    related_recall_measure_test.go:100: early assertion failed\n",
        ):
            for control, body in (("recency", RESULT + FLOOR), ("omit-target-markdown", COUNT_RESULT + COUNT)):
                with self.subTest(extra=extra, control=control):
                    result = summary.inspect(log(extra + body, "FAIL"), 1, TEST, control)
                    self.assertEqual(result["control_outcome"], "inconclusive")
        result = summary.inspect(log(RESULT + FLOOR, "FAIL"), 2, TEST, "recency")
        self.assertEqual(result["control_outcome"], "inconclusive")

    def test_omitted_markdown_allows_floor_failure_beside_count(self):
        result = summary.inspect(log(COUNT_RESULT + COUNT + FLOOR, "FAIL"), 1, TEST, "omit-target-markdown")
        self.assertEqual(result["control_outcome"], "caught")
        self.assertEqual(result["floor_lines"], 1)
        self.assertEqual(result["verdict"], "FAIL")

    def test_count_failure_must_agree_with_measured_counts_and_differ_from_pin(self):
        for body in (
            RESULT + COUNT,
            COUNT_RESULT + COUNT.replace("for 1 of", "for 2 of"),
            COUNT_RESULT + COUNT.replace("of the 2 pairs", "of the 3 pairs"),
            COUNT_RESULT + COUNT.replace("COUNT's 2,", "COUNT's 1,"),
            COUNT_RESULT + "    related_recall_measure_test.go:980: want DISPATCH_RECALL_MAIN_COUNT's 2\n",
            COUNT_RESULT + COUNT + COUNT,
        ):
            with self.subTest(body=body):
                result = summary.inspect(log(body, "FAIL"), 1, TEST, "omit-target-markdown")
                self.assertEqual(result["control_outcome"], "inconclusive")

    def test_staging_contract_failure_cannot_prove_omission_control(self):
        name = "TestRecallStagePairStagesAndRestoresTheTargetsText"
        staging = (
            f"=== RUN   {name}\n"
            "    related_recall_measure_test.go:581: target markdown was not staged\n"
            f"--- FAIL: {name} (0.01s)\n"
        )
        result = summary.inspect(log(COUNT_RESULT + COUNT, "FAIL") + staging, 1, TEST, "omit-target-markdown")
        self.assertEqual(result["control_outcome"], "inconclusive")
        result = summary.inspect(log(COUNT_RESULT + COUNT + FLOOR + "    stage_test.go:1: another assertion failed\n", "FAIL"), 1, TEST, "omit-target-markdown")
        self.assertEqual(result["control_outcome"], "inconclusive")

    def test_missing_or_repeated_run_is_not_a_pass(self):
        for text in (log().replace(f"=== RUN   {TEST}\n", ""), log() + log()):
            with self.subTest(text=text):
                self.assertEqual(summary.inspect(text, 0, TEST, "")["verdict"], "FAIL")

    def test_load_mode_requires_its_own_ready_marker(self):
        name = "TestLoadRelatedRecallCorpus"
        text = f"=== RUN   {name}\n    related_recall_measure_test.go:1: recall load ready: example\n--- PASS: {name} (1.00s)\nPASS\n"
        self.assertEqual(summary.inspect(text, 0, name, "")["verdict"], "PASS")
        self.assertEqual(summary.inspect(text.replace("recall load ready:", "other:"), 0, name, "")["verdict"], "FAIL")


if __name__ == "__main__":
    unittest.main()
