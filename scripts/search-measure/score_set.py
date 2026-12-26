#!/usr/bin/env python3
"""Inspect and score frozen Dispatch search-quality sets."""

import argparse
import json
import math
import os
import re
import sys
import tempfile
import time
from collections import Counter
from collections.abc import Callable
from contextlib import contextmanager
from dataclasses import dataclass, replace
from datetime import datetime
from itertools import pairwise
from pathlib import Path

from dispatch_read import DispatchRefused, DispatchUnanswered, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import (ItemReads, SetArtifacts, read_seeded_items, read_versioned_set, reference_tree,
                              require_issue, write_artifact)
from quality_gate import RUN_LABEL as _RUN_LABEL
from quality_gate import compare as compare_gate
from quality_gate import (
    aimed_classes, build_record, case_wordings, check_step_name, gate_history, leave_out_queries, print_aims,
    print_comparison, print_leave_out, save_record, start_check,
)
from quality_judge import (
    JudgingResult, JudgingSetup, KeptJudgments, add_judge_arguments, check_judging, grade_runs, is_set_judge,
    kappa_text, load_prompt, model_family, parse_models_under_test, pool_grades, prepare_judgments, read_known_grades,
    sample_grades,
)
from quality_output import (
    OutputRefused, PublicOutput, choice, commit as checked_commit, join, message, phrase, position, prompt_hash, token,
)
from quality_outcome import date_exclusions, later_label, report_outcome
from quality_run import (
    MODES, RunRefused, baseline_label, check_search_query, check_search_url, read_baseline_answers,
    read_baseline_data, read_saved_run, read_search_token, run_set, write_comparison_run, write_saved_run,
)
from quality_score import (MEASURES, ScoreRefused, UngradedItems, bootstrap_summary, format_failed_counts,
                           group_failure_counts, keep_items, merge_candidate, paired_differences, prepare_rankings,
                           public_failed_counts, query_half_summary, score_runs, tuning_ids_text, validate_run_queries)
from quality_set import (CLASSES, HALF_CHOICES, REFERENCE_SET_ISSUE, Diagnostic, PrivateArgumentParser, SetRefused,
                         diagnostic_id, format_diagnostic, read_set, select_half, with_diagnostics, worker_error_record)


def _answers_name(label):
    return f"answers-{label}.jsonl.gz"


def _print_counts(query_set):
    print(f"Set version {query_set.version}")
    for part, field in (("a", "opened"), ("b", "named"), ("c", "opened")):
        rows = [query for query in query_set.queries if query.part == part]
        if not rows:
            continue
        counts = Counter(query.query_class for query in rows)
        classes = ", ".join(f"{name} {counts[name]}" for name in CLASSES if counts[name])
        held_out = sum(query.held_out for query in rows)
        with_item = sum(bool(getattr(query, field)) for query in rows)
        item = "a named item" if field == "named" else "an opened item"
        print(f"Part ({part}): {len(rows)} queries ({classes}); {held_out} held out; {with_item} with {item}")
    print(f"Ungraded items: {sum(len(query.unreadable) for query in query_set.queries)}")
    for field in ("opened", "named"):
        grades = [query.pool[key] for query in query_set.queries for key in getattr(query, field)
                  if key in query.pool]
        print(f"{field.capitalize()} items graded 2 or 3: {sum(grade >= 2 for grade in grades)} of {len(grades)} graded")


def _sample_summary(query_set, data):
    model, sample = sample_grades(data)
    if model is None:
        return [phrase("Second judge: no sample")]
    grades = pool_grades(query_set)
    if query_set.version >= 3:
        missing = len(sample.keys() - grades.keys())
        return [message("Second judge agreement: {}", kappa_text(grades, sample)), message("Pairs not found: {}", missing)]
    return [f"Second judge: {model}; {kappa_text(grades, sample)}",
            *(f"Pair not found: {qid}|{key}" for qid, key in sample if (qid, key) not in grades)]


def _attach_context(query_set, path, artifacts, issue):
    if query_set.version == 1:
        if path:
            later = read_set(path.read_bytes(), issue)
            if later.version < 2:
                raise SetRefused("context file: expected set version 2 or later")
        else:
            later = artifacts.read_context() if artifacts else None
        if later is not None:
            query_set.attach_context(later)


def _read_set(args):
    artifacts = None
    if args.file:
        filename = re.fullmatch(r"set-v([1-9][0-9]*)\.jsonl\.gz", args.file.name)
        version = int(filename[1]) if filename else args.set_version
        if args.set_version is not None and args.set_version != version:
            raise SetRefused("--set-version does not match the set filename")
        try:
            data = args.file.read_bytes()
        except OSError as error:
            raise with_diagnostics(SetRefused(str(error)), Diagnostic("--file", "cannot read local set"),
                                   blind=True) from None
        query_set = read_versioned_set(data, args.issue, version, blind_gate=True)
    else:
        artifacts = SetArtifacts(args.issue)
        query_set = artifacts.read(args.set_version, blind_gate=True)
    args.blind_gate = query_set.version >= 3
    if args.show_prompt:
        query = next((query for query in query_set.queries if query.id == args.show_prompt), None)
        if query is None:
            raise with_diagnostics(SetRefused(f"unknown query id: {args.show_prompt}"),
                                   Diagnostic("--show-prompt", "query ID not in the set"))
        if args.blind_gate and query.held_out:
            reason = "cannot show a held-out prompt"
            raise with_diagnostics(SetRefused(reason), Diagnostic("--show-prompt", reason))
        if args.blind_gate:
            label = diagnostic_id(query.id, blind_gate=True, query_ids={query.id})
            PublicOutput(print).line(message("Prompt hash for {}: {}", label,
                                             prompt_hash(query_set.meta["judge_prompt_hash"])))
            return
        if artifacts is None:
            artifacts = SetArtifacts(args.issue)
        prompt = load_prompt(artifacts, query_set.meta["judge_prompt"])
        _attach_context(query_set, args.context_file, artifacts, args.issue)
        print(prompt.fill(query, "<item text>"))
        return
    if args.sample:
        sample = args.sample.read_bytes()
        agreement = _sample_summary(query_set, sample)
    else:
        agreement = None
    _attach_context(query_set, args.context_file, artifacts, args.issue)
    if agreement is None:
        agreement = _sample_summary(query_set, artifacts.read_sample(query_set) if artifacts else None)
    _print_counts(query_set)
    if args.blind_gate:
        for line in agreement:
            PublicOutput(print).line(line)
    else:
        print(*agreement, sep="\n")
    if query_set.version == 1:
        found = sum(bool(query.context and query.context["found"]) for query in query_set.queries)
        print(f"Context attached: {found} of {len(query_set.queries)} queries")


