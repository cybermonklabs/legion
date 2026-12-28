"""Compare saved search runs and keep the gate history on the change's issue."""

import hashlib
import json
import re
import tempfile
import unicodedata
from collections import Counter
from contextlib import contextmanager
from dataclasses import asdict, replace
from itertools import chain, islice
from pathlib import Path

from dispatch_read import DispatchRefused, DispatchUnanswered, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import SetArtifacts, write_artifact
from quality_output import PublicOutput, choice, commit as public_commit, fields, join, message, phrase, position, token
from quality_run import MODES, RunRefused
from quality_score import (Estimate, ScoreRefused, UngradedItems, group_failure_counts, paired_differences,
                           prepare_rankings, print_run_details, public_failed_counts, query_half_summary, score_runs,
                           tuning_ids_text)
from quality_set import CLASSES, REFERENCE_SET_ISSUE, Diagnostic, SetRefused, diagnostic_id, select_half, with_diagnostics

GATE_RECORD = "search-gate-record.json"
DRY_RECORD = "search-gate-dry-run.json"
PLACEMENT_REVERSE_RECORD = "search-gate-placement-reverse.json"
PLACEMENT_REVERSE_DEPTH = 50
METRIC = "nDCG@10"
AGENT_INTERVAL_FLOOR = -0.05
MIN_CLASS_SIZE = 20
NO_ESTIMATE = Estimate(0, None, None, None)
RUN_LABEL = re.compile(r"[A-Za-z0-9_.-]+")
_SIDES = ("main", "change")
_READINGS = ("failed_as_misses", "failed_left_out")
_VERDICTS = ("pass", "fail")
_PARTS = ("a", "b", "c")
_CASES_REFERENCE = re.compile(r"([A-Z][A-Z0-9]*-[0-9]+)/([^/@\s]+)@([1-9][0-9]*)")
DEFAULT_LEAVE_OUT_CASES = "INFRA-8556/ruling-search-cases.json@1"
_RULING_CASE_WORDINGS = 104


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


def cases_references(values):
    """Parse each --leave-out-cases value before anything is read."""
    references = []
    for row, value in enumerate(values, 1):
        match = _CASES_REFERENCE.fullmatch(value)
        if not match:
            problem = "expected ISSUE/FILE@VERSION"
            raise with_diagnostics(ScoreRefused(f"--leave-out-cases: {problem}, got {value!r}"),
                                   Diagnostic("--leave-out-cases", problem, row=row))
        references.append((value, match[1], match[2], int(match[3])))
    return references


@contextmanager
def _source_read(source, problem, *, blind_gate):
    """Name a broken source without repeating its rows in blind gate diagnostics."""
    try:
        yield
    except (SetRefused, DispatchRefused, DispatchUnanswered) as error:
        if not blind_gate:
            raise
        status = getattr(error, "status", None)
        if type(status) is int and 100 <= status <= 599:
            raise with_diagnostics(SetRefused(f"{source}: {problem} (HTTP {status})"),
                                   Diagnostic(source, problem, http_status=status)) from None
        reason = "missing or invalid" if isinstance(error, SetRefused) else "no response"
        raise with_diagnostics(SetRefused(f"{source}: {problem} ({reason})"),
                               Diagnostic(source, f"{problem} ({reason})")) from None


