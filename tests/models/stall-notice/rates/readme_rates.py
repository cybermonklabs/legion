#!/usr/bin/env python3
"""Check every number in the README rates table's Result cells against measure.py.

The fixed population and statistical definitions live in measure.py. This check uses its
fresh summary, not expected.json or a second copy of the printed numbers.
"""

import argparse
from pathlib import Path
import re
import sys

import measure

NUMBER = re.compile(r"[+-]?\b[0-9][0-9,]*(?:\.[0-9]+)?\b")
RESULTS = {
    "Merged PRs": ["merged_prs", "legion_merged_prs"],
    "Pushes to `main`": ["main_pushes", "main_pushes_per_hour.n", "main_pushes_per_hour.median", "main_pushes_per_hour.p90", "main_pushes_per_hour.max"],
    "Time between `main` pushes": ["main_push_gaps_minutes.median", "main_push_gaps_minutes.p90", "main_push_gaps_minutes.max"],
    "Merged `legion/*` PR lifetime": ["legion_lifetime_hours.median", "legion_lifetime_hours.p90", "legion_lifetime_hours.max"],
    "Head pushes per merged `legion/*` PR": ["head_pushes.median", "head_pushes.p90", "head_pushes.max", "head_pushes.sum"],
    "Head pushes while open": ["head_pushes_while_open.median", "head_pushes_while_open.p90", "head_pushes_while_open.max", "head_pushes_while_open.sum"],
    "PRs open on `main` concurrently": ["main_concurrency.hourly.n", "main_concurrency.hourly.median", "main_concurrency.hourly.p90", "main_concurrency.hourly.max", "main_concurrency.peak"],
    "Phases with a PR open": ["phases.total", "phases.instances.implementation", "phases.instances.testing", "phases.instances.review", "phases.instances.acceptance review", "phases.instances.retro", "phases.instances.merge", "phases.per_pr_instances.INFRA-1588", "phases.per_pr_instances.INFRA-4115", "phases.per_pr_instances.INFRA-6322", "phases.per_pr_instances.INFRA-6180"],
}


def value(summary, path):
    at = summary
    for key in path.split("."):
        at = at[key]
    return float(at)


def check(text, summary):
    # total is derived from the measured phase instances; it is not a saved expected value.
    summary = {**summary, "phases": {**summary["phases"], "total": sum(summary["phases"]["instances"].values())}}
    seen = set()
    table = False
    for line in text.splitlines():
        if line.strip() == "| Quantity | Fixed population / method | Result |":
            table = True
            continue
        if not table:
            continue
        if not line.startswith("|"):
            break
        cells = [cell.strip() for cell in line.split("|")[1:-1]]
        if cells and set(cells[0]) <= {"-", ":", " "}:
            continue
        if len(cells) != 3 or cells[0] not in RESULTS:
            raise ValueError(f"README rate cell has an unrecognized row: {line}")
        quantity = cells[0]
        if quantity in seen:
            raise ValueError(f"README rate cell is duplicated: {quantity}")
        seen.add(quantity)
        printed = [float(token.replace(",", "")) for token in NUMBER.findall(cells[2])]
        actual = [value(summary, path) for path in RESULTS[quantity]]
        if printed != actual:
            raise ValueError(f"README rate cell {quantity!r}: printed {printed}; measured {actual}")
    if seen != RESULTS.keys():
        raise ValueError(f"UNKNOWN: README rates table is absent or incomplete; missing {sorted(RESULTS.keys() - seen)}")
    return len(seen)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--stdin", action="store_true", help="check README text supplied on stdin")
    parser.add_argument("--readme", type=Path, default=measure.HERE.parent / "README.md")
    args = parser.parse_args()
    try:
        text = sys.stdin.read() if args.stdin else args.readme.read_text()
        count = check(text, measure.summarize(measure.HERE))
    except (KeyError, OSError, ValueError) as error:
        print(error, file=sys.stderr)
        return 1
    print(f"README rates: all {count} Result cells match the measured values")
    return 0


if __name__ == "__main__":
    sys.exit(main())