def _offline(args, local_set):
    """Whether all grading inputs can come from local files, without the set's artifacts."""
    if local_set is None or not args.no_judge or args.judgments:
        return False
    if not is_set_judge(args.set_issue, local_set.meta, args.judge_model or local_set.meta["judge_model"], None):
        return False
    if args.judge_prompt is not None and args.judge_prompt != local_set.meta["judge_prompt"]:
        return False
    if args.command == "outcome":
        return args.baseline is not None and local_set.version <= 2
    return True


def _scoring_set(args, client):
    path = getattr(args, "set_file", None)
    local_set = read_set(path.read_bytes(), args.set_issue) if path else None
    artifacts = None if _offline(args, local_set) else SetArtifacts(args.set_issue, client=client)
    if local_set is None:
        local_set = artifacts.read(getattr(args, "set_version", None), blind_gate=True)
    _report_set(args, local_set)
    return local_set, artifacts


def _report_set(args, query_set):
    args.blind_gate = query_set.version >= 3
    if args.blind_gate:
        args.query_ids = {query.id for query in query_set.queries}



def _read_run(path, label, *, mode=None, query_set=None, blind_gate=False):
    try:
        run = read_saved_run(path, query_set=query_set, blind_gate=blind_gate, source=label)
    except OSError as error:
        reason = "missing saved run" if isinstance(error, FileNotFoundError) else "cannot read saved run"
        raise with_diagnostics(RunRefused(f"{label}: {error}"), Diagnostic(label, reason)) from error
    except RunRefused as error:
        details = getattr(error, "safe_diagnostics", (Diagnostic(label, "invalid saved run"),))
        raise with_diagnostics(RunRefused(f"{label}: {error}"), *details) from error
    if mode is not None and run.mode != mode:
        reason = f"expected mode {mode}"
        raise with_diagnostics(RunRefused(f"{label}: {reason}, got {run.mode}"), Diagnostic(label, reason))
    return run


def _ranked_candidates(query_set, groups, keep_item, run_removals):
    candidates = {}
    for group in groups:
        prepared = prepare_rankings(query_set, group, keep_item=keep_item, run_removals=run_removals)
        for pair, hit in prepared.candidates().items():
            merge_candidate(candidates, pair, hit)
    return candidates


def _judging_for(args, query_set, artifacts, *, promptless=False):
    sample_path = getattr(args, "sample", None)
    sample = None
    if sample_path:
        sample = sample_path.read_bytes()
    elif promptless:
        sample = artifacts.read_sample(query_set)
    return check_judging(query_set, None if promptless else artifacts, judge_model=args.judge_model,
                         judge_prompt=args.judge_prompt, second_judge=args.second_judge, sample_data=sample,
                         set_issue=args.set_issue,
                         models_under_test=args.model_under_test, no_judge=args.no_judge,
                         gateway_url=args.gateway_url, gateway_token_file=args.gateway_token_file,
                         workers=args.judge_workers, blind_gate=args.blind_gate)


def _grade_runs(args, query_set, items, judging, *, groups, keep_item, baseline_runs=(), run_removals=None):
    if args.no_judge:
        judged = read_known_grades(query_set, judging)
        if not (judged.refused or judged.unjudged):
            return judged
        candidates = _ranked_candidates(query_set, groups, keep_item, run_removals)
        return replace(judged,
                       refused={pair: reason for pair, reason in judged.refused.items() if pair[1:] in candidates},
                       unjudged={pair: reason for pair, reason in judged.unjudged.items() if pair[1:] in candidates})
    candidates = _ranked_candidates(query_set, groups, keep_item, run_removals)
    return grade_runs(query_set, items, candidates, judging, baseline_runs=baseline_runs)


@dataclass
class _Scoring:
    judged: JudgingResult
    keep_item: Callable[[str], bool]
    unknown_owners: set[str]
    run_removals: dict[str, set[str]] | None
    late_count: int
    unknown_dates: set[str]

    def print_judging(self, query_set, seed, *, production=False):
        self.judged.report(query_set, production=production)
        if not production:
            PublicOutput(print).line(message("{}, 95% intervals", bootstrap_summary(query_set.version, seed)))

    def print_unknown_owners(self, *, list_items=False):
        if self.unknown_owners:
            PublicOutput(print).line(message("Items kept because no read gave their owner: {}", len(self.unknown_owners)))
            if list_items:
                for key in sorted(self.unknown_owners):
                    print(f"  {key}")


@dataclass
class _ScoringInputs:
    items: ItemReads
    owners: set[str]
    judging: JudgingSetup


def _cache_dir(args):
    return args.cache if args.cache is not None else Path(tempfile.gettempdir()) / "score-set-cache"


