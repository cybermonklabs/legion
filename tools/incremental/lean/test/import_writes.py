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
          publish-before  T.B says `a + 4` now and compiles in the build: its new `.olean`, in its directory, before it goes
                          to its place (a stop)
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
import os
import pathlib
import shutil
import sys
import threading
import time

from at_once import Case, Checkout, Nothing, differ, short, until, whole

# T.C reads the value of `b` this long after its imports are loaded, and ends this long after that
BEFORE, AFTER = 2000, 6000
LAKEFILE = 'name = "t"\ndefaultTargets = ["T"]\n\n[[lean_lib]]\nname = "T"\n'
WITH_DEP = 'name = "app"\ndefaultTargets = ["Consumer"]\n\n[[require]]\nname = "t"\npath = "dep"\n\n[[lean_lib]]\nname = "Consumer"\nroots = ["T.C"]\n'
DEP = 'name = "t"\ndefaultTargets = ["T"]\n\n[[lean_lib]]\nname = "T"\nroots = ["T.A", "T.B"]\n'
C = f"""import T.B
import Lean.Elab.Command

run_cmd IO.sleep {BEFORE}

#eval b

run_cmd IO.sleep {AFTER}

def c : Nat := b + 1
"""
# The value of `b` at first, where T.B compiles in the build, and that of `semantic-`
BASE, PUBLISHED, SEMANTIC = "a + 5", "a + 4", "70"
# Where one of these gives an `.olean` with as many bytes as BASE, that is the one of `swap`
SWAPS = ("a + 6", "a + 7", "a + 8", "a + 9", "a + 3")


def sources(dep=False, b=BASE):
    at = "dep/" if dep else ""
    files = {f"{at}T/A.lean": "def a : Nat := 1\n", f"{at}T/B.lean": f"import T.A\n\ndef b : Nat := {b}\n", "T/C.lean": C}
    if dep:
        return files | {"lakefile.toml": WITH_DEP, "dep/lakefile.toml": DEP}
    return files | {"lakefile.toml": LAKEFILE, "T.lean": "import T.C\n"}


