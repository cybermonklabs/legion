"""Compare saved search runs and keep the gate history on the change's issue."""

import json
import tempfile
from dataclasses import asdict
from pathlib import Path
from urllib.parse import quote

from dispatch_read import DispatchRefused, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import write_artifact
from quality_score import (Estimate, ScoreRefused, failure_summary, format_failed_counts, group_failure_counts,
                           paired_differences, score_runs)
from quality_set import CLASSES

GATE_RECORD = "search-gate-record.json"
DRY_RECORD = "search-gate-dry-run.json"
METRIC = "nDCG@10"
NO_ESTIMATE = Estimate(0, None, None, None)


def aimed_classes(classes, *, required=True):
    classes = list(dict.fromkeys(classes))
    if required and not classes:
        raise ScoreRefused("name at least one aimed class with --aim")
    for name in classes:
        if name not in CLASSES:
            raise ScoreRefused(f"unknown aimed class: {name}")
    return classes


def _record_versions(client, issue, name):
    slug = name.replace(".", "-")
    path = f"/api/v1/issues/{quote(issue, safe='')}/artifacts/{slug}"
    try:
        artifact = client.get(path)
    except DispatchRefused as error:
        if error.status != 404:
            raise
        return path, []
    return path, sorted(artifact["versions"], key=lambda version: version["number"])


def gate_history(client, issue):
    """Return the first aimed classes, count and latest version token."""
    path, versions = _record_versions(client, issue, GATE_RECORD)
    if not versions:
        return [], 0, None
    first = json.loads(client.get_bytes(f"{path}/versions/{versions[0]['number']}"))
    if not isinstance(first, dict) or first.get("kind") != "gate" or not isinstance(first.get("aimed_classes"), list):
        raise ScoreRefused(f"{issue}: invalid first {GATE_RECORD}")
    return aimed_classes(first["aimed_classes"]), len(versions), versions[-1].get("token")


def print_aims(classes, count):
    print(f"First aimed classes: {', '.join(classes) or 'none'}")
    print(f"Gate runs: {count}")


def start_check(issue, classes):
    """Read the kept classes and count before a build starts, without scoring or writing."""
    classes = aimed_classes(classes)
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    first, count, _ = gate_history(client, issue)
    kept = first or classes
    print_aims(kept, count)
    return kept, count


def mode_numbers(paired, aimed):
    """Read the held-out verdict from the paired nDCG estimates for one mode."""
    def estimate(part, query_class=None):
        return paired.get((part, query_class, "held-out"), {}).get(METRIC, NO_ESTIMATE)

    agents = estimate("a")
    reasons = []
    if agents.mean is None:
        reasons.append("Agent part has no paired held-out nDCG@10")
    else:
        if agents.mean < 0:
            reasons.append("Agent mean is below 0")
        if agents.lo <= -0.05:
            reasons.append("Agent interval lower end is not above -0.05")

    agent_classes = {}
    for name in CLASSES:
        value = estimate("a", name)
        if value.n >= 20 and value.hi < 0:
            reasons.append(f"Agent class {name} interval is wholly below 0")
        agent_classes[name] = asdict(value)

    people = {}
    for part in ("b", "c"):
        if (part, None, "held-out") in paired:
            value = estimate(part)
            if value.hi is not None and value.hi < 0:
                reasons.append(f"People's part ({part}) interval is wholly below 0")
            people[part] = asdict(value)

    return {"verdict": "fail" if reasons else "pass", "reasons": reasons,
            "agents": asdict(agents), "agent_classes": agent_classes, "people": people,
            "aimed_classes": {name: agent_classes[name] for name in aimed}}


def compare(query_set, runs, judge_id, grades, aimed, **options):
    """Score a main/build pair and report rank losses without exposing held-out IDs."""
    sides = score_runs(query_set, runs, judge_id, grades, **options)
    main, change = sides["main"], sides["change"]
    failures = {side: failure_summary(query_set, scored.failed_queries) for side, scored in sides.items()}
    counts = {side: group_failure_counts(query_set, scored.failed_queries) for side, scored in sides.items()}
    failed_queries = main.failed_queries.keys() | change.failed_queries.keys()
    readings = {}
    for name, excluded in (("failed_as_misses", ()), ("failed_left_out", failed_queries)):
        paired = paired_differences(query_set, main, change, measures=(METRIC,), halves=(("held-out", True),),
                                    exclude_queries=excluded)
        reading = mode_numbers(paired, aimed)
        for part, query_class, estimate in [
            ("a", None, reading["agents"]),
            *(("a", name, value) for name, value in reading["agent_classes"].items()),
            *((part, None, value) for part, value in reading["people"].items()),
        ]:
            estimate["failed"] = {side: groups[part, query_class, "held-out"] for side, groups in counts.items()}
        readings[name] = reading
    passed = all(reading["verdict"] == "pass" for reading in readings.values())
    tuning, held_out = [], 0
    for query in query_set.queries:
        before = main.first_relevant_rank[query.id]
        after = change.first_relevant_rank[query.id]
        if before is not None and (after is None or after > before):
            if query.held_out:
                held_out += 1
            else:
                tuning.append(query.id)
    return {"verdict": "pass" if passed else "fail", "readings": readings, "failed_queries": failures,
            "lost_first_relevant_hit": {"tuning": tuning, "held_out": held_out}}


def print_comparison(numbers):
    def show(label, value):
        interval = ("n/a" if value["mean"] is None else
                    f"{value['mean']:+.3f} [95% CI {value['lo']:+.3f}, {value['hi']:+.3f}]")
        failed = format_failed_counts(value["failed"].items())
        print(f"  {label}: {interval} (n={value['n']}); {failed}")

    failures = numbers["failed_queries"]
    totals = format_failed_counts((side, len(value["tuning"]) + value["held_out"])
                                  for side, value in failures.items())
    for side, value in failures.items():
        print(f"  {side} failed queries, tuning: {', '.join(value['tuning']) or 'none'}")
        print(f"  {side} failed queries, held-out: {value['held_out']}")
    for key, label in (("failed_as_misses", "failed queries as misses"), ("failed_left_out", "failed queries left out")):
        reading = numbers["readings"][key]
        print(f"  Verdict ({label}): {reading['verdict']}; {totals}")
        print(f"  Held-out {METRIC} paired difference (change minus main):")
        show("Agents", reading["agents"])
        for name, value in reading["agent_classes"].items():
            if value["n"] or name in reading["aimed_classes"]:
                note = " (aimed)" if name in reading["aimed_classes"] else ""
                if value["n"] < 20:
                    note += " (reported only: fewer than 20 scored queries)"
                show(f"Agent class {name}{note}", value)
        for part, value in reading["people"].items():
            show(f"People's part ({part})", value)
        for reason in reading["reasons"]:
            print(f"  {reason}")
    losses = numbers["lost_first_relevant_hit"]
    print(f"  Lost first relevant hit, tuning: {', '.join(losses['tuning']) or 'none'}")
    print(f"  Lost first relevant hit, held-out: {losses['held_out']}")


def save_record(client, issue, record, *, token=None, omit_env=None):
    name = GATE_RECORD
    if record["kind"] == "dry_run":
        name = DRY_RECORD
        _, versions = _record_versions(client, issue, name)
        token = versions[-1].get("token") if versions else None
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / name
        path.write_text(json.dumps(record, indent=2, allow_nan=False) + "\n", encoding="utf-8")
        write_artifact(issue, name, path, token=token, omit_env=omit_env)
