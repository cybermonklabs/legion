#!/usr/bin/env python3
"""Builds a project after each of many edits with one or more programs, and holds what each leaves against a build from nothing.

    run_edits.py --work DIR --toolchain DIR [--lake SETTING...] [--program NAME=COMMAND...] [--control NAME=COMMAND...]
        [--faults COMMAND] [--of garden|losses|together|dropped|back|gained|garden-dropped|moved...] [--lanes N] [--jobs N] [--wrap COMMAND] [EDIT...]

The edits are those of the garden (`edits.py`), and those after which a module loses something that its importers used
(`losses.py`), each in a small project of its own; `together` makes one project of all of these and does all edits at once,
which is quick, but a fault can hide behind another there. Three more sets are made from the cases of `losses.py`, where nobody
says what has to compile (`garden-dropped` does the first of them to the garden): `dropped` takes each command, each import and each word that says how
something is given out of each module that another one imports, one at a time; `back` builds without it and then with it again;
`gained` begins without it. An edit of these whose project can't be built before it is left out, and said to be. In `moved` each
module of the cases and of the garden gets its imports through a new one, in which they then change places, so that only the
order of what the module sees is another one. The programs that build:
- `--lake`: `lake build` of the toolchain in a setting of `LAKE`. Without this option it is `lake`; `--lake none` leaves it out;
- `--program`: any other. COMMAND can begin with assignments to variables, as in a shell. {root} is the project, {store} and
  {cache} are directories of this program alone, and {jobs} is how many compiles may run at once. A program whose name ends
  with `lake` says what it compiled in the log that LAKE_USAGE_DECISIONS names, and any other one as the engine does, in lines;
- `--control`: as `--program`, but one with a fault. It has to leave something wrong after some edit of each kind. A run with
  `--faults` needs a control beside them that forgets everything a module gives (the build with the feature `blind`): each
  fault of `faults.py` makes the program deaf under one kind of key alone, and an edit whose loss is told under more than one
  kind leaves every one of them right. The eleven edits of the kind `notation` are such edits: each of the ten `deaf-*` faults
  still compiles the importer after them, and `blind` is caught by all eleven.

Every file that Lean writes for a module, every message and every error has to be the one that a build from nothing gives, which
`lake build` makes in an empty directory. A module that a program did not compile, though it is another one from nothing, is kept
wrongly. A comparison of nothing counts as unknown, and so does an edit after which no module but the changed ones differs from
nothing where `losses.py` says that one does.

DIR/rows.json has all that was found, and DIR/table.md the same for a reader. It fails if a program's result is another one for
any edit, if an edit was not judged or makes other modules compile than `losses.py` says, if the controls find no edit of some
kind, and if a program compiled a module that Lake kept, except for the one reason that `WHOLE` stands for.
"""

import argparse
import collections
import concurrent.futures
import dataclasses
import hashlib
import json
import os
import pathlib
import queue
import re
import shutil
import signal
import subprocess
import sys
import time
import tomllib

import edits
import faults
import losses

HERE = pathlib.Path(__file__).resolve().parent
PARTS = (".olean", ".olean.server", ".olean.private", ".ilean", ".ir", ".ir.sig", ".c")
# a line of the engine about a unit: what became of it, its name, and why
UNIT = re.compile(r"(kept|restored|ran|failed|no run)\s+([\w.«»-]+)(.*)")
ERROR = re.compile(r"(?:\./)?((?:Garden|Losses)\S*\.lean:\d+:\d+: .*)")
# a module that is not there, as the engine and Lake each say it
NO_MODULE = re.compile(r"there is no file ((?:Garden|Losses|Lean/)\S*)\.lean|no such file or directory \(error code: 2\)\s+file: \S*?((?:Garden|Losses|Lean/)\S*)\.lean|a library has the module ([\w.«»-]+), and its file is not there")
# an import that belongs to no library, or that has no file: the engine says one thing of both, Lake and Lean one of each
NOBODYS = re.compile(r"failed\s+([\w.«»-]+): unknown module prefix or module: ((?:Garden|Losses)[\w.«»-]*)")
# Lean has another text for an import without a file where the build directory has a directory of its first name by then. That hangs
# on whether another module of the library was made before, so in a build from nothing on which of the two was faster. Both are read
# as the text that Lean has without that directory.
NO_FILE = re.compile(r"object file '\S+' of module (\S+) does not exist")
FAILED = re.compile(r"(?:✖ \[\d+/\d+\] \w+|failed)\s+((?:Garden|Losses)[\w.«»-]*)")
ENDED = re.compile(r"Lean exited with code \d+")
MESSAGE = re.compile(r"\S*\.lean:\d+:\d+: ")
# where a program lies in memory, another place in each run: Lean prints it where it panics and goes on
# also the directory of a library of Lean in the trace of a panic, which the compile on a build service has elsewhere
ADDRESS = re.compile(r"\[0x[0-9a-f]+\]|[^\s(]*/(?=lib\w+\.so)")
# The settings of Lake. In r27 it records what a first compile asks unless LAKE_USAGE_FIRST_QUESTIONS is 0, so that `lake` and
# `lake-first` are the same there. In `lake-full` it also writes down the answers, and checks its own right after each compile.
# In `lake-artifacts` it also keeps the files that it made, and puts older ones back in their places, where they are compared
# (without `LAKE_RESTORE_ARTIFACTS` it takes the old ones away and gives importers those of its cache); the others do without.
LAKE = {
    "lake": [],
    "lake-first": ["LAKE_USAGE_FIRST_QUESTIONS=1"],
    "lake-full": ["LAKE_USAGE_FIRST_QUESTIONS=1", "LAKE_USAGE_FULL_TRACE=1"],
    "lake-artifacts": ["LAKE_ARTIFACT_CACHE=true", "LAKE_RESTORE_ARTIFACTS=true"],
}


