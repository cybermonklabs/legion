#!/usr/bin/env python3
"""Results between two checkouts at different paths: what `lake build` and the plug-in take in the second place from the first,
and whether what they take is right there.

    other_place.py --work DIR --toolchain DIR [--program LEANPLUG] [--jobs N] [--lanes N] [WAY...]

The project has a module for each thing that a compile can learn of where it runs, which puts what it learned into its `.olean`:
`IO.currentDir`, `IO.appPath`, the files that `/proc/self/maps` names, and `PWD` of the environment. In the project `native` its
library is compiled to native code with `-g` too, so that the C compiler puts the place of each object into it: the object of
`Where.Base`, whose C code is the same in each place, is looked into. Each project is built in one place, and then in the other,
in one of these ways:

    lake-copy        the project, with its `.lake`, is copied to the other place; one cache of Lake for both
    lake-move        the project, with its `.lake`, is moved there
    lake-cache       a checkout of its own in the other place, with the cache of Lake of the first: what Lake does by default
    lake-artifacts   the same with Lake's artifact cache (LAKE_ARTIFACT_CACHE=true)
    lake-restore     the same, and each artifact is restored (LAKE_RESTORE_ARTIFACTS=true too)
    lake-shared      both checkouts have one build directory: `.lake/build` of each is a link to it
    ours-store       a checkout of its own in the other place, with the store of the first
    ours-copy        the project, with its `.lake`, is copied there; one store for both
    ours-move        the project and its store are moved there
    planted          the control of the judge: the project is copied as in lake-copy, and nothing builds it there, so that each
                     output that tells the places apart is wrong there

For each: what was compiled in the second place, and for each output whether it holds the first place, the second, or neither,
against a build from nothing in each place, laid out the same way. Those are the controls: an output that can tell the places
apart holds the place where it was built from nothing, and not the other one. An output that Lake leaves in its artifact cache
alone is the one that the first place made. Lake is only shown. Ends with 1 where an output of the plug-in is wrong in the second
place, 2 where something could not be told or the planted keep is not found, and 0 where all is well.
"""

import argparse
import concurrent.futures
import pathlib
import shutil
import subprocess
import sys

from run_edits import settings, within
from run_native import BUILT, UNIT

LIMIT = 900
LAKEFILES = {
    "lean": 'name = "where"\ndefaultTargets = ["Where"]\n\n[[lean_lib]]\nname = "Where"\n',
    "native": 'name = "where"\ndefaultTargets = ["Where"]\n\n[[lean_lib]]\nname = "Where"\nprecompileModules = true\nmoreLeancArgs = ["-g"]\n',
}
SOURCES = {
    "Where.lean": "import Where.Cwd\nimport Where.App\nimport Where.Maps\nimport Where.Pwd\n",
    "Where/Base.lean": """import Lean

open Lean Elab Term

elab "cwd%" : term => return mkStrLit ("cwd=" ++ (← IO.currentDir).toString)

elab "app%" : term => return mkStrLit ("app=" ++ (← IO.appPath).toString)

/-- The files that the process has mapped, each once, in order. -/
elab "maps%" : term => do
  let text ← IO.FS.readFile "/proc/self/maps"
  let files := text.splitOn "\\n" |>.filterMap fun line =>
    ((line.splitOn " ").filter (· ≠ "")).drop 5 |>.head? |>.filter (·.startsWith "/")
  return mkStrLit ("maps=" ++ ",".intercalate (files.toArray.qsort (· < ·)).toList.eraseDups)

elab "pwd%" : term => return mkStrLit ("pwd=" ++ ((← IO.getEnv "PWD").getD "(not set)"))
""",
    "Where/Cwd.lean": "import Where.Base\n\ndef Where.cwd : String := cwd%\n",
    "Where/App.lean": "import Where.Base\n\ndef Where.app : String := app%\n",
    "Where/Maps.lean": "import Where.Base\n\ndef Where.maps : String := maps%\n",
    "Where/Pwd.lean": "import Where.Base\n\ndef Where.pwd : String := pwd%\n",
}
# The outputs that are looked into, by what each tells, and the text before the value in an `.olean`
OUTPUTS = {
    "IO.currentDir": ("lib/lean/Where/Cwd.olean", b"cwd="),
    "IO.appPath": ("lib/lean/Where/App.olean", b"app="),
    "/proc/self/maps": ("lib/lean/Where/Maps.olean", b"maps="),
    "PWD": ("lib/lean/Where/Pwd.olean", b"pwd="),
    "-g object": ("ir/Where/Base.c.o.export", None),
    "-g library": ("lib/lean/where_Where_Base.so", None),
}
WAYS = ("lake-copy", "lake-move", "lake-cache", "lake-artifacts", "lake-restore", "lake-shared", "ours-store", "ours-copy", "ours-move", "planted")


