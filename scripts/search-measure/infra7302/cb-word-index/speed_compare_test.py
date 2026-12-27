import contextlib
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import speed_compare  # noqa: E402

PER_ROUND = speed_compare.LEAST_REQUESTS // 2
ROUNDS = ("round-1", "round-2")
SLOW_EMBEDDING = "degraded embedder_unavailable: embed_timeout"
OFF = speed_compare.OFF_ARM


def records(p95s=None, marked=None, count=PER_ROUND, arms=speed_compare.ARMS, graphs=None):
    """Each arm's records, each request at 100 ms but each round's slowest tenth, which is at the
    arm's p95 of p95s (default 500 ms), so that the pool's p95 is that time. The first marked[arm]
    full searches of each round carry a mark."""
    made = []
    for search, scope in speed_compare.FORMS:
        for arm in arms:
            for phase in ROUNDS:
                slowest = count // 10
                times = [100.0] * (count - slowest) + [(p95s or {}).get(arm, 500.0)] * slowest
                marks = (marked or {}).get(arm, 0) if search == "full" else 0
                record = {"build": arm, "phase": phase, "search": search, "scope": scope, "shape": "request",
                          "version": 1, "requests_sha256": "list",
                          "times_ms": times, "drawn_ms": [40.0] * count, "marks": [SLOW_EMBEDDING] * marks + [""] * (count - marks)}
                if search == "full":
                    record["embed_ms"] = [ms / 4 for ms in times]
                record["graphs"] = dict((graphs or {}).get((arm, scope), {"issue": 3, "ask": 3, "message": 3}))
                made.append(record)
    return made