def _scoring_inputs(args, query_set, artifacts, client, judging):
    if not args.no_judge:
        _attach_context(query_set, getattr(args, "context_file", None), artifacts, artifacts.issue)
    judging = prepare_judgments(judging, args.judgments.read_bytes() if args.judgments else b"")
    cache = _cache_dir(args)

    for directory in (cache, *cache.parents):
        if directory.is_symlink() or directory.exists():
            if not directory.is_dir() or not os.access(directory, os.W_OK | os.X_OK):
                raise SetRefused(f"--cache: cannot write to {directory}")
            break
    items = ItemReads(client, cache, read_seeded_items(args.items) if args.items else None)
    return _ScoringInputs(items, reference_tree(client), judging)


def _prepare_scoring(args, query_set, inputs, runs, groups, *, baseline_runs=(), later=None):
    items = inputs.items
    keep_item = keep_items(runs.values(), inputs.owners, items.owner)
    late, unknown_dates, run_removals = set(), set(), None
    if later is not None:
        late, unknown_dates = date_exclusions(later, items, keep_item)
        run_removals = {later_label(mode): late for mode in later}
    judged = _grade_runs(args, query_set, items, inputs.judging, groups=groups, keep_item=keep_item,
                         baseline_runs=baseline_runs, run_removals=run_removals)
    return _Scoring(judged, keep_item, items.owner_unknown, run_removals, len(late), unknown_dates)


def _print_measures(groups, failure_counts):
    for (part, query_class, half), estimates in groups.items():
        group = f"Part ({part})" + (f" {query_class}" if query_class else "")
        measures = []
        for name, value in estimates.items():
            interval = ("n/a" if value.mean is None
                        else f"{value.mean:.3f} [{value.lo:.3f}, {value.hi:.3f}]")
            measures.append(f"{name} {interval} (n={value.n})")
        failed = format_failed_counts((label, counts[part, query_class, half]) for label, counts in failure_counts)
        print(f"{group} {half}: " + "; ".join([*measures, failed]))


def _score(args):
    paths = {}
    for option in args.run:
        label, equals, path = option.partition("=")
        if not (_RUN_LABEL.fullmatch(label) and equals and path):
            raise ScoreRefused("--run requires LABEL=PATH with a filename-safe label")
        if label in paths:
            raise ScoreRefused(f"duplicate run label: {label}")
        paths[label] = Path(path)
    if not paths and not args.baseline:
        raise ScoreRefused("give at least one --run or --baseline")
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    query_set, artifacts = _scoring_set(args, client)
    query_set = select_half(query_set, args.half)
    selected_set = query_set if args.half == "tuning" else None
    runs = {label: _read_run(path, "saved run" if args.blind_gate else f"--run {label}",
                            query_set=selected_set, blind_gate=args.blind_gate) for label, path in paths.items()}
    baseline = read_baseline_answers(args.baseline, query_set=selected_set) if args.baseline else {}
    for mode, run in baseline.items():
        label = baseline_label(mode)
        if label in runs:
            raise ScoreRefused(f"duplicate run label: {label}")
        runs[label] = run
    if args.compare and (args.compare[0] == args.compare[1] or any(label not in runs for label in args.compare)):
        raise ScoreRefused("--compare requires two distinct run labels")
    for label in paths:
        version = runs[label].header["set_version"]
        if version != query_set.version:
            raise ScoreRefused(f"{label}: set version {version} does not match {query_set.version}")
    selected = {label: runs[label] for label in args.compare or ()}
    if query_set.half == "tuning":
        groups = [runs]
    else:
        groups = [selected] if selected else []
        groups.extend({label: run} for label, run in runs.items() if label not in selected)
    validate_run_queries(query_set, runs, blind_gate=args.blind_gate)
    if paths and not args.no_save and args.set_file:
        require_issue(client, args.set_issue)
    judging = _judging_for(args, query_set, artifacts)
    if args.no_save:
        judging = replace(judging, store=KeptJudgments(judging.store, _cache_dir(args) / "judgments" / args.set_issue))
    inputs = _scoring_inputs(args, query_set, artifacts, client, judging)
    scoring = _prepare_scoring(args, query_set, inputs, runs, groups,
                               baseline_runs=baseline.values())
    judge_id, grades = scoring.judged.judge_id, scoring.judged.grades
    scored = {}
    missing = set()
    for group in groups:
        try:
            scored.update(score_runs(query_set, group, judge_id, grades, keep_item=scoring.keep_item, seed=args.seed))
        except UngradedItems as error:
            missing.update(error.pairs)
    if missing:
        raise UngradedItems(missing, held_out_ids={query.id for query in query_set.queries if query.held_out})
    scoring.print_judging(query_set, args.seed)
    failure_counts = {label: group_failure_counts(query_set, side.failed_queries) for label, side in scored.items()}
    if args.blind_gate:
        _public_score(query_set, runs, scored, failure_counts, args.compare)
    else:
        for label, side in scored.items():
            print(f"{label}: degraded {side.degraded}, failed {side.failed}")
            failures = query_half_summary(query_set, side.failed_queries.keys())
            print(f"  Failed queries, tuning: {', '.join(failures['tuning']) or 'none'}")
            if query_set.half == "all":
                print(f"  Failed queries, held-out: {failures['held_out']}")
            for field, (relevant, total) in side.agreement.items():
                print(f"{field.capitalize()} items graded 2 or 3: {relevant} of {total} graded")
            _print_measures(side.summarize(query_set), [("", failure_counts[label])])
        if args.compare:
            a, b = args.compare
            print(f"Paired difference: {b} minus {a}")
            _print_measures(paired_differences(query_set, scored[a], scored[b]),
                            [(a, failure_counts[a]), (b, failure_counts[b])])
    scoring.print_unknown_owners(list_items=not args.blind_gate)
    if not args.no_save and args.blind_gate:
        with tempfile.TemporaryDirectory() as directory:
            saved = []
            for index, label in enumerate(paths, 1):
                name = position("run", index, separator="-")
                path = Path(directory) / _answers_name(name)
                run = runs[label]
                if args.half == "tuning":
                    run = replace(run, header={**run.header, "half": "tuning"})
                write_comparison_run(path, run, name)
                saved.append(path)
            for path in saved:
                write_artifact(args.set_issue, path.name, path, quiet=True)
    elif not args.no_save:
        if query_set.half == "tuning":
            with tempfile.TemporaryDirectory() as directory:
                for label in paths:
                    path = Path(directory) / _answers_name(label)
                    run = runs[label]
                    write_saved_run(path, {**run.header, "half": "tuning"}, run.lines)
                    write_artifact(args.set_issue, path.name, path)
        else:
            for label, path in paths.items():
                write_artifact(args.set_issue, _answers_name(label), path)


