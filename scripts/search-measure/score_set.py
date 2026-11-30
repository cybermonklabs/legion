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
from collections.abc import Mapping
from dataclasses import replace
from datetime import datetime
from itertools import pairwise
from pathlib import Path

from dispatch_read import DispatchRefused, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import ItemReads, SetArtifacts, jsonl_objects, read_seeded_items, reference_tree, write_artifact
from quality_gate import compare as compare_gate
from quality_gate import gate_history, print_aims, print_comparison, save_record, start_check
from quality_judge import (JudgingResult, add_judge_arguments, grade_runs, kappa_text, load_prompt, model_family,
                           pool_grades, read_known_grades, sample_grades)
from quality_outcome import baseline_label, date_exclusions, later_label, report_outcome
from quality_run import MODES, RunRefused, read_baseline_answers, read_saved_run, run_set, standing_request
from quality_score import TOP, ScoreRefused, UngradedItems, paired_differences, prepare_rankings, score_runs
from quality_set import CLASSES, REFERENCE_SET_ISSUE, SetRefused, item_key, read_set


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
        return ["Second judge: no sample"]
    grades = pool_grades(query_set)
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
    artifacts = SetArtifacts(args.issue) if not args.file or args.show_prompt else None
    if args.file:
        query_set = read_set(args.file.read_bytes(), args.issue)
        if args.set_version is not None and args.set_version != query_set.version:
            raise SetRefused(f"header version: expected {args.set_version}, got {query_set.version}")
    else:
        query_set = artifacts.read(args.set_version)
    _attach_context(query_set, args.context_file, artifacts, args.issue)
    if args.show_prompt:
        query = next((query for query in query_set.queries if query.id == args.show_prompt), None)
        if query is None:
            raise SetRefused(f"unknown query id: {args.show_prompt}")
        prompt = load_prompt(query_set, artifacts)
        print(prompt.fill(query, "<item text>"))
        return
    sample = args.sample.read_bytes() if args.sample else artifacts.read_sample(query_set) if artifacts else None
    agreement = _sample_summary(query_set, sample)
    _print_counts(query_set)
    print(*agreement, sep="\n")
    if query_set.version == 1:
        found = sum(bool(query.context and query.context["found"]) for query in query_set.queries)
        print(f"Context attached: {found} of {len(query_set.queries)} queries")


def _judgments(query_set, path):
    """Read an explicitly supplied set-judge file for offline scoring."""
    model = query_set.meta["judge_model"]
    grades = pool_grades(query_set)
    prompt = None
    supplied = set()
    if path:
        for number, row in jsonl_objects(path, "judgments"):
            qid, key = row.get("query"), row.get("item")
            grade, current_prompt = row.get("grade"), row.get("prompt")
            if (not isinstance(qid, str) or not qid or not isinstance(key, str) or not key
                    or "grade" not in row or (grade is not None and (type(grade) is not int or not 0 <= grade <= 3))
                    or not isinstance(row.get("at"), str)):
                raise ScoreRefused(f"judgments line {number}: expected query, item, grade and timestamp")
            if (row.get("model") != model or not isinstance(current_prompt, str)
                    or not re.fullmatch(r"[a-f0-9]{12}", current_prompt) or prompt not in (None, current_prompt)):
                raise ScoreRefused(f"judgments line {number}: expected the set's judge model and one prompt hash")
            if (qid, key) in supplied:
                raise ScoreRefused(f"judgments line {number}: duplicate {qid} {key}")
            prompt = current_prompt
            supplied.add((qid, key))
            grades[qid, key] = grade
    return f"{model}@{prompt or query_set.meta['judge_prompt']}", grades


