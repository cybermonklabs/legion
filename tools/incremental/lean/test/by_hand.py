#!/usr/bin/env python3
"""Asks the plug-in by hand, with no engine, what the engine's tests ask of every language, in its Lean form.

    by_hand.py --work DIR --toolchain DIR --plugin PROGRAM --cache DIR [--wrap COMMAND]

It compiles a part of the garden through `run`, then changes files and asks again.
"""

import argparse
import json
import os
import pathlib
import shutil
import subprocess
import sys
import time

HERE = pathlib.Path(__file__).resolve().parent


def own(kind, key):
    return {"own": [kind, key]}


class Ended(Exception):
    """The plug-in ended, with its reason if it gave one."""


class PlugIn:
    def __init__(self, options, project):
        self.env = {"HOME": options.work, "PATH": f"{options.toolchain}/bin:/usr/bin:/bin", "LEAN_SYSROOT": options.toolchain}
        self.command = [*options.wrap.split(), *options.plugin.split(), options.cache]
        self.process = subprocess.Popen(self.command, cwd=project, env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
        self.names, self.facts, self.runs, self.asked = [], [], 0, {}
        self.project, self.places = project, self.read()["plugin"]["places"]

    def say(self, message):
        self.process.stdin.write(json.dumps(message) + "\n")
        self.process.stdin.flush()

    def read(self):
        line = self.process.stdout.readline()
        if not line:
            raise Ended("without a reason")
        message = json.loads(line)
        if isinstance(message, dict) and "failed" in message:
            raise Ended(message["failed"])
        if isinstance(message, dict) and "outputs" in message.get("ran", {}):
            self.compare_times(message["ran"]["outputs"].values())
        return message

    def compare_times(self, outputs):
        """Compares the time of each file of a module with that of a file written now, just after the line that says that the
        module ended. The engine takes an output with the time of the line, or a later one, for changed by somebody else."""
        # a new file: a kernel can give one that somebody has looked at a finer time than the others
        clock = os.open(self.project / ".lake", os.O_TMPFILE | os.O_WRONLY)
        now = os.fstat(clock).st_ctime_ns
        os.close(clock)
        files = [self.project / self.places[one["path"][0]] / one["path"][1] for one in outputs if "path" in one]
        waited.append(bool(files) and all(file.stat().st_ctime_ns < now for file in files))

    def answer(self, *questions, asker=None):
        self.say({"answer": {"asker": asker, "questions": list(questions), "values": []}})
        return self.read()["answers"]

    def many(self, *groups):
        """The answers to one request for several askers."""
        self.say({"answer_many": [{"asker": asker, "questions": questions} for asker, questions in groups]})
        return self.read()["answers"]

    def one(self, question, asker=None):
        given = self.answer(question, asker=asker)[0]
        return given["answer"] if isinstance(given, dict) and "answer" in given else given

    def ran(self, unit):
        """What the plug-in says of `unit` after it ran."""
        self.say({"run": {"id": self.runs, "units": [{"unit": unit, "why": "no_record"}]}})
        self.runs += 1
        ran = None
        while "done" not in (message := self.read()):
            self.names += message.get("names", [])
            self.facts += message.get("facts", [])
            ran = message.get("ran", ran)
        return ran

    def run(self, unit):
        """What `unit` asked, by its name; fails if it fails."""
        ran = self.ran(unit)
        if ran["ended"] != "done" or ran["complete"] is not True:
            sys.exit(f"{unit}: {ran.get('word')} {ran.get('complete')}")
        stated = ran["asked"] + [n for part in ran.get("parts", []) for n in part["asked"]]
        facts = [self.facts[n] for n in stated if isinstance(n, int)]
        if not facts:
            sys.exit(f"{unit} asked nothing of the plug-in's own")
        self.asked[unit] = ran["asked"]
        return {unit: {json.dumps(self.names[q]): a for q, a in facts}}

    def run_asking(self, unit, question):
        """Runs `unit` and asks `question` over and over meanwhile. Gives each answer, and whether the unit had ended by then,
        which is when its `ran` line was there."""
        self.say({"run": {"id": self.runs, "units": [{"unit": unit, "why": "no_record"}]}})
        self.runs += 1
        seen, ended, done = [], False, False
        while not done:
            self.say({"answer": {"asker": None, "questions": [question], "values": []}})
            while "answers" not in (message := self.read()):
                self.names += message.get("names", [])
                self.facts += message.get("facts", [])
                ended |= "ran" in message
                done |= "done" in message
            seen.append((message["answers"][0]["answer"], ended))
        return seen


failures = []
# for each module that ended, whether each of its files is older than the line that says so
waited = []


def check(what, holds, seen=""):
    print(f"{'ok  ' if holds else 'FAIL'} {what}{f': {seen}' if seen else ''}", flush=True)
    if not holds:
        failures.append(what)


def main():
    parser = argparse.ArgumentParser()
    for name in ("work", "toolchain", "plugin", "cache"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--wrap", default="")
    options = parser.parse_args()
    project = pathlib.Path(options.work) / "by-hand"
    if project.exists():
        shutil.rmtree(project)
    shutil.copytree(HERE / "garden", project)
    lean = PlugIn(options, project)

    units = {u["unit"]: u for u in lean.answer({"units": None})[0]["value"]}
    sources = {str(p.relative_to(project).with_suffix("")).replace("/", ".") for p in project.rglob("*.lean")}
    check("each source file is a unit", units.keys() == sources, len(units))
    check("a unit needs what it imports", units["Garden.Near"]["needs"] == ["Garden.Shed"])
    check("a module may not be kept before what it needs has a record", lean.one({"may_keep": "Garden.Near"}) is None)

    asked = {}
    for unit in ("Garden.Basic", "Garden.Tools", "Garden.Shed", "Garden.Near", "Garden.Seeds", "Garden.Count"):
        asked |= lean.run(unit)
    check("a module whose imports have records may be kept", lean.one({"may_keep": "Garden.Near"}) is not None)

    wrong = 0
    for unit, facts in asked.items():
        questions = list(facts)
        for question, given in zip(questions, lean.answer(*map(json.loads, questions), asker=unit), strict=True):
            wrong += given["answer"] != facts[question]
    counts = {unit: len(facts) for unit, facts in asked.items()}
    check("asked again, every question has the answer that the compile saw", len(counts) == 6 and wrong == 0, counts)

    # Test 5: one question, two modules, two answers
    pairs = [(a, b) for a in asked for b in asked if a < b]
    two, own_answer = 0, 0
    for a, b in pairs:
        questions = [q for q in asked[a].keys() & asked[b].keys() if asked[a][q] != asked[b][q]]
        two += len(questions)
        for unit in (a, b) if questions else ():
            given = lean.answer(*map(json.loads, questions), asker=unit)
            own_answer += sum(g["answer"] == asked[unit][q] for q, g in zip(questions, given, strict=True))
    seen = f"{two} questions differ in {len(pairs)} pairs of modules"
    check("an answer for one module is not given to another (test 5)", two and own_answer == 2 * two, seen)

    # Several askers in one request: lists of other lengths, and for two modules the same questions with other answers
    a, b = next((a, b) for a, b in pairs if any(asked[a][q] != asked[b][q] for q in asked[a].keys() & asked[b].keys()))
    both = [q for q in asked[a].keys() & asked[b].keys() if asked[a][q] != asked[b][q]]
    lists = [(a, both), (b, []), (b, both), *((unit, list(facts)[: 100 * place + 1]) for place, (unit, facts) in enumerate(asked.items()))]
    lean.say({"answer_many": [{"asker": unit, "questions": [json.loads(q) for q in questions]} for unit, questions in lists]})
    given = [g["answer"] for g in lean.read()["answers"]]
    right = [asked[unit][q] for unit, questions in lists for q in questions]
    mixed = [asked[unit][q] for unit, questions in ((b, both), (a, both), *lists[3:]) for q in questions]
    check("each of several askers gets its own answers, in their order", given == right and right != mixed, [len(q) for _, q in lists])

    # The order of the imports: `Garden.SeedsUsed` imports `Garden.Seeds`, then `Garden.Shed`
    listed = own("modules", "")
    used = project / "Garden/SeedsUsed.lean"
    text = used.read_text()
    questions = own("sees", "Garden.SeedsUsed"), own("graph", "Garden.SeedsUsed")
    before = lean.one(questions[0]), lean.one(listed, "Garden.SeedsUsed"), lean.one(questions[1])
    used.write_text(text.replace("import Garden.Seeds\nimport Garden.Shed\n", "import Garden.Shed\nimport Garden.Seeds\n"))
    after = lean.one(questions[0]), lean.one(listed, "Garden.SeedsUsed"), lean.one(questions[1])
    used.write_text(text)
    check("two imports that change places change the list", None not in before + after and before[1] != after[1])
    check("so what the module sees must show their order", before[0] != after[0])
    check("and so must the graph, on which that rests", before[2] != after[2])

    # How a module is imported: `Garden.Box.All` imports all of `Garden.Box.A`, what others may not see included
    lean.run("Garden.Box.A")
    whole = project / "Garden/Box/All.lean"
    text = whole.read_text()
    shown = own("module", "Garden.Box.A")
    questions = own("sees", "Garden.Box.All"), own("graph", "Garden.Box.All")
    before = lean.one(questions[0]), lean.one(shown, "Garden.Box.All"), lean.one(questions[1])
    whole.write_text(text.replace("import all Garden.Box.A", "import Garden.Box.A"))
    after = lean.one(questions[0]), lean.one(shown, "Garden.Box.All"), lean.one(questions[1])
    whole.write_text(text)
    check("an import that shows less changes how the module sees it", None not in before + after and before[1] != after[1])
    check("so what the module sees must show how each is imported", before[0] != after[0])
    check("and so must the graph beside it", before[2] != after[2])

    # Names from code: `Garden.Veil.Helper` loads only the code of `Garden.Veil.Inner`, which the answer for all says nothing of
    for unit in ("Garden.Veil.Deep", "Garden.Veil.Inner", "Garden.Veil.Mid"):
        lean.run(unit)
    inner = project / "Garden/Veil/Inner.lean"
    text = inner.read_text()
    named = own("resolve", "Garden.Veil.inner @privateConst")
    before = lean.one(named), lean.one(named, "Garden.Veil.Helper"), lean.one(own("sees", "Garden.Veil.Helper"))
    inner.write_text(text.replace("inner : Nat := 0", "inner : Nat := 1"))
    lean.run("Garden.Veil.Inner")
    after = lean.one(named), lean.one(named, "Garden.Veil.Helper"), lean.one(own("sees", "Garden.Veil.Helper"))
    check("another body of a name from code changes the answer for the module", None not in before + after and before[1] != after[1])
    check("the answer for all stays, since the name is declared where it was", before[0] == after[0])
    check("so what the module sees must show the record of that module", before[2] != after[2])
    inner.write_text(text)
    lean.run("Garden.Veil.Inner")

    # Test 11: `Garden.Near` looks for `rake` in `Garden.Shed` first and does not find it there
    nearer = own("resolve", "Garden.Shed.rake @privateConst")
    check("the compile asked for the nearer name, and it was absent", asked["Garden.Near"].get(json.dumps(nearer)) is False)
    records = own("records", "")
    before = lean.one(nearer), lean.one(own("sees", "Garden.Near")), lean.one(nearer, "Garden.Near"), lean.one(records)
    shed = project / "Garden/Shed.lean"
    older = (project / ".lake/build/lib/lean/Garden/Shed.qcontrib").read_bytes()
    shed.write_text(shed.read_text().replace("end Garden.Shed", "def rake (n : Nat) : Nat := n + 100\n\nend Garden.Shed"))
    meanwhile = lean.run_asking("Garden.Shed", nearer)
    after = lean.one(nearer), lean.one(own("sees", "Garden.Near")), lean.one(nearer, "Garden.Near"), lean.one(records)
    early = [answer for answer, ended in meanwhile if not ended]
    late = [answer for answer, ended in meanwhile if ended]
    check("an answer changes only after the line that says that the unit ended", early and set(early) == {before[0]}, f"{len(early)} answers before it")
    check("and has changed after it", late and set(late) == {after[0]}, f"{len(late)} after it")
    check("the module sees the same", before[1] == after[1])
    check("its answer is another one", before[2] is False and after[2] not in (False, None))
    check("so an answer for all from before the import was compiled must not be used after it (test 11)", before[0] != after[0])
    check("nor must one that is kept as long as the records are the same", before[3] != after[3])
    lean.run("Garden.Shed")
    check("a module that compiles to the same leaves the records as they are", lean.one(records) == after[3])

    # Test 1: an empty module before the others
    check("the compile asked for the list of its imports", json.dumps(listed) in asked["Garden.Count"])
    questions = listed, own("sees", "Garden.Count"), own("graph", "Garden.Count")
    before = *map(lean.one, questions), lean.one(listed, "Garden.Count")
    (project / "Garden/Empty.lean").write_text("/-! Nothing. -/\n")
    basic = project / "Garden/Basic.lean"
    basic.write_text("import Garden.Empty\n" + basic.read_text())
    lean.answer({"units": None})
    for unit in ("Garden.Empty", "Garden.Basic", "Garden.Tools"):
        lean.run(unit)
    after = *map(lean.one, questions), lean.one(listed, "Garden.Count")
    check("a new, empty import changes the list", before[3] != after[3])
    check("the answer for all does not show it, since it holds no list of any module", before[0] == after[0])
    check("so what the module sees must show it (test 1)", before[1] != after[1])
    check("and so must the graph, four modules above the new one", before[2] != after[2])

    # A file that is half written (test 18 of the contract). First the record of an import
    questions = own("records", ""), own("graph", "Garden.Near"), {"may_keep": "Garden.Near"}
    before = [*map(lean.one, questions)]
    of_all = [own("records", ""), *map(json.loads, asked["Garden.Near"])]
    whole_of_all = [g["answer"] for g in lean.answer(*of_all)]
    record = project / ".lake/build/lib/lean/Garden/Shed.qcontrib"
    whole = record.read_bytes()
    record.write_bytes(whole[: len(whole) // 2])
    together = [g["answer"] for g in lean.answer(*of_all, {"units": None})[:-1]]
    half = [*map(lean.one, questions)]
    half_of_all = [g["answer"] for g in lean.answer(*of_all)]
    others = sum(a != b for a, b in zip(whole_of_all[1:], half_of_all[1:], strict=True))
    record.write_bytes(whole)
    lean.answer({"units": None})
    check("while the record of an import is half written, no answer rests on the rest", None not in before and half[0] != before[0] and half[1:] == [None, None], half)
    check("the answers of one request are of one state, though the units in it read a record again", others and together == half_of_all, f"{others} answers for all are other ones")
    check("and when it is whole, each answer is as it was", [*map(lean.one, questions)] == before)
    # The engine puts an older result back after it asked whether the module may be kept, and asks for no units after that
    lean.one({"may_keep": "Garden.Shed"})

    def put(data):
        new = record.with_name("new")
        new.write_bytes(data)
        new.rename(record)

    put(older)
    without = [g["answer"] for g in lean.answer(*of_all)]
    lean.answer({"units": None})
    with_units = [g["answer"] for g in lean.answer(*of_all)]
    record.write_bytes(whole)
    lean.answer({"units": None})
    check("a request that does not ask for the units sees a result that was put back too", without == with_units != whole_of_all)
    # nobody asks about Shed any more, so only the units show that its record is another one
    below, states = own("below", "Garden.Near"), []
    for _ in range(2):
        lean.one({"may_keep": "Garden.Near"})
    for data in (whole, older):
        put(data)
        states.append(lean.many(("Garden.Near", [below]), (None, [{"units": None}]))[0]["answer"])
        states.append(lean.one(below, "Garden.Near"))
    check("nor does it matter who else asks for the units in a request", states[0] == states[1] != states[2] == states[3], states)
    # what a module sees finds the change by itself in a plug-in that has not looked at the record since it began
    put(whole)
    other = PlugIn(options, project)
    other.answer({"units": None})
    before = other.one(own("records", ""))
    put(older)
    together = other.answer(own("records", ""), own("sees", "Garden.Near"))[0]["answer"]
    after = other.one(own("records", ""))
    other.process.stdin.close()
    check("what all records hold is said after what the other answers found there", together == after != before, [before, together, after])
    put(whole)
    lean.answer({"units": None})
    # then its source, which was compiled when it was whole. Another process answers, since this one knows what it saw before
    questions = own("graph", "Garden.Near"), own("sees", "Garden.Near")
    before, whole = [*map(lean.one, questions)], shed.read_bytes()
    states = []
    for text in b"import Gard", whole:
        shed.write_bytes(text)
        other = PlugIn(options, project)
        other.answer({"units": None})
        states.append([*map(other.one, questions)])
        other.process.stdin.close()
        other.process.wait()
    lean.answer({"units": None})
    check("what a module sees below it is what was compiled, while a source there is half written and after it", None not in before and states == [before, before], states)

    # A file that a compile looks for and does not find
    look = 'import Lean.Elab.Command\n\nrun_cmd do\n  Lean.logInfo m!"{← System.FilePath.pathExists "nowhere.txt"}"\n'
    (project / "Garden/Look.lean").write_text(look)
    # and a compile that takes long
    (project / "Garden/Slow.lean").write_text("import Lean.Elab.Command\n\nrun_cmd IO.sleep 8000\n")
    root = project / "Garden.lean"
    root.write_text(root.read_text() + "import Garden.Look\nimport Garden.Slow\n")
    lean.answer({"units": None})
    lean.run("Garden.Look")
    check("a file that was not there is said to be absent", [{"file": "nowhere.txt"}, False] in lean.asked["Garden.Look"])
    inputs = own("compile", "Garden.Look")
    check("a compile says itself which inputs it had", [inputs, lean.one(inputs)] in lean.asked["Garden.Look"])
    (project / "Garden/Path.lean").write_text('import Lean.Elab.Command\n\nrun_cmd do\n  discard <| IO.getEnv "PATH"\n')
    root.write_text(root.read_text() + "import Garden.Path\n")
    lean.answer({"units": None})
    ran = lean.ran("Garden.Path")
    check("a module that reads PATH is not called complete", ran["ended"] == "done" and "PATH" in str(ran["complete"]), ran["complete"])

    # What no question stands for: who holds a lock, what a process finds under its own name, what a device gives, what a
    # program did, and where a file went
    opened = 'let h ← IO.FS.Handle.mk "{}" .read\n  discard <| h.{}'.format
    unasked = {
        "Gate": (opened("notes.txt", "tryLock"), "lock"),
        "Self": ('discard <| IO.FS.readFile "/proc/self/cwd/notes.txt"', "/proc/self"),
        "Twice": ('discard <| IO.FS.readFile "//proc/self/cwd/notes.txt"', "//proc/self"),
        "Beside": ('discard <| IO.FS.readFile "/dev/fd/../cwd/notes.txt"', "/dev/fd"),
        "Dice": (opened("/dev/urandom", "read 4"), "/dev/urandom"),
        "Helper": ('discard <| IO.Process.output {cmd := (← IO.appPath).toString, args := #["--version"]}', "`exec` of"),
        "Mover": ('let d ← IO.FS.createTempDir\n  IO.FS.writeFile (d / "a") ""\n  IO.FS.rename (d / "a") (d / "b")\n  IO.FS.removeDirAll d', "`rename` of"),
    }
    for name, (act, _) in unasked.items():
        (project / f"Garden/{name}.lean").write_text(f"import Lean.Elab.Command\n\nrun_cmd do\n  {act}\n")
        root.write_text(root.read_text() + f"import Garden.{name}\n")
    lean.answer({"units": None})
    for name, (_, word) in unasked.items():
        ran = lean.ran(f"Garden.{name}")
        check(f"nor is one that reads this: {word}", ran["ended"] == "done" and word in str(ran["complete"]), ran.get("complete", ran.get("word")))

    # `..` leads out of the toolchain, and after a link not to where it seems to lead
    outside = pathlib.Path(options.work).resolve() / "outside"
    (outside / "deep").mkdir(parents=True, exist_ok=True)
    (outside / "note.txt").write_text("a note\n")
    (project / "turn").symlink_to(outside / "deep")
    library = pathlib.Path(options.toolchain) / "lib/lean"
    ways = {"Out": f"{library}/{os.path.relpath(outside, library.resolve())}/note.txt", "Turn": "turn/../note.txt"}
    for name, path in ways.items():
        (project / f"Garden/{name}.lean").write_text(f'import Lean.Elab.Command\n\nrun_cmd do\n  discard <| IO.FS.readFile "{path}"\n')
        root.write_text(root.read_text() + f"import Garden.{name}\n")
    lean.answer({"units": None})
    for name, path in ways.items():
        ran = lean.ran(f"Garden.{name}")
        read = [one[0]["file"] if isinstance(one, list) else one.get("file") for one in ran["asked"] if "file" in (one[0] if isinstance(one, list) else one if isinstance(one, dict) else {})]
        found = [p for p in read if (project / p).resolve() == outside / "note.txt"]
        check(f"a file read as {path} is an input", ran["complete"] is True and len(found) == 1, [ran["complete"], read])

    # What it made for itself is no input, and the toolchain's solver reads only that
    for name in ("Drafts", "Solved"):
        ran = lean.ran(f"Garden.{name}")
        check(f"a module that uses files of its own is complete: {name}", ran["ended"] == "done" and ran["complete"] is True, ran.get("complete"))

    # Where Lean ran out of heartbeats it does not say what counted
    low = own("below", "Garden.Tired")
    lean.run("Garden.Num")
    ran = lean.ran("Garden.Tired")
    stated, before = [one[1] for one in ran["asked"] if isinstance(one, list) and one[0] == low], lean.one(low)
    check("a module that ran out of heartbeats asks for all that is below it", ran["complete"] is True and stated == [before], ran["complete"])
    num = project / "Garden/Num.lean"
    num.write_text(num.read_text().replace("end Garden", "theorem nobody_asks : 1 + 1 = 2 := rfl\n\nend Garden"))
    lean.run("Garden.Num")
    check("and that changes with a theorem that it never asked for", before != lean.one(low))

    # A line that comes too early is in the tick of the last write only now and then, so this takes many
    for _ in range(30):
        lean.ran("Garden.Lane")

    # The input ends while a module compiles: the next engine works in the same directory
    stages, olean = project / ".lake/build/leanplug", project / ".lake/build/lib/lean/Garden/Slow.olean"
    lean.say({"run": {"id": lean.runs, "units": [{"unit": "Garden.Slow", "why": "no_record"}]}})
    # it has this directory from its start, and files in it only at its end
    while not list(stages.glob("Garden.Slow.*")):
        time.sleep(0.05)
    time.sleep(2)
    lean.process.stdin.close()
    began = time.monotonic()
    lean.process.wait()
    took = time.monotonic() - began
    check("the plug-in ends at once when its input does", took < 4, f"{took:.1f} s")
    time.sleep(max(0, 12 - took))
    check("and puts nothing in place afterwards", not olean.exists())
    # what another build of the plug-in left in the cache
    index = pathlib.Path(options.cache) / "usage/v1/tci"
    (index / "blobs").mkdir(parents=True, exist_ok=True)
    (index / f"{'0' * 64}.json").write_text("{}")
    (index / "blobs" / ("0" * 64)).write_text("")
    lean = PlugIn(options, project)
    check("the next one removes what was left", not stages.exists())
    lean.answer({"units": None})
    lean.process.stdin.close()
    lean.process.wait()
    left = [p.name for p in (*index.glob("*.json"), *(index / "blobs").iterdir())]
    check("one index of the toolchain stays in the cache", len(left) == 2 and not any(name.startswith("0" * 64) for name in left), left)

    # Projects that this plug-in would not build as Lake does, and one beside them that it does
    needs = '[[input_file]]\nname = "paper"\npath = "{}"\n'.format
    # each with the end of its lakefile, what stands at the start of some files, and why one of its modules is refused, if it is
    projects = [
        ("needs-library", 'needs = ["Other"]\n\n[[lean_lib]]\nname = "Other"\nglobs = []\n', {}, "Garden.Basic", "needs targets"),
        ("package-beside", '\n[[require]]\nname = "tools"\npath = "../tools"\n', {"Garden/Basic.lean": "import Tools\n"}, "Tools", "its package is at"),
        (
            "c-files-beside",
            '\n[[require]]\nname = "tools"\npath = "tools"\n',
            {
                "Garden/Basic.lean": "import Tools\n",
                "tools/lakefile.toml": f'name = "tools"\nirDir = "{pathlib.Path(options.work).resolve()}/beside"\n\n[[lean_lib]]\nname = "Tools"\n',
                "tools/Tools.lean": "def hammer : Nat := 1\n",
            },
            "Tools",
            "/beside/Tools.c, and the engine keeps only files below the project",
        ),
        (
            "native-library",
            '\n[[lean_lib]]\nname = "Native"\nprecompileLibrary = true\n',
            {"Garden/Basic.lean": "import Native\n", "Native.lean": "def native : Nat := 1\n"},
            "Native",
            "native code",
        ),
        (
            "two-packages",
            '\n[[require]]\nname = "shed"\npath = "shed"\n',
            {"shed/lakefile.toml": 'name = "shed"\n\n[[lean_lib]]\nname = "Shed"\nroots = ["Garden.Size"]\n', "shed/Garden/Size.lean": "def other : Nat := 1\n"},
            "Garden.SizeList",
            "several packages have Garden.Size",
        ),
        (
            "two-libraries",
            'globs = ["Garden", "Garden.+"]\n\n[[lean_lib]]\nname = "Strict"\nroots = ["Garden.Size"]\nleanOptions = {maxRecDepth = 1000}\n',
            {},
            "Garden.Size",
            "depends on the names of the modules that import it",
        ),
        ("two-libraries-alike", 'globs = ["Garden", "Garden.+"]\n\n[[lean_lib]]\nname = "Strict"\nroots = ["Garden.Basic"]\n', {}, "Garden.Basic", None),
        (
            "program-imported",
            '\n[[lean_exe]]\nname = "tool"\nroot = "Tool"\n\n[[lean_lib]]\nname = "Toolbox"\n',
            {"Tool.lean": "def main : IO Unit := pure ()\n", "Garden/Basic.lean": "import Tool\n"},
            "Garden.Basic",
            "Tool, which it imports, is the root of a program",
        ),
        # a source that somebody is writing
        ("no-text", "", {"Garden/Basic.lean": b"\xff".decode(errors="surrogateescape")}, "Garden.Basic", "can't be read"),
        ("needs-nothing", 'needs = ["paper"]\n\n' + needs("nowhere.txt"), {}, "Garden.Basic", "nowhere.txt, which is not there"),
        # it can read what Lean stores, past all records
        ("opened", "", {"Garden/Basic.lean": "module\n\nimport all Lean.Environment\n\n"}, "Garden.Basic", None),
        # the last one: what follows goes on with it
        ("needs-file", 'needs = ["paper"]\n\n' + needs("notes.txt"), {}, "Garden.Basic", None),
    ]
    beside = pathlib.Path(options.work) / "tools"
    beside.mkdir(exist_ok=True)
    (beside / "lakefile.toml").write_text('name = "tools"\n\n[[lean_lib]]\nname = "Tools"\n')
    (beside / "Tools.lean").write_text("def hammer : Nat := 1\n")
    # what a compile of another project writes there just now
    writing = beside / ".lake/build/leanplug/Tools.1/Tools.olean"
    writing.parent.mkdir(parents=True, exist_ok=True)
    writing.write_text("half")
    for name, config, starts, unit, refused in projects:
        project = pathlib.Path(options.work) / name
        if project.exists():
            shutil.rmtree(project)
        shutil.copytree(HERE / "garden", project)
        for path, start in starts.items():
            file = project / path
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text(start + (file.read_text() if file.exists() else ""), errors="surrogateescape")
        lakefile = project / "lakefile.toml"
        # the library's own name comes last in the file
        lakefile.write_text(lakefile.read_text() + config)
        try:
            lean = PlugIn(options, project)
            lean.answer({"units": None})
            ran = lean.ran(unit)
        except Ended as why:
            check(f"{name}: the plug-in goes on", False, why)
            continue
        if refused:
            check(f"{name}: is refused, with why", ran["ended"] == "failed" and refused in ran["word"], ran.get("word"))
        else:
            check(f"{name}: is compiled", ran["ended"] == "done" and ran["complete"] is True, ran.get("word") or "")
        if name == "needs-file":
            before = lean.one({"may_keep": unit})
            (project / "notes.txt").unlink()
            check(f"{name}: may be kept only while the file is there", (before, lean.one({"may_keep": unit})) == ("yes", None))
        if name == "opened":
            text = lean.one({"may_keep": unit})
            check(f"{name}: may be kept only while nothing below it changes", text == "while nothing below it changes", text)
            check(f"{name}: so it asks for all that is below it", own("below", unit) in [one[0] for one in ran["asked"] if isinstance(one, list)], ran["asked"])
        lean.process.stdin.close()
        lean.process.wait()
        if name == "package-beside":
            check(f"{name}: what another project's compile is writing there stays", writing.exists())

    # Other default targets than the library
    text = lakefile.read_text() + '\n[[lean_exe]]\nname = "main"\nroot = "Garden.Near"\n'
    units = json.dumps({"answer": {"asker": None, "questions": [{"units": None}], "values": []}}) + "\n"

    def with_targets(names):
        lakefile.write_text(text.replace('["Garden"]', names))
        done = subprocess.run(lean.command, cwd=project, env=lean.env, input=units, capture_output=True, text=True, check=False)
        given = [json.loads(line) for line in done.stdout.splitlines()]
        found = [{one["unit"] for one in line["answers"][0]["value"]} for line in given if "answers" in line]
        return found[0] if found else None, done.stdout + done.stderr if not found else done.stderr

    found, said = with_targets('["Garden", "main"]')
    check("it says which default target it does not make", "Garden" in found and "main" in said and "Garden" not in said, said.strip())
    found, said = with_targets('["main"]')
    check("of a program it makes the root and what that imports", found and "Garden.Near" in found and "Garden.Shed" in found and "Garden" not in found, found)
    found, said = with_targets('["paper"]')
    check("it fails where no default target has a module", found is None and "builds modules alone" in said, said.strip()[-200:])
    found, said = with_targets('["nobody"]')
    check("it fails where a default target is not there", found is None and "has no target nobody" in said, said.strip()[-200:])
    check("the line that a module ended comes after the time of its last write", waited and all(waited), f"{waited.count(False)} of {len(waited)} came too early")
    print(f"{len(failures)} failed")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
