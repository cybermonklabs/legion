#!/usr/bin/env python3
"""Two checkouts of the garden that share one store: whether what one of them leaves there makes the other wrong.

    two_checkouts.py --work DIR --toolchain DIR --program NAME=COMMAND [--control NAME=COMMAND] [--lanes N] [EDIT...]

First checkout 1 builds the garden, then checkout 2, which must take some modules from the store. Then, for each edit E of the
garden, in the files that E changes:

| Step | Checkout 1 | Checkout 2 | Built |
| 1 | E | the start | 1 |
| 2 | E | the start, and a comment at the end of each of these files | 2 |
| 3 | E | the start, and a definition there instead | 2 |
| 4 | E | the start | 2 |
| 5 | E | E too | 2 |
| 6 | E, and another definition | E, and another comment | both at the same time |
| 7 | as in step 6 | the sources of checkout 1 | 2 |

After each step the checkout that was built must be what a build from nothing of its sources gives. In the other one, each file
that changed during the step must be that too. A step in which the two builds did not overlap is not judged. A control must be
found; and so must a file that this test itself changes in the other checkout, which shows that it looks there.
"""

import argparse
import concurrent.futures
import pathlib
import queue
import shutil
import subprocess
import sys
import time

import edits
from run_edits import HERE, Lane, built, edit_tree, named, sources

# Edits that change the sources alone, after which most modules are kept, each for another reason
SHARED = ("body", "proof", "simp", "instance", "macro", "private-body", "compiler-rule", "read-file", "late")


def add(kind, number):
    """A step that adds a comment or a definition at the end of these files. In a file that is not Lean it is other text."""

    def step(root, paths):
        for place, path in enumerate(paths):
            file = root / path
            text = f"\n-- the {kind} {number}\n" if kind == "comment" or file.suffix != ".lean" else f"\ndef gardenShared{number}_{place} : Nat := {number}\n"
            file.write_text(file.read_text() + text)

    return step


def states(name, root):
    """The sources of each state of a checkout, by its name."""
    shutil.rmtree(root, ignore_errors=True)
    shutil.copytree(HERE / "garden", root)
    now = lambda: {path.relative_to(root): text for path, text in sources(root).items()}
    start = now()
    edits.apply(edits.EDITS[name][1], root)
    edited = now()
    paths = sorted(path for path, text in edited.items() if start.get(path) != text)

    def after(base, step):
        for path in now().keys() - base.keys():
            (root / path).unlink()
        for path, text in base.items():
            (root / path).write_text(text)
        step(root, [path for path in paths if path in base])
        return now()

    return {
        "start": start,
        "E": edited,
        "start and a comment": after(start, add("comment", 1)),
        "start and a definition": after(start, add("definition", 2)),
        "E and a definition": after(edited, add("definition", 3)),
        "E and a comment": after(edited, add("comment", 4)),
    }


# the state of each checkout, and which of them are built
STEPS = [
    ("E", "start", (0,)),
    ("E", "start and a comment", (1,)),
    ("E", "start and a definition", (1,)),
    ("E", "start", (1,)),
    ("E", "E", (1,)),
    ("E and a definition", "E and a comment", (0, 1)),
    ("E and a definition", "E and a definition", (1,)),
]


def put(state, tree):
    edit_tree([], tree, {tree / path: text for path, text in state.items()})


def digests(tree):
    return {file: one for file, one in built(tree).items()}