def value(content, marker):
    """The text of an `.olean` after `marker`, to the end of the string."""
    at = content.find(marker)
    return None if at < 0 else content[at + len(marker) : content.find(b"\0", at)].decode(errors="replace")


class Way:
    def __init__(self, options, project, name):
        self.project, self.name, self.options = project, name, options
        self.dir = options.work / f"{project}-{name}"
        self.one, self.two = self.dir / "one/where", self.dir / "two/where"
        self.is_lake = not name.startswith("ours")
        self.outputs = {what: out for what, out in OUTPUTS.items() if project == "native" or out[1]}
        self.lines, self.wrong, self.telling = [], 0, 0

    def holds(self, tree):
        """Which place each output holds: `1`, `2`, `both`, `neither`, or `no file`; and the values in the `.olean` files."""
        found, values = {}, {}
        for what, (path, marker) in self.outputs.items():
            file = tree / ".lake/build" / path
            if not file.exists():
                found[what] = "no file"
                continue
            content = file.read_bytes()
            at = [str(k) for k, place in ((1, self.one), (2, self.two)) if str(place).encode() in content]
            found[what] = {0: "neither", 1: at[0] if at else "neither", 2: "both"}[len(at)]
            if marker:
                values[what] = value(content, marker)
        return found, values

    def env(self, tree, home):
        more = {"LAKE_ARTIFACT_CACHE": "true"} if self.name in ("lake-artifacts", "lake-restore") else {}
        more |= {"LAKE_RESTORE_ARTIFACTS": "true"} if self.name == "lake-restore" else {}
        toolchain = self.options.toolchain
        return settings(
            "LAKESIDE",
            HOME=str(home),
            PATH=f"{toolchain}/bin:/usr/local/bin:/usr/bin:/bin",
            LEAN_SYSROOT=str(toolchain),
            PWD=str(tree),
            XDG_CACHE_HOME=str(home / "cache"),
            LAKE_CACHE_DIR=str(home / "cache/lake"),
            **more,
        )

    def build(self, tree, store, home):
        if self.is_lake:
            command = ["lake", "build", "-v"]
        else:
            command = [self.options.program, "run", "--store", str(store), "--root", str(tree), "--jobs", str(self.options.jobs)]
        done = within(command, LIMIT, cwd=tree, env=self.env(tree, home), stderr=subprocess.STDOUT)
        text = done.stdout or ""
        if self.is_lake:
            ran = sorted({found[1] for found in BUILT.finditer(text)})
        else:
            ends = [unit for unit in map(UNIT.match, text.splitlines()) if unit and unit[1] != "kept"]
            ran = sorted(f"{unit[2]}{' (restored)' if unit[1] == 'restored' else ''}" for unit in ends)
        return done.returncode, ran, text

    def write(self, tree, shared=None):
        for path, text in (SOURCES | {"lakefile.toml": LAKEFILES[self.project]}).items():
            (tree / path).parent.mkdir(parents=True, exist_ok=True)
            (tree / path).write_text(text)
        if shared:
            shared.mkdir(parents=True, exist_ok=True)
            (tree / ".lake").mkdir(exist_ok=True)
            (tree / ".lake/build").symlink_to(shared)

    def from_nothing(self, tree):
        """What a build from nothing in that place leaves, laid out as the way does it, with a cache and a store of its own."""
        home = self.dir / "nothing"
        self.write(tree, home / "shared-build" if self.name == "lake-shared" else None)
        try:
            code, _, text = self.build(tree, home / "store", home)
            return code, *self.holds(tree), text
        finally:
            shutil.rmtree(tree, ignore_errors=True)
            shutil.rmtree(home, ignore_errors=True)

    def run(self):
        shutil.rmtree(self.dir, ignore_errors=True)
        self.one.parent.mkdir(parents=True)
        self.two.parent.mkdir(parents=True)
        controls = {}
        for k, place in ((1, self.one), (2, self.two)):
            code, found, values, text = self.from_nothing(place)
            if code != 0:
                return self.lines.append(f"UNKNOWN {self.project} {self.name}: a build from nothing in place {k} ended with {code}: {text[-800:]}")
            controls[k] = found, values
        home, store_one, store_two = self.dir / "home", self.dir / "one/store", self.dir / "two/store"
        shared = self.dir / "shared-build" if self.name == "lake-shared" else None
        self.write(self.one, shared)
        code, _, text = self.build(self.one, store_one, home)
        if code != 0:
            return self.lines.append(f"UNKNOWN {self.project} {self.name}: the build in place 1 ended with {code}: {text[-800:]}")
        first, _ = self.holds(self.one)
        store = store_one
        if self.name in ("lake-copy", "ours-copy", "planted"):
            subprocess.run(["cp", "-a", self.one, self.two], check=True)
        elif self.name == "lake-move":
            self.one.rename(self.two)
        elif self.name == "ours-move":
            (self.dir / "one").rename(self.dir / "two")
            store = store_two
        else:
            self.write(self.two, shared)
        code, ran, text = (0, [], "") if self.name == "planted" else self.build(self.two, store, home)
        second, _ = self.holds(self.two)
        taken = [unit for unit in ran if unit.startswith(("Where", "where"))]
        self.lines.append(f"== {self.project} {self.name}: the second build ended with {code}; compiled or restored there: {', '.join(taken) or 'nothing'}")
        for what in self.outputs:
            holds = second[what]
            if holds == "no file" and code == 0:
                # Lake's artifact cache keeps it, as the first place made it, and gives importers that file
                holds = f"{first[what]} (the cache's)"
            right = "right" if holds.split()[0] == controls[2][0][what] else "WRONG"
            self.wrong += right == "WRONG"
            self.telling += controls[1][0][what] != controls[2][0][what]
            self.lines.append(
                f"   {what:16} place 2 holds {holds:20} {right:5}  (built in place 1: {first[what]}; from nothing: place 1 {controls[1][0][what]}, place 2 {controls[2][0][what]})"
            )
        shown = {what: (text[:90] + "…" if text and len(text) > 90 else text) for what, text in controls[2][1].items()}
        self.lines.append(f"   from nothing in place 2: {shown}")
        if code != 0:
            self.lines.append(f"   it said: {text[-800:]}")
        return None


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=9)
    parser.add_argument("--projects", nargs="+", default=list(LAKEFILES))
    parser.add_argument("ways", nargs="*", default=list(WAYS))
    options = parser.parse_args()
    options.work, options.toolchain = options.work.resolve(), options.toolchain.resolve()
    if any(way not in WAYS for way in options.ways) or any(project not in LAKEFILES for project in options.projects):
        parser.error(f"the ways are {', '.join(WAYS)}, the projects {', '.join(LAKEFILES)}")
    if not options.program and any(way.startswith("ours") for way in options.ways):
        parser.error("the ways of the plug-in need --program")
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    ways = [Way(options, project, name) for project in options.projects for name in options.ways]
    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        done = {pool.submit(way.run): way for way in ways}
        for future in concurrent.futures.as_completed(done):
            way = done[future]
            if future.exception():
                way.lines.append(f"UNKNOWN {way.project} {way.name}: {future.exception()!r}")
            print("\n".join(way.lines), flush=True)
    unknown = sum(line.startswith("UNKNOWN") for way in ways for line in way.lines)
    for way in ways:
        if way.name == "planted" and not any(line.startswith("UNKNOWN") for line in way.lines):
            found = way.wrong == way.telling > 0
            print(f"{'ok  ' if found else 'FAIL'} the control of {way.project}: {way.wrong} outputs are found wrong, of {way.telling} that tell the places apart")
            unknown += not found
    failed = [f"{way.project} {way.name}" for way in ways if not way.is_lake and way.wrong]
    print(f"{len(ways)} ways, {unknown} unknown; wrong outputs of the plug-in: {', '.join(failed) or 'none'}")
    return 1 if failed else 2 if unknown else 0


if __name__ == "__main__":
    sys.exit(main())