# The variables of this session that a build of a trial gets, beside those its caller names. The others stay out, so that a
# trial gives the same answer in every session, and nothing of the session gets into its store.
KEEP = ("TMPDIR", "LANG", "USER")


def settings(*also, **more):
    """The environment of a build: the short list, those of `also` that this session has, and `more`. Every script that starts
    a build takes its environment from here."""
    return {name: os.environ[name] for name in KEEP + also if name in os.environ} | more


# How many seconds one build may take. These projects are small, and one that has not ended then does not end.
LIMIT = 900


def within(command, limit=LIMIT, **started_with):
    """Runs a command to its end, or for so many seconds. Then it is killed with all that it started, and has ended by that signal."""
    text = {name: subprocess.PIPE for name in ("stdout", "stderr") if name not in started_with}
    with subprocess.Popen(command, start_new_session=True, text=True, **text, **started_with) as started:
        try:
            out, err = started.communicate(timeout=limit)
            return subprocess.CompletedProcess(command, started.returncode, out, err)
        except subprocess.TimeoutExpired:
            os.killpg(started.pid, signal.SIGKILL)
            out, err = started.communicate()
            return subprocess.CompletedProcess(command, -signal.SIGKILL, out, f"{err or ''}\nerror: it did not end within {limit} s\n")
        except BaseException:
            os.killpg(started.pid, signal.SIGKILL)
            raise


class Builds:
    def __init__(self, options, work=None):
        self.work = pathlib.Path(work or options.work).resolve()
        self.toolchain = pathlib.Path(options.toolchain).resolve()
        self.wrap = options.wrap.split() if options.wrap else []
        self.jobs = str(options.jobs)
        self.env = settings(
            HOME=str(self.work),
            PATH=f"{self.toolchain}/bin:/usr/local/bin:/usr/bin:/bin",
            LEAN_SYSROOT=str(self.toolchain),
            LAKE_ARTIFACT_CACHE="false",
            # else the first compile of a module records nothing to decide by
            LAKE_USAGE_FIRST_QUESTIONS="1",
        )

    def run(self, command, cwd, env, limit=LIMIT):
        began = time.monotonic()
        done = within([*self.wrap, *command], limit, cwd=cwd, env=self.env | env)
        return done, time.monotonic() - began


# The versions of a line of Lake's log that `decided` can read. Version 3 says also where a kept entry was and who wrote it.
DECISIONS = (2, 3)


def decided(log):
    """What Lake compiled, with why, as its log says."""
    ran = {}
    for line in log.read_text().splitlines() if log.exists() else []:
        row = json.loads(line)
        if row.get("v") not in DECISIONS:
            sys.exit(f"{log} has a line of version {row.get('v')}, and only {DECISIONS} can be read, so nobody knows what Lake compiled")
        if row["record"] == "decision" and row["verdict"] == "compile":
            why = row["rule"] if row["question"] is None else f"{row['question']}: {row['old']} → {row['new']}"
            ran[row["module"].replace("«", "").replace("»", "")] = why
    return ran


def places(tree):
    """Where a build puts the files that importers load, and the C files, as the lakefile says. One in Lean says nothing of it here."""
    lakefile = tree / "lakefile.toml"
    config = tomllib.loads(lakefile.read_text()) if lakefile.exists() else {}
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
                try:
                    found[str(file.relative_to(tree))] = hashlib.sha256(file.read_bytes()).hexdigest()
                except PermissionError:
                    found[str(file.relative_to(tree))] = "nobody may read it"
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


def of_modules(said):
    """The lines of the engine about a module itself: not those about its native code, which name it as `Garden.A:dynlib`."""
    lines = (UNIT.match(line) for line in said.splitlines())
    return [found for found in lines if found and not re.match(r":\S", found[3])]


def has(done):
    """The modules of which the engine says that it has a result."""
    return {found[2].replace("«", "").replace("»", "") for found in of_modules(done.stdout) if found[1] in ("kept", "restored", "ran")}


