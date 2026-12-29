#!/usr/bin/env python3
"""Builds the project in `native/`, whose library Lake compiles to native code, with `leanplug run` and with `lake build` at
one path, from nothing and after each of a few changes, and holds every file of the one build against that of the other.

    run_native.py --work DIR --toolchain DIR --bin DIR (--control PROGRAM | --build-control DIR) [--jobs N]

`--bin` holds `leanplug`, `lakeside`, and `commit`, the commit that they were built from. `lake` and both programs have to find
the C compiler and the linker that Lake uses, as `lake build` of the project does. The cases:

1. from nothing: every file is the same;
2. nothing changed: `leanplug` keeps every unit, native steps included, and neither runs nor restores one;
3. an edit of `sumTo` in `Fast.A`, which the compiles of importers run as native code: every file is the same, and the units
   that ran stand beside the jobs that Lake built;
4. a comment in `Fast.A`: its C file stays the same, so no native step runs, and no module compiles that Lake keeps;
5. an edit of `Use`, which loads the library and is not in it: only `Use` compiles;
6. native files taken out of the build directory: each is put back from the store, no unit runs, and all others are kept;
7. a flag of the C compiler for the library (`moreLeancArgs`), which changes what its code computes for `Use` and no Lean
   code: every file is the same, and the units that ran stand beside the jobs that Lake built;
8. the control: a `leanplug` whose module compiles do not say that they load the library. It makes each change of the cases
   in a tree of its own, and has to keep something wrongly after 3 or 7. After 3 it can not: Lean's own record of `Use` holds
   the `semantic` digest of the code that the compile ran, and that digest takes in each function that the code calls, in
   any module, so a change of the Lean code of the library reaches `Use` without the native code. `--build-control` makes
   it in DIR from the sources of the commit in `--bin`, without the line that says it; `--control` names one that is made.

In cases 3, 4, 5 and 7 nothing takes a file away, so no unit may be restored there. The modules of `Fast/Deep/` and of
`Fast/Deep/More/`, some with the `module` header, make native steps that write into a directory and the one above it while
others run there.

The script empties the work directory first. All builds are at its `tree`: the tree of each program waits beside it while
another one builds. The files compared are those of the build directory with an ending in `COMPARED`, and the messages of
each module. A case that compares no file or no message is unknown, and fails. The logs are in `logs` there. Exit status 0:
every case holds, and the control fails.
"""

import argparse
import collections
import hashlib
import os
import pathlib
import re
import shutil
import subprocess
import sys
import time

import run_edits

HERE = pathlib.Path(__file__).resolve().parent
PROJECT = HERE / "native"
COMPARED = ("olean", "olean.server", "olean.private", "ilean", "ir", "ir.sig", "c", "qcontrib", "setup.json", "c.o.export", "so")
# a line of `leanplug` about a unit: what became of it, and its name, which may hold a colon
UNIT = re.compile(r"(kept|restored|ran|failed|no run)\s+(\S+?)(?::\s| \(|:$)")
# a job that Lake ran, in `lake build -v`
BUILT = re.compile(r"\] Built (\S+)")
# the changes, each in one file, as the text that is there and the text that takes its place
SUM = ("Fast/A.lean", "    s := s + i % 7\n", "    s := s + i % 5\n")
COMMENT = ("Fast/A.lean", "namespace Fast\n", "namespace Fast\n\n-- A comment that moves all below it by two lines.\n")
USE = ("Use.lean", "def name : String := Fast.fastName 3\n", "def name : String := Fast.fastName 5\n")
# under it the C compiler takes `w == w` to be true, so `nan_seen%` of `Fast.B` gives 0 instead of 1
FLAG = ("lakefile.toml", "precompileModules = true\n", 'precompileModules = true\nmoreLeancArgs = ["-ffinite-math-only"]\n')
# the native files that case 6 takes away, in the build directory, by the unit that makes each
TAKEN = {"Fast.A:c.o": "ir/Fast/A.c.o.export", "Fast.B:dynlib": "lib/lean/native_Fast_B.so", "Fast:shared": "lib/libnative_Fast.so"}
# the line of `plug.rs` that the control leaves out: a module compile asks for the native code that it loads
CONTROL_LINE = '        ran.asked.extend(loads.map(|load| Asked::Alone(Question::Output(load.step.clone(), "so".to_owned()))));\n'


