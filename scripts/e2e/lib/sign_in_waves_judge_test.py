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


def wave(configuration, **values):
    return {
        "kind": "wave", "hang_ms": 0, "refused": 0, "cut": 0, "without_a_path": 0, "hub_lost": 0, "listen_drops": 0, "slow_commits_ms": 0,
        "stopped_at_ms": 0, "longest_commit_ms": 4, "connection_cut": ["on"] * configuration.get("processes", 2), "ended_rows": {"nats_ended": 2000},
    } | values


def evidence(plan="stops", **configuration):
    configuration = {"kind": "configuration", "plan": plan, "sides": list(LAST), "sessions": 21700, "rounds": 5, "hangs_ms": [0, 200, 500, 1000], "ended_rows": 2000} | configuration
    events = [configuration]
    for turn in range(configuration["rounds"]):
        for hang in configuration["hangs_ms"]:
            for kind in ("new", "known", "over"):
                for side in configuration["sides"]:
                    events.append(wave(
                        configuration, kind="wave" if plan == "stops" else "alone", wave=kind, hang_ms=hang, side=side, turn=turn, last_ms=LAST[side],
                        refused=REFUSED[side], stopped_at_ms=1002 if hang else 0, longest_commit_ms=hang + 4,
                        ended_rows={"nats_ended": 2000} | ({"service_ends": 2000} if side == "candidate" else {}),
                    ))
        for side in configuration.get("again", []):
            events.append(wave(configuration, wave="again", side=side, turn=turn, last_ms=150000, sessions=21700, renewed=21700, **{"in": 21700, "in_after_five_minutes": 21700}))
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

    def test_a_run_qualifies_only_where_its_commits_take_as_long_as_productions(self):
        for production, took, qualifies, says in (
            (450, [600, 611, 900], True, []),
            (450, [611, 599], False, ["a commit took 599 us, under 600"]),
            (800, [800, 805], True, []),
            (800, [799, 805], False, ["a commit took 799 us, under 800"]),
            (None, [700], False, ["nobody named how long a commit of production takes (--commit-us)"]),
        ):
            with self.subTest(production=production, took=took):
                events = evidence(commit_us=production) + [{"kind": "database", "one_commit_us": 300}] + [{"kind": "commit", "one_commit_us": one} for one in took]
                result = judge.judge(events)
                self.assertEqual((result["passed"], result["qualifies"], result["unlike_production"]), (True, qualifies, says))

    def test_the_commits_at_the_end_of_a_round_count_and_those_before_the_first_do_not(self):
        for before, says in (((300, 600), []), ((300, 590), ["a commit took 590 us, under 600"])):
            with self.subTest(before=before):
                events = evidence(commit_us=450) + [{"kind": "commit", "before_us": one, "one_commit_us": 630} for one in before]
                self.assertEqual(judge.judge(events)["unlike_production"], says)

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

    def test_each_side_has_as_many_processes_as_the_run_names(self):
        for named, logged, failed in ((3, 3, 0), (3, 2, 1), (1, 1, 0), (1, 2, 1)):
            with self.subTest(named=named, logged=logged):
                failures = self.failures(changed(evidence(processes=named), turns=(3,), hang_ms=0, connection_cut=["on"] * logged))
                self.assertEqual(["the cut of connections" in failure for failure in failures], [True] * failed)

    def test_in_a_wave_again_every_session_is_in_after_five_minutes(self):
        again = evidence(again=["main"])
        self.assertEqual(self.failures(again), [])
        self.assertEqual([(row["side"], row["last_ms"]) for row in judge.judge(again)["table"] if row["wave"] == "again"], [("main", 150000)])
        for values, says in (
            ({"in_after_five_minutes": 21699}, "21699 of 21700 sessions were in after five minutes"),
            ({"hub_lost": 1}, "not measured"),
            ({"listen_drops": 1}, "not measured"),
            ({"cut": 1}, "1 connections cut after they were in"),
            ({"connection_cut": ["on", "off"]}, "not measured"),
            ({"renewed": 21699}, "not measured, since 21700 sessions were in and 21699 stored that their path is in use"),
        ):
            with self.subTest(values):
                other = copy.deepcopy(again)
                other[-1].update(values)
                self.assertEqual([says in failure for failure in self.failures(other)], [True])
        nobody = copy.deepcopy(again)
        del nobody[-1]["last_ms"]
        nobody[-1].update({"in": 0, "in_after_five_minutes": 0, "renewed": 0})
        self.assertEqual(len(self.failures(nobody)), 1)
        self.assertEqual(["main, again: 4 of 5 waves"], self.failures(again[:-1]))
        broken = copy.deepcopy(again)
        broken[-1] = {"kind": "broken_wave", "wave": "again", "hang_ms": 0, "side": "main", "turn": 4, "in": 9, "sessions": 21700}
        self.assertEqual(
            ["main, again: 4 of 5 waves", "main, again, 0 ms, turn 4: not measured, since the driver ended before its record was whole, with 9 of 21700 sessions in"],
            self.failures(broken),
        )

    def test_the_use_of_each_process_is_told_and_not_judged(self):
        events = evidence(processes=2, processors=2, pod_processors=20, rounds=1, hangs_ms=[0])
        main = next(event for event in events if event.get("side") == "main" and event["wave"] == "known")
        main["seconds"] = [
            {"at_ms": 1000, "in": 10, "refused": 40, "cpu_ms": [1800, 499], "pod_cpu_ms": 18000},
            {"at_ms": 2000, "in": 20, "refused": 7, "cpu_ms": [1799, 2000], "pod_cpu_ms": 17999},
            {"at_ms": 2500, "in": 30, "refused": 1, "cpu_ms": [900, 0], "pod_cpu_ms": None},
            {"at_ms": 2625, "in": 31, "refused": 0, "cpu_ms": [500, 0], "pod_cpu_ms": None},
        ]
        result = judge.judge(events)
        self.assertEqual(result["failures"], [])
        self.assertEqual(result["use"], [
            {"wave": "known", "hang_ms": 0, "side": "main", "process": "0", "seconds": 2.625, "highest": 0.9, "full_s": 1.625, "idle_s": 0, "refused_full": 41, "refused_idle": 0},
            {"wave": "known", "hang_ms": 0, "side": "main", "process": "1", "seconds": 2.625, "highest": 1, "full_s": 1, "idle_s": 1.625, "refused_full": 7, "refused_idle": 41},
            {"wave": "known", "hang_ms": 0, "side": "main", "process": "pod", "seconds": 2, "highest": 0.9, "full_s": 1, "idle_s": 0, "refused_full": 40, "refused_idle": 0},
        ])
        for event in events:
            event.pop("processors", None)
        self.assertEqual([row["process"] for row in judge.judge(events)["use"]], ["pod"], "a process without a limit is never full")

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
