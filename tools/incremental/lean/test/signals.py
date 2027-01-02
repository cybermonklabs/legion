#!/usr/bin/env python3
"""What a build leaves when the program is ended while a module compiles.

    signals.py --work DIR --toolchain DIR --program COMMAND [--jobs N] [CASE...]

The project has one slow module, four quick ones, and one that imports them all. The program is started, and it is ended once a
quick module has its file while the `lean` of the slow one runs. The cases:

- `sigint`, `sigterm`, `sighup`, `sigkill`: the signal goes to the program alone. The next build begins at once, so that it runs
  beside the `lean` that the program left.
- `sigint-group`: the signal goes to the whole process group, as a terminal sends it. No `lean` may be left.
- `held`: the program gets SIGKILL, and the `lean` that it left is stopped before it writes. The source of the slow module
  changes, a new build runs to its end, and only then the old `lean` goes on. It has another result than the new one, so a file
  of it in the build would show.

In each case the program has to end by that signal, and the next build has to end well and to leave what a build from nothing
leaves, also once the old `lean` has ended. A case in which no `lean` ran when the signal was sent says nothing, and the test ends
with UNKNOWN.

A `lean` whose program is gone runs to its end, as it does with Lake. It writes in a directory of its own, from which only its
program moves files into the build. The next build removes that directory, and the old `lean` then ends without a place to write to.
What a kill loses is work and never rightness: the records of modules that ended wait up to 60 s for the engine's next write, so the
next build may compile them again. How many modules it kept is therefore printed, and no number is demanded.

With --control, `held` puts what the old `lean` would have written into the build, as a leftover would whose file got there, and the
test has to fail: that shows that the comparison sees such a file.
"""

import argparse
import os
import pathlib
import shutil
import signal
import subprocess
import sys
import time

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from run_edits import built, compare, settings  # noqa: E402

SLOW = "import Lean.Elab.Command\nopen Lean Elab Command\nrun_cmd do\n  IO.sleep 10000\ndef slow : Nat := {}\n"
QUICK = [f"Fast{number}" for number in range(4)]
SIGNALS = {name.lower(): getattr(signal, name) for name in ("SIGINT", "SIGTERM", "SIGHUP", "SIGKILL")}
CASES = [*SIGNALS, "sigint-group", "held"]
CONTROL = False


def unknown(why):
    raise SystemExit(f"UNKNOWN: {why}")


def until(what, found, seconds=180):
    """Waits until `found` gives something, and gives that."""
    end = time.monotonic() + seconds
    while not (there := found()):
        if time.monotonic() > end:
            unknown(f"{what} did not come within {seconds} s")
        time.sleep(0.02)
    return there


class Case:
    """A project with its own store, and what is found of it."""

    def __init__(self, options, name):
        self.name, self.is_right = name, True
        self.dir = pathlib.Path(options.work).resolve() / name
        self.tree = self.dir / "tree"
        self.lib = self.tree / ".lake/build/lib/lean/Signals"
        shutil.rmtree(self.dir, ignore_errors=True)
        (self.tree / "Signals").mkdir(parents=True)
        self.write_slow(1)
        for number, module in enumerate(QUICK):
            (self.tree / f"Signals/{module}.lean").write_text(f"def fast{number} : Nat := {number}\n")
        (self.tree / "Signals.lean").write_text("".join(f"import Signals.{module}\n" for module in ["Slow", *QUICK]))
        (self.tree / "lakefile.toml").write_text('name = "signals"\ndefaultTargets = ["Signals"]\n\n[[lean_lib]]\nname = "Signals"\n')
        toolchain = pathlib.Path(options.toolchain).resolve()
        fields = {"root": self.tree, "store": self.dir / "store", "cache": self.dir / "cache", "jobs": options.jobs}
        self.command = [word.format(**fields) for word in options.program.split()]
        self.env = settings(
            HOME=str(self.dir), PATH=f"{toolchain}/bin:/usr/local/bin:/usr/bin:/bin", LEAN_SYSROOT=str(toolchain), LAKE_ARTIFACT_CACHE="false"
        )

    def write_slow(self, number):
        (self.tree / "Signals/Slow.lean").write_text(SLOW.format(number))

    def say(self, is_right, words):
        self.is_right &= is_right
        print(f"    {'ok   ' if is_right else 'WRONG'} {words}", flush=True)

    def build(self):
        """Runs a build to its end, and gives the lines about what it kept."""
        done = subprocess.run(self.command, cwd=self.tree, env=self.env, capture_output=True, text=True, timeout=600)
        self.say(done.returncode == 0, f"the build ended with {done.returncode}" + ("" if done.returncode == 0 else f": {done.stdout}{done.stderr}"))
        return [line for line in done.stdout.splitlines() if line.startswith("kept")]

    def compiles(self):
        """The `lean` processes that compile the slow module of this project, by number."""
        found = []
        for entry in pathlib.Path("/proc").glob("[0-9]*"):
            try:
                words = (entry / "cmdline").read_bytes().decode(errors="replace").split("\0")
            except OSError:
                continue
            if pathlib.Path(words[0]).name == "lean" and any(word.startswith(f"{self.tree}/") and "/Slow." in word for word in words):
                found.append(int(entry.name))
        return found

    def end_halfway(self, which, to_group=False):
        """Starts a build, and sends the signal once a quick module has its file while the slow one compiles. Gives the `lean`
        processes that ran then."""
        began = time.monotonic()
        out = (self.dir / "ended.log").open("w")
        # A shell starts what runs in the background with SIGINT ignored, and that passes on to each program below it.
        default = lambda: [signal.signal(one, signal.SIG_DFL) for one in SIGNALS.values() if one != signal.SIGKILL]
        program = subprocess.Popen(
            self.command, cwd=self.tree, env=self.env, stdout=out, stderr=out, start_new_session=True, preexec_fn=default
        )
        halfway = lambda: any((self.lib / f"{module}.olean").exists() for module in QUICK) and self.compiles()
        ran = until("a moment at which one module has ended and the slow one compiles", halfway)
        (os.killpg if to_group else os.kill)(program.pid, which)
        status = program.wait(timeout=60)
        if (self.lib / "Slow.olean").exists():
            left = [path.name for path in sorted(self.tree.glob(".lake/build/leanplug/*"))]
            unknown(f"the slow module had ended before the signal came: {len(ran)} `lean` ran, {time.monotonic() - began:.1f} s"
                    f" from the start to the signal, the stage directories are {left}, the program said"
                    f" {(self.dir / 'ended.log').read_text()[-400:]!r}")
        self.say(status == -which, f"the program ended by signal {-status}" if status < 0 else f"the program ended with status {status}")
        return ran

    def same(self, nothing, when):
        other = compare(built(self.tree), nothing)
        self.say(not other, f"{when} the files are those of a build from nothing" if not other else f"{when} other files: {other}")