def _grade_runs(args, query_set, artifacts, items, runs, *, removed_owners=(), remove_items=(), groups=None):
    path = getattr(args, "judgments", None)
    if args.no_judge:
        model = args.judge_model or query_set.meta["judge_model"]
        if args.model_under_test or args.judge_model:
            family = model_family(model)
            if family in {model_family(tested) for tested in args.model_under_test}:
                raise ScoreRefused(f"judge {model} shares the {family} family with a model under test")
        if artifacts is not None:
            return read_known_grades(query_set, artifacts, model, path.read_bytes() if path else b"")
        if args.judge_model:
            raise ScoreRefused("--no-judge with a local set requires the set's judge")
        judge_id, grades = _judgments(query_set, path)
        return JudgingResult(judge_id, grades, 0, {})
    _attach_context(query_set, getattr(args, "context_file", None), artifacts, artifacts.issue)
    candidates = {}
    for group in groups if groups is not None else (runs,):
        prepared = prepare_rankings(query_set, group, removed_owners=removed_owners,
                                    remove_items=remove_items, owner_of=items.owner)
        candidates.update({pair: hit for pair, hit in prepared.candidates().items()
                           if candidates.get(pair) is None or (hit and hit.get("block_id"))})
    if args.judge_model and args.judge_model != query_set.meta["judge_model"]:
        # A different judge also grades the raw baseline top tens. For date-filtered
        # later runs, only the results that make it into the scored ranks are needed.
        for label, run in runs.items():
            if isinstance(remove_items, Mapping) and label in remove_items:
                continue
            for line in run.lines:
                if standing_request(line) is not None:
                    for hit in line["results"][:TOP]:
                        pair = line["id"], item_key(hit["kind"], hit["id"])
                        if candidates.get(pair) is None or not candidates[pair].get("block_id"):
                            candidates[pair] = hit
    return grade_runs(query_set, artifacts, items, candidates, model=args.judge_model,
                      models_under_test=args.model_under_test, gateway_url=args.gateway_url,
                      gateway_key_env=args.gateway_key_env, workers=args.judge_workers,
                      extra_judgments=path.read_bytes() if path else b"")


def _print_measures(groups):
    for (part, query_class, half), estimates in groups.items():
        group = f"Part ({part})" + (f" {query_class}" if query_class else "")
        measures = []
        for name, value in estimates.items():
            interval = ("n/a" if value.mean is None
                        else f"{value.mean:.3f} [{value.lo:.3f}, {value.hi:.3f}]")
            measures.append(f"{name} {interval} (n={value.n})")
        print(f"{group} {half}: " + "; ".join(measures))


def _score(args):
    paths = {}
    for option in args.run:
        label, equals, path = option.partition("=")
        if not (re.fullmatch(r"[A-Za-z0-9_.-]+", label) and equals and path):
            raise ScoreRefused("--run requires LABEL=PATH with a filename-safe label")
        if label in paths:
            raise ScoreRefused(f"duplicate run label: {label}")
        paths[label] = Path(path)
    runs = {label: read_saved_run(path) for label, path in paths.items()}
    if args.baseline:
        for mode, run in read_baseline_answers(args.baseline).items():
            label = f"baseline-{mode}"
            if label in runs:
                raise ScoreRefused(f"duplicate run label: {label}")
            runs[label] = run
    if not runs:
        raise ScoreRefused("give at least one --run or --baseline")
    if args.compare and (args.compare[0] == args.compare[1] or any(label not in runs for label in args.compare)):
        raise ScoreRefused("--compare requires two distinct run labels")
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    artifacts = None if args.set_file and args.no_judge else SetArtifacts(args.set_issue, client=client)
    if args.set_file:
        query_set = read_set(args.set_file.read_bytes(), args.set_issue)
    else:
        query_set = artifacts.read(args.set_version)
    for label in paths:
        version = runs[label].header["set_version"]
        if version != query_set.version:
            raise ScoreRefused(f"{label}: set version {version} does not match {query_set.version}")
    cache = args.cache if args.cache is not None else Path(tempfile.gettempdir()) / "score-set-cache"
    items = ItemReads(client, cache, read_seeded_items(args.items) if args.items else None)
    options = {"removed_owners": reference_tree(client), "owner_of": items.owner, "seed": args.seed}
    selected = {label: runs[label] for label in args.compare or ()}
    groups = [selected] if selected else []
    groups.extend({label: run} for label, run in runs.items() if label not in selected)
    judged = _grade_runs(args, query_set, artifacts, items, runs, removed_owners=options["removed_owners"],
                         groups=groups)
    judge_id, grades = judged.judge_id, judged.grades
    scored = {}
    missing = set()
    for group in groups:
        try:
            scored.update(score_runs(query_set, group, judge_id, grades, **options))
        except UngradedItems as error:
            missing.update(error.pairs)
    if missing:
        raise UngradedItems(missing)
    judged.report()
    print(f"Set version {query_set.version}, bootstrap seed {args.seed}, 2000 resamples, 95% intervals")
    for label in runs:
        side = scored[label]
        print(f"{label}: degraded {side.degraded}, failed {side.failed}")
        for field, (relevant, total) in side.agreement.items():
            print(f"{field.capitalize()} items graded 2 or 3: {relevant} of {total} graded")
        _print_measures(side.summarize(query_set))
    if args.compare:
        a, b = args.compare
        print(f"Paired difference: {b} minus {a}")
        _print_measures(paired_differences(query_set, scored[a], scored[b]))
    if items.owner_unknown:
        print(f"Items kept because no read gave their owner: {len(items.owner_unknown)}")
        for key in sorted(items.owner_unknown):
            print(f"  {key}")
    if not args.no_save:
        for label, path in paths.items():
            write_artifact(args.set_issue, f"answers-{label}.jsonl.gz", path, omit_env=args.gateway_key_env)


