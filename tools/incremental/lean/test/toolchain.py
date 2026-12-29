#!/usr/bin/env python3
"""The garden after somebody wrote to a file of the toolchain, beside `lake build`.

    toolchain.py --work DIR --toolchain DIR --engine PROGRAM --plugin PROGRAM [--wrap COMMAND] [--jobs N]

DIR gets a copy of the toolchain, about 3.5 GB, whose files change here. A file that comes out with the bytes that it had
changes nothing. With other bytes every module compiles and none is kept. Where nobody can tell which of the two it is, each
module that would compile fails, with the reason. It also says how long the plug-in takes to start, and what Lake compiles in
each case. Then several plug-ins start at once, and one toolchain is reached by two links. At the end a file changes while a
build runs.
"""

import argparse
import pathlib
import shutil
import subprocess
import sys
import threading
import time

import by_hand
from run_edits import HERE, UNIT, Builds, built, compare, files, replace_tree

LISTED = "is not the file that the toolchain's manifest lists"

# A message of Lean's own, in `libleanshared.so`, and a module that puts it into its outputs
SAYS, SAYS_ELSE = b"declaration uses `", b"declaration USES `"
PLOT = {
    "lakefile.toml": 'name = "plot"\ndefaultTargets = ["Garden"]\n\n[[lean_lib]]\nname = "Garden"\n',
    "Garden.lean": "import Garden.B\n",
    "Garden/A.lean": "import Lean.Elab.Command\n\nrun_cmd IO.sleep 12000\n",
    "Garden/B.lean": """import Garden.A
import Lean

open Lean Elab Term

elab "the_warning" : term => do
  let before := (← getThe Core.State).messages
  modifyThe Core.State fun s => {s with messages := {}}
  let value := mkApp2 (mkConst ``sorryAx [levelZero]) (mkConst ``False) (mkConst ``Bool.true)
  warnIfUsesSorry (.thmDecl {name := `gap, levelParams := [], type := mkConst ``False, value})
  let said ← (← getThe Core.State).messages.toList.mapM fun m => m.data.toString
  modifyThe Core.State fun s => {s with messages := before}
  return mkStrLit (String.intercalate " " said)

def gapWarning : String := the_warning
""",
}