def _leave_out(versions, artifacts, references, *, blind_gate):
    """Read each (label, [(id, text), ...]) that a measurement scored, for leave_out_queries."""
    sources = []
    for version in versions:
        label = f"set-v{version}.jsonl.gz" if blind_gate else f"{artifacts.issue}/set-v{version}.jsonl.gz"
        with _source_read(label, "required frozen set", blind_gate=blind_gate):
            owner = artifacts
            if blind_gate and version == 2 and artifacts.issue != REFERENCE_SET_ISSUE:
                owner = SetArtifacts(REFERENCE_SET_ISSUE, client=artifacts.client)
            prior = owner.read(version)
        if blind_gate and version == 2 and not prior.meta.get("frozen_at"):
            raise with_diagnostics(SetRefused(f"{label}: expected a frozen set"),
                                   Diagnostic(label, "expected a frozen set"))
        display = message("set version {}", version) if blind_gate else f"set version {version}"
        sources.append((display, [(query.id, query.text) for query in prior.queries]))
    for number, (label, issue, name, version) in enumerate(references, 1):
        source = f"leave-out cases file {number}" if blind_gate and label != DEFAULT_LEAVE_OUT_CASES else label
        with _source_read(source, "required cases file", blind_gate=blind_gate):
            cases = SetArtifacts(issue, client=artifacts.client)
            if name not in cases.files:
                raise SetRefused(f"{issue}: no {name} file")
            data = cases.read_file(cases.files[name], version)
        expected = _RULING_CASE_WORDINGS if blind_gate and label == DEFAULT_LEAVE_OUT_CASES else None
        if blind_gate:
            source_label = (phrase("INFRA-8556/ruling-search-cases.json@1") if label == DEFAULT_LEAVE_OUT_CASES
                            else message("leave-out {}", position("cases file", number)))
        else:
            source_label = source
        sources.append((source_label, case_wordings(data, source, expected_wordings=expected)))
    return sources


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
        labels.append(message("{} ({} queries)", label, len(queries)) if query_set.version >= 3
                      else f"{label} ({len(queries)} queries)")
        ids.update(qid for qid, _ in queries)
        texts.update(fold_query(text) for _, text in queries)
    left_out = frozenset(query.id for query in query_set.queries
                         if query.id in ids or fold_query(query.text) in texts)
    scored = [query for query in query_set.queries if query.held_out and query.id not in left_out]
    if sources and not scored:
        reason = f"the leave-out list leaves no held-out query of set version {query_set.version} to score"
        raise with_diagnostics(ScoreRefused(f"{reason}; nothing was written"), Diagnostic("gate", reason))
    if query_set.version >= 3 and not any(query.part in ("b", "c") for query in scored):
        reason = f"set version {query_set.version} requires a held-out query from people to score"
        raise with_diagnostics(ScoreRefused(reason), Diagnostic("gate", reason))
    scored_ids = sorted(query.id for query in scored)
    return left_out, {
        "sources": labels, "left_out": len(left_out),
        "scored": {"count": len(scored_ids), "by_part": dict(sorted(Counter(query.part for query in scored).items())),
                   "sha256": hashlib.sha256("\n".join(scored_ids).encode()).hexdigest()},
    }


def resolve_leave_out(query_set, artifacts, versions=(), references=()):
    """Read the gate's exclusion sources and check that the resulting set can be scored."""
    if query_set.version in versions:
        raise ScoreRefused(f"--leave-out-set-version {query_set.version}: that is the set version the gate scores, "
                           "so it would leave out every query")
    blind_gate = query_set.version >= 3
    if blind_gate:
        if 2 not in versions:
            versions = (2, *versions)
        if not any(reference[0] == DEFAULT_LEAVE_OUT_CASES for reference in references):
            references = (*references, *cases_references([DEFAULT_LEAVE_OUT_CASES]))
    sources = _leave_out(versions, artifacts, references, blind_gate=blind_gate)
    return leave_out_queries(query_set, sources)


def gate_scoring_set(query_set, left_out):
    """Select v3 and later scoring rows without changing the frozen input or the saved rankings."""
    if query_set.version < 3 or not left_out:
        return query_set
    return replace(query_set, queries=[query for query in query_set.queries if query.id not in left_out],
                   excluded_query_ids=query_set.excluded_query_ids | left_out)


def select_run_queries(query_set, run):
    """Keep the full saved run separate from its scoring view."""
    if not query_set.excluded_query_ids:
        return run
    return replace(run, lines=[line for line in run.lines if query_set.keeps_query(line["id"])])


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


def build_record(*, dry_run, commit, named, first, count, query_set, judged, seed, modes, steps, leave_out):
    if query_set.version >= 3:
        record = fields(
            kind=phrase("dry_run") if dry_run else phrase("gate"), commit=public_commit(commit),
            aimed_classes=[choice(name, CLASSES, "aimed class") for name in named],
            first_aimed_classes=[choice(name, CLASSES, "first aimed class") for name in first],
            gate_runs=count + (not dry_run),
            verdict=phrase("pass") if all(numbers["verdict"] == "pass" for numbers in modes.values())
            else phrase("fail"),
            numbers=fields(
                set_version=query_set.version, judge=judged.public_id(), judge_stats=judged.public_stats(query_set),
                seed=seed, leave_out=_public_leave_out(leave_out),
                modes=_public_modes(modes),
                steps={token(name, "step label", "step"): _public_modes(value) for name, value in steps.items()},
            ),
        )
        return PublicOutput().record(record)
    return {
        "kind": "dry_run" if dry_run else "gate", "commit": commit, "aimed_classes": named,
        "first_aimed_classes": first, "gate_runs": count + (not dry_run),
        "verdict": "pass" if all(numbers["verdict"] == "pass" for numbers in modes.values()) else "fail",
        "numbers": {"set_version": query_set.version, "judge": judged.judge_id, "seed": seed, "leave_out": leave_out,
                    "modes": modes, "steps": steps},
    }