# What a module that begins with `module` sees of an import hangs on what is public there, and on how each import line is written.
# The engine has no key for that yet, so all that the import gives is one key, and such a module compiles whenever it changes.
# Lake looks at each name there too.
HEADED = re.compile(r"\s*(?:/-.*?-/\s*|--[^\n]*\n\s*)*module\b", re.DOTALL)
WHOLE = re.compile(
    r'\{"(?:output":\["[^"]*","qcontrib"\]\} was \S+ and is \S+|own":\["line","[^"]*"\]\} (?:changed|is there now|is no longer there),) and gives something else$'
)
# where r27's Lake is wrong itself: it leaves the files of a module that is no longer one of the project where Lean looks for
# imports, so a compile finds them there. In the third it compiles two modules at once of which one loads the file of the
# other without importing it, and finds the one from before.
LAKE_IS_WRONG = {"no-module-of-the-project", "import-by-hand-gone", "import-by-hand-waiting"}
TOGETHER = " (together)"


INDEX = pathlib.Path("usage/v1/tci")


def of_now(said):
    """What the engine or Lake said, without why each module ran: that can hold the errors of an earlier build, in many lines."""
    older = False
    for line in said.splitlines():
        # a message can have a line such as "failed to synthesize"
        if (unit := UNIT.match(line)) and unit[3].startswith(":"):
            older = unit[1] not in ("failed", "no run")
        if not older:
            line, found, _ = line.partition("; it ran, because ")
            older = bool(found)
            yield line


def errors(done, tree):
    """None for a build that ended well, else the first line of each error, as Lake and the engine each say it, and each module
    that is not there. A Lean that crashed names no place, so its module and its exit code stand for it. The engine has all
    errors of a module in one line, and also says why the module ran. It ends with 2 where it stops, which no build is the
    same as."""
    if not done.returncode:
        return None
    if done.returncode == 2:
        return ["it stopped: " + done.stderr[-300:]]
    said = [*of_now(done.stdout), *of_now(done.stderr)]
    each, crashed, module, placed, ours = [], set(), None, False, False
    for line in said:
        # the engine's line of a module goes on wherever a message has lines of its own
        ours = line.startswith("failed ") or (ours and not UNIT.match(line))
        if ours or line.startswith("error: "):
            each += re.split(r"; (?=(?:\./)?(?:Garden|Losses)\S*\.lean:\d)", line)
        if found := FAILED.match(line):
            module, placed = found[1], False
        placed |= bool(ERROR.search(line))
        if module and not placed and (found := ENDED.search(line)):
            crashed.add(f"{module.replace('.', '/')}.lean:0:0: {found[0]}")
    said = "\n".join(said)
    absent = {f"there is no {(found[1] or found[2] or found[3]).replace('/', '.')}" for found in NO_MODULE.finditer(said)}
    for module, wanted in NOBODYS.findall(said):
        there = (pathlib.Path(tree) / (wanted.replace(".", "/") + ".lean")).exists()
        absent.add(f"{module.replace('.', '/')}.lean:1:0: unknown module prefix '{wanted.split('.')[0]}'" if there else f"there is no {wanted}")
    first_text = lambda found: f"unknown module prefix '{found[1].split('.')[0]}'"
    return sorted({NO_FILE.sub(first_text, found[1]).strip() for part in each if (found := ERROR.search(part))} | crashed | absent)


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



@dataclasses.dataclass
class Build:
    """What one build came to. `parts` has the digest of each file of each module, its messages and its errors; `ran` the modules
    that it compiled, with why; `has` those of which the engine says that it has a result, and None for Lake."""

    ran: dict
    has: set | None
    parts: dict
    exit: int
    seconds: float
    said: str
    restored: set
    raw: dict

    def stopped(self):
        """Why this build can't be judged, if it can't."""
        if self.exit < 0:
            return f"it ended by the signal {-self.exit}: {self.said[-600:]}"
        if self.exit and not any("errors" in parts for parts in self.parts.values()):
            return f"it ended with {self.exit} and named no module that failed: {self.said[-600:]}"
        return None

    def given(self):
        """The modules that this build has a result for, by its files."""
        return {module for module, parts in self.parts.items() if ".olean" in parts and "errors" not in parts}


def by_module(tree, raw):
    """What `built` and `errors` found, as `parts` of each module. Of one that failed only the errors: Lake leaves older files."""
    parts = collections.defaultdict(dict)
    roots = sorted((str(root.relative_to(tree)) for root in places(tree)), key=len, reverse=True)
    for name, value in raw["built"].items():
        if name.startswith("messages of "):
            module, part = name.removeprefix("messages of "), "messages"
        else:
            name = next(name[len(root) + 1 :] for root in roots if name.startswith(root + "/"))
            part = next(p for p in sorted(PARTS, key=len, reverse=True) if name.endswith(p))
            module = name[: -len(part)]
        parts[module.replace("/", ".")][part] = value
    for error in raw["errors"] or []:
        absent = error.removeprefix("there is no ")
        module = absent if absent != error else error.partition(".lean:")[0].replace("/", ".")
        parts[module.replace("«", "").replace("»", "")].setdefault("errors", []).append(error)
    return {module: {"errors": found["errors"]} if "errors" in found else found for module, found in parts.items()}


