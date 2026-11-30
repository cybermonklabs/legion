#!/usr/bin/env python3
"""Inspect and score frozen Dispatch search-quality sets."""

import argparse
import json
import re
import sys
import tempfile
from collections import Counter
from pathlib import Path

from dispatch_read import DispatchRefused, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import ItemReads, SetArtifacts, jsonl_objects, read_seeded_items, reference_tree, write_artifact
from quality_judge import (JudgingResult, add_judge_arguments, grade_runs, kappa_text, load_prompt, model_family,
                           pool_grades, read_known_grades, sample_grades)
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
        # A different judge also grades the original ranked top tens, even if
        # the comparison will exclude those items.
        for run in runs.values():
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
    args = parser.parse_args(argv)
    try:
        {"read-set": _read_set, "run": _run, "score": _score}[args.command](args)
    except (SetRefused, ScoreRefused, RunRefused, DispatchRefused, OSError, RuntimeError,
            KeyError, json.JSONDecodeError) as error:
        print(error, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
