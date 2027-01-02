#!/usr/bin/env python3
"""Builds a small project on a build service with `leanplug` and with `lake build`, and here with `leanplug`.

    service.py --work DIR --toolchain DIR --program LEANPLUG --incremental FILE [--with NAME=VALUE]... [--blobs DIR]

The variables `LAKE_REMOTE_EXEC...` of this script name the service, as for Lake. Without them it ends with 3, since nothing was looked
at. `lakeside` and `farside` have to lie where `build.sh` puts them. --with gives each build on the service another variable.
--incremental is the program of the engine, which shows what a record says (`incremental show`).
--blobs is the directory in which the service keeps its files, each by its SHA-256: with it one that is gone is a case too, and one
that has other bytes or is cut.

After each build on the service every file of the compiler has to be the one that `lake build` on the same service leaves at the same
path, and the one that `leanplug` leaves here. So have those to be that `--files` brings after a build that left them on the service.
The controls: a file with another byte is found, and another option of the compiler finds nothing on the service. Exit status 0: every
case holds, and the controls are found.
"""

import argparse
import contextlib
import hashlib
import json
import os
import pathlib
import re
import secrets
import shutil
import subprocess
import sys
import threading
import time

HERE = pathlib.Path(__file__).resolve().parent.parent
# An option of the compiler that no build before had: the service keeps its results, and one of an earlier test is no evidence.
DEPTH = 1000 + secrets.randbelow(10**9)
LAKEFILE = f"""name = "look"
moreLeanArgs = ["-DmaxRecDepth={DEPTH}"]
defaultTargets = ["Look"]

[[input_file]]
name = "data"
path = "data.txt"
text = true

[[lean_lib]]
name = "Look"
needs = ["data"]

[[lean_lib]]
name = "Fast"
precompileModules = true
srcDir = "quick"

[[lean_lib]]
name = "Zoo"
precompileModules = true
srcDir = "quick"
"""
# A module that compiles to one thing until a moment of the machine's clock, which stands at TURNS, and to another one after it
CHANGES = """open Lean Elab Command
run_cmd do
  elabCommand (← `(def $(mkIdent `{}) : Nat := $(quote (if (← IO.monoNanosNow) < TURNS then 1 else 2))))
"""
FILES = {
    "lakefile.toml": LAKEFILE,
    "data.txt": "one line\n",
    "quick/Fast.lean": "def fast (n : Nat) : Nat := n + 1\n",
    "Look.lean": "import Look.A\nimport Look.B\nimport Look.C\nimport Look.D\nimport Look.N\n",
    "Look/A.lean": "def a : Nat := 1\ntheorem a_pos : 0 < a := by decide\n",
    "Look/B.lean": "import Look.A\ndef b : Nat := a + 1\ntheorem b_pos : 0 < b := Nat.succ_pos a\n",
    # native code that its compile loads, `#eval`, and a warning
    "Look/C.lean": "import Look.B\nimport Fast\ntheorem c : b = 2 := rfl\n#eval fast b\ntheorem open_ : b = b := by sorry\n",
    # a file that its library declares
    "Look/D.lean": 'import Look.B\ndef text : String := include_str "../data.txt"\n#print axioms b_pos\n',
    "Look/M.lean": "module\npublic def m : Nat := 3\n",
    "Look/N.lean": "module\npublic import Look.M\npublic def n : Nat := m + 1\n",
    # a file that nobody declares; no default target needs this module
    "Look/Asks.lean": 'import Look.A\n#eval (System.FilePath.pathExists "secret.txt" : IO Bool)\n',
    # modules that are other ones after each compile, and what imports them
    **{f"Look/{name}.lean": f"""import Lean
open Lean Elab Command
run_cmd do
  let now ← IO.monoNanosNow
  elabCommand (← `(def $(mkIdent `{name.lower()}) : Nat := $(quote now)))
""" for name in ("Moment", "Later", "Again")},
    # four layers of modules; each imports all of the layer below it, and uses nothing of it
    **{f"Look/L{layer}{name}.lean": "".join(f"import Look.L{layer - 1}{other}\n" for other in "wxyz" if layer) + "import Lean\n" * (not layer) + text.format(f"l{layer}{name}")
       for layer in range(4) for name, text in (("w", CHANGES), ("x", "def {} : Nat := 1\n"), ("y", "def {} : Nat := 2\n"), ("z", "def {} : Nat := 3\n"))},
    "Look/Top.lean": "".join(f"import Look.L3{name}\n" for name in "wxyz") + "def top : Nat := 1\n",
    "Look/After.lean": "import Look.Moment\nimport Look.Later\ndef after : Nat := moment + later + 1\n",
    "Look/Last.lean": "import Look.After\nimport Look.Again\ndef last : Nat := after + again + 1\n",
    # native code of several modules, imported in another order than that of their names
    "quick/Zoo/Zebra.lean": "def zebra (n : Nat) : Nat := n + 1\n",
    "quick/Zoo/Ant.lean": "def ant (n : Nat) : Nat := n + 2\n",
    "quick/Zoo.lean": "import Zoo.Zebra\nimport Zoo.Ant\n#eval zebra (ant 1)\n",
    # a compile that takes its time, so that something can change meanwhile
    "Look/Slow.lean": 'import Look.D\n#eval (IO.sleep 2000 : IO Unit)\ndef slow : Nat := b + 0\n',
}
MODULES = ["Fast", "Look", "Look.A", "Look.B", "Look.C", "Look.D", "Look.M", "Look.N"]
ENDINGS = ("olean", "olean.server", "olean.private", "ir", "ir.sig", "ilean", "c", "qcontrib")


