#!/usr/bin/env python3
"""Another process writes into the `.olean` of an import at one point of a build, in one of many ways. Each build is held
against `lake build` from nothing.

    import_writes.py --work DIR --toolchain DIR --program COMMAND [--holds COMMAND] [--with NAME=VALUE]... [--jobs N] [--lanes N]
                     [CASE...]

COMMAND is `leanplug`, with `lakeside` beside it, where LAKESIDE says, or where `build.sh` puts it. `--holds` is a `leanplug`
built with debug assertions, which stops where LEANPLUG_HOLDS says (`src/hold.rs`). The project has T.A, T.B, which imports
T.A and says `def b : Nat := a + 5`, T.C, which imports T.B, waits, says the value of `b` in a message and waits again, and T,
which imports T.C. T.C's `.olean` is the same for every value of `b`; its message is not. T.A and T.B are built first, alone.
A case is `[dep-|semantic-]TIME-HOW`:

    TIME  idle            after that first build, before the build of all
          queued          in the build of all, once the engine started T.C and before the plug-in looked at anything of
                          its imports, as where T.C waits for a free job (a stop). On the build service the file then has
                          a digest that the service does not have, and it is sent
          before          in the build of all, once the plug-in looked at what it gives the `lean` of T.C, before that `lean`
                          starts (a stop); on the build service, once it took the digests of what it gives, before it asks
                          the service (a stop)
          open            once the `lean` of T.C has the file mapped, before it reads the value of `b`
          bounce          the same, and once it read that value, the bytes of before are put back, with the time of change of
                          before where HOW puts the time back, and else with a new one
          ended           T.B says `a + 4` now and compiles in the build: its new `.olean`, in its directory, right after its
                          `lean` ended, before the plug-in reads the file there. The build runs with a copy of the toolchain
                          whose `lean` is a wrapper that stops there (`WRAPPER`); on the build service the copy is the one that
                          LAKE_REMOTE_EXEC_SYSROOT names. `lean` put the SHA-256 of the file as it wrote it into its
                          contribution record, so T.B has to compile once more in that build, which has to end with 0 and
                          leave what a build from nothing leaves. HOW `each`: the wrapper writes by itself, at each compile
                          of T.B; the build has to fail T.B, name its `.olean`, and compile nothing that imports it. HOW `c`
                          and `ilean`: the write goes into the `.c` or the `.ilean`, of which the record has no SHA-256.
                          These are open (`OPEN`), as `lake build` keeps such a write too
          publish-before  the same, once the plug-in read it, before it goes to its place (a stop). The build in which the
                          write came has to fail T.B and name its `.olean`, and nothing that imports T.B may compile in it
          publish-after   the same, once it is in its place and before the other files of T.B are (a stop)
          renamed         the same, right after it came to its place and before the plug-in looked at it there (a stop)
    HOW   cp              the bytes are written into the file, which stays the same file
          cp-p            the same, and its time of change is put back
          putback         the same (the name of the other suite for a write in place that puts the time back)
          size            the same with 4096 zero bytes more
          rename          a new file with the bytes and the old time of change takes its place
          hardlink        the file is removed, and another name of a new file with the bytes takes its place
          touch           its times are set to what they are
          chmod           its rights are set to what they are
          churn           a second name is made for it and removed again
          swap            in place, the `.olean` of another `b := a + N` with as many bytes, and the time of change put back
          swap-new-time   the same, and the file keeps the new time of change
    The bytes are those of the file with one byte that Lean does not read (39, after the version) as 1. `semantic-` writes
    the `.olean` of `b := 70` in place instead. `dep-` puts T.A and T.B into the package `dep` in the project's directory.

Three cases more are bounce-swap, with the build held where the plug-in looks at what the compiles that ended were handed,
right before the engine writes their records (a stop, reached once T.C compiled):

    bounce-swap-killed         the build is killed there. The next build has to leave what a build from nothing leaves, and
                               the one after it compiles nothing
    bounce-swap-second-build   meanwhile another checkout with the same store builds, and so does the same directory. Each
                               has to end well and leave what a build from nothing leaves: at once where it ends while the
                               first is held, else once all have ended. The one in the same directory may also end at once
                               and say that another engine works there, as in `at_once.py` same-checkout. Then the first
                               goes on and has to end well, and once more each place leaves what a build from nothing
                               leaves and compiles nothing. The stop holds a build for a minute at most, so the first goes
                               on 45 s after it came there
    bounce-swap-package-build  T.A, T.B and T.C are in the package `dep`, which the project requires by its path, and the
                               project's build is the one held. Meanwhile the package's own directory builds with the same
                               store: past the lock of the engine, at the same files. The first goes on once that build
                               ended, or says that it waits for a lock, or after 30 s. Each has to end well and leave what a
                               build from nothing leaves, at once where it ended while the first was held; so has the next
                               build in each place, and the one after it compiles nothing. That build compiles T.A, T.B and
                               T.C itself, as it does not take the records of the project's build of them: it cannot see
                               the held window, and the case shows that nothing goes wrong

Three cases more bounce at some compiles of T.C in one build, so that a module compiles on a result of T.C from the other
bytes. In them T imports T.D, which imports T.C. T.C makes `c` a literal, the value of `b` that it read plus 1, and T.D makes
`d` from `c` in the same way and says `c` in a message: so the files of both show what T.C read. T.D has to compile once on a
result of T.C from the other bytes, as the messages or the `.olean` of one of its compiles show while the build runs, in their
places or still staged; else the case is UNKNOWN.

    bounce-swap-once    at the first compile of T.C. The build has to end with 0, with T.C compiled twice at least, and
                        leave what a build from nothing leaves at once; the next build has to leave that too, and the
                        one after it compiles nothing
    bounce-swap-twice   the same at the first two compiles of T.C, with T.C compiled three times at least
    bounce-swap-always  at each compile of T.C. The build has to end with 1 and say that T.C failed, with the file, and
                        T.D may not compile once the last compile of T.C began. The next build has to leave what a build
                        from nothing leaves, and the one after it compiles nothing

Two cases more replace all files of a module by those of another text of it, in another project, while the build runs:

    rewrite-outside      P.M imports P.D, P.E and P.Slow, and says the value of P.D's `sharedValue`, 2. P.E and P.Slow
                         change, so that P.M is decided after P.Slow compiled. While P.Slow compiles, the files of P.D are
                         replaced by those of a project where `sharedValue` is 3
    rewrite-compiletime  the same, done by code that P.Slow runs while it compiles

After that build, one more with nothing changed has to leave what a build from nothing leaves; then P.D says 3 and P.E
changes once more, and that build too has to leave what a build from nothing leaves.

One case more has no write, and none may be seen (`put-back`): the files of T.E go and T.F, which imports T.D and T.E,
changes, so that T.E is put back from the store while T.F and T.G, which imports T.F, compile. The build after that has to
compile nothing. T.D and T.E have the same text, and the case says which of their files the store keeps as one.

The build in which the write came has to end well or name what failed. After it the project builds again, with the file as the
writer left it, and that has to leave every file and message that `lake build` from nothing leaves; once more, nothing compiles.
In the cases of `QUIET_NEXT` that build already compiles nothing. Where the write came before the build (idle), that already
holds after the first build. A stop that is never reached, a `lean` of T.C that never has the file mapped, or a write that
changes no byte where it has to, or one where none may, makes the case UNKNOWN. The comparison is checked too: a byte more in a
file has to be found. A case of `OPEN` is one that the engine does not meet yet: it is said in one line, and passes while it
fails in just the way that `OPEN` names; in any other way, a repair too, it fails, and its entry has to change. `--with` is as in
`at_once.py`. Ends with 1 where something failed, 2 where something could not be told, and 0 where all is well.
"""

