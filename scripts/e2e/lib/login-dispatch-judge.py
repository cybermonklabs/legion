import collections
import json
import pathlib
import statistics
import sys


def positive(value):
    return type(value) is int and value > 0


SECOND = 10**9
OUTAGE_SERVICES = ("ahead", "behind")
OUTAGE_LOSSES = ("list", "everything")
OUTAGE_DEPENDENT = ("private", "preparing", "limited")
OUTAGE_INDEPENDENT = ("public", "colleague", "platform")
OUTAGE_EVERYBODY = OUTAGE_DEPENDENT + OUTAGE_INDEPENDENT
OUTAGE_IN_CONTACT = tuple(f"minute-{minute}" for minute in range(1, 10))
OUTAGE_OUT_OF_CONTACT = ("minute-10", "minute-11")
OUTAGE_AGES = {f"minute-{minute}": (60 * minute, 60 * (minute + 1)) for minute in range(1, 11)} | {"minute-11": (660, float("inf"))}
OUTAGE_MOMENTS = ("stopped", *OUTAGE_AGES, "back")


def full_commit(value):
    return isinstance(value, str) and len(value) == 40 and all(c in "0123456789abcdef" for c in value)


def contact_age(row):
    return row["db_at_ns"] - row["contact_at_ns"]


def alarm_contact_age(moment):
    return moment["db_at_ns"] - max(moment["exported_contact_s"].values(), default=0) * SECOND


def at_age(row, moment):
    low, high = OUTAGE_AGES[moment]
    return low * SECOND <= contact_age(row) < high * SECOND


def judge_outage(config, rows):
    failures = []
    short = config.get("form") == "short"
    clocks = config.get("clocks_ns", {})
    if config.get("form") not in ("full", "short"):
        failures.append("unknown form of the outage")
    if config.get("binding") != "test-process":
        failures.append("unknown source binding")
    if not full_commit(config.get("candidate")):
        failures.append("missing full candidate commit")
    if set(clocks) != set(OUTAGE_SERVICES) or not clocks["ahead"] > 0 > clocks["behind"] or clocks["ahead"] - clocks["behind"] != 120 * SECOND:
        failures.append("the clocks are not two minutes apart, one ahead and one behind")
    for loss in OUTAGE_LOSSES:
        failures += [f"with {loss} away, {failure}" for failure in judge_loss(loss, short, [row for row in rows if row.get("loss") == loss])]
    passed = not failures
    not_shown = ["the short form moves the stored contact by hand and never qualifies",
                 "the ends of the wave's logins, which were signed before the contact was moved"] if short else []
    return dict(passed=passed, qualifying=passed and not short, binding=config.get("binding"), case="dispatch-outage",
                form=config.get("form"), failures=failures, not_shown=not_shown)


