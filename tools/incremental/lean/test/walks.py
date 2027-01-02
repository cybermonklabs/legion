#!/usr/bin/env python3
"""Random edits of the projects of `losses.py`, one on top of the other, each held against a build from nothing.

    walks.py --work DIR --toolchain DIR [--lake SETTING...] [--program NAME=COMMAND...] [--control NAME=COMMAND...]
        [--alike NAME=NAME...] [--walks N] [--steps N] [--from N] [--lanes N] [--jobs N] [--wrap COMMAND] [CASE...]

A walk begins with the project of three cases, of those that are named or of all, built. In each step it makes one change more to
the sources as they were at first, or takes one of its changes back, so that at most `HELD` hold at once, and builds. So a program
has results of many states to choose from, some of which failed. A change is one that `losses.drops` makes, or two imports change
places, a command moves to another module or comes there too, a number is another one, a definition is made private or protected,
an import has another form, a module gets the `module` header or loses it, or is strict, or reads the clock, or it imports one more
of another case.
Many of these fail, and then the same modules have to fail as from
nothing.

The programs are those of `run_edits.py`. A walk is the same whenever it is made again with its number and the same cases. After a
step that left something wrong the sources before and after it are in DIR/wrong, and the walk goes on from a build from nothing.
It fails if that happens to a program that is no control, if a control neither does it nor is unlike a program that it is to be
alike, or if no module was kept.

`--alike` names two programs that have to compile the same modules in each step, such as one that remembers what earlier builds
asked, and one that does not. Where one of them is a control, they have to differ somewhere, or the comparison shows nothing.
"""

import argparse
import concurrent.futures
import dataclasses
import json
import pathlib
import queue
import random
import re
import shutil
import sys

import losses
from run_edits import LAKE, Lane, complaints, named

HELD = 5
IMPORTS = re.compile(r"^((?:(?:public )?(?:meta )?import .*\n)+)", re.M)
FORMS = ("import ", "public import ", "import all ", "public meta import ", "meta import ")


@dataclasses.dataclass(frozen=True)
class Change:
    """What stands in one module for something else, and what comes to the end of another one, if anything does."""

    module: str
    old: str
    new: str
    to: str | None = None

    def do(self, texts):
        if self.old not in texts[self.module]:
            return
        texts[self.module] = texts[self.module].replace(self.old, self.new, 1)
        if self.to:
            texts[self.to] += self.old

    def __str__(self):
        return f"{self.module}: {self.old.strip()!r} is {self.new.strip()!r}" + (f", and is in {self.to}" if self.to else "")


def changes(case):
    """All that can change in the modules of a case that others import."""
    texts = case.modules
    imported = {found[2] for text in texts.values() for found in losses.IMPORT.finditer(text)}
    for what, module, left in losses.drops(texts):
        text = texts[module]
        start = next((k for k, (a, b) in enumerate(zip(text, left)) if a != b), len(left))
        lost = text[start : start + len(text) - len(left)]
        # enough of what follows to find the same place again
        after = text[start + len(lost) :][:12]
        yield Change(module, lost + after, after)
        if what.startswith(f"{module} loses") and lost.endswith("\n") and not re.match(r"(public |meta )*import |module\b", lost):
            for other in sorted(imported - {module}):
                if other in texts:
                    yield Change(module, lost, "", other)
                    yield Change(module, lost, lost, other)
    for module, text in texts.items():
        if module in imported:
            for found in re.finditer(r"\b\d+\b", text):
                yield Change(module, text[found.start() : found.end() + 8], str(int(found[0]) + 4) + text[found.end() : found.end() + 8])
            for found in re.finditer(r"^(?:public )?(def|theorem) .*", text, re.M):
                plain = found[0].removeprefix("public ")
                for word in ("private ", "protected "):
                    yield Change(module, found[0], word + plain)
        lines = [line for block in IMPORTS.findall(text) for line in block.splitlines(keepends=True)]
        for a, b in zip(lines, lines[1:]):
            yield Change(module, a + b, b + a)
        for line in lines if text.startswith("module\n") else []:
            form = next(form for form in sorted(FORMS, key=len, reverse=True) if line.startswith(form))
            for other in FORMS:
                if other != form:
                    yield Change(module, line, other + line.removeprefix(form))


def surroundings(case):
    """What can change in a module that decides which things count of the modules below it, and one of those things."""
    for module, text in case.modules.items():
        begins = text[:24]
        yield Change(module, begins, begins.removeprefix("module\n") if begins.startswith("module\n") else "module\n" + begins)
        if block := IMPORTS.search(text):
            yield Change(module, block[1], block[1] + "\nset_option usage.strict true\n")
        ends, name = text[-24:], re.sub(r"\W", "", module)
        yield Change(module, ends, f"{ends}\n{'public ' * text.startswith('module')}def tick{name} : BaseIO Nat := IO.monoNanosNowUnobserved\n")