class Two:
    """One program with two checkouts and one store."""

    def __init__(self, options, name, command, work):
        self.name, self.dir = name, work / name
        self.both = [Lane(argparse.Namespace(**vars(options) | {"work": str(self.dir / f"checkout-{k}"), "programs": {name: command}}), 0).programs[0] for k in (1, 2)]
        for one in self.both:
            one.store, one.cache = self.dir / "store", self.dir / "store/cache"

    def begin(self, start):
        """Builds both, and says why the test can't begin, if it can't."""
        shutil.rmtree(self.dir / "store", ignore_errors=True)
        for one in self.both:
            shutil.rmtree(one.tree, ignore_errors=True)
            one.tree.mkdir(parents=True)
            put(start, one.tree)
        first, second = (one.build() for one in self.both)
        if first.exit or second.exit:
            return f"the garden is not built: {(first.said if first.exit else second.said)[-600:]}"
        if first.parts != second.parts:
            return "the two checkouts are not the same at the start"
        if not second.restored:
            return "checkout 2 took nothing from the store"
        self.taken = len(second.restored)
        # with the links that a program may make between the store and the checkouts
        subprocess.run(["cp", "-a", self.dir, self.dir.with_name(f"{self.name}-base")], check=True)
        return None

    def again(self):
        shutil.rmtree(self.dir)
        subprocess.run(["cp", "-a", self.dir.with_name(f"{self.name}-base"), self.dir], check=True)

    def step(self, state, fresh, which, tamper):
        """What is wrong after a step, what it compiled, and why it can't be judged, if it can't."""
        for one, name in zip(self.both, state, strict=True):
            put(fresh[name][0], one.tree)
        before = [digests(one.tree) for one in self.both]
        times = {}

        def build(k):
            began = time.monotonic()
            done = self.both[k].build()
            times[k] = began, time.monotonic()
            return done

        with concurrent.futures.ThreadPoolExecutor(2) as pool:
            builds = dict(zip(which, pool.map(build, which), strict=True))
        if tamper:
            file = next((self.both[0].tree / ".lake").rglob("Num.ilean"))
            text = file.read_bytes()
            file.unlink()
            file.write_bytes(text + b" ")
        unknown = [f"checkout {k + 1}: {why}" for k, one in builds.items() if (why := one.stopped())]
        if len(which) == 2 and not max(began for began, _ in times.values()) < min(ended for _, ended in times.values()):
            unknown.append("the two builds did not run at the same time")
        wrong = {}
        for k, one in enumerate(self.both):
            right, after = fresh[state[k]][1], digests(one.tree)
            if k in builds:
                ours = builds[k]
                reached = right.parts.keys() | {module for module, parts in ours.parts.items() if "errors" in parts}
                differs = {module for module in reached if ours.parts.get(module) != right.parts.get(module)}
                if ours.has is not None:
                    differs |= ours.has ^ right.given()
                wrong |= {f"checkout {k + 1}, {module}": "compiled" if module in ours.ran else "KEPT WRONGLY" for module in sorted(differs)}
                # what was read while the other build may still have run
                late = {file for file in after.keys() | ours.raw["built"].keys() if after.get(file) != ours.raw["built"].get(file)}
            else:
                late = {file for file in after.keys() | before[k].keys() if after.get(file) != before[k].get(file)}
            wrong |= {f"checkout {k + 1}, {file}": "CHANGED BY THE OTHER BUILD" for file in sorted(late) if after.get(file) != right.raw["built"].get(file)}
        return wrong, {k: one for k, one in builds.items()}, unknown


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("work", "toolchain"):
        parser.add_argument(f"--{name}", required=True)
    for name in ("program", "control"):
        parser.add_argument(f"--{name}", type=named, action="append", default=[], metavar="NAME=COMMAND")
    parser.add_argument("--wrap", default="")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=1)
    parser.add_argument("edits", nargs="*", metavar="EDIT")
    options = parser.parse_args()
    if unknown := set(options.edits) - edits.EDITS.keys():
        sys.exit(f"there is no edit {sorted(unknown)}")
    programs, controls = dict(options.program) | dict(options.control), dict(options.control)
    options.programs = {}
    work = pathlib.Path(options.work).resolve()
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    lanes = queue.SimpleQueue()
    for number in range(options.lanes):
        lanes.put(number)

    def run(name):
        number = lanes.get()
        dir, rows = work / f"lane-{number}", []
        try:
            nothing = Lane(argparse.Namespace(**vars(options) | {"work": str(dir / "nothing")}), 0)
            all_of = states(name, dir / "sources")
            fresh = {state: (texts, nothing.from_nothing(lambda tree, texts=texts: put(texts, tree))) for state, texts in all_of.items()}
            for program, command in programs.items():
                two = Two(options, program, command, dir)
                if why := two.begin(all_of["start"]):
                    rows.append((program, "before the edit", {}, {}, [why], ""))
                    continue
                for step, (one, other, which) in enumerate(STEPS, 1):
                    wrong, builds, unknown = two.step((one, other), fresh, which, False)
                    rows.append((program, step, wrong, {k: (len(b.ran), len(b.restored)) for k, b in builds.items()}, unknown, f"checkout 2 took {two.taken} at the start"))
                    if wrong and program not in controls:
                        # what it left, for whoever looks for the reason
                        shutil.copytree(two.dir, work / "wrong" / f"{name}-{program}-{step}", symlinks=True)
                if program not in controls:
                    two.again()
                    wrong, _, unknown = two.step(("E", "start and a comment"), fresh | {"E": fresh["start"]}, (1,), True)
                    rows.append((program, "changed by this test", wrong, {}, unknown, ""))
                shutil.rmtree(dir / program)
                shutil.rmtree(dir / f"{program}-base")
        finally:
            lanes.put(number)
        return name, rows

    all_rows = []
    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        for done in concurrent.futures.as_completed([pool.submit(run, name) for name in options.edits or SHARED]):
            name, rows = done.result()
            all_rows += [(name, *row) for row in rows]
            for program, step, wrong, counts, unknown, more in rows:
                said = "; ".join(f"checkout {k + 1}: {ran} compiled, {back} put back" for k, (ran, back) in counts.items())
                print(f"{name}, {program}, step {step}: {said}: {'NOT JUDGED, ' + '; '.join(unknown) if unknown else wrong or 'equal'} {more if step == 1 else ''}"[:1500], flush=True)
    good = True
    for program in programs:
        mine = [row for row in all_rows if row[1] == program and row[2] != "changed by this test"]
        unknown = [(name, step) for name, _, step, _, _, why, _ in mine if why]
        wrong = [(name, step) for name, _, step, found, _, why, _ in mine if found and not why]
        shown = [row[0] for row in all_rows if row[1] == program and row[2] == "changed by this test" and any("CHANGED" in said for said in row[3].values())]
        print(f"{program}: {len(mine)} steps, not judged {unknown}, wrong {wrong}" + ("; a control" if program in controls else f"; it saw what this test changed in {len(shown)} of {len({row[0] for row in mine})} edits"))
        good &= bool(mine) and not unknown and (bool(wrong) if program in controls else not wrong and len(shown) == len({row[0] for row in mine}))
    return 0 if good else 1


if __name__ == "__main__":
    sys.exit(main())
