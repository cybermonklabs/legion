#!/usr/bin/env python3
"""Inspect and score frozen Dispatch search-quality sets."""

import argparse
import json
import sys
from collections import Counter
from pathlib import Path

from dispatch_read import DispatchRefused
from quality_dispatch import SetArtifacts
from quality_score import weighted_kappa
from quality_set import CLASSES, REFERENCE_SET_ISSUE, SetRefused, read_set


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
    if not data:
        return ["Second judge: no sample"]
    pools = {query.id: query.pool for query in query_set.queries}
    first, second, missing = [], [], []
    model = None
    for number, line in enumerate(data.splitlines(), 1):
        try:
            row = json.loads(line)
        except (ValueError, RecursionError) as error:
            raise SetRefused(f"sample line {number}: invalid JSON") from error
        if not isinstance(row, dict):
            raise SetRefused(f"sample line {number}: expected an object")
        pair, score, current_model = row.get("pair"), row.get("score"), row.get("model")
        qid, sep, key = pair.partition("|") if isinstance(pair, str) else ("", "", "")
        if not (qid and sep and key):
            raise SetRefused(f"sample line {number}: expected a query id and item key in pair")
        if type(score) is not int or not 0 <= score <= 3:
            raise SetRefused(f"sample line {number}: expected an integer score from 0 to 3")
        if not isinstance(current_model, str) or not current_model or model not in (None, current_model):
            raise SetRefused(f"sample line {number}: expected the same second judge model for every pair")
        model = current_model
        grade = pools.get(qid, {}).get(key)
        if grade is None:
            missing.append(f"Pair not found: {pair}")
        else:
            first.append(grade)
            second.append(score)
    kappa = weighted_kappa(first, second)
    value = "n/a" if kappa is None else f"{kappa:.3f}"
    return [f"Second judge: {model}; linear weighted kappa {value} over {len(first)} pairs", *missing]


def _read_set(args):
    artifacts = None if args.file else SetArtifacts(args.issue)
    if args.file:
        query_set = read_set(args.file.read_bytes(), args.issue)
        if args.set_version is not None and args.set_version != query_set.version:
            raise SetRefused(f"header version: expected {args.set_version}, got {query_set.version}")
    else:
        query_set = artifacts.read(args.set_version)
    if args.sample:
        sample = args.sample.read_bytes()
    else:
        sample = artifacts.read_sample(query_set) if artifacts else None
    agreement = _sample_summary(query_set, sample)
    if query_set.version == 1:
        if args.context_file:
            later = read_set(args.context_file.read_bytes(), args.issue)
            if later.version < 2:
                raise SetRefused("context file: expected set version 2 or later")
        else:
            later = artifacts.read_context() if artifacts else None
        if later is not None:
            query_set.attach_context(later)
    _print_counts(query_set)
    print(*agreement, sep="\n")
    if query_set.version == 1:
        found = sum(bool(query.context and query.context["found"]) for query in query_set.queries)
        print(f"Context attached: {found} of {len(query_set.queries)} queries")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    read = commands.add_parser("read-set", help="validate a set and print its counts and second-judge agreement")
    read.add_argument("--issue", default=REFERENCE_SET_ISSUE)
    read.add_argument("--set-version", type=int)
    read.add_argument("--file", type=Path, help="read a local gzipped set without contacting Dispatch")
    read.add_argument("--sample", type=Path, help="read a local second-judge JSON Lines sample")
    read.add_argument("--context-file", type=Path, help="read context for a version-1 set from this later set")
    args = parser.parse_args(argv)
    try:
        _read_set(args)
    except (SetRefused, DispatchRefused, OSError, RuntimeError) as error:
        print(error, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