def _public_score(query_set, runs, scored, failure_counts, compare):
    writer = PublicOutput(print)
    labels = {label: position("run", index) for index, label in enumerate(runs, 1)}

    def measures(groups, counts):
        for (part, query_class, half), estimates in groups.items():
            group = message("Part ({})", choice(part, ("a", "b", "c")))
            if query_class:
                group = message("{} {}", group, choice(query_class, CLASSES))
            estimates_text = []
            for name, value in estimates.items():
                interval = (phrase("n/a") if value.mean is None else
                            message("{:.3f} [{:.3f}, {:.3f}]", value.mean, value.lo, value.hi))
                estimates_text.append(message("{} {} (n={})", choice(name, MEASURES), interval, value.n))
            failed = public_failed_counts((label, rows[part, query_class, half]) for label, rows in counts)
            writer.line(message("{} {}: {}", group, choice(half, ("held-out", "tuning", "whole")),
                                join([*estimates_text, failed], sep="; ")))

    for label in labels:
        side = scored[label]
        writer.line(message("{}: degraded {}, failed {}", labels[label], side.degraded, side.failed))
        failures = query_half_summary(query_set, side.failed_queries)
        writer.line(message("  Failed queries, tuning: {}", tuning_ids_text(failures["tuning"])))
        if query_set.half == "all":
            writer.line(message("  Failed queries, held-out: {}", failures["held_out"]))
        for field, (relevant, total) in side.agreement.items():
            name = phrase("Opened") if field == "opened" else phrase("Named")
            writer.line(message("{} items graded 2 or 3: {} of {} graded", name, relevant, total))
        measures(side.summarize(query_set), [(None, failure_counts[label])])
    if compare:
        a, b = compare
        writer.line(message("Paired difference: {} minus {}", labels[b], labels[a]))
        measures(paired_differences(query_set, scored[a], scored[b]),
                 [(labels[a], failure_counts[a]), (labels[b], failure_counts[b])])


def _run(args):
    try:
        settings = json.loads(args.settings) if args.settings is not None else None
    except json.JSONDecodeError as error:
        raise RunRefused("--settings: expected a JSON object") from error
    if args.settings is not None and not isinstance(settings, dict):
        raise RunRefused("--settings: expected a JSON object")
    run_set(args.set, args.url, args.bearer_file, args.mode, args.pace, args.label, args.out,
            commit=args.commit, settings=settings, half=args.half, limit=args.limit, set_issue=args.set_issue)


def _outcome_inputs(args, query_set, artifacts, client, judging, baseline):
    if baseline is None:
        baseline = read_baseline_data(artifacts.read_file("baseline-answers-jsonl-gz"))
    validate_run_queries(query_set, {baseline_label(mode): run for mode, run in baseline.items()})

    version_one = query_set if query_set.version <= 2 else artifacts.read(1)
    grading_set = query_set
    if version_one is not query_set:
        if any(version_one.meta[name] != query_set.meta[name] for name in ("judge_model", "judge_prompt")):
            raise ScoreRefused("version 1 and the selected set must name the same set judge and prompt")
        original = {query.id: query.pool for query in version_one.queries}
        grading_set = replace(query_set, queries=[
            replace(query, pool=original.get(query.id, {}) | query.pool) for query in query_set.queries
        ])
    scoring = _scoring_inputs(args, grading_set, artifacts, client, judging)
    return baseline, version_one, grading_set, scoring


def _validate_later(query_set, later):
    for mode, run in later.items():
        version = run.header["set_version"]
        if version != query_set.version and (version, query_set.version) != (1, 2):
            raise ScoreRefused(f"{later_label(mode)}: set version {version} does not match {query_set.version}")
    validate_run_queries(query_set, {later_label(mode): run for mode, run in later.items()})


def _report_outcome(args, query_set, later, baseline, version_one, grading_set, inputs):
    groups = [{baseline_label(mode): baseline[mode], later_label(mode): later[mode]} for mode in MODES]
    runs = {label: run for group in groups for label, run in group.items()}
    scoring = _prepare_scoring(args, grading_set, inputs, runs, groups,
                               baseline_runs=baseline.values(), later=later)
    report_outcome(query_set, version_one, runs, scoring.judged.judge_id, scoring.judged.grades,
                   keep_item=scoring.keep_item, run_removals=scoring.run_removals, seed=args.seed)
    scoring.print_judging(query_set, args.seed, production=True)
    writer = PublicOutput(print)
    writer.line(message("Post-baseline items removed from later answers: {}", scoring.late_count))
    if scoring.unknown_dates:
        writer.line(message("Later items kept because Dispatch gave no creation time: {}", len(scoring.unknown_dates)))
    scoring.print_unknown_owners()