def judge_loss(loss, short, rows):
    failures = []
    found = collections.defaultdict(list)
    for row in rows:
        found[tuple(row.get(name) for name in ("kind", "name", "who", "service", "opened", "moment"))].append(row)

    def picked(kind, name=None, who=None, service=None, opened=None, moment=None):
        return found.get((kind, name, who, service, opened, moment), [])

    incomplete = ["missing or repeated moment " + name for name in OUTAGE_MOMENTS if len(picked("moment", name=name)) != 1]
    sources = picked("source")
    if len(sources) != 1:
        incomplete.append("missing or repeated record of the source")
    if incomplete:
        return incomplete
    moments = {name: picked("moment", name=name)[0] for name in OUTAGE_MOMENTS}
    source, contact = sources[0], moments["stopped"]["contact_at_ns"]

    if not short and any(moment["aged_ns"] != 0 for moment in moments.values()):
        failures.append("the stored contact was moved by hand")
    if not short and moments["minute-11"]["away_ns"] < 660 * SECOND:
        failures.append("the source was away for less than eleven minutes")
    if source["answered"] != 0:
        failures.append("the source answered while it was away")
    for service in OUTAGE_SERVICES:
        if not positive(source["unanswered"].get(service)):
            failures.append(service + " asked nothing while the source was away")
        answered, unanswered = source["people_answered"].get(service), source["people_unanswered"].get(service)
        if loss == "list":
            if not positive(answered):
                failures.append(service + " got no answer about a person")
            if unanswered != 0:
                failures.append(service + " got no answer to a question about a person")
        else:
            if answered != 0:
                failures.append(service + " got an answer about a person")
            if not positive(unanswered):
                failures.append(service + " asked about nobody in vain")
    if contact > source["last_answer_ns"]:
        failures.append("the stored contact is newer than the source's last answer")
    for name in OUTAGE_AGES:
        if moments[name]["contact_at_ns"] + moments[name]["aged_ns"] != contact:
            failures.append("the contact moved before " + name + " while the source was away")
        for service in OUTAGE_SERVICES:
            if moments[name]["exported_contact_s"].get(service) != moments[name]["contact_at_ns"] // SECOND:
                failures.append(service + " did not export the stored contact at " + name)
        if not at_age(moments[name], name):
            failures.append(name + " came at another age of the contact")
    if not 60 * SECOND < alarm_contact_age(moments["minute-1"]) < 120 * SECOND:
        failures.append("the alarm's condition did not hold at minute one")
    if moments["back"]["contact_at_ns"] <= moments["minute-11"]["db_at_ns"]:
        failures.append("the contact did not come back with the source")

    for moment, people in (("wave", OUTAGE_EVERYBODY), *((minute, OUTAGE_EVERYBODY) for minute in OUTAGE_IN_CONTACT),
                           *((minute, OUTAGE_INDEPENDENT) for minute in OUTAGE_OUT_OF_CONTACT), ("back", OUTAGE_DEPENDENT)):
        for who in people:
            for service in OUTAGE_SERVICES:
                tries = picked("login", who=who, service=service, moment=moment)
                refusals = [row["reason"] for row in tries if not row["admitted"] and row["reason"] != "path_try_again"]
                admitted = [row for row in tries if row["admitted"]]
                if refusals:
                    failures.append(f"{who} was refused at {service}, {moment}: {refusals[0]}")
                elif not admitted:
                    failures.append(f"{who} did not sign in at {service}, {moment}")
                elif moment in OUTAGE_AGES and not all(at_age(row, moment) for row in admitted):
                    failures.append(f"{who} signed in at {service} at another age of the contact than {moment}")
    for who in OUTAGE_DEPENDENT:
        for service in OUTAGE_SERVICES:
            for moment in OUTAGE_OUT_OF_CONTACT:
                tries = picked("login", who=who, service=service, moment=moment)
                if any(row["admitted"] for row in tries):
                    failures.append(f"{who} signed in at {service} without Dispatch, {moment}")
                elif not any(row["reason"] == "access_contact_lost" and at_age(row, moment) for row in tries):
                    failures.append(f"{who} was not refused at {service} for the lost contact, {moment}")
            for opened in ("minute-9",) if short else ("wave", "minute-9"):
                login = f"{who} at {service} from {opened}"
                ends = picked("ended", who=who, service=service, opened=opened)
                if len(ends) != 1:
                    failures.append(login + " did not end")
                elif ends[0]["reason"] != "Authentication Expired":
                    failures.append(login + " ended for another reason: " + ends[0]["reason"])
                elif contact_age(ends[0]) > 600 * SECOND:
                    failures.append(login + " outlived the contact's ten minutes")
                elif opened == "minute-9" and contact_age(ends[0]) < 595 * SECOND:
                    failures.append(login + " ended while its right stood")
    for moments_of, opened, people in ((OUTAGE_IN_CONTACT, "wave", OUTAGE_EVERYBODY), (OUTAGE_OUT_OF_CONTACT, "minute-9", OUTAGE_INDEPENDENT)):
        for moment in moments_of:
            for who in people:
                for service in OUTAGE_SERVICES:
                    stands = picked("stands", who=who, service=service, opened=opened, moment=moment)
                    if not any(row["alive"] is True and at_age(row, moment) for row in stands):
                        failures.append(f"{who} at {service} from {opened} did not stand at {moment}")
    return failures