def _run(args):
    settings = json.loads(args.settings) if args.settings is not None else None
    if args.settings is not None and not isinstance(settings, dict):
        raise RunRefused("settings: expected a JSON object")
    run_set(args.set, args.url, args.bearer_file, args.mode, args.pace, args.label, args.out,
            commit=args.commit, settings=settings)


def _report_outcome(args, query_set, later, artifacts, client, scratch):
    baseline_path = args.baseline
    if baseline_path is None:
        baseline_path = scratch / "baseline-answers.jsonl.gz"
        baseline_path.write_bytes(artifacts.read_file("baseline-answers-jsonl-gz"))
    baseline = read_baseline_answers(baseline_path)
    for mode, run in later.items():
        if run.mode != mode:
            raise ScoreRefused(f"{later_label(mode)}: expected mode {mode}, got {run.mode}")
        version = run.header["set_version"]
        if version != query_set.version and (version, query_set.version) != (1, 2):
            raise ScoreRefused(f"{later_label(mode)}: set version {version} does not match {query_set.version}")

    # Version 2 added only context; its query IDs, pools, and grades equal version 1's.
    version_one = query_set if query_set.version <= 2 else artifacts.read(1)
    grading_set = query_set
    if version_one is not query_set:
        if any(version_one.meta[name] != query_set.meta[name] for name in ("judge_model", "judge_prompt")):
            raise ScoreRefused("version 1 and the selected set must name the same set judge and prompt")
        original = {query.id: query.pool for query in version_one.queries}
        grading_set = replace(query_set, queries=[
            replace(query, pool=original.get(query.id, {}) | query.pool) for query in query_set.queries
        ])

    cache = args.cache if args.cache is not None else Path(tempfile.gettempdir()) / "score-set-cache"
    items = ItemReads(client, cache, read_seeded_items(args.items) if args.items else None)
    removed_owners = reference_tree(client)
    late, unknown = date_exclusions(later, items, removed_owners)
    groups = [{baseline_label(mode): baseline[mode], later_label(mode): later[mode]} for mode in MODES]
    runs = {label: run for group in groups for label, run in group.items()}
    remove_items = {later_label(mode): late for mode in MODES}
    offline = args.set_file and args.no_judge and not args.judge_model
    computed = _grade_runs(args, grading_set, None if offline else artifacts, items, runs,
                           removed_owners=removed_owners, remove_items=remove_items, groups=groups)
    report_outcome(query_set, version_one, runs, computed.judge_id, computed.grades, removed_owners=removed_owners,
                   remove_items=remove_items, owner_of=items.owner, seed=args.seed)
    computed.report()
    print(f"Post-baseline items removed from later answers: {len(late)}")
    if unknown:
        print(f"Later items kept because Dispatch gave no creation time: {len(unknown)}")
    if items.owner_unknown:
        print(f"Items kept because no read gave their owner: {len(items.owner_unknown)}")