def kind(name):
    return max((end for end in COMPARED if name.endswith(f".{end}")), key=len, default=None)


def build_files(tree):
    root = tree / ".lake/build"
    return {str(path.relative_to(root)): path for path in root.rglob("*") if path.is_file() and kind(path.name)}


def compare(lake_tree, our_tree):
    """How many files and messages of each kind were compared, and what differs."""
    theirs, ours = build_files(lake_tree), build_files(our_tree)
    counts = collections.Counter(kind(name) for name in theirs)
    wrong = [f"{name} is not in ours" for name in sorted(theirs.keys() - ours.keys())]
    wrong += [f"{name} differs" for name in sorted(theirs.keys() & ours.keys()) if theirs[name].read_bytes() != ours[name].read_bytes()]
    wrong += [f"{name} is only in ours" for name in sorted(ours.keys() - theirs.keys())]
    their_log, our_log = run_edits.messages(lake_tree), run_edits.messages(our_tree)
    counts["messages"] = sum(len(log) for log in their_log.values())
    wrong += [f"the messages of {name} differ" for name in sorted(their_log.keys() | our_log.keys()) if their_log.get(name) != our_log.get(name)]
    return counts, wrong


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.exists() else None


def loaders(tree):
    """The modules whose compiles load native code, as Lake's setups say."""
    found = set()
    for setup in (tree / ".lake/build/ir").rglob("*.setup.json"):
        text = setup.read_text()
        if re.search(r'"(plugins|dynlibs)":\s*\[\s*\{|"dynlibs":\s*\[\s*"', text):
            found.add(re.search(r'"name":\s*"([^"]+)"', text)[1])
    return found


def ran(ends):
    return sorted(unit for unit, end in ends.items() if end in ("ran", "failed", "no run"))


def native(units):
    return [unit for unit in units if ":" in unit]


def restored(ends):
    """The units whose outputs were put back from the store: right only where something took one away."""
    return sorted(unit for unit, end in ends.items() if end == "restored")


def not_kept(ends, said):
    """Each unit of which `leanplug` said anything but `kept`, with its line."""
    others = sorted(unit for unit, end in ends.items() if end != "kept")
    for unit in others:
        print(f"     {said.get(unit, unit)[:300]}")
    return others


