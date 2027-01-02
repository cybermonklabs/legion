import copy
import importlib.util
import pathlib
import unittest

path = pathlib.Path(__file__).with_name("sign-in-waves-judge.py")
spec = importlib.util.spec_from_file_location("sign_in_waves_judge", path)
judge = importlib.util.module_from_spec(spec)
spec.loader.exec_module(judge)

LAST = {"legacy": 3000, "main": 6000, "candidate": 3500}
REFUSED = {"legacy": 300, "main": 900, "candidate": 0}


def evidence(plan="stops", **configuration):
    configuration = {"kind": "configuration", "plan": plan, "sides": list(LAST), "sessions": 21700, "rounds": 5, "hangs_ms": [0, 200, 500, 1000], "ended_rows": 2000} | configuration
    events = [configuration]
    for turn in range(configuration["rounds"]):
        for hang in configuration["hangs_ms"]:
            for wave in ("new", "known", "over"):
                for side in configuration["sides"]:
                    events.append({
                        "kind": "wave" if plan == "stops" else "alone", "wave": wave, "hang_ms": hang, "side": side, "turn": turn, "last_ms": LAST[side],
                        "refused": REFUSED[side], "cut": 0, "without_a_path": 0, "hub_lost": 0, "listen_drops": 0, "slow_commits_ms": 0,
                        "stopped_at_ms": 1002 if hang else 0, "longest_commit_ms": hang + 4, "connection_cut": ["on", "on"],
                        "ended_rows": {"nats_ended": 2000} | ({"service_ends": 2000} if side == "candidate" else {}),
                    })
    return events


def changed(events, turns=range(5), **values):
    """events with values in the candidate's waves of known sessions at values["hang_ms"], in turns."""
    events, hang = copy.deepcopy(events), values.pop("hang_ms")
    for event in events:
        if event.get("side") == "candidate" and event["wave"] == "known" and event["hang_ms"] == hang and event["turn"] in turns:
            event.update(values)
    return events


class Judge(unittest.TestCase):
    def failures(self, events):
        result = judge.judge(events)
        self.assertEqual(result["passed"], not result["failures"])
        return result["failures"]

    def test_a_full_run_within_the_limits_qualifies(self):
        self.assertEqual(self.failures(evidence()), [])
        self.assertTrue(judge.judge(evidence())["qualifies"])
        self.assertFalse(judge.judge(evidence(sessions=300))["qualifies"])
        self.assertFalse(judge.judge(evidence(rounds=1))["qualifies"])

    def test_each_limit_is_held_at_its_edge(self):
        for hang, last in ((0, 3600), (200, 3600), (500, 3600), (1000, 6300)):
            for name, most, says in (
                ("last_ms", last, f"times legacy, over {last / LAST['legacy']:.2f}"),
                ("refused", REFUSED["main"], "the median wave refuses 901, over 900"),
            ):
                with self.subTest(hang=hang, limit=name):
                    over = {"hang_ms": hang, name: most + 1}
                    self.assertEqual(self.failures(changed(evidence(), hang_ms=hang, **{name: most})), [])
                    self.assertEqual([says in failure for failure in self.failures(changed(evidence(), **over))], [True])
                    self.assertEqual(self.failures(changed(evidence(), turns=(0, 1), **over)), [], "two waves of five do not move the median")

    def test_one_wave_that_loses_somebody_fails(self):
        for values in ({"cut": 1}, {"without_a_path": 1}, {"hub_lost": 1}, {"listen_drops": 1}):
            with self.subTest(values):
                self.assertEqual(len(self.failures(changed(evidence(), turns=(3,), hang_ms=0, **values))), 1)

    def test_a_wave_that_its_hang_did_not_meet_is_not_measured(self):
        for values in ({"last_ms": 900}, {"longest_commit_ms": 189}):
            with self.subTest(values):
                failures = self.failures(changed(evidence(), turns=(3,), hang_ms=200, **values))
                self.assertEqual(["not measured" in failure for failure in failures], [True])
        self.assertEqual(self.failures(changed(evidence(), hang_ms=0, last_ms=900)), [])
        self.assertEqual(self.failures(changed(evidence(), hang_ms=200, longest_commit_ms=190)), [])
        self.assertEqual(self.failures(changed(evidence(plan="alone"), hang_ms=200, longest_commit_ms=190)), [])
        self.assertEqual(len(self.failures(changed(evidence(plan="alone"), turns=(3,), hang_ms=200, longest_commit_ms=189))), 1)

    def test_a_wave_without_the_cut_or_the_ended_rows_is_not_measured(self):
        full = {"nats_ended": 2000, "service_ends": 2000}
        for values in (
            {"connection_cut": ["on", "off"]},
            {"connection_cut": ["on"]},
            {"connection_cut": ["on", None]},
            {"ended_rows": full | {"nats_ended": 1999}},
            {"ended_rows": full | {"service_ends": 0}},
            {"ended_rows": {"nats_ended": 2000}},
            {"ended_rows": {"service_ends": 2000}},
        ):
            with self.subTest(values):
                failures = self.failures(changed(evidence(), turns=(3,), hang_ms=0, **values))
                self.assertEqual(["not measured" in failure for failure in failures], [True])
        other = evidence()
        next(event for event in other if event.get("side") == "main")["ended_rows"] = {"nats_ended": 0}
        self.assertEqual(len(self.failures(other)), 1)
        row = judge.judge(evidence())["table"][-1]
        self.assertEqual((row["connection_cut"], row["ended_rows"]), ("on on", "nats_ended=2000 service_ends=2000"))

    def test_a_run_from_before_the_ended_rows_is_judged_without_them(self):
        earlier = evidence()
        for event in earlier:
            event.pop("ended_rows")
            event.pop("connection_cut", None)
        self.assertEqual(self.failures(earlier), [])

    def test_a_verdict_that_rests_on_slow_stretches_is_none(self):
        for hang in (0, 500):
            with self.subTest(hang):
                slow = changed(evidence(), turns=(0, 1, 2), hang_ms=hang, last_ms=3700, slow_commits_ms=600)
                self.assertEqual(["not decided" in failure for failure in self.failures(slow)], [False, True])

    def test_missing_evidence_fails(self):
        self.assertTrue(self.failures([]))
        self.assertIn("no limits", self.failures(evidence(plan="another"))[0])
        self.assertEqual(len(self.failures(evidence()[:-1])), 1)
        self.assertEqual(len(self.failures(evidence(plan="alone")[:-1])), 1)

    def test_a_session_alone_is_refused_by_no_hang_of_half_a_second(self):
        alone = evidence(plan="alone", hangs_ms=[500, 1000])
        self.assertEqual(self.failures(alone), [])
        self.assertEqual(self.failures(changed(alone, hang_ms=1000, refused=1)), [])
        self.assertEqual(len(self.failures(changed(alone, turns=(0,), hang_ms=500, refused=1))), 1)


if __name__ == "__main__":
    unittest.main()
