"""Controls for the one place that says whether a run ended a test."""

import unittest

from inventory import outcomes


def action(run=1, shard=1, attempt=1, writer="test"):
    return {"run": run, "shard": shard, "attempt": attempt, "status": "PASSED", "writer": writer}


def row(name, result, run=1, shard=1, attempt=1):
    return {"name": name, "result": result,
            "attempt": {"run": run, "shard": shard, "attempt": attempt}}


def states(actions, rows, **named):
    """The state of each name in each run number of a target with these actions and results."""
    found = outcomes.outcomes({"label": "//p:t", "actions": actions, "tests": rows}, **named)
    return {run: {name: outcome.state for name, outcome in names.items()}
            for run, names in found.items()}


class EndsTests(unittest.TestCase):
    def test_a_pass_or_a_failure_the_test_reported_ends_a_name(self):
        for result in ("pass", "fail"):
            self.assertTrue(outcomes.ends(result, writer="test"))

    def test_a_skip_and_a_case_with_no_end_end_nothing(self):
        for result in ("skip", "unfinished", None, "PASSED"):
            for graph_named in (False, True):
                self.assertFalse(outcomes.ends(result, writer="test", graph_named=graph_named))

    def test_a_report_bazel_wrote_ends_only_the_case_the_graph_names(self):
        """Bazel writes a report only where the test wrote none: one case, named after the file
        it ran. Its failure is the same whether a test of one case failed or a test of many was
        killed, so it ends nothing; its pass ends the one case the rule graph gives such a
        target, and no name of a target that reports its own cases."""
        self.assertTrue(outcomes.ends("pass", writer="bazel", graph_named=True))
        self.assertFalse(outcomes.ends("pass", writer="bazel"))
        for result in ("fail", "unfinished", "skip"):
            self.assertFalse(outcomes.ends(result, writer="bazel", graph_named=True))

    def test_a_report_whose_writer_nothing_names_ends_nothing(self):
        for writer in (None, "", "runner"):
            for graph_named in (False, True):
                self.assertFalse(outcomes.ends("pass", writer=writer, graph_named=graph_named))


class OutcomesTests(unittest.TestCase):
    def test_each_run_number_is_read_on_its_own(self):
        self.assertEqual(
            states([action(run=1), action(run=2)], [row("TestA", "pass"),
                                                    row("TestB", "pass"),
                                                    row("TestA", "fail", run=2)]),
            {1: {"TestA": "pass", "TestB": "pass"}, 2: {"TestA": "fail"}})

    def test_the_last_attempt_of_a_shard_stands_whatever_it_reports(self):
        self.assertEqual(
            states([action(attempt=10), action(attempt=2)],
                   [row("TestA", "pass", attempt=2), row("TestB", "pass", attempt=2),
                    row("TestA", "unfinished", attempt=10)]),
            {1: {"TestA": "unfinished", "TestB": "left-out"}})

    def test_a_first_attempt_that_wrote_no_report_leaves_nothing_behind(self):
        """Bazel wrote the report of the attempt that was killed, and its one case is the file
        Bazel ran: no test of the target, and nothing the attempt that stands left out."""
        self.assertEqual(
            states([action(writer="bazel"), action(attempt=2)],
                   [row("p/t", "unfinished"), row("TestA", "pass", attempt=2)]),
            {1: {"TestA": "pass"}})

    def test_a_name_two_shards_share_is_ended_only_where_each_ended_it(self):
        """The name of a test whose subtests are split over the shards. The state that says least
        of it is the one it has."""
        actions = [action(shard=1), action(shard=2)]
        subtests = [row("TestA/x", "pass"), row("TestA/y", "pass", shard=2)]
        for second, state in (("pass", "pass"), ("fail", "fail"), ("skip", "skip"),
                              ("unfinished", "unfinished")):
            with self.subTest(second=second):
                found = states(actions, [row("TestA", "pass"), row("TestA", second, shard=2),
                                         *subtests])
                self.assertEqual(found[1]["TestA"], state)

    def test_a_shard_that_reports_a_subtest_and_not_its_test_did_not_end_the_test(self):
        """The other shard ended its own part of TestA, which says nothing of this one's."""
        found = states([action(shard=1), action(shard=2)],
                       [row("TestA", "pass"), row("TestA/x", "pass"),
                        row("TestA/y", "pass", shard=2)])
        self.assertEqual(found, {1: {"TestA": "left-out", "TestA/x": "pass", "TestA/y": "pass"}})

    def test_a_slash_in_a_name_that_is_no_subtest_names_no_test(self):
        rows = [row('["b/x.test.ts","adds"]', "pass"), row("[chromium] a/b", "pass")]
        self.assertEqual(states([action()], rows), {1: {held["name"]: "pass" for held in rows}})

    def test_a_name_with_no_subtest_that_two_shards_share_is_double(self):
        found = states([action(shard=1), action(shard=2)],
                       [row("TestA", "pass"), row("TestA", "pass", shard=2)])
        self.assertEqual(found, {1: {"TestA": "double"}})

    def test_one_shard_whose_report_bazel_wrote_leaves_the_others_ended(self):
        """The writer is of one report, not of the target."""
        found = states([action(shard=1), action(shard=2, writer="bazel")],
                       [row("TestA", "pass"), row("p/t", "unfinished", shard=2)])
        self.assertEqual(found, {1: {"TestA": "pass", "p/t": "unreported"}})

    def test_a_target_that_names_no_action_ended_nothing_and_says_so(self):
        for actions in (None, [], [{"run": 1, "shard": 1}], ["1"]):
            with self.subTest(actions=actions):
                target = {"label": "//p:t", "actions": actions, "tests": [row("TestA", "pass")]}
                self.assertEqual(outcomes.outcomes(target), {})
                self.assertEqual(len(outcomes.shape_problems(target)), 1)

    def test_a_result_of_no_action_of_the_target_is_named_and_ends_nothing(self):
        rows = [row("TestA", "pass", shard=3)]
        self.assertEqual(states([action()], rows), {1: {"TestA": "left-out"}})
        line, = outcomes.shape_problems({"label": "//p:t", "actions": [action()], "tests": rows})
        self.assertIn("TestA", line)


