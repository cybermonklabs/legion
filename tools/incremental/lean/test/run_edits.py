#!/usr/bin/env python3
"""Each edit of the garden, built three ways from the same built state: by the engine with this plug-in, by `lake build`
of the same Lean, and by `lake build` from nothing.

    run_edits.py --work DIR --toolchain DIR --engine PROGRAM --plugin PROGRAM [--wrap COMMAND] [EDIT...]

For each edit it says which modules each of the first two compiled, and whether what they end with is what the build from
nothing gives: every file that Lean writes for a module, and every message. A comparison of nothing counts as unknown.
What the builds from nothing gave stays in DIR/nothing.json, for `faulty_edits.py`. It fails if the engine's result is
another one for any edit.
"""

import argparse
import hashlib
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import time
import tomllib

import edits

HERE = pathlib.Path(__file__).resolve().parent
PARTS = (".olean", ".olean.server", ".olean.private", ".ilean", ".ir", ".ir.sig", ".c")
# a line of the engine about a unit: what became of it, its name, and why
UNIT = re.compile(r"(kept|restored|ran|failed|no run)\s+([\w.«»-]+)(.*)")
ERROR = re.compile(r"(?:\./)?(Garden\S*\.lean:\d+:\d+: .*)")
# a module that is not there, as the engine and Lake each say it
NO_MODULE = re.compile(r"there is no file ((?:Garden|Lean/)\S*)\.lean|no such file or directory \(error code: 2\)\s+file: \S*?((?:Garden|Lean/)\S*)\.lean")
MESSAGE = re.compile(r"\S*\.lean:\d+:\d+: ")
# where a program lies in memory, another place in each run: Lean prints it where it panics and goes on
ADDRESS = re.compile(r"\[0x[0-9a-f]+\]")


class Builds:
    def __init__(self, options, work=None, plugin=None):
        self.work = pathlib.Path(work or options.work).resolve()
        self.toolchain = pathlib.Path(options.toolchain).resolve()
        self.engine, self.plugin = options.engine, plugin or options.plugin
        self.cache = self.work / "engine-cache"
        self.wrap = options.wrap.split() if options.wrap else []
        self.jobs = str(options.jobs)
        keep = ("TMPDIR", "LANG", "USER")
        self.env = {k: os.environ[k] for k in keep if k in os.environ} | {
            "HOME": str(self.work),
            "PATH": f"{self.toolchain}/bin:/usr/local/bin:/usr/bin:/bin",
            "LEAN_SYSROOT": str(self.toolchain),
            "LAKE_ARTIFACT_CACHE": "false",
            # else the first compile of a module records nothing to decide by
            "LAKE_USAGE_FIRST_QUESTIONS": "1",
        }

    def run(self, command, cwd, env):
        began = time.monotonic()
        done = subprocess.run([*self.wrap, *command], cwd=cwd, env=self.env | env, capture_output=True, text=True, check=False)
        return done, time.monotonic() - began

    def with_engine(self, tree):
        """The units that ran, with why, and the whole output."""
        store = self.work / "engine-store"
        command = [self.engine, "run", "--store", str(store), "--root", str(tree), "--jobs", self.jobs, "--", *self.plugin.split(), str(self.cache)]
        done, took = self.run(command, tree, {"LEANPLUG_COUNTS": str(self.work / "counts.jsonl")})
        ran = {}
        for line in done.stdout.splitlines():
            found = UNIT.match(line)
            if found and found[1] not in ("kept", "restored", "no run"):
                ran[found[2]] = f"{found[1]}: {found[3]}"
        return ran, done, took

    def with_lake(self, tree, cache):
        log = self.work / "decisions.jsonl"
        log.unlink(missing_ok=True)
        done, took = self.run(["lake", "build", "-v"], tree, {"LAKE_CACHE_DIR": str(cache), "LAKE_USAGE_DECISIONS": str(log)})
        ran = {}
        for line in log.read_text().splitlines() if log.exists() else []:
            row = json.loads(line)
            if row["record"] == "decision" and row["verdict"] == "compile":
                why = row["rule"] if row["question"] is None else f"{row['question']}: {row['old']} → {row['new']}"
                ran[row["module"]] = why
        return ran, done, took


