#!/usr/bin/env python3
"""The contract's cases (texts/engine-contract.md) for the bun-test plug-in, one line of output for each.

Run:  python3 -I plugin/tests/cases.py [case ...]      (no case: all of them; e.g. `cases.py 1 9 42a`)

Each case that a `bun test` file can meet runs twice, in its own copy of the project and its own store:
  - as it is: the case must hold (what must run runs, what must be kept is kept);
  - with a planted fault in the plug-in (`--fault ...`): the case must then NOT hold. That is the control.
A line says PASS only where both are so. A case that cannot occur for this plug-in says N/A and why.
UNKNOWN means that the test could not tell (for example: run as root, where file rights bind nobody).
"""
import json
import os
import re
import shutil
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time

# Python's own SIGINT handler has no SA_RESTART; with it, a call of this process can end early beside the units,
# and the engine's recorder then reports a `signal` gap (the engine side's reading, 2026-12-29; README "Known costs").
signal.siginterrupt(signal.SIGINT, False)

HERE = os.path.dirname(os.path.abspath(__file__))
AUTHOR = os.path.dirname(os.path.dirname(HERE))
PLUGIN = os.path.join(AUTHOR, "plugin", "bun-test-plugin.ts")
ENGINE = os.path.join(AUTHOR, "bin", "incremental-engine")
PROJECT = os.path.join(AUTHOR, "project")
VERBOSE = bool(os.environ.get("CASES_VERBOSE"))

# A directory above the project whose listing changes by itself (other agents make and remove names in it).
# The engine compares the listing of each directory that `bun` reads, so it has to be accepted; see questions.md Q3.
SCRATCH = os.environ.get("TMPDIR", "/tmp")
ACCEPT = ["--accept", "plug-in", "--accept", "dir: " + os.path.realpath(SCRATCH),
          "--accept", "moved: /proc/meminfo"]
if os.environ.get("CASES_NO_DIR_ACCEPT"):  # to show what the accept of the directories above the project costs
    ACCEPT = ACCEPT[:2] + ACCEPT[4:]
RAN = ("ran", "failed")  # the engine says `failed` of a unit that ran and failed
LINE = re.compile(r"^(ran|kept|restored|failed|no run|unknown|cannot run|\S+)\s+(\S+): (.*)$")


class Box:
    """A copy of the project with only some test files, a store of its own, and a directory early on PATH."""

    def __init__(self, keep, faults=(), where=None):
        self.dir = where or tempfile.mkdtemp(prefix="bun-case-")
        self.root = os.path.join(self.dir, "proj")
        shutil.copytree(PROJECT, self.root, symlinks=True)
        for name in os.listdir(os.path.join(self.root, "tests")):
            if name.split(".")[0] not in keep:
                os.remove(os.path.join(self.root, "tests", name))
        self.store = os.path.join(self.dir, "store")
        self.pathbin = os.path.join(self.dir, "pathbin")
        os.makedirs(self.pathbin, exist_ok=True)
        self.faults = list(faults)
        self.last = ""

    def p(self, rel):
        return os.path.join(self.root, rel)

    def write(self, rel, text, mode=None):
        path = self.p(rel)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w") as f:
            f.write(text)
        if mode is not None:
            os.chmod(path, mode)

    def read(self, rel):
        with open(self.p(rel)) as f:
            return f.read()

    def command(self, extra=(), give=None, root=None, store=None):
        env = {"PATH": f"{self.pathbin}:/usr/local/bin:/usr/bin:/bin"}
        gives = []
        for k, v in (give or {}).items():
            env[k] = v
            gives += ["--give", k]
        plug = ["bun", PLUGIN, "--jobs", "4"] + (["--fault", ",".join(self.faults)] if self.faults else [])
        cmd = [ENGINE, "run", "--store", store or self.store, "--root", root or self.root, "--watch"] + ACCEPT
        return cmd + gives + list(extra) + ["--"] + plug, env

    def run(self, extra=(), give=None, umask=None, root=None, store=None):
        """Runs the engine once; gives {unit: verb} for the units of the project, with the reasons in .last."""
        cmd, env = self.command(extra, give, root, store)
        pre = (lambda: os.umask(umask)) if umask is not None else None
        r = subprocess.run(cmd, cwd=AUTHOR, env=env, capture_output=True, text=True, timeout=110, preexec_fn=pre)
        self.last = r.stdout + r.stderr
        if VERBOSE:
            print("   $ run" + (" faults=" + ",".join(self.faults) if self.faults else ""), file=sys.stderr)
            print("   " + self.last.replace("\n", "\n   "), file=sys.stderr)
        verdicts = {}
        for line in r.stdout.splitlines():
            m = LINE.match(line)
            if m:
                verdicts[m.group(2)] = m.group(1)
        return verdicts

    def start(self, extra=(), give=None):
        cmd, env = self.command(extra, give)
        return subprocess.Popen(cmd, cwd=AUTHOR, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)

    def finish(self, proc):
        out, _ = proc.communicate(timeout=110)
        self.last = out
        if VERBOSE:
            print("   " + out.replace("\n", "\n   "), file=sys.stderr)
        return {m.group(2): m.group(1) for m in map(LINE.match, out.splitlines()) if m}

    def settle(self, units, **kw):
        """Runs until each of `units` is kept, at most four times (a watched run can have a gap that passes)."""
        for _ in range(4):
            v = self.run(**kw)
            if all(v.get(u) == "kept" for u in units):
                return True
        return False

    def close(self):
        for top, dirs, files in os.walk(self.dir):
            for d in dirs:
                try:
                    os.chmod(os.path.join(top, d), 0o755)
                except OSError:
                    pass
        shutil.rmtree(self.dir, ignore_errors=True)