import argparse
import concurrent.futures
import contextlib
import hashlib
import json
import os
import pathlib
import shutil
import subprocess
import sys
import threading
import time

from at_once import Case, Checkout, Nothing, differ, short, until, whole
from run_edits import ADDRESS, MESSAGE, places

# T.C reads the value of `b` this long after its imports are loaded, and ends this long after that
BEFORE, AFTER = 2000, 6000
LAKEFILE = 'name = "t"\ndefaultTargets = ["T"]\n\n[[lean_lib]]\nname = "T"\n'
WITH_DEP = 'name = "app"\ndefaultTargets = ["Consumer"]\n\n[[require]]\nname = "t"\npath = "dep"\n\n[[lean_lib]]\nname = "Consumer"\nroots = ["T.C"]\n'
DEP = 'name = "t"\ndefaultTargets = ["T"]\n\n[[lean_lib]]\nname = "T"\nroots = ["T.A", "T.B"]\n'
# The package `dep` with T.C too, and a project that requires it by its path
PACKAGE = 'name = "t"\ndefaultTargets = ["T"]\n\n[[lean_lib]]\nname = "T"\nroots = ["T.A", "T.B", "T.C"]\n'
WITH_PACKAGE = 'name = "app"\ndefaultTargets = ["App"]\n\n[[require]]\nname = "t"\npath = "dep"\n\n[[lean_lib]]\nname = "App"\n'
C = f"""import T.B
import Lean.Elab.Command

run_cmd IO.sleep {BEFORE}

#eval b

run_cmd IO.sleep {AFTER}

def c : Nat := b + 1
"""
# T.C and T.D of the cases that bounce at more than one compile of T.C, where T imports T.D. Each makes a literal of the value
# that it reads of the module below it, so that its files show that value, and T.D says `c` in a message. `mkIdent` keeps the
# name out of the hygiene of the quotation, so that the module above sees it
C_ABOVE = f"""import T.B
import Lean.Elab.Command

open Lean Elab Command

run_cmd IO.sleep {BEFORE}

#eval b

run_cmd do
  let v : Nat := b
  elabCommand (← `(def $(mkIdent `c) : Nat := $(quote (v + 1))))

run_cmd IO.sleep {AFTER}
"""
D = """import T.C
import Lean.Elab.Command

open Lean Elab Command

#eval c

run_cmd do
  let v : Nat := c
  elabCommand (← `(def $(mkIdent `d) : Nat := $(quote (v + 1))))
"""
# The value of `b` at first, where T.B compiles in the build, and that of `semantic-`
BASE, PUBLISHED, SEMANTIC = "a + 5", "a + 4", "70"
# Where one of these gives an `.olean` with as many bytes as BASE, that is the one of `swap`
SWAPS = ("a + 6", "a + 7", "a + 8", "a + 9", "a + 3")


def sources(dep=False, b=BASE, above=False, package=False):
    at = "dep/" if dep or package else ""
    files = {f"{at}T/A.lean": "def a : Nat := 1\n", f"{at}T/B.lean": f"import T.A\n\ndef b : Nat := {b}\n"}
    if package:
        return files | {"dep/T/C.lean": C, "dep/lakefile.toml": PACKAGE, "lakefile.toml": WITH_PACKAGE, "App.lean": "import T.C\n"}
    files["T/C.lean"] = C_ABOVE if above else C
    if dep:
        return files | {"lakefile.toml": WITH_DEP, "dep/lakefile.toml": DEP}
    if above:
        return files | {"lakefile.toml": LAKEFILE, "T/D.lean": D, "T.lean": "import T.D\n"}
    return files | {"lakefile.toml": LAKEFILE, "T.lean": "import T.C\n"}


