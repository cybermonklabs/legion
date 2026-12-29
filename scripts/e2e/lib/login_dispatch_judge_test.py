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
                   list_changed=0, apply_ns=0, far_admitted=40, lists=100, native=100,
                   ListenOverflows=0, ListenDrops=0, RetransSegs=0)
        row.update(changes)
        return row

    def evidence(self):
        rows = [dict(kind="configuration", case="wave", sessions=100, rounds=1,
                     binding="production", candidate="a" * 40, baseline="b" * 40),
                dict(kind="database", fsync="on", full_page_writes="on", synchronous_commit="on"),
                dict(kind="no_update", side="candidate", sessions=100, admitted=100,
                     refused=0, causes={}, list_changed=0),
                dict(kind="changed_guard", side="candidate", admitted=1, attempts=1, refused=0,
                     causes={}, list_changed=1, apply_ns=10)]
        for phase in ("first", "stored"):
            rows += [self.round("baseline", phase), self.round("candidate", phase, last=110,
                     apply_ns=10), self.round("pool1", phase, last=180,
                     causes={"path_try_again": 2}, path_no_answer=2, apply_ns=10)]
        return rows

    def test_complete_small_production_run_is_not_qualifying(self):
        result = self.judge.judge(self.evidence())
        self.assertTrue(result["passed"])
        self.assertFalse(result["qualifying"])
        self.assertEqual(result["binding"], "production")

    def test_missing_round_is_not_a_pass(self):
        result = self.judge.judge(self.evidence()[:-1])
        self.assertFalse(result["passed"])
        self.assertIn("missing", " ".join(result["failures"]))

    def test_unadmitted_session_fails_even_if_it_only_saw_list_changed(self):
        rows = self.evidence()
        rows[5].update(admitted=99, refused=2, causes={"list_changed": 2}, list_changed=2)
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_every_refusal_has_one_cause(self):
        rows = self.evidence()
        rows[5]["causes"] = {"waiting_bound": 1}
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_baseline_cannot_report_list_changed(self):
        rows = self.evidence()
        rows[4].update(causes={"list_changed": 2}, list_changed=2)
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_no_update_control_counts_no_list_changed(self):
        rows = self.evidence()
        rows += [dict(kind="no_update", side="candidate", admitted=12, sessions=12,
                      refused=0, causes={}, list_changed=1)]
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_one_connection_must_fail_for_path_capacity(self):
        rows = self.evidence()
        rows[6]["path_no_answer"] = 0
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_a_control_that_fills_the_waiting_places_failed_for_path_capacity(self):
        rows = self.evidence()
        for row in (rows[6], rows[9]):
            row.update(path_no_answer=0, refused=3, causes={"waiting_bound": 3})
        self.assertTrue(self.judge.judge(rows)["passed"])

    def test_a_control_that_waits_no_more_than_the_candidate_is_rejected(self):
        rows = self.evidence()
        rows[6].update(path_no_answer=0, refused=2, causes={"waiting_bound": 2})
        rows[9].update(path_no_answer=0, refused=50, causes={"waiting_bound": 50})
        self.assertEqual(self.judge.judge(rows)["failures"], ["pool1 did not fail for path capacity in first"])

    def test_other_refusals_of_the_control_show_no_path_capacity(self):
        for cause in ("before_connect_connection_error", "authorization"):
            with self.subTest(cause):
                rows = self.evidence()
                rows[6].update(path_no_answer=0, refused=9, causes={cause: 9})
                self.assertEqual(self.judge.judge(rows)["failures"], ["pool1 did not fail for path capacity in first"])

    def test_a_control_within_the_ratio_is_rejected_whatever_it_refused(self):
        rows = self.evidence()
        rows[6].update(last_ns=120, refused=9, causes={"waiting_bound": 9})
        self.assertEqual(self.judge.judge(rows)["failures"], ["pool1 did not fail the last-in ratio in first"])

    def test_slow_candidate_fails_the_unchanged_ratio(self):
        rows = self.evidence()
        rows[5]["last_ns"] = 121
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_a_round_with_lost_connections_is_not_measured(self):
        rows = self.evidence()
        rows[8].update(last_ns=1000, ListenOverflows=5, ListenDrops=5, RetransSegs=9)
        result = self.judge.judge(rows)
        self.assertFalse(result["passed"])
        self.assertEqual(result["failures"], [])
        self.assertEqual(result["not_measured"], ["candidate stored 0"])
        self.assertEqual(list(result["ratios"]), ["first"])

    def test_lost_connections_excuse_no_other_wave(self):
        rows = self.evidence()
        rows[5].update(ListenOverflows=5, ListenDrops=5)
        rows[8]["last_ns"] = 121
        self.assertEqual(self.judge.judge(rows)["failures"], ["candidate last-in ratio exceeds 1.2 for stored"])

    def test_retransmits_alone_leave_a_round_measured(self):
        rows = self.evidence()
        rows[8]["RetransSegs"] = 7
        self.assertTrue(self.judge.judge(rows)["passed"])

    def test_a_round_without_its_listen_queue_counts_fails(self):
        rows = self.evidence()
        del rows[8]["ListenDrops"]
        self.assertIn("missing TCP counts", " ".join(self.judge.judge(rows)["failures"]))

    def test_duplicate_round_cannot_replace_a_missing_round(self):
        rows = self.evidence()
        rows[-1] = dict(rows[6])
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_missing_no_update_control_fails(self):
        rows = self.evidence()
        del rows[2]
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_missing_changed_guard_fails(self):
        rows = self.evidence()
        del rows[3]
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_stale_verdict_must_enter_on_the_same_connection(self):
        rows = self.evidence()
        rows[3].update(admitted=1, attempts=2, refused=1, causes={"list_changed": 1})
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_only_production_binding_can_qualify(self):
        rows = self.evidence()
        rows[0]["binding"] = "unknown"
        self.assertFalse(self.judge.judge(rows)["passed"])

    def distance(self):
        rows = self.evidence()
        rows[0].update(case="distance", rtt_ms=50)
        for row in rows:
            if row.get("side") == "pool1":
                row["side"] = "pool8"
        for operation in ("open", "select"):
            rows.append(dict(kind="network", operation=operation, count=20,
                             average_ns=50_000_000, p99_ns=60_000_000, max_ns=60_000_000))
        for side in ("candidate", "pool8", "unprepared"):
            rows.append(dict(kind="pools", side=side, near_path=8, near_hold=2,
                             far_path=8 if side == "pool8" else 64,
                             far_hold=2 if side == "pool8" else 64))
        for index in range(12):
            for side in ("baseline", "candidate", "unprepared"):
                rows.append(dict(kind="apart", side=side, index=index,
                                 admitted=side != "unprepared", tries=2,
                                 elapsed_ns=100, causes=["authorization"]))
        return rows

    def test_complete_distance_controls_pass(self):
        self.assertTrue(self.judge.judge(self.distance())["passed"])

    def test_missing_distance_connection_fails(self):
        self.assertFalse(self.judge.judge(self.distance()[:-1])["passed"])

    def test_missing_preparation_control_fails(self):
        rows = [row for row in self.distance() if row.get("side") != "unprepared"]
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_preparation_control_must_reject_a_new_session(self):
        rows = self.distance()
        for row in rows:
            if row.get("kind") == "apart" and row.get("side") == "unprepared":
                row["admitted"] = True
        self.assertFalse(self.judge.judge(rows)["passed"])

    def test_distance_cannot_omit_round_trip_measurements(self):
        rows = [row for row in self.distance() if row.get("kind") != "network"]
        self.assertFalse(self.judge.judge(rows)["passed"])


if __name__ == "__main__":
    unittest.main()