def _outcome(args):
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    query_set, artifacts = _scoring_set(args, client)
    later = {mode: _read_run(path, "saved run" if args.blind_gate else label, mode=mode, blind_gate=args.blind_gate)
             for mode, path, label in (("full", args.later_full, "--later-full"),
                                       ("keywords_only", args.later_keywords, "--later-keywords"))}
    baseline = read_baseline_answers(args.baseline) if args.baseline else None
    _validate_later(query_set, later)
    judging = _judging_for(args, query_set, artifacts)
    inputs = _outcome_inputs(args, query_set, artifacts, client, judging, baseline)
    _report_outcome(args, query_set, later, *inputs)


def _print_production_times(runs, *, protected=False):
    starts = []
    for mode, run in runs.items():
        header = run.header
        start, end = (datetime.fromisoformat(header[field].replace("Z", "+00:00"))
                      for field in ("started_at", "ended_at"))
        if protected:
            PublicOutput(print).line(message("production-{}: {} to {} ({:.3f} s)", choice(mode, MODES),
                                             token(header["started_at"], "started_at", "timestamp"),
                                             token(header["ended_at"], "ended_at", "timestamp"),
                                             (end - start).total_seconds()))
        else:
            print(f"{header['label']}: {header['started_at']} to {header['ended_at']} ({(end - start).total_seconds():.3f} s)")
        starts.extend(datetime.fromisoformat(request["at"].replace("Z", "+00:00"))
                      for line in run.lines for request in line["requests"])
    gap = min(((b - a).total_seconds() for a, b in pairwise(starts)), default=None)
    period = message("{:.6f} s", gap) if gap is not None else phrase("n/a")
    PublicOutput(print).line(message("Smallest gap between search starts: {}", period))


def _production(args):
    if not math.isfinite(args.pace) or args.pace < 1:
        reason = "production --pace must be at least 1 second and finite"
        raise with_diagnostics(RunRefused(reason), Diagnostic("production", reason))
    url, bearer_file = os.environ.get("DISPATCH_URL"), os.environ.get("DISPATCH_TOKEN_FILE")
    if not url or not bearer_file:
        reason = "production requires DISPATCH_URL and DISPATCH_TOKEN_FILE"
        raise with_diagnostics(RunRefused(reason), Diagnostic("production", reason))
    check_search_url(url, "DISPATCH_URL")
    token = read_search_token(bearer_file, "DISPATCH_TOKEN_FILE")
    baseline = read_baseline_answers(args.baseline) if args.baseline else None
    client = ReadOnlyDispatch(base=url, token=token, user_agent=SEARCH_USER_AGENT)
    artifacts = SetArtifacts(args.set_issue, client=client)
    data, query_set = artifacts.read_input(args.set_version, blind_gate=True)
    _report_set(args, query_set)
    if "frozen_at" not in query_set.meta:
        raise SetRefused(f"set version {query_set.version} is not frozen")
    for query in query_set.queries:
        check_search_query(query.id, query.text, query.filters)
    judging = _judging_for(args, query_set, artifacts)
    inputs = _outcome_inputs(args, query_set, artifacts, client, judging, baseline)
    with tempfile.TemporaryDirectory() as directory:
        scratch = Path(directory)
        set_path = scratch / "set.jsonl.gz"
        set_path.write_bytes(data)
        later = {}
        for mode in MODES:
            if later:

                time.sleep(args.pace)
            label = f"production-{mode}"
            name = _answers_name(label)
            path = scratch / name
            later[mode] = run_set(set_path, url, bearer_file, mode, args.pace, label, path, set_issue=args.set_issue)
            if args.blind_gate:
                write_comparison_run(path, later[mode], message("production-{}", choice(mode, MODES)))
            options = {"quiet": True} if args.blind_gate else {}
            write_artifact(args.set_issue, name, path, **options)
        _print_production_times(later, protected=args.blind_gate)
        _report_outcome(args, query_set, later, *inputs)


def _gate_groups(args):
    paths = {
        "full": {"main": args.main_full, "change": args.change_full},
        "keywords_only": {"main": args.main_keywords, "change": args.change_keywords},
    }
    missing = [f"{side}'s {'full-search' if mode == 'full' else 'keyword-only'} run"
               for mode, pair in paths.items() for side, path in pair.items() if path is None]
    if missing and not args.dry_run:
        raise RunRefused("gate requires " + ", ".join(missing))
    whole = {mode: pair for mode, pair in paths.items() if all(pair.values())}
    if not whole:
        raise RunRefused("dry run requires both builds' saved runs in at least one mode")
    steps = {}
    for row, option in enumerate(args.step, 1):
        name, sep, value = option.partition("=")
        files = value.split(",")
        if not sep or len(files) != len(MODES):
            raise RunRefused("--step requires NAME=FULL,KEYWORDS")
        try:
            check_step_name(name)
        except RunRefused as error:
            raise with_diagnostics(error, Diagnostic("gate step", "invalid or reserved step name", row=row)) from None
        if name in steps:
            raise with_diagnostics(RunRefused(f"duplicate step: {name}"),
                                   Diagnostic("gate step", "duplicate step", row=row))
        step = {mode: {"main": paths[mode]["main"], "change": Path(file)}
                for mode, file in zip(MODES, files) if mode in whole and file}
        if not step or (not args.dry_run and step.keys() != whole.keys()):
            problem = "supply a saved run for each required mode"
            raise with_diagnostics(RunRefused(f"step {name}: {problem}"),
                                   Diagnostic("gate step", problem, row=row))
        steps[name] = step
    return whole, steps