def _outcome(args):
    later = {"full": read_saved_run(args.later_full), "keywords_only": read_saved_run(args.later_keywords)}
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    query_set = read_set(args.set_file.read_bytes(), args.set_issue) if args.set_file else None
    use_local = args.set_file and args.baseline and args.no_judge and not args.judge_model and query_set.version <= 2
    artifacts = None if use_local else SetArtifacts(args.set_issue, client=client)
    if query_set is None:
        query_set = artifacts.read(args.set_version)
    with tempfile.TemporaryDirectory() as directory:
        _report_outcome(args, query_set, later, artifacts, client, Path(directory))


def _print_production_times(runs):
    starts = []
    for run in runs.values():
        header = run.header
        start, end = (datetime.fromisoformat(header[field].replace("Z", "+00:00"))
                      for field in ("started_at", "ended_at"))
        print(f"{header['label']}: {header['started_at']} to {header['ended_at']} ({(end - start).total_seconds():.3f} s)")
        starts.extend(datetime.fromisoformat(request["at"].replace("Z", "+00:00"))
                      for line in run.lines for request in line["requests"])
    gap = min(((b - a).total_seconds() for a, b in pairwise(starts)), default=None)
    print(f"Smallest gap between search starts: {f'{gap:.6f} s' if gap is not None else 'n/a'}")


def _production(args):
    if not math.isfinite(args.pace) or args.pace < 1:
        raise RunRefused("production --pace must be at least 1 second and finite")
    url, bearer_file = os.environ.get("DISPATCH_URL"), os.environ.get("DISPATCH_TOKEN_FILE")
    if not url or not bearer_file:
        raise RunRefused("production requires DISPATCH_URL and DISPATCH_TOKEN_FILE")
    client = ReadOnlyDispatch(base=url, user_agent=SEARCH_USER_AGENT)
    if not client.token:
        raise RunRefused("DISPATCH_TOKEN_FILE is empty")
    artifacts = SetArtifacts(args.set_issue, client=client)
    data, query_set = artifacts.read_input(args.set_version)
    if "frozen_at" not in query_set.meta:
        raise SetRefused(f"set version {query_set.version} is not frozen")
    with tempfile.TemporaryDirectory() as directory:
        scratch = Path(directory)
        set_path = scratch / "set.jsonl.gz"
        set_path.write_bytes(data)
        later, paths = {}, {}
        for mode in MODES:
            if later:
                # The runner paces within a mode; keep that bound across modes too.
                time.sleep(args.pace)
            label = f"production-{mode}"
            name = f"answers-{label}.jsonl.gz"
            path = scratch / name
            later[mode] = run_set(set_path, url, bearer_file, mode, args.pace, label, path)
            paths[name] = path
        _print_production_times(later)
        for name, path in paths.items():
            write_artifact(args.set_issue, name, path, token=artifacts.file_token(name), omit_env=args.gateway_key_env)
        _report_outcome(args, query_set, later, artifacts, client, scratch)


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
    for option in args.step:
        name, sep, value = option.partition("=")
        files = value.split(",")
        if not name or not sep or len(files) != len(MODES):
            raise RunRefused("--step requires NAME=FULL,KEYWORDS")
        if name in steps:
            raise RunRefused(f"duplicate step: {name}")
        step = {mode: {"main": paths[mode]["main"], "change": Path(file)}
                for mode, file in zip(MODES, files) if mode in whole and file}
        if not step or (not args.dry_run and step.keys() != whole.keys()):
            raise RunRefused(f"step {name}: supply a saved run for each required mode")
        steps[name] = step
    return whole, steps


