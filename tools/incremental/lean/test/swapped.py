#!/usr/bin/env python3
"""Builds, while a second process keeps putting the files of another build in the place of theirs.

    swapped.py --work DIR --toolchain DIR --program COMMAND --incremental FILE [--with NAME=VALUE]... [--jobs N] [--lanes N] [ROUND...]

With LAKE_REMOTE_EXEC and what goes with it in `--with` these builds go to that build service, and else each compile and step runs here.
Here no planted fault has made it fail so far, so that it ends well here says little; `at_once.py` has single orders that do fail.

Another project that has the same package by path can put a file of its own version at any place of it at any moment. Single orders of
two builds (`at_once.py`) show only what somebody thought of. Here `dep` in the project has native code, and a second process puts the
files of a good build of version 3 wherever one of the same name lies in the project, for as long as the builds of version 2 go on:
those of modules, their C files, object files, libraries and lock files. Three edits make each kind of run start: `all` (other
arguments for the C compiler and the linker, and a module that loads the library), `link` (other arguments for the linker alone, so
that it gets an object file of an earlier build) and `use` (the module alone, so that it loads a library of an earlier build). In
`link` and `use`, what they get comes from a result that the build keeps.

A result whose own file was taken away before the engine took it in is not kept, so a build in which all files are swapped without
an end fails early, and shows little of what the store keeps. So three rounds spare the files of one kind, and ten wait by chance
before they swap a file again:

    none      all files are swapped
    module    all but those of the modules
    object    all but those of the object files
    library   all but those of the libraries: what a linker gets is swapped, and what it makes is kept
    added     all files are swapped, and one that the other build has goes to its place also where none lies
    400-1     as `added`, but each file goes to its place at moments by chance, 400 ms apart on average. The builds end well with
              few of them, and keep what they made of swapped files; with many they hit the short gaps. So there are rounds of 400,
              200, 100, 50 and 25 ms, two of each (`400-1`, `400-2`, `200-1` and so on)

A build that the second process disturbs has to end well, or to name what failed. Of a unit that failed it may keep only what an
earlier run of that unit in the same build left, and that has to be what a build from nothing has. After it, without the second process, the next build has to end well and to hold what a build from nothing of its sources leaves, and so has one of each
edit in both versions, all with the store of the round: its native files have to hold that version alone. And each record of that
store is held against those of builds from nothing of the same sources, which nobody disturbed: two records of a unit
with the same questions and answers, which saw the same of the imports and used the same of it, have to name the same outputs. Ends
with 1 where something failed, 2 where something could not be told, such as a round in which no file of some kind was swapped or no
record could be compared, and 0 where all is well.

Not covered: linked programs (`lean_exe`), since the plug-in makes none.

`--incremental` is the program of the engine, which shows the records (`incremental show`).

An earlier form of the plug-in wrote beside each place which file had stayed on the service (`.there`). Where a build leaves such
files, they are swapped like the others: that form fails here.
"""

import argparse
import concurrent.futures
import json
import os
import pathlib
import random
import shutil
import signal
import subprocess
import sys
import threading
import time

from at_once import LIMIT, UNIT, Case, Checkout, Nothing, native_files, short, with_native

ROUNDS = ("none", "module", "object", "library", "added", *(f"{every}-{number}" for every in (400, 200, 100, 50, 25) for number in (1, 2)))
EDITS = ("all", "link", "use")


def sources(version, edit=""):
    """The sources of this version with one of the edits, none of which changes what a file holds."""
    files = with_native(version)
    if edit in ("all", "link"):
        args = {"all": "both", "link": "gnu"}[edit]
        files["dep/lakefile.toml"] += f'moreLinkArgs = ["-Wl,--hash-style={args}"]\n'
    if edit == "all":
        files["dep/lakefile.toml"] += 'moreLeancArgs = ["-DSWAPPED=1"]\n'
    if edit in ("all", "use"):
        files["dep/Dep/U.lean"] += f"-- {edit}\n"
    return files