def _public_leave_out(numbers):
    scored = numbers["scored"]
    return fields(sources=numbers["sources"], left_out=numbers["left_out"], scored=fields(
        count=scored["count"],
        by_part={choice(part, _PARTS, "query part"): count for part, count in scored["by_part"].items()},
        sha256=token(scored["sha256"], "scored ID digest", "sha256"),
    ))


def _public_modes(modes):
    def sides(values):
        return {choice(side, _SIDES, "comparison side"): value for side, value in values.items()}

    def summary(values):
        return fields(tuning=values["tuning"], held_out=values["held_out"])

    def estimate(value):
        result = fields(n=value["n"], mean=value["mean"], lo=value["lo"], hi=value["hi"],
                        failed=sides(value["failed"]))
        if "held_out_size" in value:
            result.update(fields(held_out_size=value["held_out_size"]))
        return result

    def reading(value):
        return fields(
            verdict=choice(value["verdict"], _VERDICTS, "reading verdict"), reasons=value["reasons"],
            agents=estimate(value["agents"]),
            agent_classes={choice(name, CLASSES, "agent class"): estimate(row)
                           for name, row in value["agent_classes"].items()},
            people={choice(part, ("b", "c"), "people part"): estimate(row) for part, row in value["people"].items()},
            aimed_classes={choice(name, CLASSES, "aimed class"): estimate(row)
                           for name, row in value["aimed_classes"].items()},
        )

    return {
        choice(mode, MODES, "search mode"): fields(
            verdict=choice(value["verdict"], _VERDICTS, "mode verdict"),
            readings={choice(name, _READINGS, "reading"): reading(row) for name, row in value["readings"].items()},
            failed_queries=sides({side: summary(row) for side, row in value["failed_queries"].items()}),
            degraded=sides(value["degraded"]),
            agreement=sides({side: {choice(key, ("opened", "named"), "item count"): counts
                                    for key, counts in row.items()} for side, row in value["agreement"].items()}),
            lost_first_relevant_hit=summary(value["lost_first_relevant_hit"]),
        ) for mode, value in modes.items()
    }


def print_aims(classes, count, *, out=print):
    writer = PublicOutput(out)
    writer.line(message("First aimed classes: {}", join(choice(name, CLASSES, "aimed class") for name in classes)
                        if classes else phrase("none")))
    writer.line(message("Gate runs: {}", count))


def print_leave_out(numbers, query_set, left_out):
    """Print tuning IDs for version 3 onward and only counts and a hash for the blind half."""
    sources = numbers["sources"]
    scored = numbers["scored"]
    if query_set.version < 3:
        held = f" that {', '.join(sources)} hold" if sources else ""
        print(f"Left out of scoring: {numbers['left_out']} queries{held}")
        parts = ", ".join(f"{part} {count}" for part, count in scored["by_part"].items())
        print(f"Scored held-out queries: {scored['count']} ({parts}); sha256 {scored['sha256']}")
        return
    writer = PublicOutput(print)
    held = message(" that {} hold", join(sources)) if sources else phrase("")
    writer.line(message("Left out of scoring: {} queries{}", numbers["left_out"], held))
    parts = join(message("{} {}", choice(part, _PARTS, "query part"), count)
                 for part, count in scored["by_part"].items())
    digest = token(scored["sha256"], "scored ID digest", "sha256")
    writer.line(message("Scored held-out queries: {} ({}); sha256 {}", scored["count"], parts, digest))
    tuning = {query.id for query in query_set.queries if not query.held_out}
    left = [diagnostic_id(qid, blind_gate=True, query_ids=tuning) for qid in sorted(tuning & left_out)]
    kept = [diagnostic_id(qid, blind_gate=True, query_ids=tuning) for qid in sorted(tuning - left_out)]
    writer.line(message("Left-out tuning query IDs: {}", tuning_ids_text(left)))
    writer.line(message("Scored tuning query IDs: {}", tuning_ids_text(kept)))


