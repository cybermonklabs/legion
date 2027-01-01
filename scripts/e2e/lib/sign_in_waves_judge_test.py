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
    configuration = {"kind": "configuration", "plan": plan, "sides": list(LAST), "sessions": 21700, "rounds": 5, "hangs_ms": [0, 200, 500]} | configuration
    events = [configuration]
    for turn in range(configuration["rounds"]):
        for hang in configuration["hangs_ms"]:
            for wave in ("new", "known", "over"):
                for side in configuration["sides"]:
                    events.append({
                        "kind": "wave" if plan == "stops" else "alone", "wave": wave, "hang_ms": hang, "side": side, "turn": turn, "last_ms": LAST[side],
                        "refused": REFUSED[side], "cut": 0, "without_a_path": 0, "hub_lost": 0, "listen_drops": 0, "slow_commits_ms": 0,
                        "stopped_at_ms": 1002 if hang else 0, "longest_commit_ms": hang + 4,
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

    def test_each_limit_is_held(self):
        for name, values, says in (
            ("without a hang", {"hang_ms": 0, "last_ms": 3700}, "times legacy, over 1.20"),
            ("a short hang", {"hang_ms": 200, "last_ms": 3700}, "times legacy, over 1.20"),
            ("a long hang", {"hang_ms": 500, "last_ms": 6100}, "times legacy, over 2.00"),
            ("refused in a short hang", {"hang_ms": 200, "refused": 301}, "the median wave refuses 301, over 300"),
            ("refused in a long hang", {"hang_ms": 500, "refused": 901}, "the median wave refuses 901, over 900"),
        ):
            with self.subTest(name):
                self.assertEqual(len(self.failures(changed(evidence(), **values))), 1)
                self.assertIn(says, self.failures(changed(evidence(), **values))[0])
                self.assertEqual(self.failures(changed(evidence(), turns=(0, 1), **values)), [], "two waves of five do not move the median")

    def test_as_many_refusals_as_the_limit_allows_pass(self):
        for hang, refused in ((0, 900), (200, 300), (500, 900)):
            with self.subTest(hang):
                self.assertEqual(self.failures(changed(evidence(), hang_ms=hang, refused=refused)), [])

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

    def test_a_verdict_that_rests_on_slow_stretches_is_none(self):
        slow = changed(evidence(), turns=(0, 1, 2), hang_ms=0, last_ms=3700, slow_commits_ms=600)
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
