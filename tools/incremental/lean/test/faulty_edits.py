#!/usr/bin/env python3
"""Shows that `run_edits.py` can fail: each fault of `programs/planted.lean` that makes the plug-in keep what it should
not must leave something else than a build from nothing does, after some edit of the garden.

    faulty_edits.py --work DIR --toolchain DIR --engine PROGRAM --planted PROGRAM [--wrap COMMAND] [--lanes N] [FAULT...]

DIR is the one in which `run_edits.py` ran before, for what the builds from nothing gave. The garden is built once with
each fault, and then again after each edit. A fault that no edit finds makes this fail, and so does one with which the garden can't
be built at first, since no edit was tried then. The same is done without a fault, since an edit that leaves something else then
too finds nothing; that makes this fail as well. Two faults are left to `controls.py`:
- `shared`: with it a module is asked for answers of another one, and that makes it run.
- `code`: what it leaves out shows only in answers that say more than a compile asks for, so no result is wrong.
"""

import argparse
import concurrent.futures
import json
import pathlib
import shutil
import sys

import edits
from run_edits import HERE, Builds, built, errors, has, replace_tree, verdict

# in `planted.lean` this one is no fault
WITHOUT = "late"
FAULTS = ["order", "flags", "empty", "loaded", "still", "blind", "stale"]
# The kinds that the garden's modules ask, of which the answer for all can change, but three. In each edit that changes one of
# those, another answer changes too, so that a wrong one alone leaves nothing wrong:
# - `scope`: what an open namespace adds reaches a compile through the state of its extension, for which `inst` and `whole` ask;
# - `inits`: a compile that runs what an import does at the start also asks for that function by its name (`const`);
# - `extra`: a notation that is read in another way is another declaration (`const`).
KINDS = ["const", "resolve", "ns", "entry", "modEntries", "inst", "spec", "whole", "tables", "importConflicts"]


def one(options, nothing, fault):
    """What each edit left with this fault, where that is not what the build from nothing gives. A text if none was tried."""
    work = pathlib.Path(options.work) / "faults" / fault
    shutil.rmtree(work, ignore_errors=True)
    (work / "base").mkdir(parents=True)
    builds = Builds(options, work, f"{options.planted} {fault}")
    builds.cache = pathlib.Path(options.work).resolve() / "faults-cache"
    tree, store = work / "tree", work / "engine-store"
    replace_tree(HERE / "garden", tree)
    _, done, _ = builds.with_engine(tree)
    if done.returncode:
        return done.stdout[-1000:] + done.stderr[-1000:]
    for part in (tree, store):
        replace_tree(part, work / "base" / part.name)
    found = {}
    for name, fresh in nothing.items():
        if name in edits.THERE_AND_BACK:
            continue
        for part in (tree, store):
            replace_tree(work / "base" / part.name, part)
        edits.apply(edits.EDITS[name][1] if name != "none" else [], tree)
        ran, done, _ = builds.with_engine(tree)
        came_to = verdict(built(tree), errors(done, tree), fresh["built"], fresh["errors"], has(done))
        if came_to not in ("equal", "fails the same"):
            found[name] = {"ran": sorted(ran), "is": came_to}
    shutil.rmtree(work)
    return found


def main():
    parser = argparse.ArgumentParser()
    for name in ("work", "toolchain", "engine", "planted"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--wrap", default="")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=2)
    parser.add_argument("faults", nargs="*")
    options = parser.parse_args()
    options.plugin = options.planted
    work = pathlib.Path(options.work)
    # as JSON gives them back
    nothing = {name: {"built": one["built"], "errors": one["errors"]} for name, one in json.loads((work / "nothing.json").read_text()).items()}
    faults = options.faults or FAULTS + [f"deaf={kind}" for kind in KINDS]
    results, missed = {}, []
    broken = one(options, nothing, WITHOUT)
    if isinstance(broken, str):
        print(f"without a fault, the garden is not built, so nothing was tried: {broken}")
        return 1
    print(f"without a fault, these edits leave something else and so find nothing: {broken}" if broken else "without a fault, no edit leaves something else", flush=True)
    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        running = {pool.submit(one, options, nothing, fault): fault for fault in faults}
        for done in concurrent.futures.as_completed(running):
            fault, left = running[done], done.result()
            if isinstance(left, str):
                missed.append(fault)
                print(f"fault {fault}: NOT TRIED, the garden is not built with it: {left[-300:]}", flush=True)
                continue
            found = {name: what for name, what in left.items() if name not in broken}
            results[fault] = found
            if not found:
                missed.append(fault)
            print(f"fault {fault}: {'found by ' + ', '.join(found) if found else 'NOT FOUND'}", flush=True)
            (work / "faults.json").write_text(json.dumps(results, indent=1, ensure_ascii=False))
    print(f"{len(faults)} faults, {len(nothing)} edits, not found or not tried: {sorted(missed)}")
    return 1 if missed or broken else 0


if __name__ == "__main__":
    sys.exit(main())