class Program:
    """One of the programs that build, in a directory of its own below that of a lane."""

    def __init__(self, name, command, options, lane):
        self.name, self.dir = name, lane / name
        words = command if isinstance(command, list) else command.split()
        count = next(k for k, word in enumerate(words) if not re.match(r"\w+=", word))
        self.set, self.words = dict(word.split("=", 1) for word in words[:count]), words[count:]
        self.is_lake = pathlib.Path(self.words[0]).name.endswith("lake")
        self.tree, self.store, self.cache = (self.dir / part for part in ("tree", "store", "cache"))
        self.jobs, self.limit = options.jobs, LIMIT
        # `Builds` only for the environment and the command that wraps all others
        self.builds = Builds(options, self.dir)
        self.builds.env.pop("LAKE_USAGE_FIRST_QUESTIONS")
        self.dir.mkdir(parents=True, exist_ok=True)

    def clear(self):
        for part in (self.tree, self.store, self.cache):
            replace_tree(None, part)
        self.tree.mkdir(parents=True)

    def save(self):
        for part in (self.tree, self.store, self.cache):
            replace_tree(part, self.dir / "base" / part.name)

    def again(self):
        for part in (self.tree, self.store, self.cache):
            replace_tree(self.dir / "base" / part.name, part)

    def build(self):
        log = self.dir / "decisions.jsonl"
        log.unlink(missing_ok=True)
        fields = {"root": self.tree, "store": self.store, "cache": self.cache, "jobs": self.jobs}
        env = {"LAKE_CACHE_DIR": str(self.cache), "LAKE_USAGE_DECISIONS": str(log), "LEANPLUG_COUNTS": str(self.dir / "counts.jsonl")} | self.set
        if "LAKE_USAGE_DELTA_PLANT" in env:
            # Lake takes no fault in a store that is not a test's own
            (self.cache / "usage/v1").mkdir(parents=True, exist_ok=True)
            (self.cache / "usage/v1/FOR-TESTS-ONLY.planted-faults-allowed").touch()
        done, took = self.builds.run([word.format(**fields) for word in self.words], self.tree, env, self.limit)
        lines = of_modules(done.stdout)
        ran = {found[2].replace("«", "").replace("»", ""): f"{found[1]}: {found[3]}" for found in lines if found[1] in ("ran", "failed")}
        restored = {found[2].replace("«", "").replace("»", "") for found in lines if found[1] == "restored"}
        raw = {"built": built(self.tree), "errors": errors(done, self.tree)}
        if self.is_lake:
            ran, restored = decided(log), set()
        return Build(ran, None if self.is_lake else has(done), by_module(self.tree, raw), done.returncode, took, done.stdout + done.stderr, restored, raw)


@dataclasses.dataclass
class Edit:
    """One edit, and what is known of it before anything is built. `why`, `fails` and `first_fails` are None if nobody says it."""

    name: str
    kind: str
    what: str
    steps: list
    first: list | None = None
    why: dict | None = None
    fails: set | None = None
    first_fails: set | None = None
    library: str = "Garden"

    def mine(self, module):
        return module == self.library or module.startswith(self.library + ".")

    def short(self, modules):
        return sorted(module.removeprefix("Losses.").partition(".")[2] if self.library != "Garden" else module for module in modules)


@dataclasses.dataclass
class Project:
    """A project, and the edits of it. Those in one group are done at once, and each is judged by the modules of its own library."""

    name: str
    write: object
    groups: list


def garden_edits(names):
    for name in names:
        if name == "none":
            yield Edit(name, "garden", "nothing changed", [])
        elif name in edits.THERE_AND_BACK:
            what, first, steps = edits.THERE_AND_BACK[name]
            yield Edit(name, "garden", what, steps, first)
        else:
            yield Edit(name, "garden", *edits.EDITS[name])


def loss_edit(case):
    full = lambda modules: {f"{case.library}.{module}" for module in modules}
    first = losses.first_steps(case) if case.first else None
    why = {f"{case.library}.{module}": why for module, why in case.why.items()}
    return Edit(case.name, case.kind, case.what, losses.steps(case), first, why, full(case.fails), full(case.first_fails), case.library)


