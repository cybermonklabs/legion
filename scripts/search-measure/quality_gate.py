"""Compare saved search runs and keep the gate history on the change's issue."""

import hashlib
import json
import re
import tempfile
import unicodedata
from collections import Counter
from dataclasses import asdict, replace
from pathlib import Path

from dispatch_read import ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import SetArtifacts, write_artifact
from quality_run import RunRefused
from quality_score import (Estimate, ScoreRefused, format_failed_counts, group_failure_counts,
                           paired_differences, print_run_details, query_half_summary, score_runs)
from quality_set import CLASSES, Diagnostic, select_half, with_diagnostics

GATE_RECORD = "search-gate-record.json"
DRY_RECORD = "search-gate-dry-run.json"
METRIC = "nDCG@10"
AGENT_INTERVAL_FLOOR = -0.05
MIN_CLASS_SIZE = 20
NO_ESTIMATE = Estimate(0, None, None, None)
RUN_LABEL = re.compile(r"[A-Za-z0-9_.-]+")


def check_step_name(name):
    """Refuse a step name that cannot name a gate answers artifact."""
    if not isinstance(name, str) or not RUN_LABEL.fullmatch(name):
        raise RunRefused(f"step name {name!r} is not filename-safe")
    if name in ("main", "change"):
        raise RunRefused(f"step name {name!r} is reserved")


def aimed_classes(classes, *, required=True, source="aim"):
    if required and not classes:
        reason = "name at least one aimed class with --aim"
        raise with_diagnostics(ScoreRefused(reason), Diagnostic(source, reason))
    for row, name in enumerate(classes, 1):
        if name not in CLASSES:
            raise with_diagnostics(ScoreRefused(f"unknown aimed class: {name}"),
                                   Diagnostic(source, "unknown aimed class", row=row))
    return list(dict.fromkeys(classes))


def fold_query(text):
    """Fold a query's text for the leave-out match.

    Unicode NFKC, case folded, punctuation and symbols removed (Unicode categories P and S, so
    backticks, `$`, `+`, `|` and the like go too) and white space runs made one space, so a query
    typed again with other case, punctuation or spacing still counts as the same query.
    """
    folded = unicodedata.normalize("NFKC", text).casefold()
    folded = "".join(char for char in folded if unicodedata.category(char)[0] not in "PS")
    return " ".join(folded.split())


def case_wordings(data, label, *, expected_wordings=None):
    """Read the (id, text) of each scored wording of a ruling-search cases file.

    Each case that is not a control is scored, and its queries are numbered from 1 after its id,
    as the cases' harness names them (S20.1, S20.2, ...). A control is never scored.
    A pinned source also validates control values, unique case IDs and its scored count.
    """
    try:
        document = json.loads(data)
    except (ValueError, RecursionError):
        raise with_diagnostics(ScoreRefused(f"{label}: invalid JSON"), Diagnostic(label, "invalid JSON")) from None
    cases = document.get("cases") if isinstance(document, dict) else None
    if not isinstance(cases, list):
        raise with_diagnostics(ScoreRefused(f"{label}: expected an object with a cases list"),
                               Diagnostic(label, "expected an object with a cases list"))
    wordings = []
    case_ids = set()
    strict = expected_wordings is not None
    for index, case in enumerate(cases):
        queries = case.get("queries") if isinstance(case, dict) else None
        if not isinstance(case, dict) or not isinstance(case.get("id"), str) or not isinstance(queries, list):
            raise with_diagnostics(ScoreRefused(f"{label}: case {index} needs an id and a queries list"),
                                   Diagnostic(label, "id and a queries list required", row=index + 1))
        case_id = case["id"]
        control = case.get("control")
        if strict:
            if not case_id.strip() or case_id in case_ids or not queries:
                reason = "expected a unique nonempty case ID and at least one wording"
                raise with_diagnostics(ScoreRefused(reason), Diagnostic(label, reason, row=index + 1))
            case_ids.add(case_id)
            if "control" in case and control not in ("positive", "negative"):
                reason = "invalid control, expected positive or negative"
                raise with_diagnostics(ScoreRefused(reason), Diagnostic(label, reason, row=index + 1))
        elif control:
            continue
        for number, query in enumerate(queries, 1):
            text = query.get("q") if isinstance(query, dict) else None
            if not isinstance(text, str):
                raise with_diagnostics(ScoreRefused(f"{label}: case {case['id']} query {number} needs a text q"),
                                       Diagnostic(label, f"wording {number} field q must be text", row=index + 1))
            if strict and not fold_query(text):
                reason = f"wording {number} field q must be nonempty after folding"
                raise with_diagnostics(ScoreRefused(reason), Diagnostic(label, reason, row=index + 1))
            if not control:
                wordings.append((f"{case_id}.{number}", text))
    if strict and len(wordings) != expected_wordings:
        reason = f"expected {expected_wordings} scored wordings, found {len(wordings)}"
        raise with_diagnostics(ScoreRefused(reason), Diagnostic(label, reason))
    return wordings