def kind_of(name):
    """What kind of file lies at this place below a project, or None where it is none that builds share."""
    name = name.removesuffix(".there")
    kinds = ((".lock", "lock"), (".c.o.export", "object"), (".so", "library"), (".c", "C file"))
    if "/.lake/build/" not in f"/{name}" or "/build/leanplug/" in name:
        return None
    return next((kind for ending, kind in kinds if name.endswith(ending)), "module" if "/build/lib/lean/" in name else None)


def files_of(tree):
    """Each file of a build in this tree that builds share, by its name below it, with its mode and its bytes."""
    files = {str(file.relative_to(tree)): file for file in sorted(tree.rglob("*")) if file.is_file() and not file.is_symlink()}
    return {name: (file.stat().st_mode & 0o777, file.read_bytes()) for name, file in files.items() if kind_of(name)}


def swap(plan):
    """The second process: puts these files over those that lie at their places, as long as it lives, and says how often. Each goes to
    its place by a rename, as the plug-in does it. Where none lies it puts one only where it `adds`. A lock file has no bytes: a new
    one comes 20 times in a second. With `every`, each file waits by chance before it goes there, so many seconds
    on average."""
    plan = json.loads(pathlib.Path(plan).read_text())
    files = {place: (mode, pathlib.Path(other).read_bytes()) for place, (mode, other) in plan["files"].items()}
    counts, put, is_on = dict.fromkeys(files, 0), {}, [True]
    signal.signal(signal.SIGTERM, lambda *_: is_on.clear())
    new = plan["beside"]

    def later():
        return time.monotonic() + (random.expovariate(1 / plan["every"]) if plan["every"] else 0)

    times = {place: later() for place in files}
    print("on", flush=True)
    while is_on:
        for place, (mode, data) in files.items():
            if time.monotonic() < times[place]:
                continue
            try:
                there = os.stat(place)
                mine = put.get(place)
                if mine and mine[0] == (there.st_ino, there.st_mtime_ns) and (data or time.monotonic() - mine[1] < 0.05):
                    continue
                if data and there.st_size == len(data) and pathlib.Path(place).read_bytes() == data:
                    continue
            except OSError:
                if not (plan["adds"] and data and os.path.isdir(os.path.dirname(place))):
                    continue
            try:
                with open(new, "wb") as file:
                    file.write(data)
                    os.fchmod(file.fileno(), mode)
                    was = os.fstat(file.fileno())
                os.replace(new, place)
            except OSError:
                continue
            put[place] = (was.st_ino, was.st_mtime_ns), time.monotonic()
            counts[place] += 1
            times[place] = later()
        time.sleep(0.0002)
    print(json.dumps(counts), flush=True)


class Swapper:
    """Runs [`swap`] in a process of its own while a build goes on."""

    # What the builds made, and of which kinds files were swapped, in the rounds that wait by chance
    made, kinds = set(), set()

    def __init__(self, case, tree, other, names, adds, every, counts):
        self.plan, self.counts = case.dir / "swap.json", counts
        files = {str(tree / name): ((other / name).stat().st_mode & 0o777, str(other / name)) for name in names}
        self.plan.write_text(json.dumps({"beside": str(case.dir / "swap.new"), "files": files, "adds": adds, "every": every}))

    def __enter__(self):
        self.process = subprocess.Popen([sys.executable, __file__, "--swap", self.plan], stdout=subprocess.PIPE, text=True)
        assert self.process.stdout.readline() == "on\n"

    def __exit__(self, *_):
        self.process.terminate()
        said, _ = self.process.communicate(timeout=60)
        for place, count in json.loads(said).items():
            self.counts[kind_of(place)] = self.counts.get(kind_of(place), 0) + count