TIMES = ("idle", "queued", "before", "open", "bounce", "publish-before", "publish-after", "renamed")
# The times at which T.B compiles in the build
PUBLISH = ("publish-before", "publish-after", "renamed")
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
CASES = (
    [f"idle-{how}" for how in IN_PLACE + ("rename", "hardlink") + SAME + ("swap",)]
    + [f"queued-{how}" for how in ("cp", "rename", "swap")]
    + [f"before-{how}" for how in IN_PLACE + ("rename", "hardlink") + SAME + ("swap",)]
    + [f"open-{how}" for how in IN_PLACE + SAME + ("swap", "swap-new-time")]
    + ["bounce-putback", "bounce-swap", "bounce-swap-new-time"]
    + ["publish-before", "publish-before-cp", "publish-after", "publish-after-cp", "renamed", "renamed-cp", "renamed-rename"]
    + [f"semantic-{time}" for time in ("idle", "queued", "before", "open", "publish-before", "publish-after", "renamed")]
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
# The cases that the engine does not meet, each with why, and what fails. T.B compiles in the build, and another process writes
# into its new `.olean` in the directory of its compile, before the file goes to its place: nothing looks at it there, and
# nobody writes there in ordinary work. A write once it is in its place is seen (`publish-after`, `renamed`). And a write in
# place into a file that a `lean` has mapped: it reads the new bytes, and writes down the file as it was when it loaded it, so
# that nothing tells that it read others (Lake allows this too).
#
# No case here, as no stop of this program is in it: a write into a file that the engine put back from the store, before the
# plug-in hears that it did (`ended_without_run`), is taken as the store's. The engine says which files it put back, and not
# what it saw of them. In a build that put back all 2,001 modules of a project, that time was 81 ms for the median file and
# 157 ms at most (a build with debug assertions).
SAYS = "after it, tree holds what a build from nothing of its sources leaves: "
WRONG_B = SAYS + ".lake/build/lib/lean/T/B.olean"
WRONG_BC = SAYS + ".lake/build/ir/T/C.c, .lake/build/lib/lean/T/B.olean, .lake/build/lib/lean/T/C.olean, messages of T/C"
WRONG_C = SAYS + ".lake/build/ir/T/C.c, .lake/build/lib/lean/T/C.olean, messages of T/C"
STAGED = "a write into a new output of T.B in the directory of its compile is kept as T.B's output"
OPEN = {
    "publish-before": (STAGED, (WRONG_B,)),
    "publish-before-cp": (STAGED, (WRONG_B,)),
    # On the build service T.C is given T.B by the digest of what T.B's compile made there, so only T.B's file is wrong
    "semantic-publish-before": (STAGED, (WRONG_BC, WRONG_B)),
}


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


def mapping(process, victim):
    """The `lean` of T.C, once it has this file mapped: a process of the build's session whose maps name it."""
    for entry in pathlib.Path("/proc").iterdir():
        if not entry.name.isdigit():
            continue
        try:
            stat = (entry / "stat").read_text()
            fields = stat[stat.rindex(")") + 2 :].split()
            if stat[stat.index("(") + 1 : stat.rindex(")")] != "lean" or int(fields[3]) != process.pid:
                continue
            if "C.lean" in (entry / "cmdline").read_bytes().decode(errors="replace") and str(victim) in (entry / "maps").read_text():
                return int(entry.name)
        except (OSError, ValueError, IndexError):
            continue
    return None


def one_case(case, name):
    if name.startswith("rewrite-"):
        return rewrite(case, name == "rewrite-compiletime")
    if name == "put-back":
        return put_back(case)
    dep, time_, how, what = parse(name)
    at = "dep/" if dep else ""
    files = sources(dep)
    one = Checkout(case, "tree", case.dir / "store")
    one.put(files)
    victim = (one.tree / at / ".lake/build/lib/lean/T/B.olean").resolve(strict=False)
    # Where the build service keeps the files, they are brought here, so that there is a file to write into
    seed = one.build(more=("T.B", "--files") if case.options.lazy else ("T.B",))
    if not case.known("T.A and T.B are built first, alone", seed.code == 0 and victim.exists(), seed.text[-600:]):
        return
    nothing = case.nothing
    if time_ in PUBLISH:
        # T.B compiles in the build
        one.put(sources(dep, PUBLISHED))
        files = one.files

    def olean(value):
        code, _, text = nothing.of(sources(dep, value))
        case.known(f"`lake build` from nothing of b := {value} ends well", code == 0, text)
        return (nothing.tree(sources(dep, value)) / at / ".lake/build/lib/lean/T/B.olean").read_bytes() if code == 0 else None

    content = {}
    if what == "semantic":
        content[what] = olean(SEMANTIC)
    if what == "swap":
        size = len(olean(BASE) or b"")
        content[what] = next((other for other in map(olean, SWAPS) if other and len(other) == size), None)
        case.known(f"one of b := {', '.join(SWAPS)} gives an .olean with as many bytes as b := {BASE}", content[what] is not None)
    if what != "byte" and content[what] is None:
        return

    def written(bytes_):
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

    if time_ == "idle":
        write(victim)
        done = one.build()
    else:
        stop = STOPS.get(time_)
        if time_ == "before" and case.options.service.get("LAKE_REMOTE_EXEC"):
            stop = STOP_THERE
        if stop:
            one.arm(stop)
        process = one.start(held=bool(stop))
        if stop:
            reached = until(lambda: one.reached(stop), 120, while_=lambda: process.poll() is None)
            at_what = f"the stop `{stop}`"
        else:
            reached = until(lambda: mapping(process, victim), 120, while_=lambda: process.poll() is None)
            at_what = "a `lean` of T.C that has the file mapped"
        mapped_at = time.monotonic()
        if not case.known(f"the build comes to {at_what}", reached, "is it built with debug assertions?" if stop else ""):
            if stop:
                one.let_go(stop)
            one.ended(process)
            return
        path = victim
        if time_ == "publish-before":
            staged = sorted((one.tree / at / ".lake/build/leanplug").glob("T.B.*.*/B.olean"))
            case.known("one staged .olean of T.B is there", len(staged) == 1, short(map(str, staged)))
            path = staged[0] if staged else victim
        if path.exists():
            original, stat = write(path)
            if time_ == "bounce":
                # T.C reads the value of `b` about BEFORE after it loaded the file, and waits AFTER then
                time.sleep(max(0, mapped_at + (BEFORE + AFTER / 2) / 1000 - time.monotonic()))
                case.known("the `lean` of T.C still runs when the bytes are put back", mapping(process, victim) is not None or process.poll() is None)
                write_in_place(path, original, False)
                if how != "cp":
                    os.utime(path, ns=(stat.st_atime_ns, stat.st_mtime_ns))
        if stop:
            one.let_go(stop)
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
    nothing = Nothing(options)
    printing = threading.Lock()

    def run(name):
        case = Case(options, name, nothing)
        case.cost, case.open = False, ""
        began = time.monotonic()
        try:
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