def _upload_gate_runs(args, whole, steps, whole_paths, step_paths):
    change_key = (args.record_issue if args.dry_run else args.issue).lower()
    uploads = [(side, mode, path, whole[mode][side])
               for mode, pair in whole_paths.items() for side, path in pair.items()]
    uploads.extend((name, mode, pair["change"], steps[name][mode]["change"])
                   for name, modes in step_paths.items() for mode, pair in modes.items())
    if not args.blind_gate:
        for side, mode, path, _ in uploads:
            write_artifact(args.set_issue, _answers_name(f"gate-{change_key}-{side}-{mode}"), path)
        return
    with tempfile.TemporaryDirectory() as directory:
        paths = []
        for side, mode, _, run in uploads:
            name = _answers_name(f"gate-{change_key}-{side}-{mode}")
            path = Path(directory) / name
            label = choice(side, ("main", "change")) if side in ("main", "change") else token(side, "step label", "step")
            write_comparison_run(path, run, label)
            paths.append((name, path))
        for name, path in paths:
            write_artifact(args.set_issue, name, path, quiet=True)


_CASES_REFERENCE = re.compile(r"([A-Z][A-Z0-9]*-[0-9]+)/([^/@\s]+)@([1-9][0-9]*)")
_DEFAULT_LEAVE_OUT_CASES = "INFRA-8556/ruling-search-cases.json@1"
_RULING_CASE_WORDINGS = 104


def _cases_references(values):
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


def _leave_out(versions, artifacts, client, references, *, defaults, blind_gate):
    """Read each (label, [(id, text), ...]) that a measurement scored, for leave_out_queries."""
    sources = []
    for version in versions:
        label = f"set-v{version}.jsonl.gz" if blind_gate else f"{artifacts.issue}/set-v{version}.jsonl.gz"
        with _source_read(label, "required frozen set", blind_gate=blind_gate):
            prior = artifacts.read(version)
        if defaults and not prior.meta.get("frozen_at"):
            raise with_diagnostics(SetRefused(f"{label}: expected a frozen set"),
                                   Diagnostic(label, "expected a frozen set"))
        display = message("set version {}", version) if blind_gate else f"set version {version}"
        sources.append((display, [(query.id, query.text) for query in prior.queries]))
    for number, (label, issue, name, version) in enumerate(references, 1):
        source = f"leave-out cases file {number}" if blind_gate and label != _DEFAULT_LEAVE_OUT_CASES else label
        with _source_read(source, "required cases file", blind_gate=blind_gate):
            cases = SetArtifacts(issue, client=client)
            if name not in cases.files:
                raise SetRefused(f"{issue}: no {name} file")
            data = cases.read_file(cases.files[name], version)
        expected = _RULING_CASE_WORDINGS if blind_gate and label == _DEFAULT_LEAVE_OUT_CASES else None
        if blind_gate:
            source_label = (phrase("INFRA-8556/ruling-search-cases.json@1") if label == _DEFAULT_LEAVE_OUT_CASES
                            else message("leave-out {}", position("cases file", number)))
        else:
            source_label = source
        sources.append((source_label, case_wordings(data, source, expected_wordings=expected)))
    return sources

def _gate_options(args):
    """Preserve validation order and look up the split policy for unsafe option errors."""
    try:
        return _cases_references(args.leave_out_cases), _gate_groups(args)
    except (RunRefused, ScoreRefused) as error:
        if getattr(error, "safe_diagnostics", ()):
            args.blind_gate = True
            try:
                client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
                version = SetArtifacts(args.set_issue, client=client).frozen_version()
            except (DispatchRefused, OSError, RuntimeError, KeyError, ValueError):
                pass
            else:
                args.blind_gate = version is None or version >= 3
        raise


