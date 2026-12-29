import importlib.util
import pathlib
import unittest


class FollowerEvidenceTests(unittest.TestCase):
    def setUp(self):
        path = pathlib.Path(__file__).with_name("login-dispatch-judge.py")
        spec = importlib.util.spec_from_file_location("follower_judge", path)
        self.judge = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.judge)

    def round(self, side, phase="stored", index=0, last=100, **changes):
        row = dict(kind="round", side=side, phase=phase, index=index, sessions=100,
                   admitted=100, last_ns=last, refused=2, causes={"waiting_bound": 2},
                   list_changed=0, apply_ns=0, far_admitted=40, lists=100, native=100)
        row.update(changes)
        return row

    def evidence(self):
        rows = [dict(kind="configuration", case="wave", sessions=100, rounds=1,
                     binding="overlay", candidate="a" * 40, baseline="b" * 40),
                dict(kind="database", fsync="on", full_page_writes="on", synchronous_commit="on")]
        for phase in ("first", "stored"):
            rows += [self.round("baseline", phase), self.round("candidate", phase, last=110,
                     apply_ns=10), self.round("pool1", phase, last=180,
                     causes={"path_try_again": 2}, path_no_answer=2, apply_ns=10)]
        return rows

    def test_complete_small_overlay_run_is_not_qualifying(self):
        result = self.judge.judge(self.evidence())
        self.assertTrue(result["passed"])
        self.assertFalse(result["qualifying"])
        self.assertEqual(result["binding"], "overlay")

    def test_missing_round_is_not_a_pass(self):
        result = self.judge.judge(self.evidence()[:-1])
        self.assertFalse(result["passed"])
        self.assertIn("missing", " ".join(result["failures"]))

    def test_unadmitted_session_fails_even_if_it_only_saw_list_changed(self):
        rows = self.evidence()
        rows[3].update(admitted=99, refused=2, causes={"list_changed": 2}, list_changed=2)
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_every_refusal_has_one_cause(self):
        rows = self.evidence()
        rows[3]["causes"] = {"waiting_bound": 1}
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_baseline_cannot_report_list_changed(self):
        rows = self.evidence()
        rows[2].update(causes={"list_changed": 2}, list_changed=2)
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_no_update_control_counts_no_list_changed(self):
        rows = self.evidence()
        rows += [dict(kind="no_update", side="candidate", admitted=12, sessions=12,
                      refused=0, causes={}, list_changed=1)]
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_one_connection_must_fail_for_path_capacity(self):
        rows = self.evidence()
        rows[4]["path_no_answer"] = 0
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_slow_candidate_fails_the_unchanged_ratio(self):
        rows = self.evidence()
        rows[3]["last_ns"] = 121
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_duplicate_round_cannot_replace_a_missing_round(self):
        rows = self.evidence()
        rows[-1] = dict(rows[4])
        self.assertFalse(self.judge.judge(rows)["passed"])


if __name__ == "__main__":
    unittest.main()