def require_held_out_people(query_set, *, left_out=frozenset()):
    """A v3 or later gate must score at least one held-out query from part b or c."""
    if query_set.version >= 3 and not any(
        query.held_out and query.part in ("b", "c") and query.id not in left_out for query in query_set.queries
    ):
        reason = f"set version {query_set.version} requires a held-out query from people to score"
        raise with_diagnostics(ScoreRefused(reason), Diagnostic("gate", reason))


def leave_out_queries(query_set, sources):
    """Leave out of a gate's scoring each query that a measurement already scored.

    A gate on a set whose held-out queries a measurement read before the choice is not blind, so
    a query of query_set whose id, or whose folded text (fold_query), is one of sources' is left
    out. sources is a list of (label, [(id, text), ...]); the list is computed when the gate runs,
    and the set's rows carry no mark. Returns the ids left out, of either half, and the numbers
    print_leave_out shows and the record keeps: the sources, how many queries are left out, and
    the held-out queries left to score, counted before any nDCG or failed-query filter, with the
    sha256 of their sorted ids joined by line feeds. The ids themselves stay out of the numbers, as
    every held-out id stays out of the gate's output. Refuses sources that leave no held-out query.
    """
    ids, texts, labels = set(), set(), []
    for label, queries in sources:
        labels.append(f"{label} ({len(queries)} queries)")
        ids.update(qid for qid, _ in queries)
        texts.update(fold_query(text) for _, text in queries)
    left_out = frozenset(query.id for query in query_set.queries
                         if query.id in ids or fold_query(query.text) in texts)
    scored = [query for query in query_set.queries if query.held_out and query.id not in left_out]
    if sources and not scored:
        reason = f"the leave-out list leaves no held-out query of set version {query_set.version} to score"
        raise with_diagnostics(ScoreRefused(f"{reason}; nothing was written"), Diagnostic("gate", reason))
    require_held_out_people(query_set, left_out=left_out)
    scored_ids = sorted(query.id for query in scored)
    return left_out, {
        "sources": labels, "left_out": len(left_out),
        "scored": {"count": len(scored_ids), "by_part": dict(sorted(Counter(query.part for query in scored).items())),
                   "sha256": hashlib.sha256("\n".join(scored_ids).encode()).hexdigest()},
    }


def gate_history(artifacts):
    """Return the first aimed classes and the number of completed gate runs."""
    versions = artifacts.file_versions(GATE_RECORD)
    if not versions:
        return [], 0
    first = json.loads(artifacts.read_file(artifacts.files[GATE_RECORD], versions[0]["number"]))
    if not isinstance(first, dict) or first.get("kind") != "gate" or not isinstance(first.get("aimed_classes"), list):
        raise with_diagnostics(ScoreRefused(f"{artifacts.issue}: invalid first {GATE_RECORD}"),
                               Diagnostic("gate history", f"invalid first {GATE_RECORD}"))
    return aimed_classes(first["aimed_classes"], source="gate history aimed_classes"), len(versions)


def build_record(*, dry_run, commit, named, first, count, query_set, judge, seed, modes, steps, leave_out):
    return {
        "kind": "dry_run" if dry_run else "gate", "commit": commit, "aimed_classes": named,
        "first_aimed_classes": first, "gate_runs": count + (not dry_run),
        "verdict": "pass" if all(numbers["verdict"] == "pass" for numbers in modes.values()) else "fail",
        "numbers": {"set_version": query_set.version, "judge": judge, "seed": seed, "leave_out": leave_out,
                    "modes": modes, "steps": steps},
    }