TIMES = ("idle", "queued", "before", "open", "bounce", "ended", "publish-before", "publish-after", "renamed")
# The times at which T.B compiles in the build
PUBLISH = ("ended", "publish-before", "publish-after", "renamed")
# The ops that write no byte
SAME = ("touch", "chmod", "churn")
IN_PLACE = ("cp", "cp-p", "putback", "size")
# The stops of the plug-in, by the time. On the build service a compile begins where the client is asked, once the digests of
# what it is given are taken.
STOPS = {
    "queued": "a compile is started",
    "before": "lean starts",
    "publish-before": "files are staged",
    "publish-after": "one file is in place",
    "renamed": "a file is renamed",
}
STOP_THERE = "the service is asked"
# The cases in which the build after the one with the write compiles nothing: the write was found in that build
QUIET_NEXT = ("semantic-before",)
# Where the plug-in looks at what the compiles that ended were handed, before the engine writes their records (a stop), and the
# cases of bounce-swap that hold the build there, by the end of their name
LOOKED = "compiles are looked at"
HELD = ("killed", "second-build", "package-build")
# The cases of bounce-swap that bounce at more than one compile of T.C, by the end of their name, with at how many (None: at each)
AGAIN = {"once": 1, "twice": 2, "always": None}
# How long a build is held there at most, in seconds: the stop itself lets go after 60
HELD_FOR = 45
# How long the build in the package's directory may take to say that it waits for a lock, or to end, in seconds, while the
# first is held. It compiles T.A, T.B and T.C itself, which takes about 11 s
WAITS_FOR = 30
# The other builds while one is held, by the name of their checkout
WHERE = {"other": "a build in another checkout with the same store", "same": "a second build in the same directory"}
CASES = (
    [f"idle-{how}" for how in IN_PLACE + ("rename", "hardlink") + SAME + ("swap",)]
    + [f"queued-{how}" for how in ("cp", "rename", "swap")]
    + [f"before-{how}" for how in IN_PLACE + ("rename", "hardlink") + SAME + ("swap",)]
    + [f"open-{how}" for how in IN_PLACE + SAME + ("swap", "swap-new-time")]
    + ["bounce-putback", "bounce-swap", "bounce-swap-new-time", "bounce-swap-killed", "bounce-swap-second-build"]
    + ["bounce-swap-package-build", "bounce-swap-once", "bounce-swap-twice", "bounce-swap-always"]
    + ["ended", "ended-each", "ended-c", "ended-ilean"]
    + ["publish-before", "publish-before-cp", "publish-after", "publish-after-cp", "renamed", "renamed-cp", "renamed-rename"]
    + [f"semantic-{time}" for time in ("idle", "queued", "before", "open", "ended", "publish-before", "publish-after", "renamed")]
    + [f"dep-{time}-{how}" for time in ("idle", "before") for how in ("putback", "rename", "size", "churn")]
    + ["rewrite-outside", "rewrite-compiletime", "put-back"]
)
# How long P.Slow waits while it compiles
SLOW = 6000
REWRITE = 'name = "p"\ndefaultTargets = ["P"]\n\n[[lean_lib]]\nname = "P"\n'
HOOK = """
run_cmd do
  if ← System.FilePath.pathExists "alt-d" then
    for name in [{names}] do
      let to : System.FilePath := ".lake/build" / name
      IO.FS.writeBinFile (to.toString ++ ".hook") (← IO.FS.readBinFile ("alt-d" / name))
      IO.FS.rename (to.toString ++ ".hook") to
"""
# The cases that the engine does not meet (`OPEN`), each with why, and what fails. Not met either, and in no case: a write in
# place into a file that a `lean` has mapped: it reads the new bytes, and writes down the file as it was when it loaded it, so
# that nothing tells that it read others (Lake allows this too).
#
# No case here, as no stop of this program is in it: a write into a file that the engine put back from the store, before the
# plug-in hears that it did (`ended_without_run`), is taken as the store's. The engine says which files it put back, and not
# what it saw of them. In a build that put back all 2,001 modules of a project, that time was 81 ms for the median file and
# 157 ms at most (a build with debug assertions).
SAYS = "after it, tree holds what a build from nothing of its sources leaves: "
# A write into T.B's new `.c` or `.ilean` between the end of its `lean` and the plug-in's read of the file there, which comes
# right after. `lean` reads back each part of the module that an importer loads, right after it wrote it, and puts its SHA-256 into
# the contribution record: the `.olean` parts and the IR, not these two. `lake build` keeps such a write too: it hashes the files
# right after its `lean` ended (`Module.lean`). On the build service the write is there, before the service takes the digest of
# the file, and both keep it too.
UNRECORDED = "a write into T.B's new .c or .ilean right after its `lean` ended is kept: its contribution record has no SHA-256 of these"
OPEN = {
    "ended-c": (UNRECORDED, (SAYS + ".lake/build/ir/T/B.c",)),
    "ended-ilean": (UNRECORDED, (SAYS + ".lake/build/lib/lean/T/B.ilean",)),
}
# What the engine says of an output that is not what the run left there: somebody wrote there after that was known
LEFT_OTHER = "its output olean is not what its run left there"
# What the plug-in says of a new file whose bytes are not those that the contribution record of its `lean` has: here, and on the
# build service
NOT_WRITTEN = ("is not what `lean` wrote", "on the build service is not what `lean` wrote there")
# The `lean` of the copy of the toolchain that the cases `ended` build with: it runs the real one beside it. After each compile of
# T/B.lean that ended with 0 it adds the path after `-o` to `ended.runs`, beside the toolchain's `bin`. Where `ended.each` lies there,
# it writes 1 into byte 39 of that file. Else, where `ended.hold` lies there, it takes that file, writes the paths after `-o`, `-i`
# and `-c` to `ended.reached`, one to a line, and waits for `ended.go`, a minute at most, before it ends. It needs no variable, as the
# plug-in starts `lean` with its own alone.
WRAPPER = r"""#!/bin/bash
here=${0%/*}
"$here/lean.real" "$@"
code=$?
up=$here/..
b= out= ilean= c= prev=
for word in "$@"; do
	case "$word" in *T/B.lean) b=$word ;; esac
	case "$prev" in -o) out=$word ;; -i) ilean=$word ;; -c) c=$word ;; esac
	prev=$word
done
if [ "$code" = 0 ] && [ -n "$b" ] && [ -n "$out" ]; then
	case "$out" in /*) ;; *) out=$PWD/$out ;; esac
	case "$ilean" in /* | "") ;; *) ilean=$PWD/$ilean ;; esac
	case "$c" in /* | "") ;; *) c=$PWD/$c ;; esac
	printf '%s\n' "$out" >> "$up/ended.runs"
	if [ -e "$up/ended.each" ]; then
		printf '\001' | /bin/dd of="$out" bs=1 seek=39 count=1 conv=notrunc status=none
	elif /bin/mv "$up/ended.hold" "$up/ended.hold.taken" 2>/dev/null; then
		printf '%s\n%s\n%s\n' "$out" "$ilean" "$c" > "$up/ended.new" && /bin/mv "$up/ended.new" "$up/ended.reached"
		for ((i = 0; i < 600; i++)); do [ -e "$up/ended.go" ] && break; /bin/sleep 0.1; done
	fi
fi
exit "$code"
"""
# The cases `ended` use one copy of the toolchain, so one of them builds at a time
ENDED_ALONE = threading.Lock()


def wrapped(options):
    """A copy of the toolchain whose `lean` is `WRAPPER`, made once in the work directory of the run."""
    copy = options.work / "wrapped"
    if not (copy / "bin/lean.real").exists():
        shutil.rmtree(copy, ignore_errors=True)
        subprocess.run(["cp", "-a", str(options.toolchain), str(copy)], check=True)
        (copy / "bin/lean").rename(copy / "bin/lean.real")
        (copy / "bin/lean").write_text(WRAPPER)
        (copy / "bin/lean").chmod(0o755)
    return copy


