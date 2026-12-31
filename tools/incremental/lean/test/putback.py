#!/usr/bin/env python3
"""A file that a step reads is changed while a build runs and put back with the same bytes before the step ends, with its old
time of change or without it. The next run has to leave what a build from nothing leaves, and the one after it keeps all.
`lake build` is shown beside it and not judged.

    putback.py --work DIR --toolchain DIR --program COMMAND [--no-lake] [--jobs N] [--lanes N] [CASE...]

COMMAND is `leanplug`, with `lakeside` beside it. The cases:

    source-before   the source of Garden.Late, while Garden.Wait, which it imports, compiles; put back once the `lean` of
                    Garden.Late has run for a second: that `lean` reads the other bytes
    source-during   the same source, once its `lean` has run for a second; put back a second later, while it still compiles.
                    That `lean` read the source before the change, so where it is put back the case is only shown
    c-source        the C code of the module D (`.lake/build/ir/D.c`), while the C compiler waits before its compile; put back
                    while it waits after it
    header          `native/shim.h`, which the C compile of D includes, in the same way

Each case comes three times: put back with a new time of change (`back`), put back with its old time too (`back-time`), and
not put back (`stays`), the control, in which the next run has to compile again what the other bytes make. Where the compile
did not get the other bytes, the case shows nothing: it is UNKNOWN. What Lake does is said beside it. Ends with 1 where something failed, 2 where something could
not be told, and 0 where all is well.
"""

import argparse
import concurrent.futures
import os
import pathlib
import shutil
import subprocess
import sys
import threading
import time

from midrun import Lane, Toolchain, compiling, differ, outputs, runs, short
from run_native import sleeps

HERE = pathlib.Path(__file__).resolve().parent
LIMIT = 600
GARDEN = {
    "lakefile.toml": 'name = "plot"\ndefaultTargets = ["Garden"]\n\n[[lean_lib]]\nname = "Garden"\n',
    "Garden.lean": "import Garden.Late\n",
    "Garden/A.lean": "def Garden.a : Nat := 1\n",
    "Garden/Wait.lean": "import Garden.A\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep 4000\n\ndef Garden.wait : Nat := Garden.a + 1\n",
    "Garden/Late.lean": "import Garden.Wait\nimport Lean.Elab.Command\n\ndef Garden.late : Nat := Garden.wait + 1\n\nrun_cmd IO.sleep 4000\n",
}
LATE, OTHER_LATE = "def Garden.late : Nat := Garden.wait + 1", "def Garden.late : Nat := Garden.wait + 7"
SHIM = "native/shim.h"
CASES = {
    "source-before": "the source of Garden.Late, while Garden.Wait compiles, back once its own lean read it",
    "source-during": "the source of Garden.Late, while its own lean compiles, back a second later",
    "c-source": "the C code of D, while the C compiler waits before its compile, back while it waits after it",
    "header": "native/shim.h, which the C compile of D includes, in the same way",
}
WAYS = {"back": "put back with the same bytes", "back-time": "put back with the same bytes and its old time", "stays": "not put back (control)"}


class Change:
    """The file, its bytes before, the other bytes, and its times before."""

    def __init__(self, file, other):
        self.file, self.bytes = file, file.read_bytes()
        self.other, self.times = other(self.bytes), file.stat()

    def make(self):
        self.file.write_bytes(self.other)

    def back(self, keeps_time):
        self.file.write_bytes(self.bytes)
        if keeps_time:
            os.utime(self.file, ns=(self.times.st_atime_ns, self.times.st_mtime_ns))


def project(lane):
    shutil.rmtree(lane.dir, ignore_errors=True)
    lane.first.mkdir(parents=True)
    if lane.case.startswith("source"):
        for path, text in GARDEN.items():
            (lane.tree / path).parent.mkdir(parents=True, exist_ok=True)
            (lane.tree / path).write_text(text)
    else:
        shutil.copytree(HERE / "reads/put-back", lane.tree, symlinks=True, ignore=shutil.ignore_patterns(".lake"))


def wait_for(build, began, found):
    """What `found` gives once it gives something, while the build runs; else None."""
    while build.poll() is None and time.time() - began < LIMIT:
        if seen := found():
            return seen
        time.sleep(0.03)
    return found() or None


