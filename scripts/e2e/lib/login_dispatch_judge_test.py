import importlib.util
import pathlib
import unittest


def load_judge():
    path = pathlib.Path(__file__).with_name("login-dispatch-judge.py")
    spec = importlib.util.spec_from_file_location("follower_judge", path)
    judge = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(judge)
    return judge


class FollowerEvidenceTests(unittest.TestCase):
    def setUp(self):
        self.judge = load_judge()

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
                     apply_ns=10, refused=0, causes={}), self.round("pool1", phase, last=180,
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
        rows[4]["causes"] = {"waiting_bound": 1}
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
        rows = self.distance()
        rows[5].update(refused=2, causes={"waiting_bound": 2})
        rows[6].update(path_no_answer=0, refused=2, causes={"waiting_bound": 2})
        rows[9].update(path_no_answer=0, refused=50, causes={"waiting_bound": 50})
        self.assertEqual(self.judge.judge(rows)["failures"], ["pool8 did not fail for path capacity in first"])

    def test_the_candidate_of_a_wave_refuses_nobody(self):
        for cause in ("waiting_bound", "path_try_again", "admitted_after_client_gave_up", "before_connect_connection_error"):
            for row, phase in ((5, "first"), (8, "stored")):
                with self.subTest(cause, phase=phase):
                    rows = self.evidence()
                    rows[row].update(refused=1, causes={cause: 1})
                    self.assertEqual(self.judge.judge(rows)["failures"],
                                     [f"the candidate refused 1 sign-ins in {phase} 0: {{'{cause}': 1}}"])

    def test_the_baseline_and_the_control_of_a_wave_may_refuse(self):
        rows = self.evidence()
        rows[4].update(refused=1642, causes={"waiting_bound": 1546, "path_try_again": 96})
        self.assertTrue(self.judge.judge(rows)["passed"])

    def test_the_candidate_of_a_distance_may_refuse(self):
        rows = self.distance()
        rows[5].update(refused=3, causes={"waiting_bound": 1, "budget": 1, "path_try_again": 1})
        self.assertTrue(self.judge.judge(rows)["passed"])

    def test_the_refusals_of_an_unmeasured_wave_are_not_judged(self):
        rows = self.evidence()
        rows[8].update(refused=1, causes={"before_connect_connection_error": 1}, ListenOverflows=5, ListenDrops=5)
        result = self.judge.judge(rows)
        self.assertEqual(result["failures"], [])
        self.assertFalse(result["passed"])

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
                row.update(side="pool8", far_admitted=19)
        for operation in ("open", "select"):
            rows.append(dict(kind="network", operation=operation, count=20,
                             average_ns=50_000_000, p99_ns=60_000_000, max_ns=60_000_000))
        for side in ("baseline", "candidate", "pool8", "unprepared"):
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

    def test_a_baseline_with_the_controls_pools_is_no_comparison(self):
        rows = self.distance()
        for row in rows:
            if row.get("kind") == "pools" and row.get("side") == "baseline":
                row.update(far_path=8, far_hold=2)
        self.assertEqual(self.judge.judge(rows)["failures"], ["missing distance pool settings for baseline"])

    def test_the_distance_control_fails_by_its_share_and_not_by_its_time(self):
        rows = self.distance()
        for row in rows:
            if row.get("kind") == "round" and row.get("side") == "pool8":
                row["last_ns"] = 100
        self.assertTrue(self.judge.judge(rows)["passed"])

    def test_a_distance_control_that_admits_half_the_baselines_share_is_rejected(self):
        rows = self.distance()
        for row in rows:
            if row.get("kind") == "round" and row.get("side") == "pool8" and row.get("phase") == "stored":
                row["far_admitted"] = 20
        self.assertEqual(self.judge.judge(rows)["failures"], ["pool8 admitted at least half the baseline count at the distant process in stored"])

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


SECOND = 10**9
CONTACT = 1_800_000_000 * SECOND
SERVICES = ("ahead", "behind")
LOSSES = ("list", "everything")
DEPENDENT = ("private", "preparing", "limited")
INDEPENDENT = ("public", "colleague", "platform")
IN_CONTACT = range(1, 10)
OUT_OF_CONTACT = (10, 11)
MINUTES = (*IN_CONTACT, *OUT_OF_CONTACT)


class OutageEvidenceTests(unittest.TestCase):
    def setUp(self):
        self.judge = load_judge()

    def evidence(self, form="full"):
        rows = [dict(kind="configuration", case="dispatch-outage", form=form, binding="test-process",
                     candidate="a" * 40, clocks_ns=dict(ahead=60 * SECOND, behind=-60 * SECOND))]
        for loss in LOSSES:
            rows += [dict(row, loss=loss) for row in self.outage(form, loss)]
        return rows

    def outage(self, form, loss):
        asked, not_asked = dict(ahead=40, behind=41), dict(ahead=0, behind=0)
        rows = [dict(kind="source", answered=0, unanswered=dict(ahead=300, behind=299), last_answer_ns=CONTACT + SECOND // 100,
                     people_answered=asked if loss == "list" else not_asked,
                     people_unanswered=not_asked if loss == "list" else asked)]
        aged = {minute: 55 * minute if form == "short" else 0 for minute in MINUTES}
        for name, age, moved in (("stopped", 3, 0), *((f"minute-{minute}", 60 * minute + 1, aged[minute]) for minute in MINUTES)):
            rows.append(dict(self.at(age, moved), kind="moment", name=name, aged_ns=moved * SECOND,
                             away_ns=(age - 1 - moved) * SECOND,
                             exported_contact_s=dict.fromkeys(SERVICES, CONTACT // SECOND - moved)))
        rows.append(dict(kind="moment", name="back", aged_ns=0, away_ns=665 * SECOND,
                         contact_at_ns=CONTACT + 664 * SECOND, db_at_ns=CONTACT + 665 * SECOND,
                         exported_contact_s=dict.fromkeys(SERVICES, CONTACT // SECOND + 664)))
        for service in SERVICES:
            for who in DEPENDENT + INDEPENDENT:
                rows.append(self.login(who, service, "wave", 1))
                for minute in IN_CONTACT:
                    rows.append(self.login(who, service, f"minute-{minute}", 60 * minute + 2))
                    rows.append(self.standing(who, service, "wave", minute))
            for who in DEPENDENT:
                for opened in ("wave", "minute-9"):
                    if form == "full" or opened == "minute-9":
                        rows.append(dict(self.at(598), kind="ended", who=who, service=service, opened=opened,
                                         reason="Authentication Expired"))
                for minute in OUT_OF_CONTACT:
                    rows.append(self.login(who, service, f"minute-{minute}", 60 * minute + 2, admitted=False, reason="access_contact_lost"))
                rows.append(self.login(who, service, "back", 1))
            for who in INDEPENDENT:
                for minute in OUT_OF_CONTACT:
                    rows.append(self.login(who, service, f"minute-{minute}", 60 * minute + 2))
                    rows.append(self.standing(who, service, "minute-9", minute))
        return rows

    def at(self, age, aged=0):
        contact = CONTACT - aged * SECOND
        return dict(contact_at_ns=contact, db_at_ns=contact + age * SECOND)

    def login(self, who, service, moment, age, admitted=True, reason=""):
        return dict(self.at(age), kind="login", who=who, service=service, moment=moment, admitted=admitted, reason=reason)

    def standing(self, who, service, opened, minute):
        return dict(self.at(60 * minute + 1), kind="stands", who=who, service=service, opened=opened,
                    moment=f"minute-{minute}", alive=True)

    def one(self, rows, **fields):
        found = [row for row in rows if all(row.get(name) == value for name, value in fields.items())]
        self.assertEqual(len(found), 1, fields)
        return found[0]

    def in_each_loss(self, act, form="full", **fields):
        found = []
        for loss in LOSSES:
            rows, prefix = self.evidence(form), f"with {loss} away, "
            act(rows, self.one(rows, loss=loss, **fields))
            result = self.judge.judge(rows)
            self.assertEqual(result["passed"], not result["failures"])
            for failure in result["failures"]:
                self.assertTrue(failure.startswith(prefix), failure)
            found.append([failure.removeprefix(prefix) for failure in result["failures"]])
        self.assertEqual(found[0], found[1])
        return found[0]

    def without(self, **fields):
        return self.in_each_loss(lambda rows, row: rows.remove(row), **fields)

    def changed(self, changes, **fields):
        return self.in_each_loss(lambda rows, row: row.update(changes), **fields)

    def test_a_whole_outage_qualifies(self):
        result = self.judge.judge(self.evidence())
        self.assertEqual(result["failures"], [])
        self.assertTrue(result["passed"] and result["qualifying"])
        self.assertEqual(result["not_shown"], [])

    def test_a_run_shows_both_losses(self):
        for loss in LOSSES:
            with self.subTest(loss):
                result = self.judge.judge([row for row in self.evidence() if row.get("loss") != loss])
                self.assertFalse(result["passed"] or result["qualifying"])
                self.assertIn(f"with {loss} away, missing or repeated moment stopped", result["failures"])

    def test_the_short_form_passes_and_never_qualifies(self):
        rows = self.evidence("short")
        result = self.judge.judge(rows)
        self.assertEqual(result["failures"], [])
        self.assertTrue(result["passed"])
        self.assertFalse(result["qualifying"])
        self.assertEqual(result["form"], "short")
        self.assertIn("never qualifies", " ".join(result["not_shown"]))
        whole = self.evidence()
        whole[0]["form"] = "short"
        self.assertFalse(self.judge.judge(whole)["qualifying"])

    def test_the_short_form_is_held_to_every_other_condition(self):
        self.assertEqual(self.in_each_loss(lambda rows, row: rows.remove(row), form="short", kind="ended", who="private", service="ahead", opened="minute-9"),
                         ["private at ahead from minute-9 did not end"])

    def test_a_contact_that_was_moved_by_hand_is_no_whole_outage(self):
        rows = self.evidence("short")
        rows[0]["form"] = "full"
        failures = self.judge.judge(rows)["failures"]
        for loss in LOSSES:
            self.assertIn(f"with {loss} away, the stored contact was moved by hand", failures)
            self.assertIn(f"with {loss} away, the source was away for less than eleven minutes", failures)

    def test_an_outage_below_eleven_minutes_fails(self):
        self.assertEqual(self.changed(dict(away_ns=660 * SECOND - 1), kind="moment", name="minute-11"),
                         ["the source was away for less than eleven minutes"])

    def test_the_configuration_names_a_form_a_commit_and_two_clocks_two_minutes_apart(self):
        for changes, failure in (
                (dict(form="quick"), "unknown form of the outage"),
                (dict(candidate="a" * 39), "missing full candidate commit"),
                (dict(binding="production"), "unknown source binding"),
                (dict(clocks_ns=dict(ahead=60 * SECOND)), "the clocks are not two minutes apart, one ahead and one behind"),
                (dict(clocks_ns=dict(ahead=59 * SECOND, behind=-60 * SECOND)), "the clocks are not two minutes apart, one ahead and one behind"),
                (dict(clocks_ns=dict(ahead=120 * SECOND, behind=0)), "the clocks are not two minutes apart, one ahead and one behind")):
            with self.subTest(failure, **changes):
                rows = self.evidence()
                rows[0].update(changes)
                result = self.judge.judge(rows)
                self.assertIn(failure, result["failures"])
                self.assertFalse(result["qualifying"])

    def test_each_moment_is_there_once(self):
        for name in ("stopped", *(f"minute-{minute}" for minute in MINUTES), "back"):
            with self.subTest(name):
                missing = ["missing or repeated moment " + name]
                self.assertEqual(self.without(kind="moment", name=name), missing)
                self.assertEqual(self.in_each_loss(lambda rows, row: rows.append(dict(row)), kind="moment", name=name), missing)

    def test_each_moment_comes_at_its_age_of_the_contact(self):
        for name, age in (("minute-2", 119), ("minute-2", 180), ("minute-9", 539), ("minute-9", 600), ("minute-10", 599), ("minute-10", 660), ("minute-11", 659)):
            with self.subTest(name, age=age):
                self.assertEqual(self.changed(self.at(age), kind="moment", name=name),
                                 [name + " came at another age of the contact"])

    def test_the_alarms_condition_holds_at_minute_one(self):
        for age in (60, 120):
            with self.subTest(age=age):
                self.assertIn("the alarm's condition did not hold at minute one",
                              self.changed(self.at(age), kind="moment", name="minute-1"))

    def test_the_alarm_reads_the_newest_contact_that_a_service_exports(self):
        contact = CONTACT // SECOND
        self.assertIn("the alarm's condition did not hold at minute one",
                      self.changed(dict(exported_contact_s=dict(ahead=contact, behind=contact + 1)), kind="moment", name="minute-1"))

    def test_each_service_exports_the_stored_contact_while_the_source_is_away(self):
        for minute in MINUTES:
            name = f"minute-{minute}"
            for service in SERVICES:
                for exported in ({}, {service: CONTACT // SECOND - 1}, {service: 0}):
                    with self.subTest(name, service=service, exported=exported):
                        row = dict.fromkeys(SERVICES, CONTACT // SECOND)
                        del row[service]
                        self.assertEqual(self.changed(dict(exported_contact_s=row | exported), kind="moment", name=name),
                                         [f"{service} did not export the stored contact at {name}"])

    def test_nothing_renews_the_contact_while_the_source_is_away(self):
        for minute in MINUTES:
            name = f"minute-{minute}"
            with self.subTest(name):
                row = self.one(self.evidence(), loss="list", kind="moment", name=name)
                self.assertEqual(self.changed(dict(contact_at_ns=row["contact_at_ns"] + 1, db_at_ns=row["db_at_ns"] + 1),
                                              kind="moment", name=name),
                                 ["the contact moved before " + name + " while the source was away"])

    def test_the_source_is_away_and_both_services_go_on_asking(self):
        self.assertEqual(self.without(kind="source"), ["missing or repeated record of the source"])
        self.assertEqual(self.changed(dict(answered=1), kind="source"), ["the source answered while it was away"])
        for service in SERVICES:
            with self.subTest(service):
                unanswered = dict(ahead=300, behind=299)
                unanswered[service] = 0
                self.assertEqual(self.changed(dict(unanswered=unanswered), kind="source"),
                                 [service + " asked nothing while the source was away"])

    def test_questions_about_people_are_answered_with_the_list_away_and_never_with_everything_away(self):
        for loss, field, failure in (
                ("list", "people_answered", "{} got no answer about a person"),
                ("everything", "people_unanswered", "{} asked about nobody in vain")):
            for service in SERVICES:
                with self.subTest(loss, service=service):
                    rows = self.evidence()
                    row = self.one(rows, kind="source", loss=loss)
                    row[field] = row[field] | {service: 0}
                    self.assertEqual(self.judge.judge(rows)["failures"], [f"with {loss} away, " + failure.format(service)])
        for loss, field, failure in (
                ("list", "people_unanswered", "{} got no answer to a question about a person"),
                ("everything", "people_answered", "{} got an answer about a person")):
            for service in SERVICES:
                with self.subTest(loss, service=service, other=True):
                    rows = self.evidence()
                    row = self.one(rows, kind="source", loss=loss)
                    row[field] = row[field] | {service: 1}
                    self.assertEqual(self.judge.judge(rows)["failures"], [f"with {loss} away, " + failure.format(service)])

    def test_the_stored_contact_is_no_newer_than_the_sources_last_answer(self):
        self.assertEqual(self.changed(dict(last_answer_ns=CONTACT - 1), kind="source"),
                         ["the stored contact is newer than the source's last answer"])

    def test_everybody_signs_in_at_both_services_before_the_outage_and_in_each_minute_of_contact(self):
        for moment in ("wave", *(f"minute-{minute}" for minute in IN_CONTACT)):
            for who in DEPENDENT + INDEPENDENT:
                for service in SERVICES:
                    with self.subTest(moment, who=who, service=service):
                        named = dict(kind="login", who=who, service=service, moment=moment)
                        self.assertEqual(self.without(**named), [f"{who} did not sign in at {service}, {moment}"])
                        self.assertEqual(self.changed(dict(admitted=False, reason="path_try_again"), **named),
                                         [f"{who} did not sign in at {service}, {moment}"])
                        self.assertEqual(self.changed(dict(admitted=False, reason="access_lost"), **named),
                                         [f"{who} was refused at {service}, {moment}: access_lost"])

    def test_a_refusal_beside_an_admission_fails_unless_the_database_was_late(self):
        for reason, failures in (("access_contact_lost", ["private was refused at ahead, minute-9: access_contact_lost"]),
                                 ("path_try_again", [])):
            with self.subTest(reason):
                again = self.login("private", "ahead", "minute-9", 543, admitted=False, reason=reason)
                self.assertEqual(self.in_each_loss(lambda rows, row: rows.append(dict(again, loss=row["loss"])),
                                                   kind="login", who="private", service="ahead", moment="minute-9"), failures)

    def test_the_sign_ins_of_a_minute_come_in_that_minute(self):
        for minute, age in ((2, 119), (2, 180), (9, 539), (9, 600)):
            with self.subTest(minute, age=age):
                self.assertEqual(self.changed(self.at(age), kind="login", who="private", service="ahead", moment=f"minute-{minute}"),
                                 [f"private signed in at ahead at another age of the contact than minute-{minute}"])

    def test_the_wave_stands_in_each_minute_of_contact(self):
        for minute in IN_CONTACT:
            for who in DEPENDENT + INDEPENDENT:
                for service in SERVICES:
                    with self.subTest(minute, who=who, service=service):
                        named = dict(kind="stands", who=who, service=service, moment=f"minute-{minute}")
                        failure = [f"{who} at {service} from wave did not stand at minute-{minute}"]
                        self.assertEqual(self.without(**named), failure)
                        self.assertEqual(self.changed(dict(alive=False), **named), failure)

    def test_whoever_depends_on_the_contact_is_off_by_minute_ten(self):
        for who in DEPENDENT:
            for service in SERVICES:
                for opened in ("wave", "minute-9"):
                    with self.subTest(who, service=service, opened=opened):
                        named = dict(kind="ended", who=who, service=service, opened=opened)
                        login = f"{who} at {service} from {opened}"
                        self.assertEqual(self.without(**named), [login + " did not end"])
                        self.assertEqual(self.changed(self.at(601), **named), [login + " outlived the contact's ten minutes"])
                        self.assertEqual(self.changed(dict(reason="Client Closed"), **named),
                                         [login + " ended for another reason: Client Closed"])

    def test_nobody_is_off_before_the_contact_is_over(self):
        self.assertEqual(self.changed(self.at(594), kind="ended", who="limited", service="behind", opened="minute-9"),
                         ["limited at behind from minute-9 ended while its right stood"])

    def test_whoever_depends_on_the_contact_is_refused_from_minute_ten(self):
        for minute in OUT_OF_CONTACT:
            for who in DEPENDENT:
                for service in SERVICES:
                    with self.subTest(minute, who=who, service=service):
                        named = dict(kind="login", who=who, service=service, moment=f"minute-{minute}")
                        refused = [f"{who} was not refused at {service} for the lost contact, minute-{minute}"]
                        self.assertEqual(self.without(**named), refused)
                        self.assertEqual(self.changed(dict(reason="path_try_again"), **named), refused)
                        self.assertEqual(self.changed(self.at(60 * minute - 1), **named), refused)
                        self.assertEqual(self.changed(dict(admitted=True, reason=""), **named),
                                         [f"{who} signed in at {service} without Dispatch, minute-{minute}"])

    def test_everybody_else_stays_and_signs_in_again_from_minute_ten(self):
        for minute in OUT_OF_CONTACT:
            for who in INDEPENDENT:
                for service in SERVICES:
                    with self.subTest(minute, who=who, service=service):
                        moment = f"minute-{minute}"
                        stands = dict(kind="stands", who=who, service=service, moment=moment)
                        failure = [f"{who} at {service} from minute-9 did not stand at {moment}"]
                        self.assertEqual(self.without(**stands), failure)
                        self.assertEqual(self.changed(dict(alive=False), **stands), failure)
                        self.assertEqual(self.changed(self.at(60 * minute - 1), **stands), failure)
                        again = dict(kind="login", who=who, service=service, moment=moment)
                        self.assertEqual(self.without(**again), [f"{who} did not sign in at {service}, {moment}"])
                        self.assertEqual(self.changed(dict(admitted=False, reason="access_contact_lost"), **again),
                                         [f"{who} was refused at {service}, {moment}: access_contact_lost"])
                        self.assertEqual(self.changed(self.at(60 * minute - 1), **again),
                                         [f"{who} signed in at {service} at another age of the contact than {moment}"])

    def test_the_source_comes_back_and_so_do_the_ones_who_depend_on_it(self):
        minute = self.one(self.evidence(), loss="list", kind="moment", name="minute-11")
        self.assertEqual(self.changed(dict(contact_at_ns=minute["db_at_ns"]), kind="moment", name="back"),
                         ["the contact did not come back with the source"])
        for who in DEPENDENT:
            for service in SERVICES:
                with self.subTest(who, service=service):
                    named = dict(kind="login", who=who, service=service, moment="back")
                    self.assertEqual(self.without(**named), [f"{who} did not sign in at {service}, back"])
                    self.assertEqual(self.changed(dict(admitted=False, reason="access_contact_lost"), **named),
                                     [f"{who} was refused at {service}, back: access_contact_lost"])


if __name__ == "__main__":
    unittest.main()