class Builds:
    def __init__(self, options, control):
        self.work = pathlib.Path(options.work).resolve()
        self.tree, self.logs = self.work / "tree", self.work / "logs"
        self.bin, self.jobs, self.control = pathlib.Path(options.bin).resolve(), str(options.jobs), control
        # the last line of `leanplug` about each unit
        self.said = {}
        toolchain = pathlib.Path(options.toolchain).resolve()
        self.env = os.environ | {
            "PATH": f"{toolchain}/bin:{os.environ.get('PATH', '/usr/bin:/bin')}",
            "XDG_CACHE_HOME": str(self.work / "cache"),
            "LAKE_ARTIFACT_CACHE": "false",
            "LAKESIDE": str(self.bin / "lakeside"),
        }

    def start(self):
        shutil.rmtree(self.work, ignore_errors=True)
        self.logs.mkdir(parents=True)
        for who in ("lake", "ours", "control"):
            shutil.copytree(PROJECT, self.work / who, symlinks=True, ignore=shutil.ignore_patterns(".lake"))

    def at(self, who, act):
        """Does `act` with the tree of `who` at the one path where all build."""
        (self.work / who).rename(self.tree)
        try:
            return act(self.tree)
        finally:
            self.tree.rename(self.work / who)

    def run(self, command, log, tree):
        began = time.monotonic()
        with log.open("w") as out:
            done = subprocess.run(command, cwd=tree, env=self.env, stdout=out, stderr=subprocess.STDOUT, check=False)
        took = time.monotonic() - began
        if done.returncode != 0:
            sys.exit(f"{command[0]} ended with {done.returncode}: see {log}")
        return log.read_text(), took

    def lake(self, case):
        """The jobs that Lake built, and how long it took."""

        def act(tree):
            text, took = self.run(["lake", "build", "-v"], self.logs / f"{case}-lake.log", tree)
            return sorted({found[1] for found in BUILT.finditer(text)}), took

        return self.at("lake", act)

    def leanplug(self, case, who="ours"):
        """What became of each unit, as `leanplug` says, and how long it took."""
        program = self.control if who == "control" else self.bin / "leanplug"

        def act(tree):
            store = self.work / f"{who}-store"
            command = [str(program), "run", "--store", str(store), "--root", str(tree), "--jobs", self.jobs]
            text, took = self.run(command, self.logs / f"{case}-{who}.log", tree)
            self.said = {found[2]: found.string for found in map(UNIT.match, text.splitlines()) if found}
            return {found[2]: found[1] for found in map(UNIT.match, text.splitlines()) if found}, took

        return self.at(who, act)

    def edit(self, change, *whose):
        name, old, new = change
        for who in whose:
            path = self.work / who / name
            text = path.read_text()
            assert text.count(old) == 1, f"{path} does not hold {old!r} once"
            path.write_text(text.replace(old, new))

    def keep(self, who, name):
        """A copy of the tree of `who` as it is now, to compare with later."""
        shutil.copytree(self.work / who, self.work / name, symlinks=True)
        return self.work / name


class Cases:
    def __init__(self):
        self.verdicts = {}

    def files(self, case, lake_tree, our_tree):
        """The comparison of the files: none wrong, or unknown where nothing was compared."""
        counts, wrong = compare(lake_tree, our_tree)
        files = sum(count for name, count in counts.items() if name != "messages")
        print(f"   compared {files} files and {counts['messages']} messages {dict(sorted(counts.items()))}, {len(wrong)} wrong")
        for one in wrong:
            print(f"     {one}")
        if files == 0 or counts["messages"] == 0:
            print(f"   UNKNOWN: no file or no message was compared in case {case}")
            return None
        return not wrong

    def say(self, case, title, holds):
        verdict = "unknown" if holds is None else "holds" if holds else "FAILS"
        self.verdicts[case] = verdict
        print(f"{case}. {title}: {verdict}", flush=True)


def lists(ends, built):
    units = ran(ends)
    print(f"   leanplug ran {len(units)}: {', '.join(units) or 'nothing'}")
    print(f"   Lake built {len(built)}: {', '.join(built) or 'nothing'}")
    only_ours, only_lake = sorted(set(units) - set(built)), sorted(set(built) - set(units))
    print(f"   only leanplug: {', '.join(only_ours) or 'none'}; only Lake: {', '.join(only_lake) or 'none'}")
    return units