def main():
    parser = argparse.ArgumentParser()
    for name in ("work", "toolchain", "engine", "plugin"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--wrap", default="")
    parser.add_argument("--jobs", type=int, default=8)
    options = parser.parse_args()
    work = pathlib.Path(options.work).resolve()
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    toolchain = work / "toolchain"
    shutil.copytree(options.toolchain, toolchain, symlinks=True)
    options.work, options.toolchain = str(work), str(toolchain)
    builds, tree, check = Builds(options), work / "engine", by_hand.check
    replace_tree(HERE / "garden", tree)
    asks = argparse.Namespace(**vars(options), cache=str(builds.cache))

    def build():
        """What became of the modules, how the build ended, and what was said."""
        _, done, _ = builds.with_engine(tree)
        ends = [found[1] for line in done.stdout.splitlines() if (found := UNIT.match(line))]
        return {end: ends.count(end) for end in sorted(set(ends))}, done.returncode, done.stdout + done.stderr

    def lake():
        """The same garden built from nothing with Lake: how that ended, and what it left."""
        other = work / "lake"
        replace_tree(HERE / "garden", other)
        shutil.rmtree(work / "lake-cache", ignore_errors=True)
        done = builds.with_lake(other, work / "lake-cache")[1]
        return done.returncode, built(other)

    def start():
        """How long the plug-in takes until it speaks."""
        began = time.monotonic()
        plugin = by_hand.PlugIn(asks, tree)
        took = time.monotonic() - began
        plugin.process.stdin.close()
        plugin.process.wait()
        return took

    def starts(count, root=toolchain):
        """Starts so many plug-ins at once with the toolchain at `root`: how each ended, whether it spoke, and what it warned of."""
        env = builds.env | {"PATH": f"{root}/bin:/usr/bin:/bin", "LEAN_SYSROOT": str(root)}
        pipe = {name: subprocess.PIPE for name in ("stdin", "stdout", "stderr")}
        together = [subprocess.Popen([*builds.wrap, *options.plugin.split(), str(builds.cache)], cwd=tree, env=env, text=True, **pipe) for _ in range(count)]
        said = [one.communicate("") for one in together]
        return [(one.returncode, '"plugin"' in out, err.strip()[-300:]) for one, (out, err) in zip(together, said, strict=True)]

    ends, code, said = build()
    count = ends.get("ran", 0)
    check("the garden is built", code == 0 and count > 50 and ends == {"ran": count}, said[-300:] if code else count)
    kept, first = ({"kept": count}, 0), built(tree)
    check("and kept", build()[:2] == kept)
    usual = start()
    before, cache = work / "lake-before", work / "lake-before-cache"
    replace_tree(HERE / "garden", before)

    def lake_again(when):
        """Says what Lake compiles in a garden that it had built when the toolchain was as it came."""
        ran, done, _ = builds.with_lake(before, cache)
        rules = sorted({why.split(":")[0] for why in ran.values()})
        print(f"Lake {when}: {len(ran)} of {count} compiled, for {rules}, exit {done.returncode}", flush=True)

    lake_again("from nothing")
    check("Lake makes the same", (differ := compare(first, built(before))) == [], differ[:6])
    lake_again("with nothing changed")

    # The same bytes at another time
    core = toolchain / "lib/lean/Init/Core.olean"
    core.write_bytes(core.read_bytes())
    again = start()
    after = start()
    print(f"seconds to start: {usual:.2f} as usual, {again:.2f} after a file was written again, {after:.2f} the next time", flush=True)
    check("a file that was written again with the same bytes changes nothing", (found := build())[:2] == kept, found[0])
    check("and all files are compared only once for it", again > 2 * after, f"{again:.2f} s, then {after:.2f} s")
    for garden in (tree, before):
        (garden / "Garden/Num.lean").write_text((garden / "Garden/Num.lean").read_text() + "\n-- another line\n")
    ends, code, said = build()
    check("a module compiles then as before", code == 0 and ends == {"kept": count - 1, "ran": 1}, ends)
    lake_again("with a comment in Garden.Num after a file was written again")
    core.write_bytes(core.read_bytes())
    check("a second time too", (found := build())[:2] == kept, found[0])
    shutil.copy(HERE / "garden/Garden/Num.lean", tree / "Garden/Num.lean")
    build()

    # Other bytes: in a file that no compile reads, in the record of a module that every other one imports, and one that is gone
    for path, change in (
        ("include/lean/lean.h", lambda file, whole: file.write_bytes(whole + b"\n")),
        ("lib/lean/Init/Core.qcontrib", lambda file, whole: file.write_bytes(whole[: len(whole) // 2])),
        ("lib/lean/Init/Core.ilean", lambda file, whole: file.unlink()),
    ):
        file = toolchain / path
        whole = file.read_bytes()
        change(file, whole)
        code, fresh = lake()
        check(f"{path} with other bytes: `lake build` works", code == 0 and fresh)
        began = time.time_ns()
        ends, code, said = build()
        # else what follows would hold for files that nobody wrote
        written = all((tree / name).stat().st_ctime_ns >= began for name in files(tree))
        check(f"{path}: every module compiles, and it says why", code == 0 and ends == {"ran": count} and LISTED in said and path in said, ends)
        differ = compare(built(tree), fresh)
        # Lake writes no records then (`Lake.Module.compileSpec`), and without them an `.olean` has other bytes
        check(f"{path}: to what Lake makes, but for the bytes of `.olean` files", written and fresh and [one for one in differ if ".olean" not in one] == [], f"{len(fresh)} compared, {len(differ)} differ")
        check(f"{path}: which are the ones from before", written and built(tree) == first)
        check(f"{path}: and none is kept", (found := build())[:2] == ({"ran": count}, 0), found[0])
        print(f"seconds to start then: {start():.2f}", flush=True)
        lake_again(f"with {path} changed and nothing else")
        file.write_bytes(whole)
        ends, code, said = build()
        check(f"{path} as it was: every module has its result from before", code == 0 and ends.keys() <= {"kept", "restored"} and sum(ends.values()) == count and built(tree) == first, ends)

    # Nobody can tell
    file = toolchain / "include/lean/lean.h"
    whole = file.read_bytes()
    file.unlink()
    file.mkdir()
    ends, code, said = build()
    check("with a file that can't be read the build fails, with the reason", code == 1 and ends.keys() == {"failed", "no run"} and str(file) in said, ends)
    file.rmdir()
    file.write_bytes(whole)
    check("and when it is back, all is kept", (found := build())[:2] == kept, found[0])

    # The plug-in keeps a note of which file has other bytes, and whoever finds that file right again removes the note
    notes = lambda: {note: note.read_bytes() for note in builds.cache.rglob("*.other")}
    a, b = work / "by-a", work / "by-b"
    for link in (a, b):
        link.symlink_to(toolchain)
    good, other = [(0, True, "")], whole + b"\n"
    check("a plug-in that starts with the right files warns of nothing", starts(1) == good and notes() == {})
    file.write_bytes(other)
    alone = starts(1)
    left = notes()
    file.write_bytes(whole)
    check("one that starts with another file says so and leaves a note", LISTED in alone[0][2] and len(left) == 1, alone)
    starts(1)
    together = []
    for _ in range(5):
        for note, text in left.items():
            note.write_bytes(text)
        together += starts(4)
    check("of four that start at once and find the file right again, none fails", together == 20 * good, [one for one in together if one != good[0]][:2])
    file.write_bytes(other)
    alone = starts(1, a)
    file.write_bytes(whole)
    a.unlink()
    check("a note that came by one link", LISTED in alone[0][2] and len(notes()) == 1, alone)
    check("goes when the file is right by another link, though the first one is gone", (found := starts(1, b) + starts(1, b)) == 2 * good and notes() == {}, found)

    # A file with other bytes comes while a build runs, and goes again
    library = toolchain / "lib/lean/libleanshared.so"
    aside, whole = work / "libleanshared.so", library.read_bytes()

    def swap():
        library.rename(aside)
        library.write_bytes(whole.replace(SAYS, SAYS_ELSE))
        shutil.copymode(aside, library)

    def plant(name):
        given = Builds(options, work / name)
        shutil.rmtree(given.work, ignore_errors=True)
        for path, text in PLOT.items():
            file = given.work / "plot" / path
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text(text)
        return given, given.work / "plot"

    # Lake writes no records with files that it has not compared again, and then Lean makes other files
    subprocess.run([*builds.wrap, str(toolchain / "bin/lean"), "--verify-toolchain"], env=builds.env, check=True, capture_output=True)
    fresh, plot = plant("plot-lake")
    done = fresh.with_lake(plot, fresh.work / "cache")[1]
    right = built(plot)
    swap()
    fresh, plot = plant("plot-lake-else")
    fresh.with_lake(plot, fresh.work / "cache")
    says = b"declaration USES" in (plot / ".lake/build/lib/lean/Garden/B.olean").read_bytes()
    check("another Lean makes something else", done.returncode == 0 and says, done.stderr[-300:])
    aside.replace(library)

    during, plot = plant("plot-engine")

    def change():
        # a compile has this directory from its start, and files in it only at its end
        while not list((plot / ".lake/build/leanplug").glob("Garden.A.*")):
            time.sleep(0.05)
        time.sleep(4)
        swap()

    thread = threading.Thread(target=change, daemon=True)
    thread.start()
    ran, done, _ = during.with_engine(plot)
    thread.join(60)
    check("a file of the toolchain is written during a build: what ends after that fails, with the reason", done.returncode == 1 and list(ran) == ["Garden.A"] and str(library) in ran["Garden.A"], ran)
    aside.replace(library)
    ran, done, _ = during.with_engine(plot)
    check("and with the right file again it is built", done.returncode == 0 and len(ran) == 3, ran)
    check("as Lake builds it from nothing", (differ := compare(built(plot), right)) == [], differ)
    print(f"{len(by_hand.failures)} failed")
    return 1 if by_hand.failures else 0


if __name__ == "__main__":
    sys.exit(main())