def places(tree):
    """Where a build puts the files that importers load, and the C files, as the lakefile says."""
    config = tomllib.loads((tree / "lakefile.toml").read_text())
    build = tree / config.get("buildDir", ".lake/build")
    return build / "lib/lean", build / config.get("irDir", "ir")


def files(tree):
    """Each file that Lean wrote for a module of the sources that are there now, by its path."""
    found = {}
    modules = {p.relative_to(tree).with_suffix("") for p in tree.rglob("*.lean") if ".lake" not in p.parts}
    for root in places(tree):
        for file in root.rglob("*") if root.exists() else []:
            name = str(file.relative_to(root))
            part = next((p for p in sorted(PARTS, key=len, reverse=True) if name.endswith(p)), None)
            if part and pathlib.Path(name[: -len(part)]) in modules:
                found[str(file.relative_to(tree))] = hashlib.sha256(file.read_bytes()).hexdigest()
    return found


def messages(tree):
    """The messages of each module, as Lake's trace or the plug-in's file holds them."""
    found = {}
    root = places(tree)[0]
    for source in tree.rglob("*.lean"):
        if ".lake" in source.parts:
            continue
        name = source.relative_to(tree).with_suffix("")
        ours, lakes = root / f"{name}.log.json", root / f"{name}.trace"
        if ours.exists():
            log = json.loads(ours.read_text())
        elif lakes.exists():
            log = json.loads(lakes.read_text())["log"]
        else:
            continue
        found[str(name)] = sorted([e["level"], ADDRESS.sub("[]", e["message"])] for e in log if MESSAGE.match(e["message"]) and e["level"] != "trace")
    return found


def built(tree):
    """All that a build left for the modules of a tree: the digest of each file, and the messages of each module."""
    return files(tree) | {f"messages of {name}": log for name, log in messages(tree).items()}


def compare(ours, theirs):
    """What differs from the build from nothing, or `unknown`."""
    if not theirs:
        return "unknown: nothing was built from nothing"
    return sorted(name for name in ours.keys() | theirs.keys() if ours.get(name) != theirs.get(name))


def has(done):
    """The modules of which the engine says that it has a result."""
    lines = (UNIT.match(line) for line in done.stdout.splitlines())
    return {found[2].replace("«", "").replace("»", "") for found in lines if found and found[1] in ("kept", "restored", "ran")}


def verdict(ours, our_errors, theirs, their_errors, our_modules=None):
    """What a build came to, beside the one from nothing. `errors` gives the errors, and `has` the modules that the engine says
    it has: they must be the ones that could be built from nothing. Where both fail in the same way, a module that failed has
    no outputs, and our tree keeps older ones, so there all that could be built from nothing must be the same."""
    if our_errors != their_errors:
        return {"errors": our_errors, "from nothing": their_errors}
    if their_errors == []:
        return "unknown: neither build says what failed"
    their_modules = {name.partition("lib/lean/")[2][: -len(".olean")].replace("/", ".") for name in theirs if name.endswith(".olean")}
    if our_modules is not None and our_modules != their_modules:
        return {"only the engine has": sorted(our_modules - their_modules), "only from nothing": sorted(their_modules - our_modules)}
    if their_errors is not None:
        ours = {name: one for name, one in ours.items() if name in theirs}
    return compare(ours, theirs) or ("equal" if their_errors is None else "fails the same")


# Lean asks about the header of a module as a whole, with its imports and the names of all that it declares. So a module that
# prints the imports of another compiles for a new name there too. Lake keeps it if only the code of the other is loaded.
NEEDLESS = {edit: {"Garden.Veil.Imports"} for edit in ("private-name", "private-seen", "private-other")}


def wrongly_kept(row):
    """The modules that Lake kept in this edit, and that fail from nothing or have other files or messages then. To compile one
    of them is right."""
    differs = row["lake_is"]
    if isinstance(differs, dict):
        differs = set(differs.get("from nothing") or []) - set(differs.get("errors") or [])
    elif isinstance(differs, str):
        differs = []
    paths = {name.removeprefix("messages of ").rpartition("lib/lean/")[2].partition(".")[0] for name in differs}
    return {path.replace("/", ".") for path in paths} & set(row["nothing"]) - row["lake"].keys()