def more_imports(case, before):
    """The modules of the cases `before` that each module of this one can import too, so that no import goes round in a circle."""
    for module, text in case.modules.items():
        block = IMPORTS.search(text)
        for other in before if block else []:
            for name, source in other.modules.items():
                if text.startswith("module\n") <= source.startswith("module\n"):
                    line = f"import {other.library}.{name}\n"
                    yield Change(module, block[1], line + block[1])
                    yield Change(module, block[1], block[1] + line)


class Walk:
    def __init__(self, number, steps, names=()):
        self.number, self.steps, self.random = number, steps, random.Random(number)
        usable = [case for case in losses.CASES.values() if not case.lakefile and (not names or case.name in names)]
        self.cases = self.random.sample(usable, min(3, len(usable)))
        self.all = {case.name: sorted(set(changes(case)), key=str) for case in self.cases}
        self.surroundings = {case.name: sorted(set(surroundings(case)), key=str) for case in self.cases}
        self.imports = {case.name: sorted(set(more_imports(case, self.cases[:k])), key=str) for k, case in enumerate(self.cases)}
        self.held = []

    def step(self, failed):
        """Makes one change more, or takes one back, which it does more often after a build that `failed`: what stands above a
        module that fails is never reached, and shows nothing."""
        if self.held and (len(self.held) == HELD or self.random.random() < (0.75 if failed else 0.3)):
            self.held.pop(self.random.randrange(len(self.held)))
            return
        which = self.random.random()
        kind = self.imports if which < 0.2 else self.surroundings if which < 0.55 else self.all
        case = self.random.choice([case for case in self.cases if kind[case.name]] or [None])
        if case:
            self.held.append((case.name, self.random.choice(kind[case.name])))

    def texts(self):
        """The project as it is now."""
        given = []
        for case in self.cases:
            texts = dict(case.modules)
            for name, change in self.held:
                if name == case.name:
                    change.do(texts)
            given.append(dataclasses.replace(case, modules=texts))
        return given

    def says(self):
        return [f"{name}, {change}" for name, change in self.held]


def write(cases, root):
    """Makes the sources of `root` these cases, and leaves each file alone that is the same."""
    fresh = root.with_name(root.name + ".new")
    shutil.rmtree(fresh, ignore_errors=True)
    losses.write_project(cases, fresh)
    for path in fresh.rglob("*"):
        target = root / path.relative_to(fresh)
        if path.is_file() and not (target.exists() and target.read_text() == path.read_text()):
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(path.read_text())
    shutil.rmtree(fresh)