def _gate(args):
    if not args.aim and not args.dry_run:
        raise ScoreRefused("name at least one aimed class with --aim")
    if args.dry_run and not args.record_issue:
        raise ScoreRefused("a dry run requires --record-issue")
    if not args.dry_run and args.record_issue:
        raise ScoreRefused("--record-issue is only for a dry run")
    whole, steps = _gate_groups(args)
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    first, count, token = gate_history(client, args.issue)
    named = list(dict.fromkeys(args.aim))
    first = first or named
    aimed = named if args.dry_run else first
    artifacts = SetArtifacts(args.set_issue, client=client)
    query_set = artifacts.read()
    runs, groups = {}, []

    def read_pair(mode, pair, label):
        group, sides = {}, {}
        for side, path in pair.items():
            key = (mode, path)
            if key not in runs:
                run = read_saved_run(path)
                if run.mode != mode:
                    raise RunRefused(f"{label} {side}: expected mode {mode}, got {run.mode}")
                if run.header["set_version"] != query_set.version:
                    raise RunRefused(f"{label} {side}: set version {run.header['set_version']} "
                                     f"does not match frozen version {query_set.version}")
                runs[key] = run
            group[key] = runs[key]
            sides[side] = runs[key]
        groups.append(group)
        return sides

    whole = {mode: read_pair(mode, pair, "whole change") for mode, pair in whole.items()}
    steps = {name: {mode: read_pair(mode, pair, f"step {name}") for mode, pair in modes.items()}
             for name, modes in steps.items()}
    cache = args.cache if args.cache is not None else Path(tempfile.gettempdir()) / "score-set-cache"
    items = ItemReads(client, cache, read_seeded_items(args.items) if args.items else None)
    removed_owners = reference_tree(client)
    # A scratch set can score with its stored grades without a prompt or gateway.
    grading_artifacts = artifacts
    if (args.no_judge and args.set_issue != REFERENCE_SET_ISSUE
            and query_set.meta["judge_prompt"] not in artifacts.documents):
        grading_artifacts = None
    judged = _grade_runs(args, query_set, grading_artifacts, items, runs, removed_owners=removed_owners,
                         groups=groups)

    def comparisons(pairs):
        return {mode: compare_gate(query_set, pair, judged.judge_id, judged.grades, aimed,
                                   removed_owners=removed_owners, owner_of=items.owner, seed=args.seed)
                for mode, pair in pairs.items()}

    modes = comparisons(whole)
    step_numbers = {name: comparisons(pairs) for name, pairs in steps.items()}
    passed = all(numbers["verdict"] == "pass" for numbers in modes.values())
    if not args.dry_run:
        count += 1
    verdict = "pass" if passed else "fail"
    record = {
        "kind": "dry_run" if args.dry_run else "gate", "commit": args.commit, "aimed_classes": named,
        "first_aimed_classes": first, "gate_runs": count, "verdict": verdict,
        "numbers": {"set_version": query_set.version, "judge": judged.judge_id, "seed": args.seed,
                    "modes": modes, "steps": step_numbers},
    }
    target = args.record_issue if args.dry_run else args.issue
    save_record(client, target, record, token=token, omit_env=args.gateway_key_env)
    judged.report()
    print(f"Set version {query_set.version}, bootstrap seed {args.seed}, 2000 resamples, 95% intervals")
    print_aims(first, count)
    if named != first:
        print(f"Aimed classes for this submission: {', '.join(named) or 'none'}")
    for label, comparisons_by_mode in [("Whole change", modes), *step_numbers.items()]:
        for mode, numbers in comparisons_by_mode.items():
            print(f"{label}: {mode}")
            print_comparison(numbers)
    if items.owner_unknown:
        print(f"Items kept because no read gave their owner: {len(items.owner_unknown)}")
    print(f"{'Dry run' if args.dry_run else 'Gate'} verdict: {verdict}")
    return 0 if passed else 1