def records(case, store, units):
    """Each record that the store has of these units: the unit with all that it asked and was answered, and its outputs."""
    command = [case.options.incremental, "show", "--store", str(store), *sorted(units)]
    done = subprocess.run(command, capture_output=True, text=True, timeout=LIMIT, check=False)
    if not case.known("the records of a store can be read", done.returncode == 0, done.stderr[-400:]):
        return []
    rows = [json.loads(line) for line in done.stdout.splitlines()]
    # Without that, records with other imports look the same
    if not case.known("the program shows what a record saw of the imports", any("sees" in row for row in rows)):
        return []
    # A record that is not complete is never used
    rows = [row for row in rows if row["complete"] in ("yes", True, None) and row["ended"] == "done"]

    def is_by_chance(question, answer):
        """A file of its own that the compiler or a step here looked for, with a name by chance, and that is not there any more."""
        path = str(next(iter(question.values())))
        return answer is False and (path.startswith("/tmp/") or ".tmp." in path)

    def asked(row):
        every = [one for one in (*row["asked"], *(one[:2] for one in row.get("carried", []))) if not is_by_chance(*one)]
        return json.dumps([sorted(json.dumps(one, sort_keys=True) for one in every), row.get("sees")], sort_keys=True)

    return [(row["unit"], asked(row), json.dumps(row["outputs"], sort_keys=True), row["id"], row["at_ms"]) for row in rows]


def with_files(case):
    """What makes a build bring the files that stayed on the service."""
    return ("--files",) if case.options.service.get("LAKE_REMOTE_EXEC") else ()


def prepared(case):
    """For each version and edit what a build from nothing leaves, which nobody disturbs: its tree, the names of the
    files in it that builds share, its records and its units."""
    found = {}
    for version in (2, 3):
        for edit in ("", *EDITS):
            one = Checkout(case, f"clean-{version}-{edit or 'first'}", case.dir / f"store-{version}-{edit or 'first'}")
            one.put(sources(version, edit))
            done = one.build()
            case.known(f"version {version} with the edit {edit!r} is built from nothing", done.code == 0, done.text[-600:])
            units = {found[2] for found in UNIT.finditer(done.text)}
            rows, done = records(case, one.store, units), one.build(more=with_files(case))
            case.known(f"version {version} with the edit {edit!r} has all its files", done.code == 0, done.text[-600:])
            found[version, edit] = (one.tree, sorted(files_of(one.tree)), rows, units)
    return found


def built(case, project, more=()):
    """One build, all whose words go to `builds.txt` in the directory of the round."""
    done = project.build(more=more)
    with (case.dir / "builds.txt").open("a") as file:
        file.write(f"==== {' '.join(more) or 'build'}: {done.code}\n{done.text}\n")
    return done