def projects(options):
    """What is to be built, in the order in which the lanes take it."""
    known = {"garden": ["none", *edits.EDITS, *edits.THERE_AND_BACK], "losses": list(losses.CASES)}
    unknown = {name for name in options.edits if not re.fullmatch(r"garden-(moved-)?\d+", name)} - set(known["garden"]) - set(known["losses"])
    if unknown:
        sys.exit(f"there is no edit {sorted(unknown)}")
    chosen = {which: [name for name in names if not options.edits or name in options.edits] for which, names in known.items()}
    options.of = set(options.of)
    if "garden" in options.of:
        each = list(garden_edits(chosen["garden"]))
        for k in range(min(options.lanes, len(each))):
            yield Project(f"garden {k}", garden_tree, [[edit] for edit in each[k :: options.lanes]])
    cases = [losses.CASES[name] for name in chosen["losses"]]
    for case in cases if options.of - {"garden", "garden-dropped"} else []:
        if case.needs and not shutil.which(case.needs):
            print(f"{case.name}: LEFT OUT, there is no program {case.needs}, without which Lake can't build it", flush=True)
    cases = [case for case in cases if not case.needs or shutil.which(case.needs)]
    if "together" in options.of:
        # what a case changes in the project's own file would hold for all
        same = [case for case in cases if not case.lakefile]
        if same:
            yield Project("together", lambda root: losses.write_project(same, root), [[dataclasses.replace(edit, name=edit.name + TOGETHER) for edit in map(loss_edit, same)]])
    alone = lambda case: lambda root: losses.write_project([case], root)
    if "losses" in options.of:
        for case in cases:
            yield Project(case.name, alone(case), [[loss_edit(case)]])
    for case in cases if options.of & {"dropped", "back", "gained"} else []:
        lost = [(f"{case.name}-{k}", *one) for k, one in enumerate(losses.drops(case.modules), 1)]
        without = lambda module, left: losses.steps(dataclasses.replace(case, steps=[(module, case.modules[module], left)]))
        if "dropped" in options.of:
            group = [[Edit(name, "dropped", what, without(module, left), library=case.library)] for name, what, module, left in lost]
            yield Project(f"{case.name}, dropped", alone(case), group)
        if "back" in options.of:
            group = [[Edit(f"{name}-back", "back", f"{what}, and is as it was again", [], without(module, left), library=case.library)] for name, what, module, left in lost]
            yield Project(f"{case.name}, back", alone(case), group)
        for name, what, module, left in lost if "gained" in options.of else []:
            poorer = dataclasses.replace(case, modules=case.modules | {module: left}, steps=[(module, left, case.modules[module])])
            edit = Edit(f"{name}-gained", "gained", what.replace(" loses ", " gets "), losses.steps(poorer), library=case.library)
            yield Project(edit.name, alone(poorer), [[edit]])
    for case in cases if "moved" in options.of else []:
        modules, moves = losses.passed(case.modules)
        through = dataclasses.replace(case, modules=modules)
        steps = lambda module, text: losses.steps(dataclasses.replace(through, steps=[(module, modules[module], text)]))
        group = [[Edit(f"{case.name}-moved-{k}", "moved", what, steps(module, text), library=case.library)] for k, (what, module, text) in enumerate(moves, 1)]
        if group:
            yield Project(f"{case.name}, moved", alone(through), group)
    if options.of & {"garden-dropped", "moved"}:
        garden = {str(path.relative_to(HERE / "garden").with_suffix("")).replace("/", "."): path.read_text() for path in sorted((HERE / "garden").rglob("*.lean"))}
        put = lambda module, left: lambda root: (root / f"{module.replace('.', '/')}.lean").write_text(left)
    if "moved" in options.of:
        modules, moves = losses.passed({module: text for module, text in garden.items() if module != "Garden"})
        each = [Edit(f"garden-moved-{k}", "moved", what, [put(module, text)]) for k, (what, module, text) in enumerate(moves, 1)]
        each = [edit for edit in each if not options.edits or edit.name in options.edits]

        def through(root):
            garden_tree(root)
            for module, text in modules.items():
                put(module, text)(root)

        for k in range(min(options.lanes, len(each))):
            yield Project(f"garden, moved {k}", through, [[edit] for edit in each[k :: options.lanes]])
    if "garden-dropped" in options.of:
        each = [Edit(f"garden-{k}", "dropped", what, [put(module, left)]) for k, (what, module, left) in enumerate(losses.drops(garden), 1)]
        each = [edit for edit in each if not options.edits or edit.name in options.edits]
        for k in range(min(options.lanes, len(each))):
            yield Project(f"garden, dropped {k}", garden_tree, [[edit] for edit in each[k :: options.lanes]])


def garden_tree(root):
    shutil.copytree(HERE / "garden", root, symlinks=True, dirs_exist_ok=True)


def sources(tree):
    return {p: p.read_text() for p in tree.rglob("*") if p.is_file() and ".lake" not in p.parts}


def edit_tree(group, tree, originals=None):
    """Does the edits of a group: with `originals`, after the sources are again as they were in them."""
    if originals is None:
        for edit in group:
            edits.apply(edit.first or [], tree)
        return
    now = sources(tree)
    for path in now.keys() - originals.keys():
        path.unlink()
    for path, text in originals.items():
        if now.get(path) != text:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)
    for edit in group:
        edits.apply(edit.steps, tree)