def T(n):
    return f"tests/t{n:03d}.test.ts"


class Unknown(Exception):
    pass


def rights_bind():
    """Rights mean something only for an ordinary user: check that a file made with mode 0 cannot be read."""
    if os.geteuid() == 0:
        raise Unknown("run as root, who is bound by no file rights")
    d = tempfile.mkdtemp(prefix="bun-case-rights-")
    try:
        path = os.path.join(d, "f")
        with open(path, "w") as f:
            f.write("x")
        os.chmod(path, 0)
        try:
            open(path).read()
            raise Unknown("a file with mode 0 can still be read here")
        except PermissionError:
            pass
    finally:
        os.chmod(path, 0o644)
        shutil.rmtree(d)


TEST_HEAD = 'import { test, expect } from "bun:test";\n'

# ---- The cases. Each body takes a Box and says whether the case holds (True) or not (False). ----------------------


def case1(b):
    """A list (the names in data/) gets an empty item before the others: the unit that lists it runs."""
    if not b.settle([T(2), T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("data/0.txt", "")
    v = b.run()
    return v.get(T(2)) in RAN and v.get(T(0)) == "kept"


def case2(b, runs=2):
    """The plug-in says that this unit may not be kept (`// @incremental never-keep`); nothing else changes."""
    b.write("tests/t000.test.ts", "// @incremental never-keep\n" + b.read("tests/t000.test.ts"))
    v = b.run()
    ok = v.get(T(0)) in RAN
    for _ in range(runs):  # the second run of case 3 has every engine answer from its stamps
        v = b.run()
        ok = ok and v.get(T(0)) in RAN and v.get(T(1)) == "kept"
    return ok


def case3(b):
    """As 2, and a third run with nothing changed, where every answer of the engine comes from its stamps (the plug-in
    gives no layer of its own): the unit still runs."""
    return case2(b, runs=3)


def case8(b):
    """A failed unit with every question unchanged runs again."""
    b.write("tests/c08.test.ts", TEST_HEAD + 'test("fails", () => { expect(1).toBe(2); });\n')
    v1 = b.run()
    v2 = b.run()
    return v1.get("tests/c08.test.ts") != "kept" and v2.get("tests/c08.test.ts") not in ("kept", None)


def case9(b):
    """A file that the test writes is edited by hand: the unit is not kept with the edited file left there."""
    if not b.settle([T(7)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("out/t007.txt", "edited by hand\n")
    v = b.run()
    return v.get(T(7)) in ("ran", "restored") and b.read("out/t007.txt") == "value 1053\n"


def case18(b):
    """The list of units leaves out a directory that it cannot read; once it can, the unit there runs."""
    rights_bind()
    b.write("tests/sub/c18.test.ts", TEST_HEAD + 'test("c18", () => { expect(2).toBe(2); });\n')
    os.chmod(b.p("tests/sub"), 0)
    v1 = b.run()
    os.chmod(b.p("tests/sub"), 0o755)
    v2 = b.run()
    return "tests/sub/c18.test.ts" not in v1 and v2.get("tests/sub/c18.test.ts") in RAN


def case31(b):
    """A file appears, while the unit runs, in a directory that bun searched (src/lib00.tsx beside lib00.ts): the
    next run runs it. The unit is settled first, then run with --force while the file appears."""
    b.write("tests/c31.test.ts", TEST_HEAD + 'import { f00 } from "../src/lib00";\nimport { writeFileSync } from "node:fs";\n'
            'test("c31", async () => {\n  writeFileSync("out/c31.started", "");\n  await Bun.sleep(2500);\n'
            '  expect(f00(0)).toBe(1000);\n});\n')
    if not b.settle(["tests/c31.test.ts"]):
        raise Unknown("not kept with nothing changed: " + b.last)
    before = os.stat(b.p("out/c31.started")).st_mtime_ns  # the test writes it anew; its time says that it began
    proc = b.start(extra=["--force"])
    for _ in range(200):
        if os.stat(b.p("out/c31.started")).st_mtime_ns != before:
            break
        time.sleep(0.05)
    else:
        proc.kill()
        raise Unknown("the test never started")
    b.write("src/lib00.tsx", "export function f00(n: number): number { return 7; }\n")
    b.finish(proc)
    v = b.run()
    return v.get("tests/c31.test.ts") in RAN


def case34(b):
    """Something that a run loads comes: a bunfig.toml with a preload. Every unit runs."""
    if not b.settle([T(0), T(1)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("setup.ts", "export {};\n")
    b.write("bunfig.toml", '[test]\npreload = ["./setup.ts"]\n')
    v = b.run()
    return v.get(T(0)) in RAN and v.get(T(1)) in RAN


def case34a(b):
    """What is loaded is loaded in another way: src/linked.ts is a link, and becomes a file with the same bytes."""
    if not b.settle([T(3), T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    os.remove(b.p("src/linked.ts"))
    shutil.copy(b.p("src/shared.ts"), b.p("src/linked.ts"))
    v = b.run()
    return v.get(T(3)) in RAN  # t000 runs too: bun lists src/ for it, and the listing changed


def case35a(b):
    """One name from two places: src/lib00.tsx joins beside src/lib00.ts (bun takes .tsx first), then leaves."""
    if not b.settle([T(0), T(1)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("src/lib00.tsx", "export function f00(n: number): number { return 7; }\n")
    v1 = b.run()  # a run from nothing fails here: f00(0) is 7
    os.remove(b.p("src/lib00.tsx"))
    v2 = b.run()
    # t000 must not be kept on the old record: a run from nothing takes lib00.tsx and fails. When it leaves again,
    # the old passing record fits once more, so a keep is right there.
    return v1.get(T(0)) not in ("kept", None) and v2.get(T(0)) in ("ran", "kept")


def _two_places(b, near):
    """A package `fourpkg` lies in node_modules of a directory above the project; a nearer one joins at `near`."""
    os.makedirs(os.path.join(b.dir, "mid"))
    os.rename(b.root, os.path.join(b.dir, "mid", "proj"))
    b.root = os.path.join(b.dir, "mid", "proj")
    pkg_far = os.path.join(b.dir, "node_modules", "fourpkg")
    os.makedirs(pkg_far)
    with open(os.path.join(pkg_far, "index.ts"), "w") as f:
        f.write('export const V = "outer";\n')
    b.write("tests/c35.test.ts", TEST_HEAD + 'import { V } from "fourpkg";\ntest("c35", () => { expect(V).toBe("outer"); });\n')
    if not b.settle(["tests/c35.test.ts", T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    pkg_near = os.path.join(near, "node_modules", "fourpkg")
    os.makedirs(pkg_near)
    with open(os.path.join(pkg_near, "index.ts"), "w") as f:
        f.write('export const V = "inner";\n')
    v = b.run()  # bun takes the nearer place: a run from nothing fails
    return v.get("tests/c35.test.ts") not in ("kept", None)


def case35_pkg(b):
    """One name from two places: a package in node_modules above the project, and one joins inside the project."""
    return _two_places(b, os.path.join(b.dir, "mid", "proj"))


def case35a_outside(b):
    """The same where the nearer place is outside the project: node_modules joins in the directory above it."""
    return _two_places(b, os.path.join(b.dir, "mid"))


def case36(b):
    """A link on the way changes: src/linked.ts points to another file with the same bytes. The unit runs."""
    if not b.settle([T(3), T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    shutil.copy(b.p("src/shared.ts"), b.p("src/shared2.ts"))
    os.remove(b.p("src/linked.ts"))
    os.symlink("shared2.ts", b.p("src/linked.ts"))
    v = b.run()
    return v.get(T(3)) in RAN  # t000 runs too: src/ got a name


def case37(b):
    """A started tool looks for a file and finds nothing (node looks for bin/package.json); the file comes."""
    if not b.settle([T(9), T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("bin/package.json", "{}\n")
    v1 = b.run()
    ok = v1.get(T(9)) in RAN and v1.get(T(0)) == "kept"
    if not b.settle([T(9)]):
        raise Unknown("not kept again: " + b.last)
    # An earlier place on PATH: a `node` comes in the first directory of PATH.
    with open(os.path.join(b.pathbin, "node"), "w") as f:
        f.write('#!/bin/sh\nexec /usr/local/bin/node "$@"\n')
    os.chmod(os.path.join(b.pathbin, "node"), 0o755)
    v2 = b.run()
    return ok and v2.get(T(9)) in RAN and v2.get(T(0)) == "kept"


def case38(b):
    """A unit lists a directory in which it writes by a temporary name and a rename: it is kept."""
    b.write("tests/c38.test.ts", TEST_HEAD + 'import { writeFileSync, renameSync, readdirSync, mkdirSync } from "node:fs";\n'
            'test("c38", () => {\n  mkdirSync("out38", { recursive: true });\n'
            '  const tmp = "out38/.tmp-" + process.pid;\n  writeFileSync(tmp, "same\\n");\n'
            '  renameSync(tmp, "out38/final.txt");\n  expect(readdirSync("out38")).toEqual(["final.txt"]);\n});\n')
    b.run()
    b.run()
    v = b.run()
    return v.get("tests/c38.test.ts") == "kept"


LOCK_TEST = TEST_HEAD + '''import { Database } from "bun:sqlite";
import { writeFileSync } from "node:fs";
test("c39", async () => {
  const db = new Database("data39.db");
  db.exec("PRAGMA journal_mode=DELETE");
  db.exec("CREATE TABLE IF NOT EXISTS t (x)");
  db.exec("BEGIN EXCLUSIVE");
  db.exec("INSERT INTO t VALUES (1)");
  writeFileSync("out/c39.locked", "");
  await Bun.sleep(2500);
  db.exec("COMMIT");
  db.close();
});
'''


def case39(b):
    """A unit holds a write lock of SQLite on a file that it did not name; another process stays refused."""
    b.write("tests/c39.test.ts", LOCK_TEST)
    proc = b.start()
    for _ in range(200):
        if os.path.exists(b.p("out/c39.locked")):
            break
        time.sleep(0.05)
    else:
        proc.kill()
        raise Unknown("the test never took the lock")
    time.sleep(1.2)  # the watch and the planted fault have had their time
    refused = False
    try:
        con = sqlite3.connect(b.p("data39.db"), timeout=0)
        con.execute("INSERT INTO t VALUES (2)")
        con.commit()
        con.close()
    except sqlite3.OperationalError as e:
        refused = "locked" in str(e)
    b.finish(proc)
    return refused


def case40(b):
    """The umask that the starting shell gives: kept when it is the same, run when it is another."""
    if not b.settle([T(0)], umask=0o022):
        raise Unknown("not kept with nothing changed: " + b.last)
    v = b.run(umask=0o077)
    return v.get(T(0)) in RAN


def case42(b):
    """How a path may be opened: a file the unit wrote becomes read-only; a directory it listed loses `r`."""
    rights_bind()
    if not b.settle([T(7), T(2)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    os.chmod(b.p("out/t007.txt"), 0o444)
    os.chmod(b.p("data"), 0o311)
    v = b.run()
    b.fresh_now = from_nothing(b) + " (with out/t007.txt at 0444 and data at 0311)"
    os.chmod(b.p("data"), 0o755)
    os.chmod(b.p("out/t007.txt"), 0o644)
    return v.get(T(7)) in RAN and v.get(T(2)) in RAN


def case42a(b):
    """chmod 0444 on a file that a unit writes runs that unit and no other; 0644 again keeps it."""
    rights_bind()
    if not b.settle([T(7), T(17), T(1)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    os.chmod(b.p("out/t007.txt"), 0o444)
    os.chmod(b.p("data/d001.json"), 0o444)  # the control inside the case: t001 only reads it
    v1 = b.run()
    b.fresh_now = from_nothing(b) + " (with out/t007.txt at 0444)"
    first = b.last
    os.chmod(b.p("out/t007.txt"), 0o644)
    v2 = b.run()
    b.last = first + "\n-- then chmod 0644 out/t007.txt --\n" + b.last
    return (v1.get(T(7)) in RAN and v1.get(T(17)) == "kept" and v1.get(T(1)) == "kept"
            and v2.get(T(7)) == "kept" and v2.get(T(1)) == "kept")


def case43(b):
    """A path was missing because its directory was missing (data/nodir/x.txt, ENOENT); now a file stands where the
    directory would be (data/nodir, so ENOTDIR). The test lists no directory there, nor does bun for it."""
    b.write("tests/c43.test.ts", TEST_HEAD + 'import { existsSync } from "node:fs";\n'
            'test("c43", () => { expect(existsSync("data/nodir/x.txt")).toBe(false); });\n')
    if not b.settle(["tests/c43.test.ts"]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("data/nodir", "a file\n")
    v = b.run()
    return v.get("tests/c43.test.ts") in RAN


def case44(b):
    """A test reads by a whole path that it found in a file; a second checkout with the same store runs it."""
    target = b.p("data/target.txt")
    b.write("data/target.txt", "A\n")
    b.write("data/where.txt", target + "\n")
    b.write("tests/c44.test.ts", TEST_HEAD + 'import { readFileSync } from "node:fs";\ntest("c44", () => {\n'
            '  const where = readFileSync("data/where.txt", "utf8").trim();\n'
            '  expect(readFileSync(where, "utf8")).toBe("A\\n");\n});\n')
    if not b.settle(["tests/c44.test.ts"]):
        raise Unknown("not kept with nothing changed: " + b.last)
    second = os.path.join(b.dir, "second")
    shutil.copytree(b.root, second, symlinks=True)
    b.write("data/target.txt", "B\n")  # the first checkout's file changes; the second one's stays A
    b.focus = ("tests/c44.test.ts", second)
    v = b.run(root=second)
    return v.get("tests/c44.test.ts") in ("ran", "failed")


def case45(b):
    """A started tool is replaced while the unit runs; nothing of that run is kept, also once it is put back."""
    tool = os.path.join(b.pathbin, "mytool")
    v1_text = '#!/bin/sh\necho mytool\n'
    with open(tool, "w") as f:
        f.write(v1_text)
    os.chmod(tool, 0o755)
    b.write("tests/c45.test.ts", TEST_HEAD + 'import { writeFileSync } from "node:fs";\ntest("c45", async () => {\n'
            '  const a = Bun.spawnSync(["mytool"]);\n  writeFileSync("out/c45.started", "");\n'
            '  await Bun.sleep(2000);\n  expect(new TextDecoder().decode(a.stdout).trim()).toBe("mytool");\n});\n')
    if not b.settle(["tests/c45.test.ts"]):
        raise Unknown("not kept with nothing changed: " + b.last)
    os.remove(b.p("out/c45.started"))
    b.write("tests/c45.test.ts", b.read("tests/c45.test.ts") + "\n")  # so that this run runs it
    proc = b.start()
    for _ in range(200):
        if os.path.exists(b.p("out/c45.started")):
            break
        time.sleep(0.05)
    else:
        proc.kill()
        raise Unknown("the test never started")
    with open(tool + ".new", "w") as f:
        f.write('#!/bin/sh\necho other\n')
    os.chmod(tool + ".new", 0o755)
    os.rename(tool + ".new", tool)
    b.finish(proc)
    with open(tool + ".new", "w") as f:  # the old tool is put back
        f.write(v1_text)
    os.chmod(tool + ".new", 0o755)
    os.rename(tool + ".new", tool)
    v = b.run()
    return v.get("tests/c45.test.ts") in RAN


def case46(b):
    """A test reads a file beside the project (../shared46.txt); another checkout has another file there."""
    with open(os.path.join(b.dir, "shared46.txt"), "w") as f:
        f.write("A\n")
    b.write("tests/c46.test.ts", TEST_HEAD + 'import { readFileSync } from "node:fs";\n'
            'test("c46", () => { expect(readFileSync("../shared46.txt", "utf8")).toBe("A\\n"); });\n')
    if not b.settle(["tests/c46.test.ts"]):
        raise Unknown("not kept with nothing changed: " + b.last)
    other = tempfile.mkdtemp(prefix="bun-case-46-", dir=b.dir)
    shutil.copytree(b.root, os.path.join(other, "proj"), symlinks=True)
    with open(os.path.join(other, "shared46.txt"), "w") as f:
        f.write("B\n")
    b.focus = ("tests/c46.test.ts", os.path.join(other, "proj"))
    v = b.run(root=os.path.join(other, "proj"))
    return v.get("tests/c46.test.ts") in ("ran", "failed")


def case47(b):
    """A test reads data/words.txt by /proc/self/cwd/...; an edit of the file runs it."""
    b.write("tests/c47.test.ts", TEST_HEAD + 'import { readFileSync } from "node:fs";\ntest("c47", () => {\n'
            '  expect(readFileSync("/proc/self/cwd/data/words.txt", "utf8").split("\\n").length).toBeGreaterThan(1);\n});\n')
    if not b.settle(["tests/c47.test.ts", T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("data/words.txt", b.read("data/words.txt").replace("alpha", "alpha2"))
    v = b.run()
    return v.get("tests/c47.test.ts") in RAN and v.get(T(0)) == "kept"


def case48(b):
    """A test makes out48/b.txt as a hard link of data/src48.txt, and never opens it; the source is replaced by a new file of the same name (rename), so out48/b.txt keeps the old bytes: the unit runs."""
    b.write("data/src48.txt", "one\n")
    b.write("tests/c48.test.ts", TEST_HEAD + 'import { linkSync, rmSync, mkdirSync, existsSync } from "node:fs";\n'
            'test("c48", () => {\n  mkdirSync("out48", { recursive: true });\n  rmSync("out48/b.txt", { force: true });\n'
            '  linkSync("data/src48.txt", "out48/b.txt");\n  expect(existsSync("out48/b.txt")).toBe(true);\n});\n')
    if not b.settle(["tests/c48.test.ts"]):
        raise Unknown("not kept with nothing changed: " + b.last)
    # A new file takes the source's name; the old inode, which out48/b.txt still is, keeps "one".
    b.write("data/src48.txt.new", "two\n")
    os.rename(b.p("data/src48.txt.new"), b.p("data/src48.txt"))
    v = b.run()
    return v.get("tests/c48.test.ts") in RAN


# ---- Not of the contract's list, but what the acceptance asks: an edit of what a test uses runs it, only it. ------


def edit_import(b):
    """An edit of src/lib05.ts runs the tests that import it (t005, t006) and keeps t000."""
    if not b.settle([T(5), T(6), T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("src/lib05.ts", b.read("src/lib05.ts") + "// an edit\n")
    v = b.run()
    return v.get(T(5)) in RAN and v.get(T(6)) in RAN and v.get(T(0)) == "kept"


def edit_dynamic(b):
    """An edit of src/dyn0.ts, which t008 imports with `await import(...)`, runs t008 and keeps t000."""
    if not b.settle([T(8), T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("src/dyn0.ts", b.read("src/dyn0.ts") + "// an edit\n")
    v = b.run()
    return v.get(T(8)) in RAN and v.get(T(0)) == "kept"


def edit_started(b):
    """An edit of bin/emit.sh, which t005 starts, runs t005; of bin/count.js, which t009 gives to node, runs t009."""
    if not b.settle([T(5), T(9), T(0)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    b.write("bin/emit.sh", b.read("bin/emit.sh") + "# an edit\n", mode=0o755)
    v1 = b.run()
    if not b.settle([T(5), T(9)]):
        raise Unknown("not kept again: " + b.last)
    b.write("bin/count.js", b.read("bin/count.js") + "// an edit\n")
    v2 = b.run()
    return v1.get(T(5)) in RAN and v1.get(T(9)) == "kept" and v2.get(T(9)) in RAN and v2.get(T(0)) == "kept"


def edit_variable(b):
    """A variable that a test reads (FOURTH_MODE) is given with a value: the test runs again, and fails as bun's does."""
    if not b.settle([T(4)]):
        raise Unknown("not kept with nothing changed: " + b.last)
    v = b.run(give={"FOURTH_MODE": "loud"})
    return v.get(T(4)) in ("ran", "failed") and "t004" in b.last and "fail" in b.last.lower()


def edit_undone(b):
    """An edit undone finds the older record: the units are kept without a run."""
    if not b.settle([T(5), T(0)]):
        if b.faults:  # the control's fault keeps nothing at all: the case does not hold under it
            return False
        raise Unknown("not kept with nothing changed: " + b.last)
    old = b.read("src/lib05.ts")
    b.write("src/lib05.ts", old + "// an edit\n")
    b.run()
    b.write("src/lib05.ts", old)
    v = b.run()
    return v.get(T(5)) == "kept" and v.get(T(0)) == "kept"


# ---- The table: case, the test files it keeps, its body, the planted fault of its control. ---------------------------

NA = {
    "4": "an engine-side case: withdrawal and the withdrawal number live in the engine's store, the plug-in takes no "
         "part in giving a result out, and nothing that a `bun test` file does can reach the moment between a "
         "decision and the giving out",
    "5": "no askers: the plug-in names no `asker` for any unit (each test file runs in a `bun` process of its own), "
         "so no answer is kept for one asker and asked by another",
    "6": "no needs and no outputs that units read: no unit names another in `needs`, since `bun test` gives test "
         "files no order, and the only output of a unit is the text of its report, which no unit asks about",
    "7": "no process holds two units: each test file runs in a new `bun` process (as `bun test --parallel`, which "
         "implies `--isolate`), so no unit can use what an earlier unit of the same process started",
    "10": "no `parts`: bun loads and runs each module that a test imports whole, so the plug-in names no file as "
          "used in part, and no file can have new bytes while the questions that stand for it stay the same",
    "11": "no needs: no unit names another in `needs` (see 6), so no unit is decided on an answer given before a "
          "unit that it needs has run",
    "12": "no `start` part: the plug-in gives no part with `\"start\": true`, so no file is hidden as used only to "
          "start the program, and bun's own binary counts whole for every test",
    "13": "no `start` part (see 12), so no part can hide a file when the look at `ready` never comes",
    "14": "no `start` part (see 12), so there is no part whose questions could stay the same while its file changes",
    "15": "no warm process and no `shared` line: each test file gets a new `bun`, which reads what it reads after the "
          "unit was asked to run, so nothing read at a start is handed on without its answer",
    "16": "no `beside`: bun's own reuse, `bun test --changed`, keeps a test file on its import graph alone, so a test "
          "that takes another way each run is kept here on the way its last run took, as bun keeps it "
          "(contract: 'or if the language's own tool keeps such a unit in the same way'; guesses.md G5)",
    "17": "no `older`, for the reason of 16: no question of an earlier run is carried into a record",
    "19": "the plug-in keeps no picture of the project: each answer lists or reads the files at the moment of its "
          "request, so no answer of one request can come from an older state than another",
    "20": "no views and no keys: the plug-in gives no `sees`, `used` or `differs` (optional; without them a test runs "
          "on any change of a file that it opened), so no run looked for a key",
    "21": "no views and no keys (see 20), so no question of a view can lose a key that a run used",
    "22": "no `differs` request: the plug-in gives no view (see 20), so the engine never asks `differs`",
    "23": "no views (see 20), so no two questions of a view can change places",
    "24": "no `used` (see 20), so no run says `\"list\": true`",
    "25": "no views (see 20), so no keep is made with another view, and the engine keeps no notes of one",
    "26": "no keys (see 20): what a test used is the file whole, asked after the unit's needs are settled",
    "27": "no views (see 20), so no question can be seen in another way by a unit",
    "28": "no `differs` (see 20), so there is no `differs` to repair and no old reply of one",
    "29": "no views (see 20): a change of a file that a test opened always runs it; nothing is kept for an unused key",
    "30": "no views (see 20), so no entry of a list is a question of the plug-in that rests on a file",
    "32": "no views (see 20), so no list holds an entry `[question, null]`",
    "33": "no views (see 20), so no question of a view goes past others",
    "41": "bun has no command by which a person gives the result of a test by hand, and the plug-in has none",
    "49": "no output that is a path, and the word it needs is not in this engine (its first line refuses "
          "`replaces_unread`, lead's answer to Q5): the only output of a unit is the text of bun's report, and a file "
          "that a test writes is a question that the engine looks at after the run (see 9 and 42)",
    "50": "no output that is a path (see 49), so no output can be a symbolic link",
}

CASES = [
    # (case, test files to keep, body, control fault)
    ("1", ["t000", "t002"], case1, "hide:data"),
    ("2", ["t000", "t001"], case2, "always-keep"),
    ("3", ["t000", "t001"], case3, "always-keep"),
    ("8", ["t000"], case8, "failed-as-done"),
    ("9", ["t007"], case9, "hide:out"),
    ("18", ["t000"], case18, "units-layer"),
    ("31", ["t000"], case31, "hide:src"),
    ("34", ["t000", "t001"], case34, "vouch"),
    ("34a", ["t003", "t000"], case34a, "hide:src"),
    ("35", ["t000", "t001"], case35a, "hide:src"),
    ("35-pkg", ["t000"], case35_pkg, "vouch"),
    ("35a", ["t000", "t001"], case35a, "hide:src"),
    ("35a-outside", ["t000"], case35a_outside, "vouch"),
    ("36", ["t003", "t000"], case36, "hide:src"),
    ("37", ["t009", "t000"], case37, "vouch"),
    ("38", ["t000"], case38, "never-keep"),
    ("39", ["t000"], case39, "preload:" + os.path.join(HERE, "unlock.ts")),
    ("40", ["t000"], case40, "vouch"),
    ("42", ["t007", "t002"], case42, "hide:out,hide:data"),
    ("42a", ["t007", "t017", "t001"], case42a, "hide:out"),
    ("43", ["t000"], case43, "hide:data"),
    ("44", ["t000"], case44, "vouch"),
    ("45", ["t000"], case45, "vouch"),
    ("46", ["t000"], case46, "vouch"),
    ("47", ["t000"], case47, "hide:data"),
    ("48", ["t000"], case48, "hide:data"),
    ("edit-import", ["t000", "t005", "t006"], edit_import, "hide:src"),
    ("edit-dynamic", ["t000", "t008"], edit_dynamic, "hide:src"),
    ("edit-started", ["t000", "t005", "t009"], edit_started, "hide:bin"),
    ("edit-variable", ["t004"], edit_variable, "vouch"),
    ("edit-undone", ["t000", "t005"], edit_undone, "never-keep"),
]

ORDER = ["1", "2", "3", "4", "5", "6", "7", "8", "9", "11", "12", "13", "15", "17", "18", "19", "20", "21", "22", "23",
         "24", "25", "26", "27", "28", "30", "31", "32", "34", "35", "36", "37", "38", "39", "40", "41", "42", "43",
         "44", "45", "46", "47", "48", "49", "50", "34a", "35-pkg", "35a", "35a-outside", "42a", "29", "33", "10",
         "16", "14", "edit-import", "edit-dynamic", "edit-started", "edit-variable", "edit-undone"]


CASES_MD = os.path.join(AUTHOR, "plugin", "cases.md")


def from_nothing(b):
    """What plain `bun test` gives today for the unit that the case is about, without the engine."""
    unit, root = getattr(b, "focus", (None, None))
    if not unit:
        return "not asked"
    r = subprocess.run(["bun", "test", "./" + unit], cwd=root or b.root, capture_output=True, text=True, timeout=60,
                       env={"PATH": f"{b.pathbin}:/usr/local/bin:/usr/bin:/bin"})
    return f"`bun test ./{unit}` exits {r.returncode} ({'pass' if r.returncode == 0 else 'fail'})"


FOCUS = {"1": T(2), "2": T(0), "3": T(0), "8": "tests/c08.test.ts", "9": T(7), "18": "tests/sub/c18.test.ts",
         "31": "tests/c31.test.ts", "34": T(0), "34a": T(3), "35": T(0), "35a": T(0), "35-pkg": "tests/c35.test.ts",
         "35a-outside": "tests/c35.test.ts", "36": T(3), "37": T(9), "38": "tests/c38.test.ts",
         "39": "tests/c39.test.ts", "40": T(0), "42": T(7), "42a": T(7), "43": "tests/c43.test.ts",
         "44": "tests/c44.test.ts", "45": "tests/c45.test.ts", "46": "tests/c46.test.ts", "47": "tests/c47.test.ts",
         "48": "tests/c48.test.ts", "edit-import": T(5), "edit-dynamic": T(8), "edit-started": T(9),
         "edit-variable": T(4), "edit-undone": T(5)}


def attempt(keep, body, faults, focus=None):
    b = Box(keep, faults)
    b.focus = (focus, None)
    try:
        ok = body(b)
        return ok, "", b.last.strip(), getattr(b, "fresh_now", None) or from_nothing(b)
    except Unknown as e:
        return None, str(e).splitlines()[0][:160], b.last.strip(), ""
    finally:
        b.close()


def note(name, line, detail=""):
    print(line, flush=True)
    stamp = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    with open(CASES_MD, "a") as f:
        f.write(f"\n### case {name} — {stamp}\n\n`{line.strip()}`\n")
        if detail:
            f.write("\n" + detail + "\n")


def block(title, text):
    lines = text.splitlines()
    return f"{title}:\n\n```\n" + "\n".join(lines[-12:]) + "\n```\n"


def main(wanted):
    table = {c[0]: c for c in CASES}
    failed = 0
    for name in ORDER:
        if wanted and name not in wanted:
            continue
        if name in NA:
            note(name, f"case {name:<12} N/A      {NA[name]}")
            continue
        _, keep, body, fault = table[name]
        doc = " ".join((body.__doc__ or "").split())
        ok, why, last, fresh = attempt(keep, body, [], FOCUS.get(name))
        detail = f"What I did: {doc}\n\n" + block("The engine's last run", last) + f"\nA run from nothing: {fresh}\n"
        if ok is None:
            note(name, f"case {name:<12} UNKNOWN  {why} | {doc}", detail)
            continue
        if not ok:
            failed += 1
            note(name, f"case {name:<12} FAIL     {doc}", detail)
            continue
        bad, why2, last2, _ = attempt(keep, body, fault.split(","), FOCUS.get(name))
        detail += "\n" + block(f"The control, with the planted fault `{fault}`; its last run", last2)
        if bad is None:
            note(name, f"case {name:<12} UNKNOWN  the control ({fault}) could not tell: {why2} | {doc}", detail)
        elif bad:
            failed += 1
            note(name, f"case {name:<12} NO-CTRL  holds, but also with the planted fault {fault}: the test cannot "
                       f"fail | {doc}", detail)
        else:
            note(name, f"case {name:<12} PASS     control {fault} fails it | {doc}", detail)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(set(sys.argv[1:])))