def start_check(issue, classes, *, out=print):
    """Read the kept classes and count before a build starts, without scoring or writing."""
    classes = aimed_classes(classes)
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    first, count = gate_history(SetArtifacts(issue, client=client))
    kept = first or classes
    print_aims(kept, count, out=out)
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
        reasons.append(message("Agent part has no paired {} nDCG@10", choice(half, ("held-out", "tuning"))))
    else:
        if agents.mean < 0:
            reasons.append(phrase("Agent mean is below 0"))
        if agents.lo <= AGENT_INTERVAL_FLOOR:
            reasons.append(message("Agent interval lower end is not above {:g}", AGENT_INTERVAL_FLOOR))

    agent_classes = {}
    for name in CLASSES:
        value = estimate("a", name)
        size = class_sizes.get(name, 0)
        if _confident_class_loss(size, value.hi):
            reasons.append(message("Agent class {} interval is wholly below 0", choice(name, CLASSES)))
        agent_classes[name] = {**asdict(value), f"{half.replace('-', '_')}_size": size}

    people = {}
    for part in ("b", "c"):
        if (part, None, half) in paired:
            value = estimate(part)
            if value.hi is not None and value.hi < 0:
                reasons.append(message("People's part ({}) interval is wholly below 0", choice(part, ("b", "c"))))
            people[part] = asdict(value)
    if require_people and not any(part["n"] for part in people.values()):
        reasons.append(message("People's parts have no paired {} nDCG@10", choice(half, ("held-out", "tuning"))))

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
    if query_set.version >= 3 and left_out:
        query_set = gate_scoring_set(query_set, left_out)
        runs = {label: select_run_queries(query_set, run) for label, run in runs.items()}
        left_out = frozenset()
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


def _placement_result_order(hits):
    return chain(reversed(hits[:PLACEMENT_REVERSE_DEPTH]), islice(hits, PLACEMENT_REVERSE_DEPTH, None))


def reverse_top_50(run):
    """Reverse the saved ranking prefix while keeping each query and its tail."""
    def reverse(line):
        ordered = _placement_result_order(line["results"])
        prefix = [hit | {"rank": rank} for rank, hit in enumerate(islice(ordered, PLACEMENT_REVERSE_DEPTH), 1)]
        return line | {"results": [*prefix, *ordered]}

    return replace(run, lines=[reverse(line) for line in run.lines])


def placement_baseline_commit(whole):
    """Verify the two saved baseline modes identify the same build."""
    commits = {public_commit(pair["main"].header.get("commit")).lower() for pair in whole.values()}
    if len(commits) != 1:
        reason = "placement reverse control requires matching baseline commits"
        raise with_diagnostics(ScoreRefused(reason), Diagnostic("gate", reason))
    return public_commit(commits.pop())


def require_placement_reverse_grades(query_set, baselines, grades, *, keep_item):
    """Check which grades the reverse comparison will need without building a reversed run."""
    prepared = prepare_rankings(query_set, baselines, keep_item=keep_item, order_results=_placement_result_order)
    missing = prepared.candidates().keys() - grades.keys()
    if missing:
        raise UngradedItems(missing, held_out_ids={query.id for query in query_set.queries if query.held_out})