def walk(lane, number, options, work):
    """What each program did in one walk, and each step that left something wrong."""
    one = Walk(number, options.steps, options.cases)
    write_to = lambda cases: lambda root: write(cases, root)
    counts = {program.name: {"steps": 0, "ran": 0, "kept": 0, "compared": 0, "failed": 0} for program in lane.programs}
    wrong, broken, before, failed, unlike = [], set(), one.texts(), False, []
    for program in lane.programs:
        program.clear()
        write(before, program.tree)
        program.build()
    for step in range(options.steps):
        one.step(failed)
        now = one.texts()
        fresh = lane.from_nothing(write_to(now))
        failed = bool(fresh.exit)
        if fresh.stopped():
            return {"walk": number, "unknown": f"step {step}, {one.says()}: from nothing {fresh.stopped()}"}
        ran, was_broken = {}, set(broken)
        for program in lane.programs:
            if program.name in broken:
                program.clear()
                write(before, program.tree)
                program.build()
                broken.discard(program.name)
            write(now, program.tree)
            ours = program.build()
            reached = fresh.parts.keys() | {module for module, parts in ours.parts.items() if "errors" in parts}
            differs = {module: sorted(part for part in ours.parts.get(module, {}).keys() | fresh.parts.get(module, {}).keys()
                                      if ours.parts.get(module, {}).get(part) != fresh.parts.get(module, {}).get(part))
                       for module in reached if ours.parts.get(module) != fresh.parts.get(module)}
            ran[program.name] = sorted(ours.ran)
            count = counts[program.name]
            count["steps"] += 1
            count["ran"] += len(ours.ran)
            count["kept"] += len(fresh.given() - ours.ran.keys())
            count["compared"] += sum(len(parts) for parts in fresh.parts.values())
            count["failed"] += failed
            if differs or ours.stopped() or (ours.has is not None and ours.has != fresh.given()):
                broken.add(program.name)
                place = work / "wrong" / f"{program.name}-{number}-{step}"
                losses.write_project(before, place / "before")
                losses.write_project(now, place / "after")
                wrong.append({"program": program.name, "walk": number, "step": step, "changes": one.says(), "differs": differs, "ran": ours.ran, "kept wrongly": sorted(differs.keys() - ours.ran.keys()),
                              "stopped": ours.stopped(), "it said": complaints(ours.said) if ours.exit else "", "from nothing": complaints(fresh.said) if fresh.exit else ""})
        # one that began anew in this step has another past than the other one
        for a, b in options.alike:
            if ran[a] != ran[b] and not {a, b} & was_broken:
                unlike.append({"programs": [a, b], "step": step, "changes": one.says(), a: ran[a], b: ran[b]})
        before = now
    return {"walk": number, "cases": [case.name for case in one.cases], "counts": counts, "wrong": wrong, "unlike": unlike}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("work", "toolchain"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--lake", nargs="+", choices=[*LAKE, "none"], default=["lake"])
    for name in ("program", "control"):
        parser.add_argument(f"--{name}", type=named, action="append", default=[], metavar="NAME=COMMAND")
    parser.add_argument("--alike", type=lambda text: tuple(text.split("=")), action="append", default=[], metavar="NAME=NAME")
    parser.add_argument("--wrap", default="")
    for name, usual in (("jobs", 4), ("lanes", 1), ("walks", 20), ("steps", 20), ("from", 0)):
        parser.add_argument(f"--{name}", type=int, default=usual)
    parser.add_argument("cases", nargs="*", metavar="CASE")
    options = parser.parse_args()
    if unknown := set(options.cases) - losses.CASES.keys():
        sys.exit(f"there is no case {sorted(unknown)}")
    options.programs = {name: [*LAKE[name], "lake", "build", "-v"] for name in options.lake if name != "none"} | dict(options.program) | dict(options.control)
    if unknown := {name for pair in options.alike for name in pair} - options.programs.keys():
        sys.exit(f"there is no program {sorted(unknown)}")
    work = pathlib.Path(options.work).resolve()
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    lanes = queue.SimpleQueue()
    for number in range(options.lanes):
        lanes.put(Lane(options, number))

    def run(number):
        lane = lanes.get()
        try:
            return walk(lane, number, options, work)
        finally:
            lanes.put(lane)

    rows = []
    first = getattr(options, "from")
    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        for done in concurrent.futures.as_completed([pool.submit(run, number) for number in range(first, first + options.walks)]):
            row = done.result()
            rows.append(row)
            (work / "walks.json").write_text(json.dumps(rows, indent=1, ensure_ascii=False))
            print(f"walk {row['walk']}: {row['unknown']}" if "unknown" in row else f"walk {row['walk']}, {row['cases']}: {row['counts']}", flush=True)
            for one in row.get("wrong", []):
                print(f"    WRONG, {one['program']}, step {one['step']}: kept wrongly {one['kept wrongly']}; differs {one['differs']}; {one['changes']}", flush=True)
            for one in row.get("unlike", []):
                a, b = one["programs"]
                print(f"    UNLIKE, {a} and {b}, step {one['step']}: {one[a]}, {one[b]}; {one['changes']}", flush=True)
    unknown = [row["walk"] for row in rows if "unknown" in row]
    print(f"{len(rows)} walks, not judged {unknown}")
    good = not unknown
    for name in options.programs:
        total = {key: sum(row["counts"][name][key] for row in rows if "counts" in row) for key in ("steps", "ran", "kept", "compared", "failed")}
        wrong = [(one["walk"], one["step"]) for row in rows for one in row.get("wrong", []) if one["program"] == name]
        print(f"{name}: {total}; {'a control, ' if name in dict(options.control) else ''}wrong after {len(wrong)} steps: {wrong[:40]}")
        differs = any(name in one["programs"] for row in rows for one in row.get("unlike", []))
        good &= total["kept"] > 0 and (bool(wrong) or differs if name in dict(options.control) else not wrong)
    for a, b in options.alike:
        steps = sum(row["counts"][a]["steps"] for row in rows if "counts" in row)
        many = [(row["walk"], one["step"]) for row in rows for one in row.get("unlike", []) if one["programs"] == [a, b]]
        is_control = bool({a, b} & dict(options.control).keys())
        print(f"{a} and {b}: {'a control, ' if is_control else ''}not alike in {len(many)} of {steps} steps: {many[:40]}")
        good &= steps > 0 and bool(many) == is_control
    return 0 if good else 1


if __name__ == "__main__":
    sys.exit(main())