def judge(edit, base, ours, fresh, sound, changed):
    """What an edit came to with one program. `sound`: why its build before the edit can't be used, if it can't."""
    mine = {module for module in base.parts.keys() | ours.parts.keys() | fresh.parts.keys() if edit.mine(module)}
    unlike = lambda a, b: {module for module in mine if a.parts.get(module) != b.parts.get(module)}
    # what stands above a module that failed was never reached, and an older build may have left files of it
    reached = {module for module in mine if module in fresh.parts or "errors" in ours.parts.get(module, {})}
    differs = unlike(ours, fresh) & reached
    must = unlike(base, fresh) - changed
    row = {
        "ran": {module: why for module, why in sorted(ours.ran.items()) if edit.mine(module)},
        "restored": sorted(filter(edit.mine, ours.restored)),
        "compared": sum(len(fresh.parts[module]) for module in mine & fresh.parts.keys()),
        "differs": {module: sorted(part for part in ours.parts.get(module, {}).keys() | fresh.parts.get(module, {}).keys()
                                   if ours.parts.get(module, {}).get(part) != fresh.parts.get(module, {}).get(part)) for module in sorted(differs)},
        "kept wrongly": sorted(differs - ours.ran.keys()),
        "needless": sorted(filter(edit.mine, ours.ran.keys() - must - changed)) if edit.first is None else None,
        "exit": ours.exit,
        "seconds": round(ours.seconds, 1),
        "not judged": [],
    }
    if ours.has is not None and (claims := {module for module in ours.has if edit.mine(module)}) != (given := fresh.given() & mine):
        row["differs"] |= {module: ["there or not"] for module in claims ^ given}
        row["kept wrongly"] = sorted({*row["kept wrongly"], *(claims - given - ours.ran.keys())})
    for reason in (sound, ours.stopped(), fresh.stopped()):
        if reason:
            row["not judged"].append(reason)
    if not row["compared"]:
        row["not judged"].append("nothing was compared")
    for module in sorted(differs):
        for part in ("messages", "errors"):
            a, b = ours.parts.get(module, {}).get(part), fresh.parts.get(module, {}).get(part)
            if a != b:
                row.setdefault("said", {})[f"{part} of {module}"] = {"it": a, "from nothing": b}
    return row


def about(edit, base, fresh, changed):
    """What the edit itself is, by the builds from nothing before and after it, and whether that is what `losses.py` says."""
    mine = {module for module in base.parts.keys() | fresh.parts.keys() if edit.mine(module)}
    must = {module for module in mine if base.parts.get(module) != fresh.parts.get(module)}
    failed = {module for module in mine if "errors" in fresh.parts.get(module, {})}
    unmade = {module for module in must - changed if module not in fresh.parts}
    row = {"edit": edit.name, "kind": edit.kind, "what": edit.what, "changed": edit.short(changed), "must": edit.short(must - changed), "fails": edit.short(failed), "unmade": edit.short(unmade), "unlike said": []}
    row["why"] = {edit.short([module])[0]: why for module, why in (edit.why or {}).items()}
    if edit.why is not None:
        if must - changed != edit.why.keys():
            row["unlike said"].append(f"from nothing {row['must']} are other ones, and it says {edit.short(edit.why)}")
        if failed != edit.fails:
            row["unlike said"].append(f"from nothing {row['fails']} fail, and it says {edit.short(edit.fails)}")
        if not must and not edit.first:
            row["unlike said"].append("the edit changes nothing that is built")
    parts = lambda module, build: build.parts.get(module, {})
    row["other"] = {module: sorted(part for part in parts(module, base).keys() | parts(module, fresh).keys() if parts(module, base).get(part) != parts(module, fresh).get(part))
                    for module in sorted(must - changed)}
    row["errors"] = {module: fresh.parts[module]["errors"] for module in sorted(failed)}
    return row


def complaints(said):
    lines = said.splitlines()
    found = [k for k, line in enumerate(lines) if line.startswith(("error: ", "failed "))]
    return "\n".join(lines[k] for k in sorted({k + more for k in found for more in range(3)} & set(range(len(lines)))))[-3000:] or said[-3000:]


class Lane:
    """The programs in directories of their own, in which one project after the other is built."""

    def __init__(self, options, number):
        dir = pathlib.Path(options.work).resolve() / f"lane-{number}"
        self.programs = [Program(name, command, options, dir) for name, command in options.programs.items()]
        self.nothing = Program("nothing", LAKE["lake"] + ["lake", "build", "-v"], options, dir)

    def from_nothing(self, make):
        self.nothing.clear()
        make(self.nothing.tree)
        return self.nothing.build()

    def run(self, project):
        """The rows of a project's edits."""
        base = self.from_nothing(project.write)
        if base.exit:
            return [{"edit": edit.name, "kind": edit.kind, "not judged": f"it is not built before the edit: {complaints(base.said)}"} for group in project.groups for edit in group]
        sound = {}
        for program in self.programs:
            program.clear()
            project.write(program.tree)
            first = program.build()
            differ = {module for module in base.parts.keys() | first.parts.keys() if base.parts.get(module) != first.parts.get(module)}
            sound[program.name] = f"before the edit it left {sorted(differ)} other than from nothing: {first.said[-1500:]}" if first.exit or differ else None
            program.save()
        return [row for group in project.groups for row in self.group(project, group, base, sound)]

    def group(self, project, group, base, sound):
        def make(tree):
            project.write(tree)
            edit_tree(group, tree, sources(tree))

        fresh, between_wrong = self.from_nothing(make), collections.defaultdict(dict)
        now = {path.relative_to(self.nothing.tree): text for path, text in sources(self.nothing.tree).items()}
        after = {str(path.with_suffix("")).replace("/", "."): text for path, text in now.items() if path.suffix == ".lean"}
        ours = {}
        for program in self.programs:
            program.again()
            originals = sources(program.tree)
            old = {path.relative_to(program.tree): text for path, text in originals.items()}
            if any(edit.first is not None for edit in group):
                edit_tree(group, program.tree)
                between = program.build()
                failed = {module for module, parts in between.parts.items() if "errors" in parts}
                for edit in group:
                    mine = set(filter(edit.mine, failed))
                    if between.stopped() or (edit.first_fails is not None and mine != edit.first_fails):
                        between_wrong[edit.name][program.name] = f"in the build between, {sorted(mine)} failed and not {sorted(edit.first_fails or ())}: {between.said[-1500:]}"
            edit_tree(group, program.tree, originals)
            ours[program.name] = program.build()
        changed = {str(path.with_suffix("")).replace("/", ".") for path in old.keys() | now.keys() if path.suffix == ".lean" and old.get(path) != now.get(path)}
        for edit in group:
            mine = set(filter(edit.mine, changed))
            row = about(edit, base, fresh, mine)
            row["by"] = {name: judge(edit, base, build, fresh, between_wrong[edit.name].get(name, sound[name]), mine) | {"wrong between": name in between_wrong[edit.name]} for name, build in ours.items()}
            row["headed"] = sorted(module for module, text in after.items() if edit.mine(module) and HEADED.match(text))
            yield row