def print_aims(classes, count):
    print(f"First aimed classes: {', '.join(classes) or 'none'}")
    print(f"Gate runs: {count}")


def print_leave_out(numbers, query_set, left_out):
    """Print tuning IDs for version 3 onward and only counts and a hash for the blind half."""
    sources = numbers["sources"]
    held = f" that {', '.join(sources)} hold" if sources else ""
    print(f"Left out of scoring: {numbers['left_out']} queries{held}")
    scored = numbers["scored"]
    parts = ", ".join(f"{part} {count}" for part, count in scored["by_part"].items())
    print(f"Scored held-out queries: {scored['count']} ({parts}); sha256 {scored['sha256']}")
    if query_set.version >= 3:
        tuning = sorted(query.id for query in query_set.queries if not query.held_out)
        left = ", ".join(qid for qid in tuning if qid in left_out)
        kept = ", ".join(qid for qid in tuning if qid not in left_out)
        print(f"Left-out tuning query IDs: {left or 'none'}")
        print(f"Scored tuning query IDs: {kept or 'none'}")


def start_check(issue, classes):
    """Read the kept classes and count before a build starts, without scoring or writing."""
    classes = aimed_classes(classes)
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    first, count = gate_history(SetArtifacts(issue, client=client))
    kept = first or classes
    print_aims(kept, count)
    return kept, count


def _confident_class_loss(size, upper):
    """Only a class meeting the set-size minimum can have a confident loss."""
    return size >= MIN_CLASS_SIZE and upper is not None and upper < 0


def _part_a_class_sizes(queries):
    """How many of queries each agent-part class holds."""
    return Counter(query.query_class for query in queries if query.part == "a")


def mode_numbers(paired, aimed, class_sizes, *, half="held-out", require_people=False):
    """Read the verdict from one half's paired nDCG estimates for one mode."""
    def estimate(part, query_class=None):
        return paired.get((part, query_class, half), {}).get(METRIC, NO_ESTIMATE)

    agents = estimate("a")
    reasons = []
    if agents.mean is None:
        reasons.append(f"Agent part has no paired {half} nDCG@10")
    else:
        if agents.mean < 0:
            reasons.append("Agent mean is below 0")
        if agents.lo <= AGENT_INTERVAL_FLOOR:
            reasons.append(f"Agent interval lower end is not above {AGENT_INTERVAL_FLOOR:g}")

    agent_classes = {}
    for name in CLASSES:
        value = estimate("a", name)
        size = class_sizes.get(name, 0)
        if _confident_class_loss(size, value.hi):
            reasons.append(f"Agent class {name} interval is wholly below 0")
        agent_classes[name] = {**asdict(value), f"{half.replace('-', '_')}_size": size}

    people = {}
    for part in ("b", "c"):
        if (part, None, half) in paired:
            value = estimate(part)
            if value.hi is not None and value.hi < 0:
                reasons.append(f"People's part ({part}) interval is wholly below 0")
            people[part] = asdict(value)
    if require_people and not any(part["n"] for part in people.values()):
        reasons.append(f"People's parts have no paired {half} nDCG@10")

    return {"verdict": "fail" if reasons else "pass", "reasons": reasons,
            "agents": asdict(agents), "agent_classes": agent_classes, "people": people,
            "aimed_classes": {name: agent_classes[name] for name in aimed}}


def tuning_skipped_classes(query_set, raw_paired):
    """Choose class skips from the raw candidate's timeout-replayed tuning estimates."""
    sizes = _part_a_class_sizes(select_half(query_set, "tuning").queries)
    classes = mode_numbers(raw_paired, (), sizes, half="tuning")["agent_classes"]
    return [name for name in CLASSES if _confident_class_loss(sizes[name], classes[name]["hi"])]


def tuning_verdict(query_set, effective_paired, aimed=()):
    """Gate rescored tuning estimates after the caller restores skipped classes to fused order."""
    sizes = _part_a_class_sizes(select_half(query_set, "tuning").queries)
    return mode_numbers(effective_paired, aimed, sizes, half="tuning")