def state(pid):
    try:
        return pathlib.Path(f"/proc/{pid}/stat").read_text().rpartition(")")[2].split()[0]
    except OSError:
        return None


def from_nothing(options, number):
    case = Case(options, f"nothing-{number}")
    case.write_slow(number)
    case.build()
    found = built(case.tree)
    if not case.is_right or not any("Slow" in name for name in found):
        unknown("the build from nothing left no slow module")
    return found


def signalled(case, nothing, which, to_group):
    ran = case.end_halfway(which, to_group)
    if to_group:
        time.sleep(1)
        case.say(not case.compiles(), f"{len(case.compiles())} of {len(ran)} `lean` left")
    else:
        print(f"          {len(case.compiles())} of {len(ran)} `lean` left when the next build began")
    kept = case.build()
    print(f"          it kept {len(kept)} modules")
    until("the end of the old `lean`", lambda: not case.compiles())
    case.same(nothing, "once no `lean` is left")


def held(case, nothing):
    ran = case.end_halfway(signal.SIGKILL)
    left = case.compiles()
    if not left:
        unknown(f"none of {len(ran)} `lean` was left, so there is nothing to hold")
    for pid in left:
        os.kill(pid, signal.SIGSTOP)
    until("the stop of the old `lean`", lambda: all(state(pid) == "T" for pid in left))
    stages = [path.parent for path in case.tree.glob(".lake/build/leanplug/*Slow.*/Slow.setup.json")]
    if len(stages) != 1 or (stages[0] / "Slow.olean").exists():
        unknown(f"the old `lean` has written already, or its directory is not the only one: {stages}")
    case.write_slow(2)
    case.build()
    if [state(pid) for pid in left] != ["T"] * len(left):
        unknown("the old `lean` did not stay stopped while the new build ran")
    case.say(not stages[0].exists(), "the new build removed the directory of the old `lean`")
    case.same(nothing, "while the old `lean` is stopped")
    for pid in left:
        os.kill(pid, signal.SIGCONT)
    until("the end of the old `lean`", lambda: not case.compiles())
    case.say(not stages[0].exists(), "the old `lean` left nothing")
    if CONTROL:
        # What a leftover would leave whose file got into the build: the check has to see it.
        shutil.copyfile(case.dir.with_name("nothing-1") / case.lib.relative_to(case.dir) / "Slow.olean", case.lib / "Slow.olean")
    case.same(nothing, "after the old `lean` ended")
    kept = case.build()
    case.say(len(kept) == len(QUICK) + 2, f"a build where nothing changed keeps {len(kept)} of {len(QUICK) + 2} modules")
    case.same(nothing, "after that build")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--work", required=True)
    parser.add_argument("--toolchain", required=True)
    parser.add_argument("--program", required=True, help="the command, with {root} {store} {cache} {jobs}")
    parser.add_argument("--jobs", type=int, default=2)
    parser.add_argument("cases", nargs="*", metavar="CASE", help=" ".join(CASES))
    parser.add_argument("--control", action="store_true", help="puts the old `lean`'s file into the build in `held`: it has to fail")
    options = parser.parse_args()
    global CONTROL
    CONTROL = options.control
    if options.jobs < 2 or not set(options.cases) <= set(CASES):
        parser.error(f"it takes two jobs or more, and these cases: {' '.join(CASES)}")
    nothing = {number: from_nothing(options, number) for number in (1, 2)}
    if not compare(nothing[1], nothing[2]):
        unknown("the two sources of the slow module give the same files")
    wrong = []
    for name in options.cases or CASES:
        print(f"== {name}", flush=True)
        case = Case(options, name)
        if name == "held":
            held(case, nothing[2])
        else:
            signalled(case, nothing[1], SIGNALS[name.removesuffix("-group")], name.endswith("-group"))
        wrong += [] if case.is_right else [name]
    print(f"{len(options.cases or CASES)} cases, wrong: {wrong}")
    return 1 if wrong else 0


if __name__ == "__main__":
    sys.exit(main())