def _outcome_arguments(parser, *, allow_local_set=False):
    parser.set_defaults(set_file=None)
    parser.add_argument("--set-issue", "--issue", default=REFERENCE_SET_ISSUE)
    source = parser.add_mutually_exclusive_group()
    source.add_argument("--set-version", type=int)
    if allow_local_set:
        source.add_argument("--set-file", type=Path)
    parser.add_argument("--baseline", type=Path, help="use local baseline answers instead of the set issue's artifact")
    parser.add_argument("--items", type=Path)
    parser.add_argument("--judgments", type=Path, help="use extra grades from a local judgments file")
    parser.add_argument("--context-file", type=Path, help="read context for a version-1 set from this later set")
    parser.add_argument("--cache", type=Path)
    parser.add_argument("--seed", type=int, default=7)
    add_judge_arguments(parser)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    read = commands.add_parser("read-set", help="validate a set and print its counts and second-judge agreement")
    read.add_argument("--issue", default=REFERENCE_SET_ISSUE)
    read.add_argument("--set-version", type=int)
    read.add_argument("--file", type=Path, help="read a local gzipped set")
    read.add_argument("--sample", type=Path, help="read a local second-judge JSON Lines sample")
    read.add_argument("--context-file", type=Path, help="read context for a version-1 set from this later set")
    read.add_argument("--show-prompt", metavar="QID", help="print only the user prompt for this query")

    run = commands.add_parser("run", help="run searches and save ranked answers")
    run.add_argument("--set", required=True, type=Path)
    run.add_argument("--url", required=True)
    run.add_argument("--bearer-file", required=True, type=Path)
    run.add_argument("--mode", choices=MODES, required=True)
    run.add_argument("--pace", required=True, type=float)
    run.add_argument("--label", required=True)
    run.add_argument("--out", required=True, type=Path)
    run.add_argument("--commit")
    run.add_argument("--settings")

    score = commands.add_parser("score", help="score saved answers and compare two runs")
    score.add_argument("--set-issue", default=REFERENCE_SET_ISSUE)
    source = score.add_mutually_exclusive_group()
    source.add_argument("--set-version", type=int)
    source.add_argument("--set-file", type=Path)
    score.add_argument("--run", metavar="LABEL=PATH", action="append", default=[])
    score.add_argument("--baseline", type=Path)
    score.add_argument("--compare", nargs=2, metavar=("A", "B"))
    score.add_argument("--items", type=Path)
    score.add_argument("--judgments", type=Path, help="use extra grades from a local judgments file")
    score.add_argument("--context-file", type=Path, help="read context for a version-1 set from this later set")
    add_judge_arguments(score)
    score.add_argument("--cache", type=Path)
    score.add_argument("--no-save", action="store_true")
    score.add_argument("--seed", type=int, default=7)

    outcome = commands.add_parser("outcome", help="compare saved answers with the baseline without searching")
    _outcome_arguments(outcome, allow_local_set=True)
    outcome.add_argument("--later-full", type=Path, required=True)
    outcome.add_argument("--later-keywords", type=Path, required=True)

    production = commands.add_parser("production", help="run both production search modes and report the outcome")
    _outcome_arguments(production)
    production.add_argument("--pace", type=float, default=1.0)

    gate = commands.add_parser("gate", help="score a build against main and record the no-loss verdict")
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
    add_judge_arguments(gate)

    check = commands.add_parser("gate-check", help="read the kept classes and count without scoring")
    check.add_argument("--issue", required=True)
    check.add_argument("--aim", action="append", choices=CLASSES, default=[])

    args = parser.parse_args(argv)
    try:
        if args.command == "gate":
            return _gate(args)
        if args.command == "gate-check":
            start_check(args.issue, args.aim)
        else:
            {"read-set": _read_set, "run": _run, "score": _score, "outcome": _outcome,
             "production": _production}[args.command](args)
    except (SetRefused, ScoreRefused, RunRefused, DispatchRefused, OSError, RuntimeError,
            KeyError, json.JSONDecodeError) as error:
        print(error, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