INDEX = pathlib.Path("usage/v1/tci")


def errors(done):
    """None for a build that ended well, else the first line of each error, as Lake and the engine each say it, and each module
    that is not there. The engine has all errors of a module in one line, and also says why the module ran. It ends with 2
    where it stops, which no build is the same as."""
    if not done.returncode:
        return None
    if done.returncode == 2:
        return ["it stopped: " + done.stderr[-300:]]
    said = done.stdout + done.stderr
    lines = [line.partition("; it ran, because ")[0] for line in said.splitlines() if line.startswith(("error: ", "failed "))]
    each = [part for line in lines for part in re.split(r"; (?=(?:\./)?Garden\S*\.lean:\d)", line)]
    absent = {f"there is no {(found[1] or found[2]).replace('/', '.')}" for found in NO_MODULE.finditer(said)}
    return sorted({found[1].strip() for part in each if (found := ERROR.search(part))} | absent)


def replace_tree(source, target):
    """Makes `target` what `source` is, or removes it. Lake's index of the toolchain stays where it is: it holds nothing of
    the project, and a copy of it is so new that Lake would not trust it."""
    index, aside = target / INDEX, target.with_name(target.name + ".index")
    if index.exists():
        index.rename(aside)
    if target.exists():
        shutil.rmtree(target)
    if source is not None and source.exists():
        shutil.copytree(source, target, symlinks=True, ignore=shutil.ignore_patterns(INDEX.name))
    if aside.exists():
        index.parent.mkdir(parents=True, exist_ok=True)
        aside.rename(index)