class EvidenceTests(unittest.TestCase):
    """What a run must be to say which names a target computes: each action that stands passed."""

    def lines(self, actions, rows=()):
        return outcomes.unpassed({"label": "//p:t", "actions": actions, "tests": list(rows)})

    def test_a_run_whose_last_attempts_passed_is_evidence(self):
        failed = {**action(attempt=1), "status": "FAILED"}
        self.assertEqual(self.lines([failed, action(attempt=2), action(shard=2)],
                                    [row("TestA", "fail"), row("TestA", "pass", attempt=2),
                                     row("TestB", "skip", shard=2)]), [])

    def test_an_action_that_did_not_pass_is_named_whatever_its_report_says(self):
        for status in ("FAILED", "TIMEOUT", None):
            line, = self.lines([action(), {**action(run=2), "status": status}],
                               [row("TestA", "pass"), row("TestA", "pass", run=2)])
            self.assertIn(f"run 2 shard 1 attempt 1 ended {status}, so", line)

    def test_a_failed_or_unfinished_test_is_named_whatever_the_action_says(self):
        for result in ("fail", "unfinished"):
            line, = self.lines([action()], [row("TestA", result), row("TestB", "pass")])
            self.assertIn("(TestA)", line)

    def test_a_result_that_no_cache_served_is_the_only_answer_for_a_skip(self):
        view = {"//p:a": {1: {}}, "//p:b": {1: {}}, "//p:c": {1: {}}}
        targets = [{"label": "//p:a", "cached": False}, {"label": "//p:b", "cached": True},
                   {"label": "//p:c"}]
        self.assertEqual(list(outcomes.fresh(targets, view)), ["//p:a"])


class EndedInTests(unittest.TestCase):
    """The other target a skip's declaration names is a witness only where it ended the test."""

    def found(self, *held):
        return outcomes.ended_in("TestA", "//p:here", ["//p:here", "//p:there"], {
            "//p:here": {1: {"TestA": outcomes.Outcome("pass")}},
            **({"//p:there": {number: names for number, names in enumerate(held, 1)}}
               if held else {})})

    def test_the_named_target_that_ended_it_in_each_run_number_is_the_witness(self):
        ended = {"TestA": outcomes.Outcome("pass")}
        self.assertEqual(self.found(ended), "//p:there")
        self.assertEqual(self.found(ended, {"TestA": outcomes.Outcome("fail")}), "//p:there")

    def test_a_target_that_left_it_out_of_one_run_number_is_none(self):
        ended = {"TestA": outcomes.Outcome("pass")}
        for held in ((), ({},), (ended, {}), (ended, {"TestA": outcomes.Outcome("skip")})):
            with self.subTest(held=held):
                self.assertIsNone(self.found(*held))


if __name__ == "__main__":
    unittest.main()
