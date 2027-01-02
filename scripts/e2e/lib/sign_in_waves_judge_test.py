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
LOSS = {"after_ms": 3000, "answers": ["503  after 9 ms", "204  after 900 ms"], "connections": 30, "gone_before": 0, "gone_within_ten_seconds": 30, "other_stays": True}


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
            events.append(wave(configuration, wave="again", side=side, turn=turn, last_ms=150000, sessions=21700, renewed=21700, loss=dict(LOSS), **{"in": 21700, "in_after_five_minutes": 21700}))
    return events


def commits(production, changes=None):
    """The commits that the driver measured before each of five rounds and at the end, with changes in the rows that it names by their place."""
    took = max(600, production or 0) + 60
    rows = [{"kind": "commit", "when": f"round {turn}", "before_us": took, "one_commit_us": took, "write_us": took - 30, "floor_us": took - 60, "beside_us": 30, "rest_us": 30} for turn in range(5)]
    rows.append({"kind": "commit", "when": "end", "one_commit_us": took, "write_us": took - 30, "beside_us": 30})
    for at, values in (changes or {}).items():
        rows[at].update(values)
    return rows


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
        for values, qualifies in (({}, True), ({"sessions": 300}, False), ({"rounds": 1}, False)):
            with self.subTest(values):
                result = judge.judge(evidence(commit_us=450, **values) + commits(450))
                self.assertEqual((result["failures"], result["unlike_production"], result["qualifies"]), ([], [], qualifies))
        earlier = judge.judge(evidence())
        self.assertEqual((earlier["passed"], earlier["qualifies"], earlier["unlike_production"]), (True, False, ["nobody named how long a commit of production takes (--commit-us)"]))

    def test_a_wave_beside_judges_is_measured_only_where_they_took_each_sign_in(self):
        for took, fails in (({"admitted": 21600, "budget": 100}, False), ({"admitted": 21699}, True), (None, True)):
            with self.subTest(took):
                events = evidence(sides=list(LAST), hangs_ms=[0], rounds=1)
                events[0]["sides"].append("judged")
                events += [event | {"side": "judged", "last_ms": 9000, "ended_rows": {"nats_ended": 2000}} | ({"judged": took} if took else {}) for event in events if event.get("side") == "candidate"]
                result = judge.judge(events)
                self.assertEqual(result["passed"], not fails, result["failures"])
                row = next(row for row in result["table"] if row["side"] == "judged")
                self.assertEqual(row["judged"], "admitted=21600 budget=100" if not fails else "admitted=21699" if took else "")

    def test_a_run_qualifies_only_where_its_commits_take_as_long_as_productions(self):
        for production, changes, says in (
            (450, {}, []),
            (450, {2: {"one_commit_us": 600}}, []),
            (450, {2: {"one_commit_us": 599, "write_us": 569}}, ["a commit took 599 us, under 600"]),
            (800, {}, []),
            (800, {5: {"one_commit_us": 799}}, ["a commit took 799 us, under 800"]),
            (450, {0: {"before_us": 300}}, []),
            (450, {1: {"before_us": 590}}, ["a commit took 590 us, under 600"]),
            (450, {3: {"one_commit_us": 965, "write_us": 900, "floor_us": 570.5, "beside_us": 29.5}}, []),
            (450, {3: {"one_commit_us": 965, "write_us": 900, "floor_us": 569.5}}, ["the shortest time of a write lets a commit take 599.5 us, under 600"]),
            (450, {3: {"floor_us": 580, "beside_us": 50}, 5: {"beside_us": 20}}, []),
            (450, {3: {"floor_us": 579, "beside_us": 50}, 5: {"beside_us": 20}}, ["the shortest time of a write lets a commit take 599 us, under 600"]),
            (450, {3: {"rest_us": 20, "floor_us": 580}}, []),
            (450, {3: {"rest_us": 20, "floor_us": 579}}, ["the shortest time of a write lets a commit take 599 us, under 600"]),
            (450, {3: {"one_commit_us": 1800, "write_us": 900, "beside_us": 900}}, []),
            (450, {3: {"one_commit_us": 1801, "write_us": 900, "beside_us": 901}}, ["round 3: a commit took 901 us beside its write and 900 in it, so it mostly waited for others"]),
            (None, {}, ["nobody named how long a commit of production takes (--commit-us)"]),
        ):
            with self.subTest(production=production, changes=changes):
                result = judge.judge(evidence(commit_us=production) + [{"kind": "database", "one_commit_us": 300}] + commits(production, changes))
                self.assertEqual((result["passed"], result["qualifies"], result["unlike_production"]), (True, not says, says))

    def test_a_run_qualifies_only_with_a_commit_measured_at_each_round_and_the_end(self):
        rows = commits(450)

        def without(name, at=2):
            return rows[:at] + [{key: value for key, value in rows[at].items() if key != name}] + rows[at + 1:]

        for left, says in (
            (rows[:-1], "no commit was measured for end"),
            (rows[:2] + rows[3:], "no commit was measured for round 2"),
            (without("floor_us"), "the record has no floor_us for round 2"),
            (without("rest_us"), "the record has no rest_us for round 2"),
            (without("beside_us"), "the record has no beside_us for round 2"),
            (without("beside_us", at=5), "the record has no beside_us for end"),
            ([], "no commit was measured for round 0, round 1, round 2, round 3, round 4, end"),
        ):
            with self.subTest(says):
                result = judge.judge(evidence(commit_us=450) + [{"kind": "database", "one_commit_us": 300}] + left)
                self.assertEqual((result["passed"], result["qualifies"], result["unlike_production"]), (True, False, [says]))
        self.assertEqual(result["commits"], "one commit took 300 to 300 us, and 600 are wanted")

    def test_each_limit_is_held_at_its_edge(self):
        for hang, last in ((0, 3600), (200, 3600), (500, 3600), (1000, 6300)):
            with self.subTest(hang=hang):
                over = {"hang_ms": hang, "last_ms": last + 1}
                self.assertEqual(self.failures(changed(evidence(), hang_ms=hang, last_ms=last)), [])
                self.assertEqual([f"times legacy, over {last / LAST['legacy']:.2f}" in failure for failure in self.failures(changed(evidence(), **over))], [True])
                self.assertEqual(self.failures(changed(evidence(), turns=(0, 1), **over)), [], "two waves of five do not move the median")

    def test_the_refusals_are_told_beside_mains_and_not_judged(self):
        for main, candidate, told in ((900, 1800, 2), (900, 0, 0), (0, 300, None)):
            with self.subTest(main=main, candidate=candidate):
                events = changed(evidence(hangs_ms=[0]), hang_ms=0, refused=candidate)
                for event in events:
                    if event.get("side") == "main":
                        event["refused"] = main
                result = judge.judge(events)
                self.assertEqual(result["failures"], [])
                self.assertEqual([row["refused_to_main"] for row in result["table"] if (row["wave"], row["side"]) == ("known", "candidate")], [told])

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

    def test_a_loss_of_access_in_a_wave_again_ends_that_persons_connections_alone(self):
        again = evidence(again=["main"])
        for values, says in (
            ({}, []),
            ({"gone_within_ten_seconds": 29}, ["main, again, turn 4: 29 of 30 connections were gone ten seconds after their person lost the project"]),
            ({"gone_before": 1, "gone_within_ten_seconds": 29}, ["main, again, turn 4: not measured, since 1 of 30 connections were gone before their person lost the project"]),
            ({"other_stays": False}, ["main, again, turn 4: a connection was cut whose person had lost nothing"]),
            ({"answers": ["204  after 900 ms", "0 timeout after 20000 ms"], "gone_within_ten_seconds": 0}, ["main, again, turn 4: not measured, since the first process never took the loss, and answered last: 0 timeout after 20000 ms"]),
            ({"answers": []}, ["main, again, turn 4: not measured, since the first process never took the loss, and answered last: nothing"]),
            ({"connections": 0, "gone_within_ten_seconds": 0}, ["main, again, turn 4: not measured, since no person lost a project in it"]),
            ({"after_ms": 149999}, []),
            ({"after_ms": 150000}, ["main, again, turn 4: not measured, since the last session was in after 150000 ms, and the loss came after 150000 ms"]),
        ):
            with self.subTest(values):
                other = copy.deepcopy(again)
                other[-1]["loss"] |= values
                self.assertEqual(self.failures(other), says)
        del again[-1]["loss"]
        self.assertEqual(self.failures(again), ["main, again, turn 4: not measured, since no person lost a project in it"])

    def test_a_time_that_could_not_be_read_makes_the_wave_not_measured(self):
        for values, says in (
            ({"longest_without_beat_ms": 0, "longest_without_look_ms": 90000}, []),
            ({"longest_without_beat_ms": None}, ["main, again, turn 4: not measured, since the longest time without a beat could not be read"]),
            ({"longest_without_look_ms": None}, ["main, again, turn 4: not measured, since the longest time without a look could not be read"]),
        ):
            with self.subTest(values):
                again = evidence(again=["main"])
                again[-1] |= values
                self.assertEqual(self.failures(again), says)

    def test_no_service_is_refused_beside_a_wave(self):
        served = evidence(again=["main"], service_every_ms=200)
        for event in served[1:]:
            event["service"] = {"sign_ins": 20, "refused": 0, "told": {}, "slowest_ms": 900}
        self.assertEqual(self.failures(served), [])
        refused = copy.deepcopy(served)
        refused[-1]["service"]["refused"] = 20
        result = judge.judge(refused)
        self.assertEqual((result["passed"], result["table"][-1]["service_sign_ins"], result["table"][-1]["service_refused"], result["services_judged"]), (True, 100, 20, False), "told and not judged yet")
        self.addCleanup(setattr, judge, "SERVICES_JUDGED", judge.SERVICES_JUDGED)
        judge.SERVICES_JUDGED = True
        self.assertEqual(self.failures(served), [])
        for side, kind, service, says in (
            ("candidate", "known", {"sign_ins": 20, "refused": 1, "slowest_ms": 900}, ["candidate, known, 0 ms, turn 3: a service was refused 1 of 20 times"]),
            ("main", "known", {"sign_ins": 20, "refused": 1, "slowest_ms": 900}, []),
            ("main", "again", {"sign_ins": 20, "refused": 20}, ["main, again, turn 3: a service was refused 20 of 20 times"]),
            ("main", "again", {"sign_ins": 0, "refused": 0}, ["main, again, turn 3: not measured, since no service signed in beside it"]),
            ("candidate", "over", None, ["candidate, over, 0 ms, turn 3: not measured, since no service signed in beside it"]),
        ):
            with self.subTest(side=side, kind=kind, service=service):
                other = copy.deepcopy(served)
                event = next(event for event in other[1:] if (event["side"], event["wave"], event["hang_ms"], event["turn"]) == (side, kind, 0, 3))
                event["service"] = service
                result = judge.judge(other)
                self.assertEqual(result["failures"], says)
                row = next(row for row in result["table"] if (row["side"], row["wave"], row["hang_ms"]) == (side, kind, 0))
                self.assertEqual((row["service_refused"], row["service_ms"]), (service["refused"] if service else 0, 900))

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
        main["seconds"] = [{"at_ms": 400, "in": 31, "refused": 0, "cpu_ms": [800, 0], "pod_cpu_ms": None}]
        self.assertEqual([(row["full_s"], row.get("highest")) for row in judge.judge(events)["use"]], [(0.4, None), (0, None)], "no part lasted half a second")
        main["seconds"] = [{"at_ms": 1000, "in": 31, "refused": 0, "cpu_ms": [800, 0], "pod_cpu_ms": 18000}]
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