def table(rows, options):
    """The rows for a reader, in Markdown."""
    names = list(options.programs)
    lines = ["| edit | what | has to compile, and why | " + " | ".join(names) + " |", "|" + " --- |" * (len(names) + 3)]
    for row in rows:
        if "by" not in row:
            lines.append(f"| {row['edit']} | NOT JUDGED |" + " |" * (len(names) + 1))
            continue
        why = "; ".join(f"{module}: {row['why'].get(module, '')}".rstrip(": ") + (" (fails)" if module in row["fails"] else "") for module in row["must"]) or "none"
        cells = []
        for name in names:
            one = row["by"][name]
            short = lambda modules: ", ".join(module.rpartition(".")[2] if row["kind"] != "garden" else module for module in modules) or "none"
            many = short(one["ran"]) if len(one["ran"]) < 8 else f"{len(one['ran'])} modules"
            back = f"; put back: {short(one['restored'])}" if one["restored"] else ""
            more = f"; not needed: {short(one['needless'])}" if one["needless"] else ""
            cells.append(f"{many}{back}{more}; {outcome(one)}")
        lines.append(f"| {row['edit']} | {row['what']} | {why} | ".replace("\n", " ") + " | ".join(cells) + " |")
    return "\n".join(lines) + "\n"


def outcome(one):
    if one["not judged"]:
        return "NOT JUDGED"
    if one["kept wrongly"]:
        return f"KEPT WRONGLY: {', '.join(one['kept wrongly'])}"
    return f"OTHER: {', '.join(one['differs'])}" if one["differs"] else "equal"


def tell(row):
    """What is said of an edit while the others run."""
    if "by" not in row:
        return f"{row['edit']}: " + ("left out, not built before the edit" if row["kind"] == "gained" else f"NOT JUDGED, {row['not judged']}")
    lines = [f"{row['edit']} ({row['what']}): has to compile {row['must']}" + (f", fails {row['fails']}" if row["fails"] else "")]
    for one in row["unlike said"]:
        lines.append(f"    UNLIKE losses.py: {one}; what is other: {row['other']}")
        lines += [f"        {error}"[:400] for errors in row["errors"].values() for error in errors]
    for name, one in row["by"].items():
        lines.append(f"    {name}: {len(one['ran'])} compiled, {len(one['restored'])} put back, {one['compared']} compared, {one['seconds']} s: {outcome(one)}"
                     + (f"; needless: {one['needless']}" if one["needless"] else ""))
        if outcome(one) != "equal":
            lines += [f"        {reason}" for reason in one["not judged"]]
            lines += [f"        {module}: {', '.join(parts)}; {one['ran'].get(module, 'not compiled')}"[:400] for module, parts in one["differs"].items()]
            lines += [f"        {what}: {said}"[:900] for what, said in one.get("said", {}).items()]
    return "\n".join(lines)