def judge(rows):
    failures = []
    configurations = [row for row in rows if row.get("kind") == "configuration"]
    if len(configurations) != 1:
        return dict(passed=False, qualifying=False, binding="unknown", failures=["missing or repeated configuration"])
    config = configurations[0]
    if config.get("case") == "dispatch-outage":
        return judge_outage(config, rows)
    binding = config.get("binding", "unknown")
    mode = config.get("case")
    count, rounds = config.get("sessions"), config.get("rounds")
    if mode not in ("wave", "distance") or not positive(count) or count > 21700 or not positive(rounds) or rounds > 5:
        return dict(passed=False, qualifying=False, binding=binding, failures=["invalid configuration"])
    if binding not in ("overlay", "production"):
        failures.append("unknown source binding")
    for name in ("candidate", "baseline"):
        if not full_commit(config.get(name)):
            failures.append("missing full " + name + " commit")
    databases = [row for row in rows if row.get("kind") == "database"]
    if len(databases) != 1 or any(databases[0].get(field) != "on" for field in ("fsync", "full_page_writes", "synchronous_commit")):
        failures.append("missing durable database settings")
    controls = [row for row in rows if row.get("kind") == "no_update"]
    if len(controls) != 1 or controls[0].get("side") != "candidate" or not positive(controls[0].get("sessions")) or controls[0].get("admitted") != controls[0].get("sessions") or controls[0].get("list_changed") != 0:
        failures.append("missing or failed no-update control")
    guards = [row for row in rows if row.get("kind") == "changed_guard"]
    if len(guards) != 1 or guards[0].get("side") != "candidate" or guards[0].get("causes") != {} or guards[0].get("refused") != 0 or guards[0].get("list_changed") != 1 or guards[0].get("admitted") != 1 or guards[0].get("attempts") != 1 or not positive(guards[0].get("apply_ns")):
        failures.append("missing or failed stale-verdict control")
    control = "pool1" if mode == "wave" else "pool8"
    expected = {(side, phase, index) for side in ("baseline", "candidate", control)
                for phase in ("first", "stored") for index in range(rounds)}
    indexed = {}
    not_measured = set()
    for row in rows:
        kind = row.get("kind")
        if kind in ("round", "no_update", "changed_guard"):
            causes = row.get("causes")
            if not isinstance(causes, dict) or any(type(n) is not int or n < 0 for n in causes.values()) or sum(causes.values()) != row.get("refused"):
                failures.append("refusal causes do not equal program-side refusals")
            if type(row.get("list_changed")) is not int or row["list_changed"] < 0:
                failures.append("missing or invalid changed-read count")
            if isinstance(causes, dict) and causes.get("list_changed", 0) != 0:
                failures.append("a changed read was reported as a refusal")
            if row.get("side") == "baseline" and row.get("list_changed", 0) != 0:
                failures.append("baseline reported list_changed")
        if kind != "round":
            continue
        key = (row.get("side"), row.get("phase"), row.get("index"))
        if key not in expected:
            failures.append("unexpected round " + str(key))
        if key in indexed:
            failures.append("duplicate round " + str(key))
        indexed[key] = row
        if any(type(row.get(name)) is not int or row[name] < 0 for name in ("ListenOverflows", "ListenDrops", "RetransSegs")):
            failures.append("missing TCP counts in " + str(key))
        elif row["ListenOverflows"] > 0 or row["ListenDrops"] > 0:
            not_measured.add(key)
            continue
        if row.get("sessions") != count or row.get("admitted") != count:
            failures.append("unadmitted sessions in " + str(key))
        if not positive(row.get("last_ns")):
            failures.append("missing last-in time in " + str(key))
        if mode == "wave" and row.get("side") == "candidate" and row.get("refused") != 0:
            failures.append(f"the candidate refused {row.get('refused')} sign-ins in {row.get('phase')} {row.get('index')}: {row.get('causes')}")
        if row.get("side") != "baseline":
            if not positive(row.get("apply_ns")):
                failures.append("missing Apply completion time in " + str(key))
            if row.get("lists") != count or row.get("native") != count:
                failures.append("missing native held lists in " + str(key))
    if mode == "distance":
        rtt = config.get("rtt_ms")
        if not positive(rtt) or rtt < 50 or count < 12:
            failures.append("invalid distance configuration")
        for operation in ("open", "select"):
            measured = [row for row in rows if row.get("kind") == "network" and row.get("operation") == operation]
            if len(measured) != 1 or any(not positive(measured[0].get(field)) for field in ("count", "average_ns", "p99_ns", "max_ns")):
                failures.append("missing network measurement for " + operation)
        for side in ("baseline", "candidate", "pool8", "unprepared"):
            pools = [row for row in rows if row.get("kind") == "pools" and row.get("side") == side]
            want = (8, 2) if side == "pool8" else (64, 64)
            if len(pools) != 1 or (pools[0].get("far_path"), pools[0].get("far_hold")) != want or pools[0].get("near_path") != 8 or pools[0].get("near_hold") != 2:
                failures.append("missing distance pool settings for " + side)
        for side in ("baseline", "candidate", "unprepared"):
            apart = [row for row in rows if row.get("kind") == "apart" and row.get("side") == side]
            if len(apart) != 12 or {row.get("index") for row in apart} != set(range(12)):
                failures.append("missing distant new-session result for " + side)
                continue
            if any(row.get("tries") not in (1, 2) or not positive(row.get("elapsed_ns")) or type(row.get("admitted")) is not bool for row in apart):
                failures.append("invalid distant new-session result for " + side)
            if side == "unprepared":
                if not any(row.get("admitted") is False and row.get("tries") == 2 for row in apart):
                    failures.append("preparation control admitted every new session")
            elif any(row.get("admitted") is not True for row in apart):
                failures.append("a new distant session missed its second try for " + side)
    ratios = {}
    for phase in ("first", "stored"):
        arms = {}
        for side in ("baseline", "candidate", control):
            values = [indexed.get((side, phase, index)) for index in range(rounds)]
            if any(row is None for row in values):
                failures.append("missing round for " + side + " " + phase)
                continue
            if any((side, phase, index) in not_measured for index in range(rounds)):
                continue
            if all(positive(row.get("last_ns")) for row in values):
                arms[side] = values
        if len(arms) != 3:
            continue
        baseline = statistics.median(row["last_ns"] for row in arms["baseline"])
        candidate = statistics.median(row["last_ns"] for row in arms["candidate"])
        ratios[phase] = candidate / baseline
        if candidate > baseline * 1.2:
            failures.append("candidate last-in ratio exceeds 1.2 for " + phase)
        waited, allowed = (sum(row["causes"].get("waiting_bound", 0) for row in arms[side]) for side in (control, "candidate"))
        if not any(row.get("path_no_answer", 0) > 0 for row in arms[control]) and waited <= allowed:
            failures.append(control + " did not fail for path capacity in " + phase)
        if mode == "distance":
            far, control_far, base_far = (statistics.median(row.get("far_admitted", 0) for row in arms[side]) for side in ("candidate", control, "baseline"))
            if base_far <= 0 or far < base_far / 2:
                failures.append("distant process admitted fewer than half the baseline count")
            if control_far >= base_far / 2:
                failures.append(control + " admitted at least half the baseline count at the distant process in " + phase)
        elif statistics.median(row["last_ns"] for row in arms[control]) <= baseline * 1.2:
            failures.append(control + " did not fail the last-in ratio in " + phase)
    passed = not failures and not not_measured
    return dict(passed=passed, qualifying=passed and binding == "production" and count == 21700 and rounds == 5,
                binding=binding, case=mode, sessions=count, rounds=rounds, ratios=ratios,
                round_results=len(indexed), expected_round_results=len(expected), failures=failures,
                not_measured=[" ".join(map(str, key)) for key in sorted(not_measured)])


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: login-dispatch-judge.py EVENTS_JSONL SUMMARY_JSON")
    try:
        rows = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines()]
        result = judge(rows)
    except (OSError, ValueError, TypeError, KeyError, ZeroDivisionError, AttributeError) as error:
        result = dict(passed=False, qualifying=False, binding="unknown", failures=[str(error)])
    pathlib.Path(sys.argv[2]).write_text(json.dumps(result, sort_keys=True, indent=2) + "\n")
    print(json.dumps(result, sort_keys=True))
    return 0 if result["passed"] else 1


if __name__ == "__main__":
    sys.exit(main())
