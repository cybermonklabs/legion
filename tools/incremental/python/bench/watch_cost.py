"""What the library costs a program that a stage starts: each way, in turns, many times; the least and the median.

    python bench/watch_cost.py <scratch directory> [--before <trial library>] [--turns N]

Ways, for one start of /bin/true by posix_spawn from a C program (2,000 starts a run):
  none          no library
  empty         an empty library in LD_PRELOAD of the started program: what loading any library costs
  idle          this library in LD_PRELOAD of the started program, without notes: loading it, its relocations, its start
                without work
  attach        and the notes: the map, the P note, the r of the program
  libraries     and the look at each loaded library for the mark (L) and for the project (r)
  child         and the search for Python's hook: all that the started program pays
  total         the program that starts them has the library too: and the look at each program it starts, its S note,
                the copy of the variables
  without-deaf  total without the look at the program to start
  before        the library of the trial, both sides
For `cat` none and total; for `python -c pass` also no-hook (total without Python's hook); Python's subprocess.run of
/bin/true none and total; each with `before` where it is given."""

from __future__ import annotations

import argparse
import ctypes
import json
import os
import pathlib
import shlex
import statistics
import subprocess
import sys
import time

CRATE = pathlib.Path(__file__).resolve().parent.parent
SOURCE = CRATE / "watch/watch.c"


def patched(source: str, *changes: tuple[str, str]) -> str:
    for old, new in changes:
        if source.count(old) != 1:
            raise SystemExit(f"not once in watch.c: {old!r}")
        source = source.replace(old, new)
    return source


NO_HOOK = ("            look_at_libraries(0);\n            hook_python(0);\n", "            look_at_libraries(0);\n")
NO_LOOK = ("            look_at_libraries(0);\n", "")
NO_LOOK_AT_END = ("    if (!in_stage) look_at_libraries(0);\n", "")
NO_DEAF = ("static int deaf(const char *path, int depth) {\n", "static int deaf(const char *path, int depth) {\n    if (path) return 0;\n")


def build(scratch: pathlib.Path) -> dict[str, pathlib.Path]:
    flags = shlex.split((CRATE / "watch/cflags").read_text())
    source = SOURCE.read_text()
    variants = {
        "watch": source,
        "no-hook": patched(source, NO_HOOK),
        "no-look": patched(source, NO_HOOK, NO_LOOK, NO_LOOK_AT_END),
        "no-deaf": patched(source, NO_DEAF),
        "empty": "",
    }
    made = {}
    for name, text in variants.items():
        (scratch / f"{name}.c").write_text(text)
        subprocess.run(["cc", *flags, "-w", "-Wno-error", "-o", scratch / f"{name}.so", scratch / f"{name}.c"], check=True)
        made[name] = scratch / f"{name}.so"
    subprocess.run(["cc", "-O2", "-o", scratch / "spawn_many", CRATE / "bench/spawn_many.c"], check=True)
    made["spawn_many"] = scratch / "spawn_many"
    return made


SUBPROCESS = """
import subprocess, sys, time
count = int(sys.argv[1])
began = time.perf_counter_ns()
for _ in range(count):
    subprocess.run(["/bin/true"], check=True)
print((time.perf_counter_ns() - began) // count)
"""


def main() -> int:
    given = argparse.ArgumentParser()
    given.add_argument("scratch", type=pathlib.Path)
    given.add_argument("--before", type=pathlib.Path)
    given.add_argument("--turns", type=int, default=11)
    given.add_argument("--starts", type=int, default=2000)
    arguments = given.parse_args()
    scratch = arguments.scratch
    scratch.mkdir(parents=True, exist_ok=True)
    made = build(scratch)
    watcher = ctypes.CDLL(str(made["watch"]))
    watcher.watch_begin.argtypes = [ctypes.c_char_p]
    plain = {k: v for k, v in os.environ.items() if k not in {"LD_PRELOAD", "INCREMENTAL_WATCH", "WATCH_SHIM"}}
    project = scratch / "project"
    project.mkdir(exist_ok=True)
    notes = scratch / "notes"
    python = sys.executable
    starts = arguments.starts

    def ours(library: str) -> dict[str, str]:
        """The program that starts them has the library, and the notes: it hands both on."""
        assert watcher.watch_begin(os.fsencode(notes)) == 0
        return plain | {"LD_PRELOAD": str(made[library]), "INCREMENTAL_WATCH": str(notes)}

    def theirs(library: str, notes_too: bool = True) -> dict[str, str]:
        """Only the programs that it starts have the library."""
        assert watcher.watch_begin(os.fsencode(notes)) == 0
        return plain | {"SPAWN_PRELOAD": str(made[library])} | ({"SPAWN_WATCH": str(notes)} if notes_too else {})

    def trial() -> dict[str, str]:
        (scratch / "trial.notes").write_bytes(b"")
        return plain | {"LD_PRELOAD": str(arguments.before), "WATCH_SHIM": f"{scratch / 'trial.notes'}||{project}"}

    true, cat, python_pass = ["/bin/true"], ["/bin/cat", "/dev/null"], [python, "-c", "pass"]
    # name: (the environment of the program that starts them, what is started (None: Python's subprocess), starts)
    ways = {
        "true none": (lambda: plain, true, starts),
        "true empty": (lambda: theirs("empty", notes_too=False), true, starts),
        "true idle": (lambda: theirs("watch", notes_too=False), true, starts),
        "true attach": (lambda: theirs("no-look"), true, starts),
        "true libraries": (lambda: theirs("no-hook"), true, starts),
        "true child": (lambda: theirs("watch"), true, starts),
        "true total": (lambda: ours("watch"), true, starts),
        "true without-deaf": (lambda: ours("no-deaf"), true, starts),
        "cat none": (lambda: plain, cat, starts),
        "cat total": (lambda: ours("watch"), cat, starts),
        "python none": (lambda: plain, python_pass, starts // 10),
        "python no-hook": (lambda: ours("no-hook"), python_pass, starts // 10),
        "python total": (lambda: ours("watch"), python_pass, starts // 10),
        "subprocess none": (lambda: plain, None, starts // 2),
        "subprocess total": (lambda: ours("watch"), None, starts // 2),
    }
    if arguments.before:
        ways |= {
            "true before": (trial, true, starts),
            "cat before": (trial, cat, starts),
            "python before": (trial, python_pass, starts // 10),
            "subprocess before": (trial, None, starts // 2),
        }
    found: dict[str, list[int]] = {name: [] for name in ways}
    names = list(ways)
    for turn in range(arguments.turns):
        order = names[turn % len(names) :] + names[: turn % len(names)]
        for name in order:
            environment, program, count = ways[name]
            env = environment()
            if program is None:
                command = [python, "-c", SUBPROCESS, str(count)]
            else:
                command = [str(made["spawn_many"]), str(count), *program]
            out = subprocess.run(command, env=env, capture_output=True, text=True)
            if out.returncode:
                raise SystemExit(f"{name}: {out.returncode} {out.stderr}")
            found[name].append(int(out.stdout))
        print(f"turn {turn + 1} of {arguments.turns} at {time.strftime('%H:%M:%SZ', time.gmtime())}", flush=True)
    (scratch / "raw.json").write_text(json.dumps(found, indent=1))
    print(f"{'way':22} {'least ns':>10} {'median ns':>10} {'least-none':>11} {'median-none':>12}")
    for name in names:
        group = name.split()[0]
        least, median = min(found[name]), statistics.median(found[name])
        base = found[f"{group} none"]
        print(f"{name:22} {least:10.0f} {median:10.0f} {least - min(base):11.0f} {median - statistics.median(base):12.0f}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