def placement_reverse_control(artifacts, gate, query_set, baselines, judged, *, keep_item, baseline_commit):
    """Score the baseline reverse only after this invocation has frozen its gate."""
    current = SetArtifacts(artifacts.issue, client=artifacts.client)
    versions = current.file_versions(GATE_RECORD)
    if (len(versions) != gate["gate_runs"] or not versions
            or json.loads(current.read_file(current.files[GATE_RECORD], versions[-1]["number"])) != gate):
        reason = "placement reverse control requires the frozen gate record from this run"
        raise with_diagnostics(ScoreRefused(reason), Diagnostic("gate", reason))

    seed = gate["numbers"]["seed"]
    aimed = gate["first_aimed_classes"]
    pairs, modes = set(), {}
    for mode, main in baselines.items():
        reversed_run = reverse_top_50(main)
        runs = {"main": main, "change": reversed_run}
        modes[mode] = compare(query_set, runs, judged.judge_id, judged.grades, aimed,
                              keep_item=keep_item, seed=seed)
        if judged.unjudged or judged.refused:
            pairs.update(prepare_rankings(query_set, runs, keep_item=keep_item).candidates())
    failed = [reading for mode in modes.values() for reading in mode["readings"].values()
              if reading["verdict"] == "fail"]
    if failed and not any(reading["agents"]["n"] and any(part["n"] for part in reading["people"].values())
                          for reading in failed):
        reason = "placement reverse control found no paired ranking loss"
        raise with_diagnostics(ScoreRefused(reason), Diagnostic("gate", reason))
    control_judgments = judged.for_reported_pairs(pairs)
    record = build_record(dry_run=True, commit=baseline_commit, named=aimed, first=aimed, count=gate["gate_runs"],
                          query_set=query_set, judged=replace(control_judgments, calls=0), seed=seed, modes=modes, steps={},
                          leave_out=gate["numbers"]["leave_out"])
    record.update(PublicOutput().record(fields(control=phrase("placement-reverse-top-50"),
                                               gate_commit=public_commit(gate["commit"]),
                                               frozen_gate_version=versions[-1]["number"])))
    save_record(current, record, protected=True, name=PLACEMENT_REVERSE_RECORD)
    return record["verdict"]


def print_comparison(numbers, *, protected=False):
    writer = PublicOutput(print)
    failures = numbers["failed_queries"]

    def show(label, value):
        interval = (phrase("n/a") if value["mean"] is None else
                    message("{:+.3f} [95% CI {:+.3f}, {:+.3f}]", value["mean"], value["lo"], value["hi"]))
        failed = public_failed_counts((choice(side, _SIDES), count) for side, count in value["failed"].items())
        size = (message("; scored held-out size={}", value["held_out_size"])
                if "held_out_size" in value else phrase(""))
        writer.line(message("  {}: {} (n={}{}); {}", label, interval, value["n"], size, failed))

    totals = public_failed_counts((choice(side, _SIDES), len(value["tuning"]) + value["held_out"])
                                  for side, value in failures.items())
    losses = numbers["lost_first_relevant_hit"]
    for side, value in failures.items():
        label = choice(side, _SIDES, "comparison side")
        print_run_details(label, numbers["degraded"][side], numbers["agreement"][side], out=writer)
        if protected:
            writer.line(message("  {} failed queries, tuning: {}", label, tuning_ids_text(value["tuning"])))
        else:
            print(f"  {side} failed queries, tuning: {', '.join(value['tuning']) or 'none'}")
        writer.line(message("  {} failed queries, held-out: {}", label, value["held_out"]))
    for key, label in (("failed_as_misses", phrase("failed queries as misses")),
                       ("failed_left_out", phrase("failed queries left out"))):
        reading = numbers["readings"][key]
        writer.line(message("  Verdict ({}): {}; {}", label, choice(reading["verdict"], _VERDICTS), totals))
        writer.line(phrase("  Held-out nDCG@10 paired difference (change minus main):"))
        show(phrase("Agents"), reading["agents"])
        for name, value in reading["agent_classes"].items():
            if value["held_out_size"] or name in reading["aimed_classes"]:
                aimed = phrase(" (aimed)") if name in reading["aimed_classes"] else phrase("")
                small = (message(" (reported only: fewer than {} scored held-out queries)", MIN_CLASS_SIZE)
                         if value["held_out_size"] < MIN_CLASS_SIZE else phrase(""))
                show(message("Agent class {}{}{}", choice(name, CLASSES), aimed, small), value)
        for part, value in reading["people"].items():
            show(message("People's part ({})", choice(part, ("b", "c"))), value)
        for reason in reading["reasons"]:
            writer.line(message("  {}", reason))
    if protected:
        writer.line(message("  Lost first relevant hit, tuning: {}", tuning_ids_text(losses["tuning"])))
    else:
        print(f"  Lost first relevant hit, tuning: {', '.join(losses['tuning']) or 'none'}")
    writer.line(message("  Lost first relevant hit, held-out: {}", losses["held_out"]))


def save_record(artifacts, record, *, protected=False, name=None):
    if name is None:
        name = DRY_RECORD if record["kind"] == "dry_run" else GATE_RECORD
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / name
        path.write_text(json.dumps(record, indent=2, allow_nan=False) + "\n", encoding="utf-8")
        options = {"quiet": True} if protected else {}
        write_artifact(artifacts.issue, name, path, token=artifacts.file_token(name), **options)