def main():
    options = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("--work", "--toolchain", "--program", "--incremental", "--blobs"):
        options.add_argument(name, type=lambda path: pathlib.Path(path).resolve(), required=name != "--blobs")
    options.add_argument("--with", action="append", default=[], dest="more")
    options = options.parse_args()
    service = {name: value for name, value in os.environ.items() if name.startswith("LAKE_REMOTE_EXEC")}
    if not service.get("LAKE_REMOTE_EXEC"):
        print("UNKNOWN: LAKE_REMOTE_EXEC names no build service, so nothing was looked at")
        return 3
    # Lake leaves the files on the service with this, and they are compared here.
    service |= {"LAKE_REMOTE_EXEC_LAZY": "0"} | dict(pair.split("=", 1) for pair in options.more)
    shutil.rmtree(options.work, ignore_errors=True)
    tree, failed = options.work / "tree", []
    # The run of the result that each unit of the lazy side has, as the last build says it that decided the unit
    results = {}
    # `lazy` is ours with all files left on the service that it does not read.
    sides = ("ours", "lake", "here", "lazy")
    for side in sides:
        (options.work / f"{side}-home").mkdir(parents=True)
        for file, text in FILES.items():
            (options.work / side / file).parent.mkdir(parents=True, exist_ok=True)
            (options.work / side / file).write_text(text)

    def build(side, *names, more=None, is_there=None, brings=False, at_once=1, meanwhile=None):
        """Builds these modules in the sources of that side, at the path that all have while they build."""
        env = {"HOME": str(options.work / f"{side}-home"), "PATH": f"{options.toolchain}/bin:/usr/bin:/bin"}
        env |= {"LAKESIDE": str(HERE / ".lake/build/bin/lakeside"), "FARSIDE": str(HERE / ".lake/build/bin/farside")}
        env |= service if (side != "here" if is_there is None else is_there) else {}
        env |= ({"LAKE_REMOTE_EXEC_LAZY": "1"} if side == "lazy" else {}) | (more or {})
        ours = [options.program, "run", "--store", options.work / f"{side}-store", "--root", tree, *names, *(["--files"] if brings else [])]
        ours += ["--decisions", options.work / f"{side}-decisions"]
        lake = [options.toolchain / "bin/lake", "build", *(f"+{name}" for name in names)]
        (options.work / side).rename(tree)
        command = [str(part) for part in (lake if side == "lake" else ours)]
        started = [subprocess.Popen(command, cwd=tree, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE) for _ in range(at_once)]
        if meanwhile:
            meanwhile(tree)
        done = [(one.communicate(timeout=600), one.returncode) for one in started]
        tree.rename(options.work / side)
        if side == "lazy" and (options.work / "lazy-decisions").is_file():
            rows = [json.loads(line) for line in (options.work / "lazy-decisions").read_text().splitlines()]
            results.update({row["unit"]: (row.get("from") or row.get("record"))["record"] for row in rows if row.get("from") or row.get("record")})
        done = [subprocess.CompletedProcess(command, code, out, err) for (out, err), code in done]
        return done[0] if at_once == 1 else done

    def files(side):
        root = options.work / side / ".lake/build"
        found = (file for ending in ENDINGS for file in root.rglob(f"*.{ending}"))
        return {str(file.relative_to(root)): hashlib.sha256(file.read_bytes()).hexdigest() for file in found}

    def differ(one, two):
        one, two = files(one), files(two)
        return sorted(name for name in one.keys() | two.keys() if one.get(name) != two.get(name)) if one and two else "a side has no files"

    def ran(done):
        return sorted(name for name in re.findall(r"^ran +(\S+): ", done.stdout, re.M) if ":" not in name)

    def on_service(done):
        """How many modules the service compiled in this build, and how many results it had."""
        said = re.search(r"the build service compiled (\d+) modules, and had the results of (\d+) more", done.stderr)
        return tuple(map(int, said.groups())) if said else (0, 0)

    def native(done):
        """How many files of native code the service made in this build, and how many it had."""
        said = re.search(r"it made (\d+) files of native code, and had (\d+) more", done.stderr)
        return tuple(map(int, said.groups())) if said else (0, 0)

    def code(side):
        """The native files of this side."""
        root = options.work / side / ".lake/build"
        names = (path for ending in ("so", "export") for path in root.rglob(f"*.{ending}"))
        return {str(path.relative_to(root)): hashlib.sha256(path.read_bytes()).hexdigest() for path in names}

    def decisions(side):
        """What the last build of this side says of each module: what became of it, and the run whose result it has."""
        rows = [json.loads(line) for line in (options.work / f"{side}-decisions").read_text().splitlines()[1:]]
        rows = {row["unit"]: row for row in rows if ":" not in row.get("unit", ":")}
        return {name: (row["is"], (row.get("from") or row.get("record") or {}).get("record")) for name, row in rows.items()}

    def case(what, is_right, got):
        print(f"{'holds ' if is_right else 'FAILED'} {what}" + ("" if is_right else f": {got}"))
        failed.extend([] if is_right else [what])

    def write(file, text):
        for side in sides:
            (options.work / side / file).write_text(text)

    def said(done):
        return done.returncode, ran(done), on_service(done), (done.stdout + done.stderr)[-1500:]

    lake = build("lake")
    ours = build("ours")
    case("a build from nothing on the service: every module", (lake.returncode, ours.returncode, ran(ours)) == (0, 0, MODULES), (lake.stderr[-600:], said(ours)))
    case("its files are those of Lake on the service", differ("ours", "lake") == [], differ("ours", "lake"))
    found = on_service(ours), native(ours)
    case("Lake had made them there, so the service had the results: of all modules, the object and the link", found == ((0, len(MODULES)), (0, 2)), said(ours))
    case("the native files are those of Lake", code("ours") == code("lake") and len(code("ours")) == 2, (code("ours"), code("lake")))
    first = decisions("ours")
    case("the record of its decisions has each module, with the run that made its result", sorted(first) == MODULES and all(is_ == "ran" and of for is_, of in first.values()), first)
    here = build("here")
    case("a build from nothing here leaves the same files", here.returncode == 0 and differ("ours", "here") == [], (said(here), differ("ours", "here")))
    done = build("ours")
    case("nothing changed: nothing compiles", (done.returncode, ran(done), on_service(done)) == (0, [], (0, 0)), said(done))

    write("Look/A.lean", FILES["Look/A.lean"].replace("by decide", "Nat.one_pos"))
    lake, ours, here = build("lake"), build("ours"), build("here")
    now = decisions("ours")
    case("the record says that it ran, and from which run each other result is", now.pop("Look.A")[0] == "ran" and now == {name: ("kept", of) for name, (_, of) in first.items() if name != "Look.A"}, (now, first))
    case("an edit of a proof: that module alone", (ours.returncode, ran(ours), ran(here)) == (0, ["Look.A"], ["Look.A"]), said(ours))
    case("and the same files", differ("ours", "lake") == [] == differ("ours", "here"), (differ("ours", "lake"), differ("ours", "here")))
    write("data.txt", "another line\n")
    lake, ours, here = build("lake"), build("ours"), build("here")
    # Native code can read each file that its library needs, and no record says so.
    asked = ["Look", "Look.C", "Look.D"]
    case("an edit of a file that a module reads: it, and the two that load native code", (ours.returncode, ran(ours), ran(here)) == (0, asked, asked), (said(ours), said(here)))
    case("and the same files", differ("ours", "lake") == [] == differ("ours", "here"), (differ("ours", "lake"), differ("ours", "here")))

    for which in ("first", "second"):
        done = build("ours", "Look.Asks")
        is_told = "it looked at secret.txt on the build service" in done.stdout
        case(f"a module that looks at a file that nobody declares compiles in every build, the {which}", (done.returncode, ran(done), on_service(done), is_told) == (0, ["Look.Asks"], (1, 0), which == "second"), said(done))
    build("lake", "Look.Asks"), build("here", "Look.Asks")

    if options.blobs:
        name = ".lake/build/lib/lean/Look/B.olean"
        digest = hashlib.sha256((options.work / "ours" / name).read_bytes()).hexdigest()
        lost = [file for file in options.blobs.rglob(f"*{digest}*") if file.is_file()]
        for file in lost:
            file.unlink()
        write("Look/C.lean", FILES["Look/C.lean"].replace("#eval fast b", "#eval fast a"))
        done = build("ours")
        case("the service lost an import: it goes there again", bool(lost) and (done.returncode, ran(done)) == (0, ["Look.C"]), (lost, said(done)))
        build("lake"), build("here")
        case("and the same files", differ("ours", "lake") == [] == differ("ours", "here"), (differ("ours", "lake"), differ("ours", "here")))

    write("Look/B.lean", FILES["Look/B.lean"] + "theorem wrong : b = 3 := rfl\n")
    done = build("ours")
    case("an error of the compiler is told", done.returncode == 1 and "Look/B.lean:4:" in done.stdout, said(done))
    write("Look/B.lean", FILES["Look/B.lean"])
    done = build("ours")
    case("without it: what stood before comes back", (done.returncode, on_service(done)[0]) == (0, 0), said(done))
    done = build("ours", more={"LAKE_REMOTE_EXEC": "grpc://127.0.0.1:1", "LAKE_REMOTE_EXEC_RECLIENT_DIR": "/nowhere", "LAKE_REMOTE_EXEC_FALLBACK": "fail"})
    case("a service that can not be reached is told, and nothing is done", done.returncode == 2 and "build service" in done.stderr, said(done))

    def stays(name):
        """The files of this unit of the lazy side that stay on the service, each with its digest there, as its record says that."""
        unit = name.replace("/", ".")
        done = subprocess.run([options.incremental, "show", "--store", options.work / "lazy-store", unit], capture_output=True, text=True, check=True)
        text = next(row["outputs"]["there"]["text"] for row in map(json.loads, done.stdout.splitlines()) if row["id"] == results[unit])
        return {part: of.split("/")[0] for part, of in (line.split("\t") for line in text.splitlines())}

    def held(*names):
        """Where the service keeps these files of the lazy side, of those that it has."""
        return [file for name in names for digest in stays(name).values() for file in options.blobs.rglob(f"*{digest}*")]

    def in_store(name):
        """Whether the store of the lazy side has each file of this module that stays on the service."""
        return all((options.work / "lazy-store/objects" / digest).is_file() for digest in stays(name).values())

    def lose(*names, spoils=None):
        """Takes these files of the lazy side from the service, or gives them the bytes that `spoils` makes, and says how many it had."""
        files = held(*names)
        for file in files:
            data = file.read_bytes()
            file.unlink()
            if spoils:
                file.write_bytes(spoils(data))
        return len(files)

    def differs(other):
        """The files of the lazy side that are not those of the other one, but for two modules that no target needs."""
        return [name for name in differ("lazy", other) if not re.search(r"Look/(Asks|Slow)\.", name)]

    def came(done):
        said = re.search(r"leanplug: (\d+) files came from the build service", done.stderr)
        return int(said[1]) if said else 0

    def made_again(done):
        said = re.search(r"it had lost files of (\d+) of them, which it made again", done.stderr)
        return int(said[1]) if said else 0

    build("lake")
    done = build("lazy")
    case("the same with the files left there: every module", (done.returncode, ran(done)) == (0, MODULES), said(done))
    here = sorted(files("lazy"))
    expected = sorted(f"lib/lean/{name.replace('.', '/')}.qcontrib" for name in MODULES)
    case("here are only the records that the next build reads, and no native code", (here, code("lazy")) == (expected, {}), (here, code("lazy")))
    done = build("lazy")
    case("nothing changed: nothing compiles and nothing comes", (done.returncode, ran(done), on_service(done), came(done)) == (0, [], (0, 0), 0), said(done))
    done = build("lazy", brings=True)
    case("--files brings them, and they are those of Lake", done.returncode == 0 and ran(done) == [] and differs("lake") == [] and code("lazy") == code("lake"), (said(done), differs("lake"), code("lazy"), code("lake")))
    done = build("lazy", brings=True)
    case("and once more brings nothing", (done.returncode, came(done)) == (0, 0), said(done))
    write("Look/B.lean", FILES["Look/B.lean"].replace("a + 1", "1 + a").replace("Nat.succ_pos a", "by decide"))
    lake, done = build("lake"), build("lazy")
    found = (done.returncode, [name for name in files("lazy") if "Look/B." in name])
    case("after an edit no file of the old result is here", found == (0, ["lib/lean/Look/B.qcontrib"]), (found, said(done)))
    wrong = options.work / "lazy/.lake/build/lib/lean/Look/B.olean"
    wrong.write_text("no file of Lean")
    write("Look/D.lean", FILES["Look/D.lean"].replace("def text", "def other"))
    lake, done = build("lake"), build("lazy")
    case("another file at the place of one that stayed there is not used", (done.returncode, ran(done)) == (0, ["Look.D"]), said(done))
    done = build("lazy", brings=True)
    case("and --files puts the right one there", done.returncode == 0 and differs("lake") == [], (said(done), differs("lake")))
    done = build("lazy", is_there=False)
    build("here")
    case("then a build without the service compiles here, with the same files", done.returncode == 0 and differs("here") == [], (said(done), differs("here")))
    done = build("lazy")
    case("and with it again all comes from the store", (done.returncode, ran(done), on_service(done)) == (0, [], (0, 0)), said(done))
    done = build("lazy", more={"LAKE_REMOTE_EXEC_LAZY": "0"})
    case("without the laziness all files come, and none compiles", done.returncode == 0 and ran(done) == [] and differs("lake") == [], (said(done), differs("lake")))

    for number, (wait, at_once) in enumerate([(0.5, 1), (1.5, 1), (2.5, 1), (0.5, 2), (1.5, 2), (2.5, 2)]):
        new = {
            "Look/B.lean": f"import Look.A\ndef b : Nat := a + {number + 5}\ntheorem b_pos : 0 < b := by decide\n",
            "Look/Slow.lean": FILES["Look/Slow.lean"] + f"theorem slow_{number} : slow = b := rfl\n",
            "data.txt": f"line {number}\n",
        }

        def changes(tree):
            time.sleep(wait)
            for file, text in new.items():
                (tree / file).write_text(text)

        write("Look/D.lean", FILES["Look/D.lean"] + f"def d_{number} : Nat := b\n")
        build("lazy", "Look.Slow", at_once=at_once, meanwhile=changes)
        for file, text in new.items():
            write(file, text)
        lake, done = build("lake", "Look.Slow"), build("lazy", "Look.Slow", brings=True)
        again = build("lazy", "Look.Slow")
        what = f"{at_once} at once and three files that change after {wait} s: the next build has the files of Lake"
        other = [name for name in differ("lazy", "lake") if re.search(r"Look/(A|B|D|Slow)\.", name)]
        case(what, (lake.returncode, done.returncode, ran(again), other) == (0, 0, [], []), (said(done), ran(again), other))
    for file in ("Look/B.lean", "Look/D.lean", "data.txt"):
        write(file, FILES[file])

    # The store lost an object of a result that a build keeps, or has other bytes there. What lies at the place of the file has the bytes.
    build("ours"), build("lazy")
    lost = [(side, name, is_cut) for side, name in (("ours", "Look/B.olean"), ("lazy", "Look/B.qcontrib")) for is_cut in (False, True)]
    for number, (side, name, is_cut) in enumerate(lost):
        digest = hashlib.sha256((options.work / side / ".lake/build/lib/lean" / name).read_bytes()).hexdigest()
        thing = options.work / f"{side}-store/objects" / digest
        was = thing.read_bytes()
        thing.unlink()
        if is_cut:
            thing.write_bytes(was[:-1])
        write("Look/C.lean", FILES["Look/C.lean"].replace("#eval fast b", f"#eval fast {number + 60}"))
        lake, done = build("lake"), build(side)
        what = f"the store of {side} {'has other bytes for' if is_cut else 'lost'} the {name} of a module that is kept"
        case(f"{what}: what imports it compiles", (lake.returncode, done.returncode, ran(done)) == (0, 0, ["Look.C"]), said(done))
        thing.unlink(missing_ok=True)
        thing.write_bytes(was)
    done = build("lazy", brings=True)
    other = [name for name in differ("ours", "lake") if not re.search(r"Look/(Asks|Slow)\.", name)]
    case("and both have the files of Lake", (done.returncode, other, differs("lake")) == (0, [], []), (said(done), other, differs("lake")))

    if options.blobs:
        shutil.rmtree(options.work / "lazy/.lake")
        done = build("lazy")
        case("without the build directory the results come from the store", (done.returncode, ran(done)) == (0, []), said(done))
        lost = lose("Look/B")
        done = build("lazy")
        case("the service lost files of a module that nobody needs now: nothing is said", lost and (done.returncode, ran(done), made_again(done)) == (0, [], 0), (lost, said(done)))
        write("Look/C.lean", FILES["Look/C.lean"].replace("#eval fast b", "#eval fast 7"))
        done = build("lazy")
        case("one that imports it compiles: that module compiles there again first", (done.returncode, ran(done), made_again(done)) == (0, ["Look.C"], 1), said(done))
        lost = lose("Look/A", "Look/B", "Look/D", "Look/M", "Look/N", "Look")
        write("Look/C.lean", FILES["Look/C.lean"].replace("#eval fast b", "#eval fast 8"))
        done = build("lazy")
        # Of the two that it imports, one that the store has the files of needs no compile: they go from there.
        needed = [name for name in "AB" if not in_store(f"Look/{name}")]
        case("the same where the files of all are lost", lost and needed and (done.returncode, ran(done), made_again(done)) == (0, ["Look.C"], len(needed)), (lost, needed, said(done)))
        loaded = next(unit for unit in results if unit in ("Fast:shared", "Fast:dynlib"))
        for what, names, again in (("the library that it loads", [loaded], 1), ("that, its object and its C code", [loaded, "Fast:c.o", "Fast"], 3)):
            lost = lose(*names)
            write("Look/C.lean", FILES["Look/C.lean"].replace("#eval fast b", f"#eval fast {again + 20}"))
            done = build("lazy")
            case(f"the same with {what}", lost and (done.returncode, ran(done), made_again(done)) == (0, ["Look.C"], again), (lost, said(done)))

        # The service loses the files of Look.B again each time that they are there. A build has a module compile there again once.
        write("Look/C.lean", FILES["Look/C.lean"].replace("#eval fast b", "#eval fast 30"))
        gone, ended, losses = held("Look/B"), threading.Event(), []

        def loses():
            while not ended.is_set():
                for file in gone:
                    with contextlib.suppress(FileNotFoundError):
                        file.unlink()
                        losses.append(file.name)
                time.sleep(0.0005)

        losing = threading.Thread(target=loses)
        losing.start()
        try:
            done = build("lazy")
        finally:
            ended.set()
            losing.join()
        twice = {name for name in losses if losses.count(name) > 1}
        why = re.search(r"^failed +Look\.C: .*$", done.stdout + done.stderr, re.M)
        is_named = why and ("Look.B" in why[0] or "Look/B" in why[0])
        case("a file that the service loses twice in one build: it fails and names the module", twice and is_named and (done.returncode, ran(done)) == (1, []), (twice, why and why[0], [line for line in done.stdout.splitlines() if "Look.C" in line], said(done)))
        build("lake")
        done = build("lazy")
        case("the next build has the module that failed, and nothing of it was kept", (done.returncode, ran(done)) == (0, ["Look.C"]), said(done))
        lost = lose("Look/A", "Look/N")
        done = build("lazy", brings=True)
        case("--files has those compiled again that the service lost", done.returncode == 0 and made_again(done) >= 2 and differs("lake") == [], (lost, said(done), differs("lake")))

        def changed(name, number):
            write(f"Look/{name}.lean", FILES[f"Look/{name}.lean"].replace("+ 1", f"+ {number}"))

        def begins():
            """How many runs the last build of this side had: each writes a first line of its own."""
            return sum("program" in json.loads(line) for line in (options.work / "lazy-decisions").read_text().splitlines())

        for number, (what, spoils) in enumerate({"other bytes": lambda data: bytes([data[0] ^ 1]) + data[1:], "half of its bytes": lambda data: data[: len(data) // 2]}.items()):
            changed("N", number + 30)
            build("lake"), build("lazy")
            spoilt = lose("Look/N", spoils=spoils)
            done = build("lazy", brings=True)
            lake, here = files("lake"), files("lazy")
            wrong = [name for name in here if name in lake and here[name] != lake[name]]
            is_named = done.returncode != 0 and "Look" in done.stdout + done.stderr
            case(f"files of the service have {what}: none of them comes here", spoilt and wrong == [] and (is_named or differs("lake") == []), (spoilt, wrong, said(done)))
            lose("Look/N")
            done = build("lazy", brings=True)
            case("and once it has lost them they are made again", done.returncode == 0 and differs("lake") == [], (said(done), differs("lake")))

        done = build("lazy", "Look.Last")
        lost = lose("Look/Moment", "Look/Later")
        changed("After", 2)
        first, runs, second = build("lazy", "Look.Last"), begins(), build("lazy", "Look.Last")
        is_told = re.search(r"lost files of Look\.(Moment|Later), Look\.(Moment|Later), which .* begins once more", first.stderr)
        case("two modules that compile to other ones then: the same build begins once more", (done.returncode, first.returncode, runs, ran(first)) == (0, 0, 2, ["Look.After", "Look.Last", "Look.Later", "Look.Moment"]) and is_told and not re.search("^(failed|cannot)", first.stdout, re.M), (lost, said(done), said(first), runs))
        case("and the next one has nothing to do", (second.returncode, ran(second), begins()) == (0, [], 1), said(second))
        lost = lose("Look/Moment", "Look/Again")
        changed("After", 3)
        first, runs, second = build("lazy", "Look.Last"), begins(), build("lazy", "Look.Last")
        again = ["Look.After", "Look.Again", "Look.Last", "Look.Moment"]
        case("one that the first run did not meet: it asks for the files of all before it begins once more", (first.returncode, runs, ran(first)) == (0, 2, again) and (second.returncode, ran(second), begins()) == (0, [], 1), (lost, said(first), said(second)))

        # The service clears space: of each layer it loses the files of a module that compiles to others now, and of one that does not.
        turns = time.monotonic_ns() + 45 * 10**9
        for layer in range(4):
            write(f"Look/L{layer}w.lean", FILES[f"Look/L{layer}w.lean"].replace("TURNS", str(turns)))
        done = build("lazy", "Look.Top")
        is_before = time.monotonic_ns() < turns
        time.sleep(max(0, turns - time.monotonic_ns()) / 10**9 + 1)
        lost = lose(*(f"Look/L{layer}{name}" for layer in range(4) for name in "wx"))
        write("Look/Top.lean", FILES["Look/Top.lean"].replace(":= 1", ":= 2"))
        first, runs = build("lazy", "Look.Top"), begins()
        again = set(ran(first))
        must, may = {"Look.Top", *(f"Look.L{layer}w" for layer in range(4))}, {f"Look.L{layer}x" for layer in range(4)}
        case("the service lost half of sixteen modules in four layers: one command makes them again, and no other one", is_before and lost and (done.returncode, first.returncode, runs) == (0, 0, 2) and must <= again <= must | may, (is_before, lost, said(done), said(first), runs))
        brought = build("lazy", "Look.Top", brings=True)
        shutil.rmtree(options.work / "lake/.lake", ignore_errors=True)
        lake = build("lake", "Look.Top")
        wrong = [name for name in files("lake").keys() | files("lazy").keys() if re.search(r"/(L\d\w|Top)\.", name) and files("lake").get(name) != files("lazy").get(name)]
        case("and all sixteen and what imports them have the files of Lake", (brought.returncode, lake.returncode, wrong) == (0, 0, []) and sum("/L" in name for name in files("lazy")) >= 16, (said(brought), said(lake), wrong))

    lake, done = build("lake", "Zoo"), build("ours", "Zoo")
    found = on_service(done), native(done)
    case("a module that loads the code of several others: the service had Lake's result", (lake.returncode, done.returncode, found) == (0, 0, ((0, 3), (0, 4))), (said(lake), said(done)))

    write("lakefile.toml", LAKEFILE.replace(str(DEPTH), str(DEPTH + 1)))
    done = build("ours")
    case("the control: with another option of the compiler the service has no result", done.returncode == 0 and on_service(done) == (len(MODULES), 0), said(done))
    with (options.work / "ours/.lake/build/lib/lean/Look/A.olean").open("ab") as file:
        file.write(b"x")
    case("the control: a file with another byte is found", "lib/lean/Look/A.olean" in differ("ours", "lake"), "it is not found")
    print(f"{len(failed)} failed")
    return bool(failed)


if __name__ == "__main__":
    sys.exit(main())