def _gate(args):
    named = aimed_classes(args.aim, required=not args.dry_run)
    if args.dry_run and not args.record_issue:
        raise ScoreRefused("a dry run requires --record-issue")
    if not args.dry_run and args.record_issue:
        raise ScoreRefused("--record-issue is only for a dry run")
    references, (whole_paths, step_paths) = _gate_options(args)
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    query_set, artifacts = _scoring_set(args, client)
    blind_gate = args.blind_gate
    versions = args.leave_out_set_version
    if query_set.version in versions:
        raise ScoreRefused(f"--leave-out-set-version {query_set.version}: that is the set version the gate scores, "
                           "so it would leave out every query")
    defaults = blind_gate and not (versions or references)
    if defaults:
        versions = (2,)
        references = _cases_references([_DEFAULT_LEAVE_OUT_CASES])
    sources = _leave_out(versions, artifacts, client, references, defaults=defaults, blind_gate=blind_gate)
    left_out, leave_out_numbers = leave_out_queries(query_set, sources)
    if blind_gate:
        token(args.issue.upper(), "change issue", "issue")
        if args.dry_run:
            token(args.record_issue.upper(), "record issue", "issue")
        step_paths = {position("step", row, separator="-"): paths for row, paths in enumerate(step_paths.values(), 1)}

    meta = query_set.meta
    set_prompt = meta["judge_prompt"]
    model = args.judge_model or meta["judge_model"]
    promptless = (args.no_judge and not args.judgments
                  and is_set_judge(args.set_issue, meta, model, None)
                  and args.judge_prompt in (None, set_prompt) and set_prompt not in artifacts.documents)
    grading_artifacts = None if promptless else artifacts
    judging = _judging_for(args, query_set, artifacts, promptless=promptless)
    require_issue(client, args.issue)
    if args.dry_run:
        require_issue(client, args.record_issue)
    change_artifacts = SetArtifacts(args.issue, client=client)
    target = SetArtifacts(args.record_issue, client=client) if args.dry_run else change_artifacts
    first, count = gate_history(change_artifacts)
    first = first or named
    aimed = named if args.dry_run else first
    runs, groups = {}, []

    def read_pair(mode, pair, label):
        group, sides = {}, {}
        for side, path in pair.items():
            key = (mode, path)
            if key not in runs:
                run = _read_run(path, f"{label} {side}", mode=mode, blind_gate=blind_gate)
                if run.header["set_version"] != query_set.version:
                    raise RunRefused(f"{label} {side}: set version {run.header['set_version']} "
                                     f"does not match frozen version {query_set.version}")
                runs[key] = run
            group[key] = runs[key]
            sides[side] = runs[key]
        groups.append(group)
        return sides

    whole = {mode: read_pair(mode, pair, "whole change") for mode, pair in whole_paths.items()}
    steps = {name: {mode: read_pair(mode, pair, f"step {index if blind_gate else name}")
                    for mode, pair in modes.items()}
             for index, (name, modes) in enumerate(step_paths.items(), 1)}
    named_runs = {f"{mode} run {path}": run for (mode, path), run in runs.items()}
    validate_run_queries(query_set, named_runs, blind_gate=blind_gate)
    inputs = _scoring_inputs(args, query_set, grading_artifacts, client, judging)
    scoring = _prepare_scoring(args, query_set, inputs, named_runs, groups)
    judged = scoring.judged

    missing = set()

    def comparisons(pairs):
        compared = {}
        for mode, pair in pairs.items():
            try:
                compared[mode] = compare_gate(query_set, pair, judged.judge_id, judged.grades, aimed,
                                              left_out=left_out, keep_item=scoring.keep_item, seed=args.seed)
            except UngradedItems as error:
                missing.update(error.pairs)
        return compared

    modes = comparisons(whole)
    step_numbers = {name: comparisons(pairs) for name, pairs in steps.items()}
    if missing:
        raise UngradedItems(missing, held_out_ids={query.id for query in query_set.queries if query.held_out})
    record = build_record(dry_run=args.dry_run, commit=args.commit, named=named, first=first, count=count,
                          query_set=query_set, judged=judged, seed=args.seed, modes=modes, steps=step_numbers,
                          leave_out=leave_out_numbers)
    _upload_gate_runs(args, whole, steps, whole_paths, step_paths)
    save_record(target, record, protected=blind_gate)
    scoring.print_judging(query_set, args.seed)
    print_aims(first, record["gate_runs"])
    if named != first:
        names = join(choice(name, CLASSES) for name in named) if named else phrase("none")
        PublicOutput(print).line(message("Aimed classes for this submission: {}", names))
    print_leave_out(leave_out_numbers, query_set, left_out)
    for label, comparisons_by_mode in [("Whole change", modes), *step_numbers.items()]:
        for mode, numbers in comparisons_by_mode.items():
            if blind_gate:
                display = phrase("Whole change") if label == "Whole change" else token(label, "step label", "step")
                PublicOutput(print).line(message("{}: {}", display, choice(mode, MODES)))
            else:
                print(f"{label}: {mode}")
            print_comparison(numbers, protected=blind_gate)
    scoring.print_unknown_owners()
    verdict = record["verdict"]
    selection = phrase("Dry run") if args.dry_run else phrase("Gate")
    PublicOutput(print).line(message("{} verdict: {}", selection, choice(verdict, ("pass", "fail"))))
    return 0 if verdict == "pass" else 1


