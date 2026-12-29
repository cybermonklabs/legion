#!/usr/bin/env python3
"""What a build leaves when the program is ended while a module compiles.

    signals.py --work DIR --toolchain DIR --program COMMAND [--signal NAME...] [--jobs N]

A project of one slow module and four quick ones. The program is started, and the signal is sent once a quick module has its
file and the slow one has not: so some modules have ended and one really runs. Then, for each signal:

- the program ends by that signal, not with a status of its own;
- it leaves no compile of its own behind that goes on writing into the build;
- the directory is free for the next program at once, and
- the next build, run to its end, leaves what a build from nothing leaves, and compiles only what has no result.

SIGKILL can not be handled, and is here for that reason: it says what the program leaves where it has no word in the matter.
The last case sends the signal to the whole process group, as a terminal does, so the compiles get it too.
"""

import argparse
import json
import os
import pathlib
import shutil
import signal
import subprocess
import sys
import time

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from run_edits import built  # noqa: E402

QUICK = 4
SLOW_MS = 6000
MODULES = {
    "Slow": f'import Lean.Elab.Command\nopen Lean Elab Command\nrun_cmd do\n  IO.sleep {SLOW_MS}\ndef slow : Nat := 1\n',
    **{f"Fast{number}": f"def fast{number} : Nat := {number}\n" for number in range(QUICK)},
}
LAKEFILE = 'name = "signals"\ndefaultTargets = ["Signals"]\n\n[[lean_lib]]\nname = "Signals"\n'


def project(tree):
    """Writes the project, as it is for every case."""
    shutil.rmtree(tree, ignore_errors=True)
    (tree / "Signals").mkdir(parents=True)
    for name, text in MODULES.items():
        (tree / "Signals" / f"{name}.lean").write_text(text)
    (tree / "Signals.lean").write_text("".join(f"import Signals.{name}\n" for name in MODULES))
    (tree / "lakefile.toml").write_text(LAKEFILE)
    (tree / "lean-toolchain").write_text("the toolchain comes from the variables\n")


def places(tree):
    """The file that each module leaves, by its name."""
    lib = tree / ".lake/build/lib/lean/Signals"
    return {name: lib / f"{name}.olean" for name in MODULES}


class Case:
    """One program under one tree, with its own store."""

    def __init__(self, work, name, command, toolchain, jobs):
        self.dir = pathlib.Path(work) / name
        self.tree, self.store, self.cache = (self.dir / part for part in ("tree", "store", "cache"))
        self.words = command.split()
        self.jobs = str(jobs)
        self.env = {
            "HOME": str(self.dir),
            "PATH": f"{toolchain}/bin:/usr/local/bin:/usr/bin:/bin",
            "LEAN_SYSROOT": str(toolchain),
            "LAKE_ARTIFACT_CACHE": "false",
            "LAKE_USAGE_FIRST_QUESTIONS": "1",
            "LAKE_CACHE_DIR": str(self.cache),
            "TMPDIR": os.environ.get("TMPDIR", "/tmp"),
        }
        self.dir.mkdir(parents=True, exist_ok=True)
        project(self.tree)

    def command(self):
        fields = {"root": self.tree, "store": self.store, "cache": self.cache, "jobs": self.jobs}
        return [word.format(**fields) for word in self.words]

    def start(self, group=False):
        """Starts a build and gives the process. With `group` it gets a process group of its own, so a signal can go to all."""
        return subprocess.Popen(
            self.command(),
            cwd=self.tree,
            env=self.env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            start_new_session=group,
        )

    def whole(self, seconds=300):
        """Runs a build to its end."""
        done = subprocess.run(self.command(), cwd=self.tree, env=self.env, capture_output=True, text=True, timeout=seconds)
        return done


def halfway(files, seconds=120):
    """Waits until a quick module has its file and the slow one has none. Gives the names that are there."""
    until = time.monotonic() + seconds
    while time.monotonic() < until:
        there = {name for name, path in files.items() if path.exists()}
        if there - {"Slow"} and "Slow" not in there:
            return there
        if "Slow" in there:
            raise SystemExit("the slow module ended before the signal: the test says nothing")
        time.sleep(0.02)
    raise SystemExit("no module ended within the time: the test says nothing")


def from_nothing(case, work, toolchain, jobs):
    """What a build of the same sources from nothing leaves."""
    other = Case(work, f"{case.dir.name}-from-nothing", " ".join(case.words), toolchain, jobs)
    done = other.whole()
    if done.returncode != 0:
        raise SystemExit(f"the build from nothing ended with {done.returncode}: {done.stdout}{done.stderr}")
    return built(other.tree)


def report(name, is_right, words):
    print(f"    {'ok  ' if is_right else 'WRONG'} {name}: {words}")
    return is_right


def one(work, command, toolchain, jobs, which, to_group):
    """One case: start, signal, and what the next build then gives."""
    name = f"{which.name.lower()}{'-group' if to_group else ''}"
    print(f"== {name}")
    case = Case(work, name, command, toolchain, jobs)
    files = places(case.tree)
    process = case.start(group=to_group)
    ended = halfway(files)
    if to_group:
        os.killpg(process.pid, which)
    else:
        process.send_signal(which)
    try:
        process.wait(timeout=60)
    except subprocess.TimeoutExpired:
        process.kill()
        return report(name, False, "the program did not end within 60 s of the signal")
    status = process.returncode
    # Anything the program left running goes on writing: the slow module's file would appear now.
    time.sleep(SLOW_MS / 1000 + 2)
    orphan = files["Slow"].exists()
    is_right = report(name, status == -which.value, f"it ended with {status}, and {-which.value} is the signal")
    is_right &= report(name, not orphan, f"a compile of the killed run {'went on and wrote Slow' if orphan else 'wrote nothing more'}")
    again = case.whole()
    is_right &= report(name, again.returncode == 0, f"the next build ended with {again.returncode}")
    after = built(case.tree)
    nothing = from_nothing(case, work, toolchain, jobs)
    same = after == nothing
    other = sorted(set(after) ^ set(nothing)) or sorted(k for k in after if after[k] != nothing.get(k))
    is_right &= report(name, same, "the next build leaves what a build from nothing leaves" if same else f"other files: {other[:4]}")
    kept = sum(1 for line in again.stdout.splitlines() if line.startswith("kept"))
    is_right &= report(name, kept >= 1, f"{kept} modules were kept in the next build, of {len(ended)} that had ended")
    return is_right


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--work", required=True)
    parser.add_argument("--toolchain", required=True)
    parser.add_argument("--program", required=True, help="the command, with {root} {store} {cache} {jobs}")
    parser.add_argument("--jobs", type=int, default=2)
    parser.add_argument("--signal", action="append", default=[])
    options = parser.parse_args()
    which = [getattr(signal, name) for name in options.signal] or [signal.SIGINT, signal.SIGTERM, signal.SIGHUP, signal.SIGKILL]
    work = pathlib.Path(options.work).resolve()
    work.mkdir(parents=True, exist_ok=True)
    right = [one(work, options.program, pathlib.Path(options.toolchain).resolve(), options.jobs, one_signal, False) for one_signal in which]
    right.append(one(work, options.program, pathlib.Path(options.toolchain).resolve(), options.jobs, signal.SIGINT, True))
    print(json.dumps({"cases": len(right), "right": sum(right)}))
    return 0 if all(right) else 1


if __name__ == "__main__":
    sys.exit(main())