def failed_late(lane):
    """Whether the run said that Garden.Late failed: the plug-in does, where the source is not the one of the header that
    it read at the start."""
    log = lane.dir / "during.log"
    return log.exists() and any(line.startswith("failed") and "Garden.Late" in line for line in log.read_text().splitlines())


def objects_of_d(tree, since):
    """The files of D's C compile that were written since `since`, wherever the program puts them before its step ends."""
    found = {}
    for path in (tree / ".lake/build").rglob("*"):
        try:
            if "D.c.o" in path.name and path.is_file() and path.stat().st_mtime >= since:
                found[str(path.relative_to(tree))] = path.read_bytes()
        except OSError:
            continue
    return found


def fact(lane, what, ok, detail=""):
    """A fact that the case needs before it can judge the plug-in; for Lake, which is only shown, it is said."""
    if lane.is_lake:
        lane.say(f"{what}: {'yes' if ok else 'no'}")
        return ok
    return lane.known(what, ok, detail)


def scene(lane, cc_slow):
    project(lane)
    if not lane.case.startswith("source"):
        lane.set["LEAN_CC"] = cc_slow
    code, _, _, text = lane.build()
    if not lane.known("the project is built from nothing", code == 0, text[-600:]):
        return
    # each run of the case compiles Wait and Late again, or D and its C code, which has to change for that
    if lane.case.startswith("source"):
        for name in ("Garden/Wait.lean", "Garden/Late.lean"):
            (lane.tree / name).write_text((lane.tree / name).read_text() + "\n-- once more\n")
    else:
        (lane.tree / "D.lean").write_text((lane.tree / "D.lean").read_text() + "\ndef D.once : Nat := 1\n")
    if lane.case.startswith("source"):
        file, other = lane.tree / "Garden/Late.lean", lambda old: old.replace(LATE.encode(), OTHER_LATE.encode())
    elif lane.case == "header":
        file, other = lane.tree / SHIM, lambda old: old.replace(b"n + 3", b"n + 4")
    else:
        file, other = lane.tree / ".lake/build/ir/D.c", lambda old: b"#define shim_value(n) ((n) + 9)\n" + old
    keeps_time, stays = lane.way == "back-time", lane.way == "stays"
    began = time.time()
    build = lane.start(lane.dir / "during.log")
    made = back = False
    compiled = {}
    try:
        if lane.case == "source-before":
            made = bool(wait_for(build, began, lambda: compiling(lane.tree, "Garden/Wait.lean")))
            if made:
                time.sleep(0.5)
                change = Change(file, other)
                change.make()
                late = wait_for(build, began, lambda: compiling(lane.tree, "Garden/Late.lean") or failed_late(lane))
                if isinstance(late, pathlib.Path):
                    time.sleep(1)
                    back = runs(late)
                elif late:
                    lane.say("no lean of Garden.Late began: its unit failed before that")
                    back = True
        elif lane.case == "source-during":
            late = wait_for(build, began, lambda: compiling(lane.tree, "Garden/Late.lean"))
            if isinstance(late, pathlib.Path):
                time.sleep(1)
                change = Change(file, other)
                change.make()
                made = True
                time.sleep(1)
                back = runs(late)
        else:
            # D.c is written by D's compile, after this run began
            made = bool(wait_for(build, began, lambda: sleeps(lane.tree, "3.01")))
            if made:
                change = Change(file, other)
                change.make()
                back = bool(wait_for(build, began, lambda: sleeps(lane.tree, "3.02")))
                # the compile is done and the C compiler waits: what it made of the bytes that it read
                compiled = objects_of_d(lane.tree, began)
        if made and not stays:
            change.back(keeps_time)
        build.wait(LIMIT)
    finally:
        if build.poll() is None:
            os.killpg(build.pid, 9)
            build.wait()
    if not fact(lane, "the change came while the step ran", bool(made)):
        return
    fact(lane, "and it was put back while the step still ran" if not stays else "and the step went on with it", bool(back) or stays)
    text = (lane.dir / "during.log").read_text()
    ran, said = lane.ends(text)
    this = outputs(lane.tree)
    lane.say(f"this run: ended with {build.returncode}; ran {short(ran, 8)}")
    for line in said[:4]:
        lane.say(f"   it says: {line[:300]}")
    code, next_ran, next_said, next_text = lane.build()
    after = outputs(lane.tree)
    lane.say(f"the next run: ended with {code}; ran {short(next_ran, 8)}")
    for line in next_said[:3]:
        lane.say(f"   it says: {line[:300]}")
    third, third_ran, _, third_text = lane.build()
    last = outputs(lane.tree)
    lane.say(f"the run after it: ended with {third}; ran {short(third_ran, 8)}")
    nothing = lane.from_nothing()
    # The bytes that are not there at the end, in a build from nothing, so that the case can fail. D.c is made by a compile.
    other_end = None
    if lane.case != "c-source":
        saved = file.read_bytes()
        file.write_bytes(change.bytes if stays else change.other)
        other_end = lane.from_nothing()
        file.write_bytes(saved)
    at_end, at_next, at_last = differ(this, nothing), differ(after, nothing), differ(last, nothing)
    if other_end is not None:
        fact(lane, "the other bytes make another build from nothing, so that the case can fail", bool(differ(other_end, nothing)))
    lane.say(f"the end of this run is that of a build from nothing: {'yes' if not at_end else 'no, ' + short(at_end) + ' differ'}")
    lane.say(f"the end of the next run is that of a build from nothing: {'yes' if not at_next else 'no, ' + short(at_next) + ' differ'}")
    if lane.is_lake:
        lane.say(f"Lake keeps a wrong end: {'yes, ' + short(at_last) + ' differ after the run after the next' if at_last else 'no'}")
        return
    if lane.case == "source-during" and not stays and not at_end:
        # The lean of Late read its source before the change: no run can end with what the other bytes make.
        lane.say("shown only: the step read the file before the change, so this case can not fail")
        return
    if lane.case in ("c-source", "header"):
        # A program may compile again in the same run what it sees changed, so the end does not tell what the step made.
        right = nothing.get("ir/D.c.o.export")
        other = [name for name, data in compiled.items() if data != right]
        if not fact(lane, "the C compile made an object of the other bytes, so that the case can fail", bool(other), sorted(compiled)):
            return
    elif not failed_late(lane) and not fact(lane, "this run made something of the other bytes, so that the case can fail", bool(at_end) or stays, short(at_end)):
        return
    failed = [line for line in text.splitlines() if line.startswith("failed")]
    lane.check("this run ends well, or says which module failed", build.returncode == 0 or bool(failed), text[-600:])
    lane.check("the next runs end well", (code, third) == (0, 0), (code, third, (next_text + third_text)[-600:]))
    lane.check("the end of the next run is that of a build from nothing", not at_next, short(at_next))
    lane.check("and the run after it keeps all", not third_ran and not at_last, (third_ran, short(at_last)))


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program", required=True)
    parser.add_argument("--no-lake", action="store_true")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=8)
    parser.add_argument("cases", nargs="*", default=list(CASES))
    options = parser.parse_args()
    options.work = options.work.resolve()
    if unknown := [case for case in options.cases if case not in CASES]:
        parser.error(f"no such case: {', '.join(unknown)}")
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    toolchain = Toolchain(options.toolchain.resolve(), options.work)
    cc_slow = options.work / "cc-slow"
    subprocess.run(["cc", "-O1", "-o", cc_slow, HERE / "reads/cc-slow.c"], check=True)
    programs = [("ours", options.program)] + ([] if options.no_lake else [("lake", "lake")])
    lanes = [Lane(options, case, way, who, command, toolchain) for who, command in programs for case in options.cases for way in WAYS]
    printing = threading.Lock()

    def whole(lane):
        began = time.monotonic()
        try:
            scene(lane, str(cc_slow))
        except Exception as error:  # noqa: BLE001 -- a lane that broke says so, and the others go on
            lane.known("the case ran to its end", False, repr(error))
        with printing:
            print(f"== {lane.name()}: {CASES[lane.case]}, {WAYS[lane.way]} ({time.monotonic() - began:.0f} s)")
            print("\n".join(lane.lines), flush=True)

    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        list(pool.map(whole, lanes))
    print("== summary")
    failed = sum(bool(lane.fails) for lane in lanes)
    unknown = sum(bool(lane.unknown) for lane in lanes)
    for lane in lanes:
        if lane.fails or lane.unknown:
            print(f"{'FAIL' if lane.fails else 'UNKNOWN'} {lane.name()}: {'; '.join(lane.fails + lane.unknown)}")
    print(f"{len(lanes)} lanes, {failed} failed, {unknown} unknown")
    return 1 if failed else 2 if unknown else 0


if __name__ == "__main__":
    sys.exit(main())