def _outcome_arguments(parser, *, allow_local_set=False):
    parser.set_defaults(set_file=None)
    parser.add_argument("--set-issue", "--issue", default=REFERENCE_SET_ISSUE)
    source = parser.add_mutually_exclusive_group()
    source.add_argument("--set-version", type=int)
    if allow_local_set:
        source.add_argument("--set-file", type=Path)
        parser.add_argument("--sample", type=Path, help="second-judge JSON Lines sample for --set-file")
    parser.add_argument("--baseline", type=Path, help="use local baseline answers instead of the set issue's artifact")
    parser.add_argument("--items", type=Path)
    parser.add_argument("--judgments", type=Path, help="use extra grades from a local judgments file")
    parser.add_argument("--context-file", type=Path, help="read context for a version-1 set from this later set")
    parser.add_argument("--cache", type=Path)
    parser.add_argument("--seed", type=int, default=7)
    add_judge_arguments(parser)


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    parser = PrivateArgumentParser(description=__doc__, private_errors=True)
    parser.set_defaults(blind_gate=True)
    commands = parser.add_subparsers(dest="command", required=True)
    read = commands.add_parser("read-set", private_errors=True,
                               help="validate a set and print its counts and second-judge agreement")
    read.add_argument("--issue", default=REFERENCE_SET_ISSUE)
    read.add_argument("--set-version", type=int)
    read.add_argument("--file", type=Path, help="read a local gzipped set")
    read.add_argument("--sample", type=Path, help="read a local second-judge JSON Lines sample")
    read.add_argument("--context-file", type=Path, help="read context for a version-1 set from this later set")
    read.add_argument("--show-prompt", metavar="QID", help="print only the user prompt for this query")

    run = commands.add_parser("run", private_errors=True, help="run searches and save ranked answers")
    run.add_argument("--set", required=True, type=Path)
    run.add_argument("--url", required=True)
    run.add_argument("--bearer-file", required=True, type=Path)
    run.add_argument("--set-issue", default=REFERENCE_SET_ISSUE,
                     help="issue owning a canonical set (used for its validation)")
    run.add_argument("--half", choices=HALF_CHOICES, default="all")
    run.add_argument("--limit", type=int, default=50, help="number of results to collect per query, from 1 to 50")
    run.add_argument("--mode", choices=MODES, required=True)
    run.add_argument("--pace", required=True, type=float)
    run.add_argument("--label", required=True)
    run.add_argument("--out", required=True, type=Path)
    run.add_argument("--commit")
    run.add_argument("--settings")
    run.add_argument("--worker-diagnostics", action="store_true", help=argparse.SUPPRESS)

    score = commands.add_parser("score", private_errors=True, help="score saved answers and compare two runs")
    score.add_argument("--set-issue", default=REFERENCE_SET_ISSUE)
    source = score.add_mutually_exclusive_group()
    source.add_argument("--set-version", type=int)
    source.add_argument("--set-file", type=Path)
    score.add_argument("--sample", type=Path, help="second-judge JSON Lines sample for --set-file")
    score.add_argument("--run", metavar="LABEL=PATH", action="append", default=[])
    score.add_argument("--baseline", type=Path)
    score.add_argument("--compare", nargs=2, metavar=("A", "B"))
    score.add_argument("--items", type=Path)
    score.add_argument("--judgments", type=Path, help="use extra grades from a local judgments file")
    score.add_argument("--context-file", type=Path, help="read context for a version-1 set from this later set")
    add_judge_arguments(score)
    score.add_argument("--cache", type=Path)
    score.add_argument("--half", choices=HALF_CHOICES, default="all")
    score.add_argument("--no-save", action="store_true",
                       help="upload neither answers nor new grades; "
                            "keep the grades in --cache for the next --no-save run")
    score.add_argument("--seed", type=int, default=7)

    outcome = commands.add_parser("outcome", private_errors=True,
                                  help="compare saved answers with the baseline without searching")
    _outcome_arguments(outcome, allow_local_set=True)
    outcome.add_argument("--later-full", type=Path, required=True)
    outcome.add_argument("--later-keywords", type=Path, required=True)

    production = commands.add_parser("production", private_errors=True,
                                     help="run both production search modes and report the outcome")
    _outcome_arguments(production)
    production.add_argument("--pace", type=float, default=1.0)

    gate = commands.add_parser(
        "gate", help="score a build against main and record the no-loss verdict",
        private_errors=True,
        description="From set version 3, the leave-out report prints query IDs for tuning queries only. "
                    "It reports the held-out counts and a SHA-256 of the scored held-out IDs.",
    )
    gate.add_argument("--issue", required=True)
    gate.add_argument("--commit", required=True)
    gate.add_argument("--aim", action="append", choices=CLASSES, default=[])
    gate.add_argument("--set-issue", default=REFERENCE_SET_ISSUE)
    gate.add_argument("--main-full", type=Path)
    gate.add_argument("--main-keywords", type=Path)
    gate.add_argument("--change-full", type=Path)
    gate.add_argument("--change-keywords", type=Path)
    gate.add_argument("--step", action="append", metavar="NAME=FULL,KEYWORDS", default=[])
    gate.add_argument("--dry-run", action="store_true")
    gate.add_argument("--record-issue")
    gate.add_argument("--items", type=Path)
    gate.add_argument("--judgments", type=Path, help="use extra grades from a local judgments file")
    gate.add_argument("--cache", type=Path)
    gate.add_argument("--seed", type=int, default=7)
    gate.add_argument("--leave-out-set-version", type=int, action="append", default=[], metavar="VERSION",
                      help="leave out each query of this set version by id or folded text. From set version 3, "
                           "with neither leave-out flag, set version 2 is required")
    gate.add_argument("--leave-out-cases", action="append", default=[], metavar="ISSUE/FILE@VERSION",
                      help="leave out each scored wording of this cases file. From set version 3, with neither "
                           f"leave-out flag, {_DEFAULT_LEAVE_OUT_CASES} is required")
    add_judge_arguments(gate)

    check = commands.add_parser("gate-check", private_errors=True, help="read the kept classes and count without scoring")
    check.add_argument("--issue", required=True)
    check.add_argument("--aim", action="append", choices=CLASSES, default=[])

    args = parser.parse_args(argv)
    try:
        if getattr(args, "commit", None) is not None:
            try:
                args.commit = checked_commit(args.commit)
            except OutputRefused as error:
                raise with_diagnostics(error, Diagnostic("--commit", "expected a 40-hex SHA")) from None
        if hasattr(args, "model_under_test"):
            args.model_under_test = parse_models_under_test(args.model_under_test, blind_gate=True)
        for field, option in (("judge_model", "--judge-model"), ("second_judge", "--second-judge")):
            if (selected := getattr(args, field, None)) is not None:
                try:
                    model_family(selected)
                except ScoreRefused as error:
                    raise with_diagnostics(error, Diagnostic(option, "expected a known judge model"),
                                           blind=True) from None
        if args.command in ("score", "outcome"):
            if args.set_file and not args.sample:
                raise ScoreRefused("--set-file needs --sample, the second-judge sample file")
            if args.sample and not args.set_file:
                raise ScoreRefused("--sample requires --set-file")
        if args.command == "gate":
            return _gate(args)
        if args.command == "gate-check":
            start_check(args.issue, args.aim)
        else:
            {"read-set": _read_set, "run": _run, "score": _score, "outcome": _outcome,
             "production": _production}[args.command](args)
    except Exception as error:
        if getattr(args, "worker_diagnostics", False):
            PublicOutput(lambda line: print(line, file=sys.stderr)).line(worker_error_record(error))
        elif isinstance(error, OutputRefused):
            PublicOutput(lambda line: print(line, file=sys.stderr)).line(format_diagnostic(
                error, blind=True, source=args.command))
        elif getattr(args, "blind_gate", False) or getattr(error, "blind_diagnostic", False):
            PublicOutput(lambda line: print(line, file=sys.stderr)).line(format_diagnostic(
                error, blind=True, source=args.command, query_ids=getattr(args, "query_ids", None)))
        elif isinstance(error, (SetRefused, ScoreRefused, RunRefused, DispatchRefused, OSError, RuntimeError,
                                json.JSONDecodeError)):
            print(str(error), file=sys.stderr)
        else:
            raise
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