def summary(rows, options):
    """Says what was found, and whether all is well."""
    judged = [row for row in rows if "by" in row]
    lost = [row["edit"] for row in rows if "by" not in row and row["kind"] != "gained"]
    left = [row["edit"] for row in rows if "by" not in row and row["kind"] == "gained"]
    controls = options.controls
    good = not lost
    print(f"{len(rows)} edits; not built before the edit: {lost}")
    if left:
        print(f"left out, since what they add is needed: {len(left)}")
    unlike = [row["edit"] for row in judged if row["unlike said"]]
    good &= not unlike
    print(f"other modules have to compile, or fail, than losses.py says: {unlike}")
    lakes = [name for name in options.programs if name in LAKE]
    for name in options.programs:
        mine = {row["edit"]: row["by"][name] for row in judged}
        unknown = [edit for edit, one in mine.items() if one["not judged"]]
        wrong = {edit: one["kept wrongly"] for edit, one in mine.items() if one["kept wrongly"] and edit not in unknown}
        other = {edit: list(one["differs"]) for edit, one in mine.items() if one["differs"] and edit not in unknown and edit not in wrong}
        known = {edit: found.pop(edit) for found in (wrong, other) for edit in list(found) if name in LAKE and edit.removesuffix(TOGETHER) in LAKE_IS_WRONG}
        needless = {edit: one["needless"] for edit, one in mine.items() if one["needless"]}
        print(f"{name}: {len(mine)} edits, {sum(one['compared'] for one in mine.values())} compared, {sum(len(one['ran']) for one in mine.values())} compiled, not judged {unknown}")
        if name in controls:
            print(f"    a control; it left something wrong after {len(wrong) + len(other)} edits: {sorted({**wrong, **other})}")
            continue
        print(f"    kept wrongly: {wrong}\n    compiled to something else: {other}\n    compiled needlessly: {needless}")
        if name in LAKE:
            print(f"    known to be wrong: {known}")
            # the list says only what r27's Lake gets wrong: an edit on it that the plain `lake` gets right makes a run
            # with another Lake excuse an error of ours, so the list has to go with the Lake that is run
            if name == "lake":
                right = sorted(edit for edit in mine if edit in LAKE_IS_WRONG and edit not in unknown and edit not in known)
                if right:
                    print(f"    on the list of Lake's own errors, and right here: {right}")
                good &= not right
        good &= not (unknown or wrong or other) and bool(mine)
        if name not in LAKE and lakes:
            more, whole = {}, {}
            for row in judged:
                ran, theirs = row["by"][name]["ran"], row["by"][lakes[0]]
                # Lake stops at a header that it can't follow, before it compiles the module
                extra = {module for module, why in ran.items() if not why.startswith("failed")} - theirs["ran"].keys() - set(theirs["kept wrongly"])
                all_of = {module for module in extra & set(row["headed"]) if WHOLE.search(ran[module])}
                whole |= {row["edit"]: sorted(all_of)} if all_of else {}
                if left := extra - all_of:
                    more[row["edit"]] = {module: ran[module][:300] for module in sorted(left)}
            print(f"    compiled and kept by {lakes[0]}, since they begin with `module`: {sum(map(len, whole.values()))} modules after {len(whole)} edits: {whole}")
            print(f"    compiled and kept by {lakes[0]}, and not known to be: {more}")
            good &= not more
    if controls:
        finds = lambda one: one["wrong between"] or (one["differs"] and not one["not judged"])
        found = {row["edit"]: [name for name in controls if finds(row["by"][name])] for row in judged}
        kinds = collections.defaultdict(list)
        for row in judged:
            kinds[row["kind"]].append(row["edit"])
        for kind, names in kinds.items():
            print(f"{kind}: the controls find {sum(bool(found[name]) for name in names)} of {len(names)}")
            good &= any(found[name] for name in names)
        for name in controls:
            finds_it = [edit for edit, by in found.items() if name in by]
            print(f"{name}: found by {len(finds_it)} edits, such as {finds_it[:6]}" if finds_it else f"{name}: NOT FOUND BY ANY EDIT")
            good &= bool(finds_it)
        print(f"no control finds: {[name for name, by in found.items() if not by]}")
        print(f"of these, nothing else has to compile after: {[row['edit'] for row in judged if not row['must'] and not found[row['edit']]]}")
        print(f"of these, all that change can't be made, since what they import fails: {[row['edit'] for row in judged if row['must'] and set(row['must']) == set(row['unmade']) and not found[row['edit']]]}")
    return good


def named(text):
    name, equals, command = text.partition("=")
    if not equals or not re.fullmatch(r"[\w-]+", name):
        raise argparse.ArgumentTypeError(f"{text!r} is not NAME=COMMAND")
    return name, command


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("work", "toolchain"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--lake", nargs="+", choices=[*LAKE, "none"], default=["lake"])
    for name in ("program", "control"):
        parser.add_argument(f"--{name}", type=named, action="append", default=[], metavar="NAME=COMMAND")
    parser.add_argument("--faults", metavar="COMMAND", help="the program of faults.py, which gets each of its faults as a control")
    parser.add_argument("--of", nargs="+", choices=["garden", "losses", "together", "dropped", "back", "gained", "garden-dropped", "moved"], default=["garden", "losses"])
    parser.add_argument("--wrap", default="")
    parser.add_argument("--jobs", type=int, default=6)
    parser.add_argument("--lanes", type=int, default=1)
    parser.add_argument("edits", nargs="*")
    options = parser.parse_args()
    options.programs = {name: [*LAKE[name], "lake", "build", "-v"] for name in options.lake if name != "none"}
    options.control += faults.controls(options.faults)
    options.programs |= dict(options.program) | dict(options.control)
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
            return lane.run(project)
        finally:
            lanes.put(lane)

    rows, all_projects = [], list(projects(options))
    order = {edit.name: k for k, edit in enumerate(edit for project in all_projects for group in project.groups for edit in group)}
    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        for done in concurrent.futures.as_completed([pool.submit(run, project) for project in all_projects]):
            for row in done.result():
                rows.append(row)
                print(tell(row), flush=True)
            rows.sort(key=lambda row: order[row["edit"]])
            (work / "rows.json").write_text(json.dumps(rows, indent=1, ensure_ascii=False))
            (work / "table.md").write_text(table(rows, options))
    return 0 if summary(rows, options) and rows else 1


if __name__ == "__main__":
    sys.exit(main())