def compare(query_set, runs, judge_id, grades, aimed, *, left_out=frozenset(), **options):
    """Score a main/build pair and report rank losses without exposing held-out IDs.

    A query whose id is in left_out (leave_out_queries) counts nowhere: not in a paired
    difference, a class size, a failed-query count or a lost first hit.
    """
    sides = score_runs(query_set, runs, judge_id, grades, **options)
    main, change = sides["main"], sides["change"]
    kept = replace(query_set, queries=[query for query in query_set.queries if query.id not in left_out])
    failures = {side: query_half_summary(kept, scored.failed_queries.keys()) for side, scored in sides.items()}
    counts = {side: group_failure_counts(kept, scored.failed_queries) for side, scored in sides.items()}
    failed_queries = main.failed_queries.keys() | change.failed_queries.keys()
    class_sizes = _part_a_class_sizes(query for query in kept.queries if query.held_out)
    readings = {}
    for name, excluded in (("failed_as_misses", left_out), ("failed_left_out", left_out | failed_queries)):
        paired = paired_differences(query_set, main, change, measures=(METRIC,), halves=(("held-out", True),),
                                    exclude_queries=excluded)
        reading = mode_numbers(paired, aimed, class_sizes, require_people=query_set.version >= 3)
        for part, query_class, estimate in [
            ("a", None, reading["agents"]),
            *(("a", name, value) for name, value in reading["agent_classes"].items()),
            *((part, None, value) for part, value in reading["people"].items()),
        ]:
            estimate["failed"] = {side: groups[part, query_class, "held-out"] for side, groups in counts.items()}
        readings[name] = reading
    passed = all(reading["verdict"] == "pass" for reading in readings.values())
    lost = set()
    for qid, before in main.first_relevant_rank.items():
        after = change.first_relevant_rank[qid]
        if before is not None and (after is None or after > before):
            lost.add(qid)
    return {"verdict": "pass" if passed else "fail", "readings": readings, "failed_queries": failures,
            "degraded": {label: side.degraded for label, side in sides.items()},
            "agreement": {label: side.agreement for label, side in sides.items()},
            "lost_first_relevant_hit": query_half_summary(kept, lost)}


def print_comparison(numbers):
    def show(label, value):
        interval = ("n/a" if value["mean"] is None else
                    f"{value['mean']:+.3f} [95% CI {value['lo']:+.3f}, {value['hi']:+.3f}]")
        failed = format_failed_counts(value["failed"].items())
        size = f"; scored held-out size={value['held_out_size']}" if "held_out_size" in value else ""
        print(f"  {label}: {interval} (n={value['n']}{size}); {failed}")

    failures = numbers["failed_queries"]
    totals = format_failed_counts((side, len(value["tuning"]) + value["held_out"])
                                  for side, value in failures.items())
    for side, value in failures.items():
        print_run_details(side, numbers["degraded"][side], numbers["agreement"][side])
        print(f"  {side} failed queries, tuning: {', '.join(value['tuning']) or 'none'}")
        print(f"  {side} failed queries, held-out: {value['held_out']}")
    for key, label in (("failed_as_misses", "failed queries as misses"), ("failed_left_out", "failed queries left out")):
        reading = numbers["readings"][key]
        print(f"  Verdict ({label}): {reading['verdict']}; {totals}")
        print(f"  Held-out {METRIC} paired difference (change minus main):")
        show("Agents", reading["agents"])
        for name, value in reading["agent_classes"].items():
            if value["held_out_size"] or name in reading["aimed_classes"]:
                note = " (aimed)" if name in reading["aimed_classes"] else ""
                if value["held_out_size"] < MIN_CLASS_SIZE:
                    note += f" (reported only: fewer than {MIN_CLASS_SIZE} scored held-out queries)"
                show(f"Agent class {name}{note}", value)
        for part, value in reading["people"].items():
            show(f"People's part ({part})", value)
        for reason in reading["reasons"]:
            print(f"  {reason}")
    losses = numbers["lost_first_relevant_hit"]
    print(f"  Lost first relevant hit, tuning: {', '.join(losses['tuning']) or 'none'}")
    print(f"  Lost first relevant hit, held-out: {losses['held_out']}")


def save_record(artifacts, record):
    name = DRY_RECORD if record["kind"] == "dry_run" else GATE_RECORD
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / name
        path.write_text(json.dumps(record, indent=2, allow_nan=False) + "\n", encoding="utf-8")
        write_artifact(artifacts.issue, name, path, token=artifacts.file_token(name))