def main():
    parser = argparse.ArgumentParser()
    for name in ("work", "toolchain", "engine", "plugin"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--wrap", default="")
    parser.add_argument("--jobs", type=int, default=6)
    parser.add_argument("edits", nargs="*")
    options = parser.parse_args()
    builds = Builds(options)
    work = builds.work
    work.mkdir(parents=True, exist_ok=True)
    trees = {who: work / who for who in ("engine", "lake", "nothing")}
    base = work / "base"
    programs = [options.engine, *options.plugin.split()]
    made_with = "\n".join(hashlib.sha256(pathlib.Path(p).read_bytes()).hexdigest() for p in programs if pathlib.Path(p).is_file())
    ready = base / "ready"
    if not ready.exists() or ready.read_text() != made_with:
        shutil.rmtree(work)
        base.mkdir(parents=True)
        for who in ("engine", "lake"):
            replace_tree(HERE / "garden", trees[who])
        ran, done, took = builds.with_engine(trees["engine"])
        print(f"base, engine: {len(ran)} ran, exit {done.returncode}, {took:.0f} s", flush=True)
        if done.returncode:
            sys.exit("\n".join(line for line in (done.stdout + done.stderr).splitlines() if not re.match(r"(ran|kept) ", line)))
        lake_cache = work / "lake-cache"
        ran, done, took = builds.with_lake(trees["lake"], lake_cache)
        print(f"base, lake: {len(ran)} compiled, exit {done.returncode}, {took:.0f} s", flush=True)
        if done.returncode:
            sys.exit(done.stdout[-2000:] + done.stderr[-2000:])
        for name in ("engine", "lake", "engine-store", "engine-cache", "lake-cache"):
            replace_tree(work / name, base / name)
        # an index for the build from nothing too, made by a build of something else
        replace_tree(HERE / "garden", trees["nothing"])
        builds.with_lake(trees["nothing"], work / "nothing-cache")
        ready.write_text(made_with)
    rows, nothing = [], {}
    for name in options.edits or ["none", *edits.EDITS, *edits.THERE_AND_BACK]:
        for part in ("engine", "lake", "engine-store", "engine-cache", "lake-cache"):
            replace_tree(base / part, work / part)
        replace_tree(HERE / "garden", trees["nothing"])
        replace_tree(None, work / "nothing-cache")
        what, steps = edits.EDITS.get(name, ("nothing changed", []))
        if name in edits.THERE_AND_BACK:
            what, first, steps = edits.THERE_AND_BACK[name]
            for who in ("engine", "lake"):
                originals = {p: p.read_text() for p in trees[who].rglob("*") if p.is_file() and ".lake" not in p.parts}
                edits.apply(first, trees[who])
                done = builds.with_engine(trees[who])[1] if who == "engine" else builds.with_lake(trees[who], work / "lake-cache")[1]
                if done.returncode:
                    sys.exit(done.stdout[-2000:] + done.stderr[-2000:])
                for path, text in originals.items():
                    if path.read_text() != text:
                        path.write_text(text)
        for tree in trees.values():
            edits.apply(steps, tree)
        engine, engine_done, engine_took = builds.with_engine(trees["engine"])
        lake, lake_done, lake_took = builds.with_lake(trees["lake"], work / "lake-cache")
        fresh, fresh_done, fresh_took = builds.with_lake(trees["nothing"], work / "nothing-cache")
        row = {
            "edit": name,
            "what": what,
            "restored": sum(line.startswith("restored") for line in engine_done.stdout.splitlines()),
            "engine": engine,
            "lake": lake,
            "nothing": sorted(fresh),
            "exits": [engine_done.returncode, lake_done.returncode, fresh_done.returncode],
            "seconds": [round(t, 1) for t in (engine_took, lake_took, fresh_took)],
        }
        fresh_built, fresh_errors = built(trees["nothing"]), errors(fresh_done)
        row |= {"compared": len(fresh_built), "nothing_errors": fresh_errors}
        nothing[name] = {"built": fresh_built, "errors": fresh_errors}
        same = {}
        for who, done in (("engine", engine_done), ("lake", lake_done)):
            modules = has(done) if who == "engine" else None
            same[who] = row[f"{who}_is"] = verdict(built(trees[who]), errors(done), fresh_built, fresh_errors, modules)
        rows.append(row)
        (work / "rows.json").write_text(json.dumps(rows, indent=1, ensure_ascii=False))
        (work / "nothing.json").write_text(json.dumps(nothing))
        print(f"{name}: engine {len(engine)} and {row['restored']} put back, lake {len(lake)}, from nothing {len(fresh)}; exits {row['exits']}; "
              f"{row['compared']} compared, engine {same['engine']}, lake {same['lake']}; {row['seconds']} s", flush=True)
        for only, other, who in ((engine, lake, "engine"), (lake, engine, "lake")):
            for module in sorted(only.keys() - other.keys()):
                print(f"    only {who}: {module}: {only[module][:300]}", flush=True)
        ours, theirs = messages(trees["engine"]), messages(trees["nothing"])
        for module in sorted(ours.keys() & theirs.keys()):
            if ours[module] != theirs[module] and isinstance(same["engine"], list):
                print(f"    messages of {module}, engine: {ours[module]}"[:700] + f"\n        from nothing: {theirs[module]}"[:700], flush=True)
        if engine_done.returncode == 2:
            print(engine_done.stderr[-1000:], flush=True)
    wrong = [row["edit"] for row in rows if row["engine_is"] not in ("equal", "fails the same")]
    ran = {row["edit"]: {module for module, why in row["engine"].items() if why.startswith("ran")} for row in rows}
    more = {row["edit"]: sorted(ran[row["edit"]] - row["lake"].keys() - wrongly_kept(row)) for row in rows}
    more = {edit: modules for edit, modules in more.items() if modules}
    print(f"{len(rows)} edits, the engine's result is another one for: {wrong}")
    print(f"kept by Lake, with another result than from nothing: { {row['edit']: sorted(kept) for row in rows if (kept := wrongly_kept(row))} }")
    print(f"compiled by the engine and kept by Lake: {more}")
    needless = {edit: left for edit, modules in more.items() if (left := set(modules) - NEEDLESS.get(edit, set()))}
    print(f"and not known to be: {needless}")
    return 1 if wrong or needless else 0


if __name__ == "__main__":
    sys.exit(main())