class SpeedCompareTests(unittest.TestCase):
    def run_main(self, made, *arguments):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            log = root / "speed.log"
            log.write_text("".join(f"    f_test.go:1: PRESENT_RESULT {json.dumps(record)}\n" for record in made))
            out, err = io.StringIO(), io.StringIO()
            argv = ["speed_compare.py", "--table", str(root / "t.tsv"), "--verdict", str(root / "v.json"), *arguments, str(log)]
            with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = speed_compare.main()
            verdict = json.loads((root / "v.json").read_text()) if (root / "v.json").exists() else None
            return code, verdict, out.getvalue(), err.getvalue()

    def row(self, verdict, arm, search="full"):
        return next(row for row in verdict["readings"] if (row["arm"], row["search"]) == (arm, search))

    def assertMisses(self, verdict, limit, count, arm=""):
        self.assertEqual(sum(f": {limit}: p95 of {arm}" in failure for failure in verdict["failures"]), count, verdict["failures"])

    def test_passes_at_every_limit(self):
        code, verdict, out, err = self.run_main(records({"main": 600.0, "head": 660.0, "head-two-draws": 1000.0, OFF: 660.0}))
        self.assertEqual((code, verdict["failures"]), (0, []), out + err)
        head = self.row(verdict, "head")
        self.assertEqual([head[name] for name in ("requests", "p50_ms", "p95_ms", "p99_ms", "embed_p95_ms", "embed_ms_of_p95_request")],
                         [400, 100.0, 660.0, 660.0, 165.0, 165.0])
        self.assertIn("p95 of the plain head in the first set is 660.0 ms", out)

    def test_the_third_set_is_judged_over_the_forms_that_both_sides_walked(self):
        none = {"issue": 0, "ask": 0, "message": 0}
        unwalked = {(arm, "one project"): none for arm in ("main", OFF)}
        code, verdict, out, _ = self.run_main(records({"main": 600.0, OFF: 661.0}, graphs=unwalked))
        self.assertEqual((code, verdict["third_set_judged_over"]), (1, ["full in every project"]))
        self.assertMisses(verdict, "the limit against main", 1, OFF)
        self.assertIn("graphs: full in one project: ask scanned 0 times by main and 0 by head-arms-off, ", out)

    def test_a_graph_that_one_side_alone_walked_is_a_miss(self):
        code, verdict, _, _ = self.run_main(records(graphs={(OFF, "every project"): {"issue": 3, "ask": 0, "message": 3}}))
        self.assertEqual((code, len(verdict["failures"])), (1, 1))
        self.assertIn("the graph of ask was scanned 6 times by main and 0 times by head-arms-off", verdict["failures"][0])

    def test_the_reading_is_void_where_no_form_walked_but_for_a_smoke(self):
        none = {(arm, scope): {"issue": 0, "ask": 0, "message": 0} for arm in ("main", OFF) for scope in ("one project", "every project")}
        code, verdict, out, _ = self.run_main(records(graphs=none))
        self.assertEqual((code, verdict["holds"]), (3, False), out)
        self.assertEqual(self.run_main(records(graphs=none), "--any-walk")[0], 0)
        self.assertEqual(self.run_main(records({OFF: 900.0}, graphs=none), "--any-walk")[0], 1)

    def test_fails_past_the_limit_in_ms_alone(self):
        code, verdict, _, _ = self.run_main(records({"main": 1000.0, "head": 1000.0, "head-two-draws": 1000.1, OFF: 1000.0}))
        self.assertEqual(code, 1)
        self.assertMisses(verdict, "the limit in ms", 4)
        self.assertMisses(verdict, "the limit against main", 0)

    def test_fails_past_the_limit_against_main_with_both_under_a_second(self):
        for arm, forms in (("head", 4), (OFF, 2)):
            with self.subTest(arm):
                code, verdict, _, _ = self.run_main(records({"main": 600.0, arm: 661.0}))
                self.assertEqual((code, len(verdict["failures"])), (1, forms))
                self.assertMisses(verdict, "the limit against main", forms, arm)

    def test_the_keyword_forms_of_the_third_set_are_printed_and_not_judged(self):
        made = records()
        for record in made:
            if (record["build"], record["search"]) == (OFF, "keywords"):
                record["times_ms"] = [900.0] * PER_ROUND
        code, verdict, out, _ = self.run_main(made)
        self.assertEqual((code, verdict["failures"]), (0, []), out)
        self.assertIn(f"not judged: keywords in one project: p95 of {OFF} is 900.0 ms, 1.800 times main's", out)

    def test_each_limit_reads_its_own_arms(self):
        slow = {"main": 1200.0, "head": 1200.0, "head-two-draws": 900.0, OFF: 1200.0}
        code, _, out, _ = self.run_main(records(slow))
        self.assertEqual(code, 0, out)

    def test_the_control_fails_every_limit_in_every_form(self):
        code, verdict, _, _ = self.run_main(records(), "--add-ms", "2000")
        self.assertEqual((code, len(verdict["failures"])), (1, 10))
        self.assertMisses(verdict, "the limit in ms", 4)
        self.assertMisses(verdict, "the limit against main", 4, "head is")
        self.assertMisses(verdict, "the limit against main", 2, OFF)
        self.assertEqual((self.row(verdict, "main")["p95_ms"], self.row(verdict, "head")["p95_ms"]), (500.0, 2500.0))

    def test_off_holds_the_limit_against_main_alone(self):
        made = records({"main": 3400.0, OFF: 3740.0}, arms=speed_compare.ARMS_OF_OFF)
        code, verdict, out, err = self.run_main(made, "--off")
        self.assertEqual((code, verdict["failures"]), (0, []), out + err)
        self.assertIn("an early reading of the third set alone", out)
        self.assertIn("VERDICT of the times: within every limit", out)
        code, verdict, _, _ = self.run_main(records({"main": 3400.0, OFF: 3741.0}, arms=speed_compare.ARMS_OF_OFF), "--off")
        self.assertEqual((code, len(verdict["failures"])), (1, 2))
        self.assertMisses(verdict, "the limit against main", 2, OFF)

    def test_the_control_of_off_fails_every_form(self):
        code, verdict, _, _ = self.run_main(records(arms=speed_compare.ARMS_OF_OFF), "--off", "--add-ms", "2000")
        self.assertEqual((code, len(verdict["failures"])), (1, 2))
        self.assertMisses(verdict, "the limit against main", 2, OFF)

    def test_rounds_of_two_arms_are_not_the_full_run(self):
        self.assertEqual(self.run_main(records(arms=speed_compare.ARMS_OF_OFF))[0], 2)
        self.assertEqual(self.run_main(records(arms=(speed_compare.MAIN,)), "--off")[0], 2)

    def test_a_failed_or_degraded_answer_of_the_head_is_slower_than_each_limit(self):
        # 10 of 200 leave the p95 at the slowest time measured; 11 put it past every time.
        every = ("head", "head-two-draws", OFF)
        code, verdict, out, _ = self.run_main(records(marked={arm: 10 for arm in every}))
        self.assertEqual((code, self.row(verdict, "head")["p95_ms"], self.row(verdict, "head")["p99_ms"]), (0, 500.0, None))
        self.assertIn(f"head, full in one project: 20 of 400 answers {SLOW_EMBEDDING}: counted slower than each limit", out)
        code, verdict, _, _ = self.run_main(records(marked={arm: 11 for arm in every}))
        self.assertEqual(code, 1)
        self.assertMisses(verdict, "the limit in ms", 2)
        self.assertMisses(verdict, "the limit against main", 2, "head is")
        self.assertMisses(verdict, "the limit against main", 2, OFF)

    def test_a_degraded_answer_of_main_keeps_its_time_and_is_counted(self):
        code, verdict, out, _ = self.run_main(records(marked={"main": 100}))
        self.assertEqual((code, self.row(verdict, "main")["p95_ms"]), (0, 500.0))
        self.assertEqual(self.row(verdict, "main")["marks"], {SLOW_EMBEDDING: 200})
        self.assertIn("timed as measured", out)

    def test_a_missing_form_or_arm_is_not_judged(self):
        for name, gone in (("form", lambda r: (r["search"], r["scope"]) == ("keywords", "every project")),
                           ("arm", lambda r: r["build"] == OFF),
                           ("round of an arm", lambda r: (r["build"], r["phase"]) == ("main", "round-2")),
                           ("everything", lambda r: True)):
            with self.subTest(name):
                self.assertEqual(self.run_main([r for r in records() if not gone(r)])[0], 2)

    def test_too_few_requests_are_not_judged(self):
        code, _, _, err = self.run_main(records(count=PER_ROUND - 1))
        self.assertEqual(code, 2)
        self.assertIn("fewer than 400", err)

    def test_arms_that_sent_other_requests_are_not_judged(self):
        for field, value in (("requests_sha256", "another"), ("version", 2), ("drawn_ms", [41.0] * PER_ROUND)):
            with self.subTest(field):
                made = records()
                next(r for r in made if r["build"] == "head")[field] = value
                self.assertEqual(self.run_main(made)[0], 2)


if __name__ == "__main__":
    unittest.main()