def swapped(case, name, clean):
    project, spared = Checkout(case, "project", case.dir / "store"), {"module": ("module", "C file")}.get(name, (name,))
    # Its store has results of both versions, each of which a wrong name of what a run got can bring back
    for version, edit in ((3, "link"), (3, ""), (2, "")):
        project.put(sources(version, edit))
        done = built(case, project)
        if not case.known(f"version {version} is built before the second process starts", done.code == 0, done.text[-600:]):
            return
    counts, failed, made, every = {}, [], set(), int(name.split("-")[0]) / 1000 if "-" in name else 0
    for edit in EDITS:
        project.put(sources(2, edit))
        tree, names, *_ = clean[3, edit]
        names = [one for one in names if kind_of(one) not in spared]
        for more in ((), with_files(case)):
            began = time.time_ns() // 1_000_000
            with Swapper(case, project.tree, tree, names, name == "added" or every > 0, every, counts):
                done = built(case, project, more)
            made |= {found[2] for found in UNIT.finditer(done.text) if found[1] == "ran"}
            failed += [(unit, began, time.time_ns() // 1_000_000) for unit in done.failed]
            case.say(f"{edit}{' with --files' if more else ''}: {done}")
            for line in done.said(3):
                case.say(f"   it says: {line[:300]}")
            case.check(f"the build of {edit!r}{' with --files' if more else ''} ends well, or names what failed", done.code == 0 or done.failed or "leanplug:" in done.text, done.text[-600:])
    swappable = {kind_of(one) for _, names, *_ in clean.values() for one in names} - set(spared)
    if every:
        Swapper.made |= made
        Swapper.kinds |= {kind for kind in counts if counts[kind]}
    else:
        case.known("the second process put files of each kind over those of the builds", all(counts.get(kind) for kind in swappable), counts)
    case.say(f"files put over those of the builds: {counts}")
    case.say(f"failed in the disturbed builds: {short({unit for unit, *_ in failed}, 12)}; made in them: {short(made, 12)}")

    case.ends_well("the next build, which nobody disturbs", built(case, project))
    case.same(project, "after it")
    native_files(case, project, 2)
    for edit in EDITS:
        for version in (3, 2):
            project.put(sources(version, edit))
            case.ends_well(f"the build of version {version} with {edit!r}", built(case, project))
            case.same(project, "then")
            native_files(case, project, version, control=version == 2)

    # Each record of this store against those of the builds that nobody disturbed
    theirs, units = {}, set().union(*(names for *_, names in clean.values()))
    for _, _, rows, _ in clean.values():
        for unit, asked, outputs, *_ in rows:
            theirs.setdefault((unit, asked), set()).add(outputs)
    ours = records(case, project.store, units)
    both = [(unit, outputs, theirs[unit, asked], id_) for unit, asked, outputs, id_, _ in ours if (unit, asked) in theirs]
    of_failed = [(unit, asked, outputs, id_) for unit, asked, outputs, id_, at in ours if any(unit == one and began <= at <= ended for one, began, ended in failed)]
    wrong = [f"{unit} (record {id_})" for unit, asked, outputs, id_ in of_failed if outputs not in theirs.get((unit, asked), ())]
    case.check("what a build kept of a unit that failed in it is what one from nothing has", not wrong, short(wrong))
    other = [f"{unit}: {outputs} and not {' or '.join(sorted(clean_ones))} (record {id_})" for unit, outputs, clean_ones, id_ in both if outputs not in clean_ones]
    compared = sorted({unit for unit, *_ in both})
    case.say(f"{len(ours)} records, {len(of_failed)} of them of a unit that failed later in the same build; {len(both)} have the questions and answers of one from nothing; units: {short(compared, 12)}")
    case.known("a record of each unit can be compared", set(compared) == units, short(sorted(units - set(compared)), 12))
    case.check("no record names other outputs than one from nothing with the same questions and answers", not other, short(other, 4))


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program", required=True)
    parser.add_argument("--incremental", required=True)
    parser.add_argument("--with", action="append", default=[], dest="more", metavar="NAME=VALUE")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=4)
    parser.add_argument("rounds", nargs="*", default=list(ROUNDS))
    options = parser.parse_args()
    if unknown := [name for name in options.rounds if name not in ROUNDS]:
        parser.error(f"no such round: {', '.join(unknown)}")
    options.work, options.toolchain, options.holds = options.work.resolve(), options.toolchain.resolve(), options.program
    options.service = dict(pair.split("=", 1) for pair in options.more)
    options.lazy = options.service.get("LAKE_REMOTE_EXEC_LAZY") == "1"
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    nothing, printing = Nothing(options), threading.Lock()

    def ran(name, do):
        case, began = Case(options, name, nothing), time.monotonic()
        try:
            found = do(case)
        except Exception as error:  # noqa: BLE001 -- a round that broke says so, and the others go on
            case.known("the round ran to its end", False, repr(error))
            found = None
        with printing:
            print(f"== {name} ({time.monotonic() - began:.0f} s)")
            print("\n".join(case.lines), flush=True)
        return case, found

    first, clean = ran("clean", prepared)
    cases = [first]
    if not first.unknown:
        with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
            jobs = [pool.submit(ran, name, lambda case, name=name: swapped(case, name, clean)) for name in options.rounds]
            cases += [job.result()[0] for job in jobs]
    print("== summary")
    for case in cases:
        if case.fails or case.unknown:
            print(f"{'FAIL' if case.fails else 'UNKNOWN'} {case.name}: {'; '.join(case.fails + case.unknown)}")
    failed, unknown = sum(bool(case.fails) for case in cases), sum(bool(case.unknown) and not case.fails for case in cases)
    if any("-" in name for name in options.rounds):
        less = {"Dep.U", "Dep.U:c.o", "Dep:shared"} - Swapper.made | {"C file", "module", "object", "library"} - Swapper.kinds
        if less:
            unknown += 1
            print(f"UNKNOWN the rounds that wait by chance: none of them made or swapped {short(less, 12)}")
    print(f"{len(cases)} cases, {failed} failed, {unknown} unknown")
    return 1 if failed else 2 if unknown else 0


if __name__ == "__main__":
    if sys.argv[1:2] == ["--swap"]:
        swap(sys.argv[2])
    else:
        sys.exit(main())