def is_ended(name):
    return name.removeprefix("semantic-").startswith("ended")


def rewrite_sources(value=2, e=0, slow=0, hook=""):
    return {
        "lakefile.toml": REWRITE,
        "P.lean": "import P.M\n",
        "P/D.lean": f"def sharedValue : Nat := {value}\n",
        "P/E.lean": f"def e{e} : Nat := 0\n",
        "P/Q.lean": "import P.D\nimport P.E\n\ndef q : Nat := sharedValue + 1\n",
        "P/Slow.lean": f"import P.Q\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep {SLOW}\n{hook}\ndef slow{slow} : Nat := q\n",
        "P/M.lean": "import P.D\nimport P.E\nimport P.Slow\n\n#eval sharedValue\n\ndef m : Nat := sharedValue + 1\n",
    }


def rewrite(case, inside):
    """The files of P.D are replaced by those of another text while P.Slow compiles, by the test or by P.Slow itself."""
    alt = Checkout(case, "alt", case.dir / "store-alt")
    alt.put(rewrite_sources(value=3))
    done = alt.build(more=("P.D",))
    if not case.known("the other project builds P.D", done.code == 0, done.text[-600:]):
        return
    build = alt.tree / ".lake/build"
    names = sorted(str(path.relative_to(build)) for path in [*build.glob("lib/lean/P/D.*"), *build.glob("ir/P/D.c")] if path.is_file())
    case.say(f"the files of P.D: {', '.join(names)}")
    one = Checkout(case, "t", case.dir / "store")
    one.put(rewrite_sources())
    done = one.build()
    if not case.known("the project is built first", done.code == 0, done.text[-600:]):
        return
    if not case.known("the two texts of P.D give other files", any((build / name).read_bytes() != (one.tree / ".lake/build" / name).read_bytes() for name in names if (one.tree / ".lake/build" / name).exists())):
        return
    hook = HOOK.format(names=", ".join(f'"{name}"' for name in names)) if inside else ""
    if inside:
        for name in names:
            (one.tree / "alt-d" / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(build / name, one.tree / "alt-d" / name)
    one.put(rewrite_sources(e=1, slow=1, hook=hook))
    process = one.start()
    stage = until(lambda: one.compiling("P.Slow"), 120, while_=lambda: process.poll() is None)
    if not inside and stage:
        for name in names:
            to = one.tree / ".lake/build" / name
            to.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(build / name, to.with_name(to.name + ".hook"))
            to.with_name(to.name + ".hook").replace(to)
        case.known("the files of P.D were replaced while P.Slow compiled", stage.exists() and process.poll() is None)
    done = one.ended(process)
    case.known("P.Slow compiled in that build", stage is not None and "P.Slow" in done.ran, done)
    case.say(f"the build in which the files of P.D were replaced: {done}")
    for line in done.said(4):
        case.say(f"   it says: {line[:300]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    if inside:
        shutil.rmtree(one.tree / "alt-d")
    case.ends_well("the next build, with nothing else changed,", one.build())
    case.same(one, "after it")
    one.put(rewrite_sources(value=3, e=2, slow=1))
    case.ends_well("the build with P.D as in the other project", one.build())
    case.same(one, "after it")
    case.sees(one)
    case.quiet(one, "then")


def put_back_sources(value=1):
    return {
        "lakefile.toml": LAKEFILE,
        "T.lean": "import T.G\n",
        "T/D.lean": "module\n",
        "T/E.lean": "module\n",
        "T/F.lean": f"module\n\npublic import T.D\npublic import T.E\n\npublic def f : Nat := {value}\n",
        "T/G.lean": "module\n\npublic import T.F\n\npublic def g : Nat := f + 1\n",
    }


def put_back(case):
    """No write by somebody else, and none may be seen: the files of T.E go, and T.F, which imports T.D and T.E, changes. T.E
    is put back from the store while T.F and T.G, which imports T.F, compile. The build after that compiles nothing. T.D and
    T.E have the same text: the files of theirs with the same bytes are one file of the store, and where the lines say that
    one of them came back as the file that T.D has too, the store's names of that file are no write either."""
    one = Checkout(case, "tree", case.dir / "store")
    one.put(put_back_sources())
    done = one.build()
    if not case.known("the project is built first", done.code == 0, done.text[-600:]):
        return
    build = one.tree / ".lake/build"

    def parts(module):
        paths = [*(build / "lib/lean/T").glob(f"{module}.*"), *(build / "ir/T").glob(f"{module}.*")]
        return {path.name.removeprefix(f"{module}."): path for path in paths if path.is_file()}

    d, e = parts("D"), parts("E")
    same = sorted(part for part in d.keys() & e.keys() if d[part].read_bytes() == e[part].read_bytes())
    case.say(f"the files of T.D and T.E with the same bytes: {short(same)}")
    for path in e.values():
        path.unlink()
    one.put(put_back_sources(2))
    done = one.build()
    case.say(f"the build that puts T.E back: {done}")
    for line in done.said(4):
        case.say(f"   it says: {line[:300]}")
    case.check("it ends well", done.code == 0, done.text[-600:])
    case.known("T.E was put back, and T.F and T.G compiled", "T.E" in done.restored and {"T.F", "T.G"} <= set(done.ran), done)
    e = parts("E")
    one_file = [part for part in same if part in e and d[part].stat().st_ino == e[part].stat().st_ino]
    case.say(f"the files of T.E that came back as the file of T.D: {short(one_file)}")
    again = one.build()
    case.ends_well("the next build", again)
    case.check("that build compiles nothing: no file was taken as written by somebody else", not again.ran, again.text[-900:])
    case.same(one, "after it")
    case.sees(one)


def parse(name):
    """(whether in `dep`, the time, how, and what is written: `byte`, `semantic` or `swap`)"""
    dep, semantic = name.startswith("dep-"), name.startswith("semantic-")
    rest = name.removeprefix("dep-").removeprefix("semantic-")
    time_ = next(time for time in sorted(TIMES, key=len, reverse=True) if rest.startswith(time))
    how = rest[len(time_) + 1 :] or "putback"
    if semantic:
        how = "cp"
    what = "semantic" if semantic else "swap" if how in ("swap", "swap-new-time") else "byte"
    return dep, time_, {"swap": "cp-p", "swap-new-time": "cp"}.get(how, how), what


def write_in_place(path, content, keep_time):
    was = path.stat()
    with path.open("r+b") as file:
        file.truncate(0)
        file.write(content)
    if keep_time:
        os.utime(path, ns=(was.st_atime_ns, was.st_mtime_ns))


def do(how, path, content):
    """Writes the file in this way; gives whether its bytes are other ones now."""
    was, stat = path.read_bytes(), path.stat()
    if how == "cp":
        write_in_place(path, content, False)
    elif how in ("cp-p", "putback"):
        write_in_place(path, content, True)
    elif how == "size":
        write_in_place(path, content + b"\0" * 4096, True)
    elif how == "rename":
        new = path.with_name(path.name + ".new")
        new.write_bytes(content)
        os.utime(new, ns=(stat.st_atime_ns, stat.st_mtime_ns))
        new.replace(path)
    elif how == "hardlink":
        other = path.with_name(path.name + ".other")
        other.write_bytes(content)
        path.unlink()
        os.link(other, path)
        other.unlink()
    elif how == "touch":
        os.utime(path, ns=(stat.st_atime_ns, stat.st_mtime_ns))
    elif how == "chmod":
        os.chmod(path, stat.st_mode & 0o7777)
    elif how == "churn":
        second = path.with_name(path.name + ".churn")
        os.link(path, second)
        time.sleep(0.05)
        second.unlink()
    return path.read_bytes() != was


def leans(process, victim):
    """Each `lean` of T.C or T.D in the build's session now: (its process, its module, whether it has this file mapped)."""
    found = []
    for entry in pathlib.Path("/proc").iterdir():
        if not entry.name.isdigit():
            continue
        try:
            stat = (entry / "stat").read_text()
            fields = stat[stat.rindex(")") + 2 :].split()
            if stat[stat.index("(") + 1 : stat.rindex(")")] != "lean" or int(fields[3]) != process.pid:
                continue
            words = (entry / "cmdline").read_bytes().decode(errors="replace")
            module = next((f"T.{name}" for name in "CD" if f"{name}.lean" in words), None)
            if module:
                found.append((int(entry.name), module, str(victim) in (entry / "maps").read_text()))
        except (OSError, ValueError, IndexError):
            continue
    return found


def mapping(process, victim):
    """The `lean` of T.C, once it has this file mapped: a process of the build's session whose maps name it."""
    return next((pid for pid, module, maps in leans(process, victim) if module == "T.C" and maps), None)


def of_d(tree):
    """What the compiles of T.D left so far, in its places or still in their own directories: the messages of each, and the
    digest of each `.olean`."""
    lib = places(tree)[0]
    found = []
    for file in [lib / "T/D.log.json", *lib.parent.parent.glob("stage/T.D.*/D.log.json")]:
        try:
            log = json.loads(file.read_text())
            found.append(("messages", sorted([e["level"], ADDRESS.sub("[]", e["message"])] for e in log if MESSAGE.match(e["message"]) and e["level"] != "trace")))
        except (OSError, ValueError, TypeError, KeyError):
            continue
    for file in [lib / "T/D.olean", *lib.parent.parent.glob("stage/T.D.*/D.olean")]:
        try:
            found.append(("olean", hashlib.sha256(file.read_bytes()).hexdigest()))
        except OSError:
            continue
    return found


def bounce_again(case, one, victim, write, how, times, swapped):
    """Bounce-swap at each of the first `times` compiles of T.C in one build, or at each where `times` is None. T imports T.D,
    which imports T.C, and the files of both show the value of `b` that T.C read. `swapped` is the text of `b` of the bytes that
    come: T.D has to have compiled on a result of T.C with it, as the messages or the `.olean` of one of its compiles show while
    the build runs, in their places or before."""
    shown = {}
    for name, files in (("wrong", sources(b=swapped, above=True)), ("right", one.files)):
        whole = case.nothing.of(files)[1]
        shown[name] = [("messages", whole.get("messages of T/D")), ("olean", whole.get(".lake/build/lib/lean/T/D.olean"))]
    wrong, right = shown["wrong"], shown["right"]
    if not case.known(f"T.D's messages and .olean differ where b := {swapped}", all(w[1] is not None and w[1] != r[1] for w, r in zip(wrong, right)), f"{wrong} and {right}"):
        return
    process = one.start()
    seen, bounced, pending, running, said = {}, [], None, 0, []
    while process.poll() is None or pending:
        for each in of_d(one.tree):
            if each not in said:
                said.append(each)
        now = time.monotonic()
        for pid, module, maps in leans(process, victim):
            seen.setdefault(pid, (module, now))
            if module == "T.C" and maps and pending is None and pid not in bounced and (times is None or len(bounced) < times):
                bounced.append(pid)
                # T.C reads the value of `b` about BEFORE after it loaded the file, and waits AFTER then
                pending = (now + (BEFORE + AFTER / 2) / 1000, pid, *write(victim))
        if pending and (now >= pending[0] or process.poll() is not None):
            _, pid, original, stat = pending
            # The build may stop that `lean` before, as it put back the file from the store
            running += pathlib.Path(f"/proc/{pid}").exists()
            write_in_place(victim, original, False)
            if how != "cp":
                os.utime(victim, ns=(stat.st_atime_ns, stat.st_mtime_ns))
            pending = None
        time.sleep(0.02)
    done = one.ended(process)
    compiles = {name: sorted(when for module, when in seen.values() if module == name) for name in ("T.C", "T.D")}
    c, d = compiles["T.C"], compiles["T.D"]
    case.say(f"the build in which the bytes came and went at {len(bounced)} compiles of T.C: {done}")
    case.say(f"`lean` ran for T.C {len(c)} times, and for T.D {len(d)} times, {short(f'{when - c[0]:.1f} s' for when in d) if c else ''} after the first of T.C began")
    told = [f"{each[0]} {'of b := ' + swapped if each in wrong else 'right' if each in right else 'other'}" for each in said]
    case.say(f"what the compiles of T.D left while it ran: {', '.join(told) or 'nothing'}")
    for line in done.said(6):
        case.say(f"   it says: {line[:300]}")
    case.say(f"the `lean` of T.C still ran when the bytes were put back at {running} of them")
    if not case.known("the bytes came and went while the `lean` of T.C ran, once at least", running):
        return
    if not case.known(f"T.D compiled on a result of T.C from b := {swapped}: what it left showed it", any(each in said for each in wrong)):
        return
    if times is not None:
        case.check("it ends with 0", done.code == 0, done.text[-900:])
        case.check(f"T.C compiled {times + 1} times at least in it", len(c) > times, f"{len(c)} times")
        case.same(one, "right after it")
        case.ends_well("the next build", one.build())
        case.same(one, "after it")
        case.sees(one)
        case.quiet(one, "then")
        return
    named = [line for line in done.text.splitlines() if line.startswith("failed") and "T.C" in line and "lib/lean/T/B.olean" in line]
    case.check("it ends with 1", done.code == 1, done.text[-900:])
    case.check("its output says that T.C failed, and names the file", bool(named), done.text[-900:])
    case.say(f"   the line: {named[0][:300]}" if named else "   no line names both")
    case.check("T.D did not compile once the last compile of T.C began", not [when for when in d if when > c[-1]], short(f"{when - c[-1]:.1f} s" for when in d))
    case.ends_well("the next build", one.build())
    case.same(one, "after it")
    case.sees(one)
    case.quiet(one, "then")


def held_at_look(case, one, process, held_as):
    """The build in which the write came, held where the plug-in looks at what the compiles that ended were handed, before the
    engine writes their records. It is killed there; or meanwhile another checkout with the same store builds, and so does the
    same directory; or, where T.C is in the package `dep`, so does the package's own directory."""
    reached = until(lambda: one.reached(LOOKED), 120, while_=lambda: process.poll() is None)
    began = time.monotonic()
    if not case.known(f"the build comes to the stop `{LOOKED}`", reached, "is it built with debug assertions?"):
        one.let_go(LOOKED)
        one.ended(process)
        return
    if held_as == "killed":
        done = one.ended(process, kill=True)
        one.let_go(LOOKED)
        case.say(f"the build in which the write came, killed at the stop: {done}")
        case.ends_well("the next build", one.build())
        case.same(one, "after it")
        case.sees(one)
        case.quiet(one, "then")
        return
    if held_as == "package-build":
        return package_build(case, one, process)
    other, same = Checkout(case, "other", one.store), Checkout(case, "same", one.store, root=one.tree)
    other.put(one.files)
    same.put(one.files)
    started = {other: other.start(), same: same.start()}
    # One that ends while the first is held is looked at at once: the first writes nothing then
    for each, second in started.items():
        if not until(lambda second=second: second.poll() is not None, max(0.0, began + HELD_FOR - time.monotonic())):
            continue
        done = each.ended(second)
        case.known("the first build is still held when it ends", process.poll() is None and one.reached(LOOKED))
        if each is same and done.code == 2 and "another engine works in" in done.text and not done.ran:
            case.say(f"{WHERE[each.name]} ended at once while the first was held, and says why: {done}")
            continue
        case.ends_well(f"{WHERE[each.name]}, which ended while the first was held,", done)
        case.same(each, "after it")
    late = {each: second for each, second in started.items() if second.returncode is None}
    for each in late:
        waits = [line for line in each.log.read_text().splitlines() if "waits for the lock" in line]
        case.say(f"{WHERE[each.name]} still runs {HELD_FOR} s after the first came to the stop; it says: {short(waits)}")
    one.let_go(LOOKED)
    first = one.ended(process)
    for each, second in late.items():
        case.ends_well(f"{WHERE[each.name]}, which ended after the first went on,", each.ended(second))
    case.say(f"the build in which the write came: {first}")
    for line in first.said(4):
        case.say(f"   it says: {line[:300]}")
    case.ends_well("the first build, once it went on,", first)
    for each in (one, other):
        case.same(each, "once all three ended")
    case.sees(one)
    for each in (one, other):
        case.quiet(each, "then")


def package_build(case, one, process):
    """The project's build, which compiled the package's T.C, is held before the records of that compile are written. A build in
    the package's own directory, with the same store, starts. The first goes on once that build ended, or says that it waits for
    a lock, or after WAITS_FOR."""
    package = Checkout(case, "package", one.store, root=one.tree / "dep")
    package.put({name.removeprefix("dep/"): text for name, text in one.files.items() if name.startswith("dep/")})
    second, victim = package.start(), one.tree / "dep/.lake/build/lib/lean/T/B.olean"
    # Whether it compiles T.C itself while the first is held, or says that it waits for a lock
    began, compiles, waits = time.monotonic(), set(), False
    while time.monotonic() < began + WAITS_FOR and second.poll() is None and not waits:
        compiles |= {pid for pid, module, _ in leans(second, victim) if module == "T.C"}
        waits = "waits for the lock" in package.log.read_text()
        time.sleep(0.05)
    case.say(f"while the first was held, a `lean` of T.C of the build in the package's directory ran {len(compiles)} times")
    if second.poll() is not None:
        # It ended while the first was held, which writes nothing then: it is looked at at once
        done = package.ended(second)
        case.known("the first build is still held when it ends", process.poll() is None and one.reached(LOOKED))
        case.ends_well("the build in the package's directory, which ended while the first was held,", done)
        case.same(package, "after it")
        second = None
    else:
        said = [line for line in package.log.read_text().splitlines() if "waits for the lock" in line]
        case.say(f"the build in the package's directory {'says that it waits for a lock' if waits else f'still runs after {WAITS_FOR} s'}: {short(said)}")
    one.let_go(LOOKED)
    first = one.ended(process)
    if second is not None:
        case.ends_well("the build in the package's directory, which ended after the first went on,", package.ended(second))
    case.say(f"the build in which the write came: {first}")
    for line in first.said(4):
        case.say(f"   it says: {line[:300]}")
    case.ends_well("the first build, once it went on,", first)
    for each in (one, package):
        case.same(each, "once both ended")
    case.sees(one)
    # Each build wrote files that the other was handed, so the next one may compile again; the one after it may not
    for each in (one, package):
        case.ends_well(f"the next build, {each.name},", each.build())
        case.same(each, "after it")
    for each in (one, package):
        case.quiet(each, "then")


def one_case(case, name):
    if name.startswith("rewrite-"):
        return rewrite(case, name == "rewrite-compiletime")
    if name == "put-back":
        return put_back(case)
    held_as = next((end for end in HELD if name.endswith(f"-{end}")), None)
    again_as = next((end for end in AGAIN if name.endswith(f"-{end}")), None)
    end = held_as or again_as
    dep, time_, how, what = parse(name.removesuffix(f"-{end}") if end else name)
    # In the cases `ended`: the part of T.B that is written, and whether the wrapper writes at each compile of T.B by itself
    part, each = "olean", False
    if time_ == "ended" and how in ("each", "c", "ilean"):
        part, each, how = ("olean" if how == "each" else how), how == "each", "putback"
    # In `bounce-swap-package-build` T.A, T.B and T.C are in the package `dep`, where the swap takes the `.olean` of `dep-`
    package = held_as == "package-build"
    dep = dep or package
    at = "dep/" if dep else ""
    files = sources(dep, above=bool(again_as), package=package)
    one = Checkout(case, "tree", case.dir / "store")
    one.put(files)
    ended_at = case.options.wrapped if time_ == "ended" else None
    if ended_at:
        # Each build of it has the copy of the toolchain whose `lean` stops at its end: here as the toolchain, and on the build
        # service as the one there, where that takes it from LAKE_REMOTE_EXEC_SYSROOT (the stand-in of the service does)
        there = case.options.service.get("LAKE_REMOTE_EXEC")
        here = {"PATH": f"{ended_at}/bin:/usr/local/bin:/usr/bin:/bin", "LEAN_SYSROOT": str(ended_at)}
        one.more = {"LAKE_REMOTE_EXEC_SYSROOT": str(ended_at)} if there else here
    victim = (one.tree / at / ".lake/build/lib/lean/T/B.olean").resolve(strict=False)
    # Where the build service keeps the files, they are brought here, so that there is a file to write into
    seed = one.build(more=("T.B", "--files") if case.options.lazy else ("T.B",))
    if not case.known("T.A and T.B are built first, alone", seed.code == 0 and victim.exists(), seed.text[-600:]):
        return
    nothing = case.nothing
    if time_ in PUBLISH:
        # T.B compiles in the build
        published = sources(dep, PUBLISHED)
        if ended_at:
            # A text of T.B of this case alone, so that the build service has no result of it from another case or run, and
            # its `lean` runs
            published[f"{at}T/B.lean"] += f"-- {name} {os.urandom(8).hex()}\n"
        one.put(published)
        files = one.files

    def olean(value):
        code, _, text = nothing.of(sources(dep, value, package=package))
        case.known(f"`lake build` from nothing of b := {value} ends well", code == 0, text)
        return (nothing.tree(sources(dep, value, package=package)) / at / ".lake/build/lib/lean/T/B.olean").read_bytes() if code == 0 else None

    content = {}
    if what == "semantic":
        content[what] = olean(SEMANTIC)
    if what == "swap":
        size = len(olean(BASE) or b"")
        swapped, content[what] = next(((value, other) for value, other in ((value, olean(value)) for value in SWAPS) if other and len(other) == size), (None, None))
        case.known(f"one of b := {', '.join(SWAPS)} gives an .olean with as many bytes as b := {BASE}", content[what] is not None)
    if what != "byte" and content[what] is None:
        return

    def written(bytes_):
        if part != "olean":
            return bytes_[:39] + (b"Y" if bytes_[39:40] == b"X" else b"X") + bytes_[40:]
        if what != "byte":
            return content[what]
        case.known("bytes 38 and 39 of the .olean are 0, so that 39 can be 1", bytes_[38:40] == b"\0\0", bytes_[30:42])
        return bytes_[:39] + b"\1" + bytes_[40:]

    def write(path):
        original = path.read_bytes()
        stat = path.stat()
        changed = do(how, path, written(original))
        case.known(f"the write ({how}) changes the bytes, or none where it may not", changed == (how not in SAME))
        return original, stat

    # Whether the write came into T.B's new `.olean` in the directory of its compile
    into_staged = False
    if time_ == "idle":
        write(victim)
        done = one.build()
    elif again_as:
        return bounce_again(case, one, victim, write, how, AGAIN[again_as], swapped)
    elif ended_at and each:
        for mark in ("ended.reached", "ended.go", "ended.hold", "ended.hold.taken", "ended.runs"):
            (ended_at / mark).unlink(missing_ok=True)
        (ended_at / "ended.each").touch()
        try:
            done = one.build()
        finally:
            (ended_at / "ended.each").unlink(missing_ok=True)
    else:
        stop = STOPS.get(time_)
        if time_ == "before" and case.options.service.get("LAKE_REMOTE_EXEC"):
            stop = STOP_THERE
        if stop:
            one.arm(stop)
        if held_as:
            one.arm(LOOKED)
        if ended_at:
            for mark in ("ended.reached", "ended.go", "ended.hold.taken", "ended.runs", "ended.each"):
                (ended_at / mark).unlink(missing_ok=True)
            (ended_at / "ended.hold").touch()
        process = one.start(held=bool(stop or held_as))
        if stop:
            reached = until(lambda: one.reached(stop), 120, while_=lambda: process.poll() is None)
            at_what = f"the stop `{stop}`"
        elif ended_at:
            reached = until(lambda: (ended_at / "ended.reached").exists(), 120, while_=lambda: process.poll() is None)
            at_what = "the end of T.B's `lean`, where the wrapper of `lean` stops"
        else:
            reached = until(lambda: mapping(process, victim), 120, while_=lambda: process.poll() is None)
            at_what = "a `lean` of T.C that has the file mapped"
        mapped_at = time.monotonic()
        if not case.known(f"the build comes to {at_what}", reached, "is it built with debug assertions?" if stop else ""):
            if stop:
                one.let_go(stop)
            if held_as:
                one.let_go(LOOKED)
            if ended_at:
                (ended_at / "ended.hold").unlink(missing_ok=True)
                (ended_at / "ended.go").touch()
            one.ended(process)
            return
        path = victim
        if ended_at:
            paths = (ended_at / "ended.reached").read_text().split("\n")
            path = pathlib.Path(paths[("olean", "ilean", "c").index(part)])
        if time_ == "publish-before":
            staged = sorted((one.tree / at / ".lake/build/leanplug").glob("T.B.*.*/B.olean"))
            case.known("one staged .olean of T.B is there", len(staged) == 1, short(map(str, staged)))
            path, into_staged = (staged[0], True) if len(staged) == 1 else (victim, False)
        if path.exists():
            original, stat = write(path)
            if time_ == "bounce":
                # T.C reads the value of `b` about BEFORE after it loaded the file, and waits AFTER then
                time.sleep(max(0, mapped_at + (BEFORE + AFTER / 2) / 1000 - time.monotonic()))
                case.known("the `lean` of T.C still runs when the bytes are put back", mapping(process, victim) is not None or process.poll() is None)
                write_in_place(path, original, False)
                if how != "cp":
                    os.utime(path, ns=(stat.st_atime_ns, stat.st_mtime_ns))
        if held_as:
            return held_at_look(case, one, process, held_as)
        if stop:
            one.let_go(stop)
        if ended_at:
            (ended_at / "ended.go").touch()
        done = one.ended(process)
    case.say(f"the build in which the write came: {done}")
    if time_ == "queued":
        case.known("T.B was decided without a compile before T.C started, as the case needs", "T.B" not in done.ran, done)
    for line in done.said(4):
        case.say(f"   it says: {line[:300]}")
    left = whole(one.tree)
    _, clean, _ = nothing.of(files)
    said = "messages of T/C"
    if "T.C" in done.ran:
        values = {value: nothing.of(sources(dep, value))[1].get(said) for value in (BASE, PUBLISHED, SEMANTIC, *SWAPS)}
        saw = next((value for value, message in values.items() if message == left.get(said)), "another value")
        case.say(f"T.C compiled in it against b := {saw}; its source says {PUBLISHED if time_ in PUBLISH else BASE}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    if into_staged:
        # What the compile left there was known before the write, and the store finds other bytes at the file's place
        case.check("it fails T.B, and names its .olean", done.code != 0 and "T.B" in done.failed and LEFT_OTHER in done.text, done.text[-900:])
        case.check("nothing that imports T.B compiles in it", not {"T.C", "T"} & set(done.ran), done)
    if ended_at:
        runs = (ended_at / "ended.runs").read_text().splitlines() if (ended_at / "ended.runs").exists() else []
        case.say(f"the `lean` of T.B ran {len(runs)} times in it")
        if each:
            named = any(f"T/B.olean {text}" in done.text for text in NOT_WRITTEN)
            case.check("it fails T.B, and names its .olean", done.code != 0 and "T.B" in done.failed and named, done.text[-900:])
            case.check("nothing that imports T.B compiles in it", not {"T.C", "T"} & set(done.ran), done)
            case.check("T.B compiled more than once in it", len(runs) > 1, runs)
        elif part == "olean":
            # Its contribution record has the SHA-256 of the file as `lean` wrote it
            case.check("T.B compiled once more in it", len(runs) == 2, runs)
            case.check("it ends with 0", done.code == 0, done.text[-900:])
            other = differ(one.outputs() if case.options.lazy else left, clean)
            case.check("right after it, tree holds what a build from nothing of its sources leaves", not other, short(other))
    if time_ == "idle":
        # Where the build service keeps the files, the build leaves them there, and they are brought first
        other = differ(one.outputs() if case.options.lazy else left, clean)
        case.check("the build after the write leaves what a build from nothing leaves", done.code != 0 or not other, short(other))
    again = one.build()
    case.ends_well("the next build, with the file as the writer left it,", again)
    if name in QUIET_NEXT:
        case.check("that build compiles nothing: the write was found in the build in which it came", not again.ran, again.text[-900:])
    case.same(one, "after it")
    case.sees(one)
    case.quiet(one, "then")
    case.cost = how in SAME and "T.C" in again.ran


def judge_open(case):
    """A case of `OPEN` passes while it fails in one of the ways that `OPEN` names, and fails otherwise. One that can not be
    made where it runs, with no failure, stays UNKNOWN."""
    if case.name not in OPEN:
        return
    why, wrongs = OPEN[case.name]
    fails = [line.split(": ", 1)[1] for line in case.lines if line.startswith("FAIL ")]
    if not fails and case.unknown:
        return
    if len(fails) == 1 and fails[0] in wrongs and not case.unknown:
        case.lines = [f"open {line.removeprefix('FAIL').lstrip()}" if line.startswith("FAIL ") else line for line in case.lines]
        case.fails, case.open = [], why
    else:
        case.check(f"the open case fails just as `OPEN` says ({why})", False, f"it fails {fails}, and can not tell {case.unknown}")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program", required=True)
    parser.add_argument("--holds", help="a leanplug with debug assertions, for the cases that stop it")
    parser.add_argument("--with", action="append", default=[], dest="more", metavar="NAME=VALUE")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=8)
    parser.add_argument("cases", nargs="*", default=CASES)
    options = parser.parse_args()
    if unknown := [case for case in options.cases if case not in CASES]:
        parser.error(f"no such case: {', '.join(unknown)}")
    options.work, options.toolchain = options.work.resolve(), options.toolchain.resolve()
    options.holds = options.holds or options.program
    options.service = dict(pair.split("=", 1) for pair in options.more)
    options.lazy = options.service.get("LAKE_REMOTE_EXEC_LAZY") == "1" and bool(options.service.get("LAKE_REMOTE_EXEC"))
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    options.wrapped = wrapped(options) if any(is_ended(name) for name in options.cases) else None
    nothing = Nothing(options)
    printing = threading.Lock()

    def run(name):
        case = Case(options, name, nothing)
        case.cost, case.open = False, ""
        began = time.monotonic()
        try:
            with ENDED_ALONE if is_ended(name) else contextlib.nullcontext():
                one_case(case, name)
        except Exception as error:  # noqa: BLE001 -- a case that broke says so, and the others go on
            case.known("the case ran to its end", False, repr(error))
        judge_open(case)
        with printing:
            print(f"== {name} ({time.monotonic() - began:.0f} s)")
            print("\n".join(case.lines), flush=True)
        return case

    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        cases = list(pool.map(run, options.cases))
    print("== summary")
    for case in cases:
        if case.fails or case.unknown:
            print(f"{'FAIL' if case.fails else 'UNKNOWN'} {case.name}: {'; '.join(case.fails + case.unknown)}")
        elif case.open:
            print(f"OPEN {case.name}: {case.open}")
    print(f"T.C compiled again in the next build though no byte had changed: {short([case.name for case in cases if case.cost], 40)}")
    failed, unknown = sum(bool(case.fails) for case in cases), sum(bool(case.unknown) and not case.fails for case in cases)
    print(f"{len(cases)} cases, {failed} failed, {unknown} unknown")
    return 1 if failed else 2 if unknown else 0


if __name__ == "__main__":
    sys.exit(main())