def make_control(repo, rev, out):
    """Builds `leanplug` from the sources of `rev`, without the line that says what native code a module compile loads."""
    src = out / "src"
    shutil.rmtree(src, ignore_errors=True)
    src.mkdir(parents=True)
    top = subprocess.run(["git", "-C", str(repo), "rev-parse", "--show-toplevel"], capture_output=True, text=True, check=True)
    archive = subprocess.run(["git", "-C", top.stdout.strip(), "archive", rev, "tools/incremental"], capture_output=True, check=True)
    subprocess.run(["tar", "-x", "-C", str(src)], input=archive.stdout, check=True)
    plug = src / "tools/incremental/lean/src/plug.rs"
    text = plug.read_text()
    if text.count(CONTROL_LINE) != 1:
        sys.exit(f"the line that the control leaves out is not in {rev}:tools/incremental/lean/src/plug.rs once")
    plug.write_text(text.replace(CONTROL_LINE, ""))
    target = out / "target"
    env = os.environ | {"CARGO_TARGET_DIR": str(target)}
    command = ["cargo", "build", "-j2", "--release", "--bin", "leanplug"]
    subprocess.run(command, cwd=src / "tools/incremental/lean", env=env, check=True)
    return target / "release/leanplug"


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("work", "toolchain", "bin"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--control", help="a leanplug that has to keep something wrongly in case 3 or 7")
    parser.add_argument("--build-control", metavar="DIR", help="builds the control in this directory")
    parser.add_argument("--jobs", type=int, default=4)
    options = parser.parse_args()
    if bool(options.control) == bool(options.build_control):
        sys.exit("name a control with --control, or ask for one with --build-control")
    if options.build_control:
        rev = (pathlib.Path(options.bin) / "commit").read_text().strip()
        control = make_control(HERE, rev, pathlib.Path(options.build_control).resolve())
    else:
        control = pathlib.Path(options.control).resolve()
    builds, cases = Builds(options, control), Cases()
    builds.start()

    built, lake_took = builds.lake(1)
    lake_1 = builds.keep("lake", "lake-1")
    ends, took = builds.leanplug(1)
    print(f"   Lake took {lake_took:.0f} s, leanplug {took:.0f} s")
    lists(ends, built)
    cases.say(1, "from nothing, every file is the same", cases.files(1, builds.work / "lake", builds.work / "ours"))

    built, _ = builds.lake(2)
    ends, _ = builds.leanplug(2)
    lists(ends, built)
    others = not_kept(ends, builds.said)
    print(f"   leanplug said something of {len(ends)} units, and of {len(others)} not that it kept them")
    files = cases.files(2, builds.work / "lake", builds.work / "ours")
    cases.say(2, "nothing changed, leanplug keeps every unit", None if not ends else files and not others)

    builds.edit(SUM, "lake", "ours")
    built, lake_took = builds.lake(3)
    lake_3 = builds.keep("lake", "lake-3")
    ends, took = builds.leanplug(3)
    print(f"   Lake took {lake_took:.0f} s, leanplug {took:.0f} s")
    units = lists(ends, built)
    for module in ("Use", "Top"):
        print(f"   {builds.said.get(module, f'nothing about {module}')[:200]}")
    back = restored(ends)
    print(f"   restored, though nothing was taken away: {', '.join(back) or 'none'}")
    files = cases.files(3, builds.work / "lake", builds.work / "ours")
    cases.say(3, "an edit of sumTo in Fast.A, every file is the same", None if not units else files and not back)

    c_file = pathlib.Path(".lake/build/ir/Fast/A.c")
    before = {who: digest(builds.work / who / c_file) for who in ("lake", "ours")}
    builds.edit(COMMENT, "lake", "ours")
    built, _ = builds.lake(4)
    ends, _ = builds.leanplug(4)
    units = lists(ends, built)
    after = {who: digest(builds.work / who / c_file) for who in ("lake", "ours")}
    same_c = all(before[who] is not None and before[who] == after[who] for who in before)
    loading = sorted(loaders(builds.work / "lake") & set(units))
    beyond = sorted(set(units) - set(built))
    print(f"   the C file of Fast.A is the same in both trees: {same_c}")
    print(f"   native steps that ran: {', '.join(native(units)) or 'none'}")
    print(f"   modules that load native code and compiled: {', '.join(loading) or 'none'}; of these Lake kept: {', '.join(sorted(set(loading) - set(built))) or 'none'}")
    files = cases.files(4, builds.work / "lake", builds.work / "ours")
    seen = "Fast.A" in units
    if not seen:
        print("   UNKNOWN: Fast.A did not compile, so the comment was not seen")
    back = restored(ends)
    print(f"   restored, though nothing was taken away: {', '.join(back) or 'none'}")
    holds = files and same_c and not native(units) and not beyond and not back
    cases.say(4, "a comment in Fast.A, no native step runs, and nothing compiles that Lake keeps", holds if seen else None)

    builds.edit(USE, "lake", "ours")
    built, _ = builds.lake(5)
    ends, _ = builds.leanplug(5)
    units = lists(ends, built)
    back = restored(ends)
    print(f"   restored, though nothing was taken away: {', '.join(back) or 'none'}")
    files = cases.files(5, builds.work / "lake", builds.work / "ours")
    cases.say(5, "an edit of Use, only Use compiles", files and units == ["Use"] and not back)

    build = builds.work / "ours/.lake/build"
    taken = {unit: build / name for unit, name in TAKEN.items()}
    there = all(path.exists() for path in taken.values())
    for path in taken.values():
        path.unlink(missing_ok=True)
    ends, _ = builds.leanplug(6)
    units, back = ran(ends), restored(ends)
    print(f"   took away {len(taken)} files; leanplug restored {', '.join(back) or 'none'} and ran {', '.join(units) or 'nothing'}")
    others = [unit for unit in not_kept(ends, builds.said) if unit not in taken]
    files = cases.files(6, builds.work / "lake", builds.work / "ours")
    holds = files and not units and back == sorted(taken) and not others and all(path.exists() for path in taken.values())
    cases.say(6, "native files taken away are put back from the store, not made again", holds if there else None)

    use_olean = pathlib.Path(".lake/build/lib/lean/Use.olean")
    before = digest(builds.work / "lake" / use_olean)
    builds.edit(FLAG, "lake", "ours")
    built, _ = builds.lake(7)
    ends, _ = builds.leanplug(7)
    units = lists(ends, built)
    for module in ("Use", "Top"):
        print(f"   {builds.said.get(module, f'nothing about {module}')[:200]}")
    changed = before != digest(builds.work / "lake" / use_olean)
    print(f"   the flag changed what Use computes, in Lake's build: {changed}")
    back = restored(ends)
    print(f"   restored, though nothing was taken away: {', '.join(back) or 'none'}")
    files = cases.files(7, builds.work / "lake", builds.work / "ours")
    if not native(units):
        print("   UNKNOWN: no native step ran, so the flag was not seen")
    cases.say(7, "a flag of the C compiler for the library, every file is the same", files and not back if native(units) else None)

    print(f"   the control: {control}")
    builds.leanplug("8-nothing", "control")
    from_nothing = cases.files("8, from nothing", lake_1, builds.work / "control")
    caught = []
    for step, change, reference in (("3", SUM, lake_3), ("4", COMMENT, None), ("5", USE, None), ("7", FLAG, builds.work / "lake")):
        builds.edit(change, "control")
        ends, _ = builds.leanplug(f"8-{step}", "control")
        if reference is None:
            continue
        print(f"   as in {step}, the control ran {', '.join(ran(ends)) or 'nothing'}")
        for module in ("Use", "Top"):
            print(f"   {builds.said.get(module, f'nothing about {module}')[:200]}")
        counts, wrong = compare(reference, builds.work / "control")
        print(f"   as in {step}: {len(wrong)} wrong of {sum(counts.values())} compared")
        for one in wrong:
            print(f"     {one}")
        if sum(counts.values()) and wrong:
            caught.append(step)
    print(f"   the control kept something wrongly as in: {', '.join(caught) or 'none'}")
    title = "the control, which does not say that its compiles load the library, keeps something wrongly"
    cases.say(8, title, bool(caught) if from_nothing else None)

    good = all(verdict == "holds" for verdict in cases.verdicts.values()) and len(cases.verdicts) == 8
    print(f"all: {cases.verdicts}")
    return 0 if good else 1


if __name__ == "__main__":
    sys.exit(main())
