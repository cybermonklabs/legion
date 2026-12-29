#!/usr/bin/env python3
"""Whether `leanplug run --check` finds a wrong decision by itself, without a build from nothing.

    check_edits.py --work DIR --toolchain DIR --program NAME=COMMAND... [--control NAME=COMMAND...]
        [--of garden|losses|together|dropped|back|gained|garden-dropped...] [--lanes N] [--jobs N] [EDIT...]

The projects and their edits are those of `run_edits.py`, and COMMAND is as there: it has to run with `--check`. Each program
builds each project, does an edit and builds again, and what counts is only what its check says. A `--program` has to be free of
faults in every build. A `--control` is a program with a fault, which the check has to find.

DIR/rows.json has what each build said. It fails if a program has a fault, if a module had no full record, if some build said
nothing of a check, if a control finds nothing or finds something before an edit, and if no control finds anything after the
edits of some kind. It lists by edit what could be checked in part only (`partly`, `unknown`), and which modules compiled to
something else though each answer holds (`unlike`): there the full answers miss something.
"""

import argparse
import collections
import concurrent.futures
import json
import pathlib
import queue
import re
import shutil
import sys

import run_edits

COUNTS = re.compile(
    r"^check: (\d+) modules checked \((\d+) kept or put back, (\d+) compiled\), (\d+) questions answered, (\d+) of them not known to hold, "
    r"(\d+) faults in (\d+) modules, (\d+) modules not checked, (\d+) checked in part, (\d+) compiled needlessly(.*)$",
    re.M,
)
NAMES = ("checked", "kept", "compiled", "questions", "unknown", "faults", "with faults", "unchecked", "partly", "needless")
SAID = re.compile(r"^(fault|unchecked|unknown|partly|unlike|needless) +(\S+): (.*)$", re.M)


def look(build):
    """What a build said of its check."""
    found = COUNTS.search(build.said)
    row = {"exit": build.exit, "ran": sorted(build.ran), "seconds": round(build.seconds, 1), "said": SAID.findall(build.said)}
    if not found:
        return row | {"counts": None, "why": build.said[-1500:]}
    return row | {"counts": dict(zip(NAMES, map(int, found.groups()))), "more": found[len(NAMES) + 1]}


class Lane:
    def __init__(self, options, number):
        dir = pathlib.Path(options.work).resolve() / f"lane-{number}"
        self.programs = [run_edits.Program(name, command, options, dir) for name, command in options.programs.items()]

    def run(self, project):
        """A row for each edit of the project and each program: its builds, the one before the edit first."""
        for program in self.programs:
            program.clear()
            project.write(program.tree)
            base = look(program.build())
            program.save()
            for group in project.groups:
                program.again()
                originals, builds = run_edits.sources(program.tree), []
                if any(edit.first is not None for edit in group):
                    run_edits.edit_tree(group, program.tree)
                    builds.append(look(program.build()))
                run_edits.edit_tree(group, program.tree, originals)
                builds.append(look(program.build()))
                yield {"program": program.name, "edit": " ".join(edit.name for edit in group), "kind": group[0].kind, "before": base, "builds": builds}


def faults(row):
    return [f"{module}: {what}" for build in row["builds"] for kind, module, what in build["said"] if kind == "fault"]


def summary(rows, options):
    good, by_kind = True, collections.Counter()
    for name in options.programs:
        mine = [row for row in rows if row["program"] == name]
        # each project is built once before its edits
        builds = [build for before in {id(row["before"]): row["before"] for row in mine}.values() for build in [before]] + [build for row in mine for build in row["builds"]]
        silent = sorted({row["edit"] for row in mine for build in [row["before"], *row["builds"]] if build["counts"] is None})
        total = collections.Counter()
        for build in builds:
            total.update(build["counts"] or {})
        print(f"{name}: {len(mine)} edits, {len(builds)} builds, {dict(total)}; builds that say nothing of a check: {silent}")
        found = {row["edit"]: faults(row) for row in mine if faults(row)}
        early = sorted({row["edit"] for row in mine if (row["before"]["counts"] or {}).get("faults")})
        if name in options.controls:
            kinds = collections.defaultdict(list)
            for row in mine:
                kinds[row["kind"]].append(row["edit"])
            print(f"    a control; its check finds {len(found)} of {len(mine)} edits; " + ", ".join(f"{kind} {sum(edit in found for edit in names)} of {len(names)}" for kind, names in kinds.items()))
            print(f"    faults before an edit: {early}; finds nothing after {[row['edit'] for row in mine if row['edit'] not in found]}")
            by_kind.update({kind: sum(edit in found for edit in names) for kind, names in kinds.items()})
            good &= bool(found) and not early
            continue
        reasons = collections.Counter(what.partition("; it ran since ")[2] for row in mine for build in row["builds"] for kind, _, what in build["said"] if kind == "needless")
        print(f"    faults: {found}, and before an edit: {early}\n    needless: {dict(reasons)}")
        for kind in ("unlike", "unchecked", "unknown", "partly"):
            print(f"    {kind}: { {row['edit']: said for row in mine if (said := [f'{module}: {what}' for build in [row['before'], *row['builds']] for one, module, what in build['said'] if one == kind])} }")
        good &= not (found or early or silent or total["unchecked"]) and total["checked"] > 0
    missed = sorted(kind for kind, count in by_kind.items() if not count)
    if missed:
        print(f"no control finds anything after the edits of {missed}")
    return good and not missed


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("work", "toolchain"):
        parser.add_argument(f"--{name}", required=True)
    for name in ("program", "control"):
        parser.add_argument(f"--{name}", type=run_edits.named, action="append", default=[], metavar="NAME=COMMAND")
    parser.add_argument("--of", nargs="+", default=["garden", "losses"])
    parser.add_argument("--wrap", default="")
    parser.add_argument("--jobs", type=int, default=6)
    parser.add_argument("--lanes", type=int, default=1)
    parser.add_argument("edits", nargs="*")
    options = parser.parse_args()
    options.programs = dict(options.program) | dict(options.control)
    options.controls = [name for name, _ in options.control]
    if not options.programs:
        sys.exit("no program is named")
    work = pathlib.Path(options.work).resolve()
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    lanes = queue.SimpleQueue()
    for number in range(options.lanes):
        lanes.put(Lane(options, number))

    def run(project):
        lane = lanes.get()
        try:
            return list(lane.run(project))
        finally:
            lanes.put(lane)

    rows = []
    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        for done in pool.map(run, list(run_edits.projects(options))):
            for row in done:
                last = row["builds"][-1]
                print(f"{row['program']}: {row['edit']}: {len(last['ran'])} compiled, {last['counts']}" + "".join(f"\n    {one[:300]}" for one in faults(row)[:4]), flush=True)
            rows += done
            (work / "rows.json").write_text(json.dumps(rows, indent=1))
    if not rows:
        sys.exit("no edit was done")
    sys.exit(0 if summary(rows, options) else 1)


if __name__ == "__main__":
    main()
