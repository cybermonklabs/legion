#!/usr/bin/env python3
"""walk.py: the random search of edits against a plug-in of incremental-engine (INFRA-9656,.

One command runs the whole walk. Each step:
  1. an edit, drawn at random from the kinds of the scene, or the undo of an earlier edit;
  2. the incremental run: the engine on the workspace with the store of the walk (`--by step=N`, so that a kept line
     names the step whose record it was kept on);
  3. a run from nothing: a copy of the same workspace with an empty store, run at the same absolute path;
  4. a second oracle that knows nothing of the plug-in (plain `bun test`, or the toy's own rule), on another copy;
  5. the comparison: each unit that step 2 kept or restored is a WRONG KEEP if the run from nothing does not end it
     `ran`, if its outputs (in the record, and the files of the workspace that it writes) differ from those of the run
     from nothing, or if the oracle says that it fails.

Usage (see --help): walk.py --scene ts|toy --plugin "CMD ..." --steps N --seed S --out DIR
"""

import argparse
import hashlib
import json
import os
import random
import re
import shlex
import shutil
import signal
import stat
import subprocess
import sys

# Python's own SIGINT handler is installed without SA_RESTART; the engine's recorder reads that of a process beside the
# units as a `signal:` gap (2026-12-29). With SA_RESTART the walk is no such process.
signal.siginterrupt(signal.SIGINT, False)
import time
import xml.etree.ElementTree as ET

LINE = re.compile(r"^(ran|kept|restored|failed|cannot run|no run|unknown)\s+(.+?): (.*)$")
FROM = re.compile(r"^from (?:.*?, )?step=(\d+)(?:, [^:]*)?: ")
KEPT = ("kept", "restored")
TIMES = re.compile(r"\[\d+(?:\.\d+)?m?s\]|\b\d+(?:\.\d+)?m?s\b")


def now():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


# ---------------------------------------------------------------------------------------------------------------------
# Files: an exact copy, a removal and a picture of a tree, also where this user may not read an entry.


def _with_rights(path, need, fn):
    """Runs fn while path has at least the rights `need` for its owner, then gives the old mode back."""
    mode = stat.S_IMODE(os.lstat(path).st_mode)
    if mode & need == need:
        return fn()
    os.chmod(path, mode | need)
    try:
        return fn()
    finally:
        os.chmod(path, mode)


def copy_exact(src, dst):
    """Copies a tree: links as links, every mode as it was, also of files and directories that may not be read."""
    st = os.lstat(src)
    if stat.S_ISLNK(st.st_mode):
        os.symlink(os.readlink(src), dst)
        return
    mode = stat.S_IMODE(st.st_mode)
    if stat.S_ISDIR(st.st_mode):
        os.mkdir(dst, 0o700)

        def children():
            for name in sorted(os.listdir(src)):
                copy_exact(os.path.join(src, name), os.path.join(dst, name))

        _with_rights(src, 0o700, children)
        os.chmod(dst, mode)
        return
    if stat.S_ISREG(st.st_mode):
        _with_rights(src, 0o400, lambda: shutil.copyfile(src, dst, follow_symlinks=False))
        os.chmod(dst, mode)
        return
    raise RuntimeError(f"copy_exact: {src} is neither a file, a directory nor a link")


def remove_tree(path):
    if not os.path.lexists(path):
        return
    if os.path.islink(path) or not os.path.isdir(path):
        os.unlink(path)
        return
    def open_up(p):
        os.chmod(p, 0o700)
        for name in os.listdir(p):
            q = os.path.join(p, name)
            if os.path.isdir(q) and not os.path.islink(q):
                open_up(q)

    open_up(path)
    shutil.rmtree(path)


def picture(root, ignore=()):
    """{relative path: (kind, content digest or target, mode)} of everything below root."""
    out = {}

    def walk(rel):
        path = os.path.join(root, rel) if rel else root
        st = os.lstat(path)
        mode = stat.S_IMODE(st.st_mode)
        if rel and any(re.search(p, rel) for p in ignore):
            return
        if stat.S_ISLNK(st.st_mode):
            out[rel] = ("link", os.readlink(path), 0)
        elif stat.S_ISDIR(st.st_mode):
            if rel:
                out[rel] = ("dir", "", mode)
            names = _with_rights(path, 0o500, lambda: sorted(os.listdir(path)))
            _with_rights(path, 0o500, lambda: [walk(os.path.join(rel, n) if rel else n) for n in names])
        elif stat.S_ISREG(st.st_mode):
            data = _with_rights(path, 0o400, lambda: open(path, "rb").read())
            out[rel] = ("file", hashlib.sha256(data).hexdigest(), mode)
        else:
            out[rel] = ("other", "", mode)

    walk("")
    return out


def read_bytes(path):
    # through a link, the rights that matter are the target's: lstat of the link says 0777 whatever the target's mode
    real = os.path.realpath(path) if os.path.islink(path) else path
    try:
        return _with_rights(real, 0o400, lambda: open(real, "rb").read())
    except FileNotFoundError:
        return None
    except PermissionError:
        return None  # a directory above may not be entered: no edit that needs these bytes applies now


# ---------------------------------------------------------------------------------------------------------------------
# Edits: each one keeps what it changed, so that an undo puts back the exact state.


class Edit:
    def __init__(self, kind, what):
        self.kind, self.what = kind, what
        self.undo_ops = []  # closures, run in reverse order
        self.env = {}  # variable changes of the walk: name -> value or None

    def describe(self):
        return f"[{self.kind}] {self.what}"


def snap(root, rel):
    path = os.path.join(root, rel)
    try:
        st = os.lstat(path)
    except FileNotFoundError:
        return ("absent",)
    mode = stat.S_IMODE(st.st_mode)
    if stat.S_ISLNK(st.st_mode):
        return ("link", os.readlink(path))
    if stat.S_ISDIR(st.st_mode):
        names = _with_rights(path, 0o500, lambda: sorted(os.listdir(path)))
        return ("dir", mode, {n: snap(root, os.path.join(rel, n)) for n in names})
    return ("file", read_bytes(path), mode)


def put_back(root, rel, s):
    path = os.path.join(root, rel)
    parent = os.path.dirname(path)
    def do():
        remove_tree(path)
        if s[0] == "absent":
            return
        if s[0] == "link":
            os.symlink(s[1], path)
        elif s[0] == "file":
            with open(path, "wb") as f:
                f.write(s[1])
            os.chmod(path, s[2])
        else:
            os.mkdir(path, 0o700)
            for n, child in s[2].items():
                put_back(root, os.path.join(rel, n), child)
            os.chmod(path, s[1])
    _with_rights(parent, 0o700, do)


class Walker:
    """Applies edits to a workspace and undoes them."""

    def __init__(self, root, rng):
        self.root, self.rng = root, rng
        self.env = {}

    def p(self, rel):
        return os.path.join(self.root, rel)

    def exists(self, rel):
        return os.path.lexists(self.p(rel))

    def is_file(self, rel):
        return os.path.isfile(self.p(rel)) and not os.path.islink(self.p(rel))

    def first_new(self, rel):
        """The first of rel's ancestors, or rel itself, that is not there: removing it undoes all that is made."""
        parts = rel.split("/")
        for i in range(1, len(parts) + 1):
            if not self.exists("/".join(parts[:i])):
                return "/".join(parts[:i])
        return rel

    def blocked(self, rel):
        """True where an ancestor of rel is there and is no directory (or is a link), so rel can't be made."""
        parts = rel.split("/")
        for i in range(1, len(parts)):
            a = self.p("/".join(parts[:i]))
            if os.path.lexists(a) and (os.path.islink(a) or not os.path.isdir(a)):
                return True
        return False

    def ls(self, rel, pattern=None):
        try:
            names = _with_rights(self.p(rel), 0o500, lambda: sorted(os.listdir(self.p(rel))))
        except (FileNotFoundError, NotADirectoryError):
            return []
        return [n for n in names if pattern is None or re.fullmatch(pattern, n)]

    def touching(self, edit, *rels):
        """Keeps the state of these paths in the edit, before it changes them."""
        states = [(rel, snap(self.root, rel)) for rel in rels]

        def undo():
            for rel, s in states:
                put_back(self.root, rel, s)

        edit.undo_ops.append(undo)

    def write(self, rel, text):
        path = self.p(rel)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        def do():
            # a content edit keeps the file's mode (an execute bit, a right taken away): only the bytes change
            old_mode = None
            if os.path.lexists(path):
                if not os.path.islink(path):
                    old_mode = stat.S_IMODE(os.lstat(path).st_mode)
                os.unlink(path)
            with open(path, "w") as f:
                f.write(text)
            if old_mode is not None:
                os.chmod(path, old_mode)
        _with_rights(os.path.dirname(path), 0o700, do)

    def read(self, rel):
        data = read_bytes(self.p(rel))
        return None if data is None else data.decode()

    def chmod(self, edit, rel, mode):
        path = self.p(rel)
        old = stat.S_IMODE(os.lstat(path).st_mode)
        os.chmod(path, mode)
        edit.undo_ops.append(lambda: os.chmod(path, old))

    def setenv(self, edit, name, value):
        old = self.env.get(name)
        if value is None:
            self.env.pop(name, None)
        else:
            self.env[name] = value
        edit.env[name] = value

        def undo():
            if old is None:
                self.env.pop(name, None)
            else:
                self.env[name] = old

        edit.undo_ops.append(undo)

    def undo(self, edit):
        for op in reversed(edit.undo_ops):
            op()


# ---------------------------------------------------------------------------------------------------------------------
# The TypeScript scene: the project of make_project.py, and plain `bun test` as the oracle.


TS_KINDS = ("change", "add", "remove", "rename", "link", "mode", "variable", "missing")


class TsScene:
    name = "ts"
    kinds = TS_KINDS
    test_file = re.compile(r"([^\s:]*?(?:\.(?:test|spec)|_(?:test|spec))\.[cm]?[jt]sx?)")
    # files that a unit writes, and the test file of that unit (for files that a plug-in may not name as outputs)
    writes = (re.compile(r"^out/t(\d+)\.txt$"), r"tests/t\1.test.ts")

    def __init__(self, maker, count, outer=False):
        self.maker, self.count, self.outer = maker, count, outer
        self.serial = 0

    def make(self, root):
        subprocess.run([sys.executable, "-I", self.maker, root, str(self.count)], check=True, stdout=subprocess.DEVNULL)
        if self.outer:
            # the package two directories above the project, which bun finds by listing each directory above it
            pkg = os.path.join(root, "..", "..", "node_modules", "fourpkg")
            os.makedirs(pkg)
            with open(os.path.join(pkg, "package.json"), "w") as f:
                f.write('{"name": "fourpkg", "main": "index.js"}\n')
            with open(os.path.join(pkg, "index.js"), "w") as f:
                f.write('export const V = "outer";\n')
            with open(os.path.join(root, "tests", "c35.test.ts"), "w") as f:
                f.write('import { test, expect } from "bun:test";\nimport { V } from "fourpkg";\n\n'
                        'test("the package above the project", () => {\n  expect(V).toBe("outer");\n});\n')

    def test_files(self, root):
        out = []
        for top, dirs, files in os.walk(root):
            dirs[:] = [d for d in dirs if d != "node_modules" and not d.startswith(".")]
            out += [os.path.relpath(os.path.join(top, f), root) for f in files if self.test_file.fullmatch(f)]
        return sorted(out)

    def unit_file(self, unit):
        m = self.test_file.search(unit)
        return m.group(1) if m else None

    def oracle(self, root, env, logdir):
        """Plain `bun test` in root: {test file: {"result": pass|fail|empty, "tests": {...}}} and the raw output."""
        junit = os.path.join(logdir, "junit.xml")
        t0 = time.time()
        p = subprocess.run(["bun", "test", "--reporter=junit", f"--reporter-outfile={junit}"], cwd=root, env=env,
                           capture_output=True, text=True, timeout=900)
        took = time.time() - t0
        files, sections, current = {}, [], None
        ran_across = None
        totals = {}
        for line in p.stderr.splitlines():
            m = re.match(r"^(\S+):$", line)
            if m and self.test_file.fullmatch(m.group(1)):
                current = {"result": None, "tests": {}, "error": False}
                files[m.group(1)] = current
                sections.append(m.group(1))
                continue
            # bun's summary after the last file: "N tests failed:" with those tests again, then the totals. It
            # belongs to no file.
            if re.match(r"^\d+ tests? (failed|skipped|todo|errored)", line) or re.match(r"^ \d+ \w", line):
                current = None
            m = re.match(r"^ (\d+) (pass|fail|errors?|skip|todo)\b", line)
            if m:
                totals[m.group(2)] = int(m.group(1))
            m = re.match(r"^Ran (\d+) tests? across (\d+) files?\.", line)
            if m:
                ran_across = int(m.group(2))
                totals["tests"] = int(m.group(1))
                current = None
            if current is None:
                continue
            m = re.match(r"^\((pass|fail|skip|todo)\) (.*?)(?: \[[\d.]+m?s\])?$", line)
            if m:
                current["tests"][m.group(2)] = m.group(1)
            elif line.startswith("# Unhandled error"):
                current["error"] = True
        for f in files.values():
            states = set(f["tests"].values())
            f["result"] = "fail" if (f["error"] or "fail" in states) else ("pass" if states else "empty")
        problems = []
        if ran_across is None:
            problems.append("no line `Ran N tests across M files`")
        elif ran_across != len(files):
            problems.append(f"bun says {ran_across} files and {len(files)} sections were read")
        try:
            for suite in ET.parse(junit).getroot().iter("testsuite"):
                name = suite.get("file") or suite.get("name")
                if name in files:
                    bad = int(suite.get("failures") or 0) + int(suite.get("errors") or 0)
                    if (bad > 0) != (files[name]["result"] == "fail"):
                        problems.append(f"{name}: junit says {bad} failures, the text says {files[name]['result']}")
                        files[name]["result"] = "fail"
        except (ET.ParseError, FileNotFoundError) as e:
            problems.append(f"junit not read: {e}")
        return {"files": files, "exit": p.returncode, "took_s": round(took, 3), "problems": problems,
                "stdout": p.stdout, "stderr": p.stderr, "totals": totals, "ran_across": ran_across}

    def unit_result(self, oracle, unit):
        f = self.unit_file(unit)
        if f is None:
            return None, "the unit names no test file"
        got = oracle["files"].get(f)
        if got is None:
            return "absent", f"plain bun test ran no file {f}"
        if f == unit or unit.endswith(f):
            return got["result"], f
        # a unit for one test of the file
        for name, state in got["tests"].items():
            if name and name in unit:
                return ("pass" if state == "pass" else "fail"), f"{f} > {name}"
        return got["result"], f

    # ---- the edits
    def libs(self, w):
        return [f"src/{n}" for n in w.ls("src", r"lib\d\d\.ts") if w.is_file(f"src/{n}")]

    def tests(self, w):
        return [f"tests/{n}" for n in w.ls("tests", r".*\.(test|spec)\.ts") if w.is_file(f"tests/{n}")]

    def datas(self, w):
        return [f"data/{n}" for n in w.ls("data", r"d\d{3}\.json") if w.is_file(f"data/{n}")]

    def readers(self, w, kind):
        """Test files of one kind (i % 10) that are there."""
        out = []
        for t in self.tests(w):
            m = re.search(r"t(\d{3})\.test\.ts$", t)
            if m and int(m.group(1)) % 10 == kind:
                out.append(t)
        return out

    def next(self):
        self.serial += 1
        return self.serial

    def edit(self, w, kind):
        """An edit of this kind that applies to the workspace now, or None."""
        r = w.rng
        options = getattr(self, f"_{kind}")(w)
        options = [o for o in options if o is not None]
        r.shuffle(options)
        for make in options:
            e = make()
            if e is not None:
                return e
        return None

    def _change(self, w):
        r = w.rng
        out = []
        libs, tests, datas = self.libs(w), self.tests(w), self.datas(w)

        def text_edit(rel, what, fn, kind="change"):
            def make():
                old = w.read(rel)
                if old is None:
                    return None
                new = fn(old)
                if new is None or new == old:
                    return None
                # an editor writes through a link: the file behind it gets the bytes, and the undo puts that file back
                real = rel
                if os.path.islink(w.p(rel)):
                    real = os.path.relpath(os.path.realpath(w.p(rel)), os.path.realpath(w.root))
                    if real.startswith(".."):
                        return None
                e = Edit(kind, f"{what}: {rel}" + (f" (through the link, in {real})" if real != rel else ""))
                w.touching(e, real)
                w.write(real, new)
                return e
            return make

        if libs:
            lib = r.choice(libs)
            out.append(text_edit(lib, "module: another constant", lambda s: re.sub(r"= (\d+);", lambda m: f"= {int(m.group(1)) + 1};", s, count=1)))
            out.append(text_edit(lib, "module: a comment only", lambda s: s + f"// edit {self.next()}\n"))
            out.append(text_edit(lib, "module: other code, same results", lambda s: s.replace("30000", "30001") if "30000" in s else s.replace("30001", "30000")))
            out.append(text_edit(lib, "module: a syntax error", lambda s: s + "export const = ;\n"))
        out.append(text_edit("src/shared.ts", "module behind the link: another TAG", lambda s: s.replace("shared-1", "shared-2") if "shared-1" in s else s.replace("shared-2", "shared-1")))
        out.append(text_edit("src/shared.ts", "module behind the link: a comment", lambda s: s + f"// edit {self.next()}\n"))
        dyn = f"src/dyn{r.randrange(4)}.ts"
        out.append(text_edit(dyn, "dynamically imported module: another NAME", lambda s: s.replace("-a\"", "-b\"") if "-a\"" in s else s.replace("-b\"", "-a\"")))
        out.append(text_edit(dyn, "dynamically imported module: a comment", lambda s: s + f"// edit {self.next()}\n"))
        if datas:
            readers = [t for t in self.readers(w, 1)]
            d = r.choice([re.sub(r"tests/t(\d+)\.test\.ts", r"data/d\1.json", t) for t in readers] or datas) if r.random() < 0.6 else r.choice(datas)
            out.append(text_edit(d, "data file: another value", lambda s: re.sub(r"(\d+)", lambda m: str(int(m.group(1)) + 1), s, count=1)))
            out.append(text_edit(d, "data file: the same value, other bytes", lambda s: s.replace('{"value": ', '{ "value":  ') if '{"value": ' in s else s.replace('{ "value":  ', '{"value": ')))
        out.append(text_edit("data/words.txt", "text data: another first line", lambda s: s.replace("alpha", "alpha2", 1) if s.startswith("alpha\n") else s.replace("alpha2", "alpha", 1)))
        out.append(text_edit("data/words.txt", "text data: a blank line at the end (trimmed by the test)", lambda s: s + "\n"))
        out.append(text_edit("data/words.txt", "text data: one more line", lambda s: s + "delta\n"))
        if tests:
            t = r.choice(tests)
            out.append(text_edit(t, "test file: another expected value", lambda s: re.sub(r"toBe\((\d+)\)", lambda m: f"toBe({int(m.group(1)) + 1})", s, count=1)))
            out.append(text_edit(t, "test file: a comment only", lambda s: s + f"// edit {self.next()}\n"))
            out.append(text_edit(t, "test file: a syntax error", lambda s: s + "this is ( not ts\n"))
        out.append(text_edit("bin/emit.sh", "started program: other output", lambda s: s.replace("emit-7", "emit-8") if "emit-7" in s else s.replace("emit-8", "emit-7")))
        out.append(text_edit("bin/emit.sh", "started program: a comment only", lambda s: s + f"# edit {self.next()}\n"))
        out.append(text_edit("bin/count.js", "program started by node: other output", lambda s: s.replace("n * 2", "n * 3") if "n * 2" in s else s.replace("n * 3", "n * 2")))
        out.append(text_edit("bin/count.js", "program started by node: a comment only", lambda s: s + f"// edit {self.next()}\n"))
        out.append(text_edit("package.json", "package.json: one more field", lambda s: s.replace('"private": true', f'"private": true,\n  "description": "edit {self.next()}"', 1)))
        outs = [f"out/{n}" for n in w.ls("out", r"t\d+\.txt") if w.is_file(f"out/{n}")]
        if outs:
            o = r.choice(outs)
            out.append(text_edit(o, "a file that a test writes, edited by hand", lambda s: s + "by hand\n"))
        return out

    def _new_test(self, w, passing, rel=None):
        n = self.next()
        i = 100 + n
        rel = rel or f"tests/t{i:03d}.test.ts"
        if w.exists(rel):
            return None
        a = i % 20
        want = i * i + 1000 + a * 7 + (0 if passing else 1)
        e = Edit("add", f"a new test file that {'passes' if passing else 'fails'}: {rel}")
        w.touching(e, rel)
        w.write(rel, f'import {{ test, expect }} from "bun:test";\nimport {{ f{a:02d} }} from "../src/lib{a:02d}";\n\n'
                     f'test("lib{a:02d} of new {i}", () => {{\n  expect(f{a:02d}({i})).toBe({want});\n}});\n')
        return e

    def _add(self, w):
        r = w.rng
        out = [lambda: self._new_test(w, True), lambda: self._new_test(w, False),
               lambda: self._new_test(w, True, f"tests/n{self.next()}.spec.ts")]

        def new_file(rel, text, what):
            def make():
                if w.exists(rel):
                    return None
                e = Edit("add", f"{what}: {rel}")
                w.touching(e, rel)
                w.write(rel, text)
                return e
            return make

        k = 20 + r.randrange(5)
        out.append(new_file(f"src/lib{k:02d}.ts", f"export const K{k} = {1000 + k};\n", "a new module that nobody imports"))
        d = 100 + r.randrange(5)
        out.append(new_file(f"data/d{d:03d}.json", '{"value": 1}\n', "a new data file (the listing of data/ changes)"))
        out.append(new_file("tests/helper.ts", "export const HELP = 1;\n", "a new module beside the tests, no test"))
        out.append(new_file("data/notes.txt", "notes\n", "a new text file that no test reads"))

        def bunfig():
            if w.exists("bunfig.toml") or w.exists("setup.ts"):
                return None
            e = Edit("add", "bunfig.toml with a preload that sets FOURTH_MODE=x, and setup.ts")
            w.touching(e, "bunfig.toml", "setup.ts")
            w.write("setup.ts", 'process.env.FOURTH_MODE = "x";\n')
            w.write("bunfig.toml", '[test]\npreload = ["./setup.ts"]\n')
            return e

        out.append(bunfig)
        return out

    def _remove(self, w):
        r = w.rng
        out = []

        def rm(rel, what):
            def make():
                if not w.exists(rel):
                    return None
                e = Edit("remove", f"{what}: {rel}")
                w.touching(e, rel)
                _with_rights(os.path.dirname(w.p(rel)), 0o700, lambda: remove_tree(w.p(rel)))
                return e
            return make

        libs, tests, datas = self.libs(w), self.tests(w), self.datas(w)
        if libs:
            out.append(rm(r.choice(libs), "a module"))
        if tests:
            out.append(rm(r.choice(tests), "a test file"))
        if datas:
            out.append(rm(r.choice(datas), "a data file"))
        out.append(rm("data/words.txt", "the text data file"))
        out.append(rm("bin/emit.sh", "a started program"))
        out.append(rm("bin/count.js", "the program that node starts"))
        out.append(rm(f"src/dyn{r.randrange(4)}.ts", "a dynamically imported module"))
        out.append(rm("src/shared.ts", "the target of the link src/linked.ts"))
        outs = [f"out/{n}" for n in w.ls("out", r"t\d+\.txt")]
        if outs:
            out.append(rm(r.choice(outs), "a file that a test writes"))
        out.append(rm("package.json", "package.json"))
        return out

    def _rename(self, w):
        r = w.rng
        out = []

        def mv(src, dst, what):
            def make():
                if not w.exists(src) or w.exists(dst) or w.blocked(dst):
                    return None
                e = Edit("rename", f"{what}: {src} -> {dst}")
                w.touching(e, src, w.first_new(dst))
                os.makedirs(os.path.dirname(w.p(dst)), exist_ok=True)
                os.rename(w.p(src), w.p(dst))
                return e
            return make

        libs, tests, datas = self.libs(w), self.tests(w), self.datas(w)
        if libs:
            lib = r.choice(libs)
            out.append(mv(lib, lib[:-3] + ".tsx", "a module to .tsx (the import still finds it)"))
            out.append(mv(lib, lib[:-3] + ".bak.ts", "a module to another name (the import fails)"))
            out.append(mv(lib, lib[:-3] + "/index.ts", "a module into a directory of its name (the import still finds it)"))
        if tests:
            t = r.choice(tests)
            out.append(mv(t, t.replace(".test.ts", ".spec.ts"), "a test file to .spec.ts (still a test)"))
            out.append(mv(t, t.replace(".test.ts", ".ts"), "a test file to a name that is no test"))
            out.append(mv(t, re.sub(r"/t(\d+)", lambda m: f"/r{m.group(1)}", t), "a test file to another test name"))
        if datas:
            d = r.choice(datas)
            out.append(mv(d, d + ".old", "a data file away"))
        out.append(mv("bin/emit.sh", "bin/emit2.sh", "a started program"))
        out.append(mv("data/words.txt", "data/words.old", "the text data file"))
        out.append(mv(f"src/dyn{r.randrange(4)}.ts", f"src/dyn{4 + r.randrange(2)}.ts", "a dynamically imported module"))
        return out

    def _link(self, w):
        r = w.rng
        out = []

        def relink(rel, target, what, make_target=None):
            def make():
                if os.path.islink(w.p(rel)) and os.readlink(w.p(rel)) == target:
                    return None
                e = Edit("link", f"{what}: {rel} -> {target}")
                extra = []
                if make_target is not None and not w.exists(make_target[0]):
                    parts = make_target[0].split("/")
                    extra = [next("/".join(parts[:i]) for i in range(1, len(parts) + 1) if not w.exists("/".join(parts[:i])))]
                w.touching(e, *extra, rel)
                if make_target is not None and not w.exists(make_target[0]):
                    w.write(make_target[0], make_target[1])
                _with_rights(os.path.dirname(w.p(rel)), 0o700, lambda: remove_tree(w.p(rel)))
                _with_rights(os.path.dirname(w.p(rel)), 0o700, lambda: os.symlink(target, w.p(rel)))
                return e
            return make

        def to_file(rel, fn, what):
            def make():
                if not os.path.islink(w.p(rel)):
                    return None
                old = w.read(rel)
                if old is None:
                    return None
                e = Edit("link", f"{what}: {rel}")
                w.touching(e, rel)
                os.unlink(w.p(rel))
                w.write(rel, fn(old))
                return e
            return make

        shared = w.read("src/shared.ts") or 'export const TAG = "shared-1";\nexport function tag(): string {\n  return TAG;\n}\n'
        out.append(relink("src/linked.ts", "shared2.ts", "the link to a module with another TAG",
                          ("src/shared2.ts", shared.replace("shared-1", "shared-2"))))
        out.append(relink("src/linked.ts", "shared3.ts", "the link to a module with the same bytes",
                          ("src/shared3.ts", shared)))
        def two_links():
            if w.exists("src/mid.ts"):
                return None
            e = Edit("link", "two links in a row: src/linked.ts -> mid.ts -> shared.ts")
            w.touching(e, "src/mid.ts", "src/linked.ts")
            os.symlink("shared.ts", w.p("src/mid.ts"))
            remove_tree(w.p("src/linked.ts"))
            os.symlink("mid.ts", w.p("src/linked.ts"))
            return e

        out.append(two_links)
        out.append(to_file("src/linked.ts", lambda s: s, "a plain file with the same bytes in place of the link"))
        out.append(to_file("src/linked.ts", lambda s: s.replace("shared-1", "shared-3"), "a plain file with another TAG in place of the link"))
        datas = self.datas(w)
        readers = [re.sub(r"tests/t(\d+)\.test\.ts", r"data/d\1.json", t) for t in self.readers(w, 1)]
        readers = [d for d in readers if w.is_file(d)]
        if readers and len(datas) > 1:
            d = r.choice(readers)
            other = r.choice([x for x in datas if x != d])
            out.append(relink(d, os.path.basename(other), "a data file made a link to another data file"))
        if w.is_file("data/words.txt"):
            out.append(relink("data/words.txt", "words-copy.txt", "the text data file made a link to a copy",
                              ("data/words-copy.txt", w.read("data/words.txt"))))
        libs = self.libs(w)
        if libs:
            lib = r.choice(libs)
            body = w.read(lib) or ""
            name = os.path.basename(lib)
            out.append(relink(lib, f"../alt/{name}", "a module made a link to a copy elsewhere",
                              (f"alt/{name}", body)))
            out.append(relink(lib, f"../alt2/{name}", "a module made a link to a changed copy elsewhere",
                              (f"alt2/{name}", re.sub(r"= (\d+);", lambda m: f"= {int(m.group(1)) + 2};", body, count=1))))
        if w.exists("bin/emit.sh") and not os.path.islink(w.p("bin/emit.sh")):
            def emit_link():
                if w.exists("bin/emit9.sh"):
                    return None
                e = Edit("link", "a started program made a link to another program: bin/emit.sh -> emit9.sh")
                w.touching(e, "bin/emit9.sh", "bin/emit.sh")
                w.write("bin/emit9.sh", '#!/bin/sh\necho "emit-9"\n')
                os.chmod(w.p("bin/emit9.sh"), 0o755)
                remove_tree(w.p("bin/emit.sh"))
                os.symlink("emit9.sh", w.p("bin/emit.sh"))
                return e
            out.append(emit_link)
        return [o for o in out if o is not None]

    def _mode(self, w):
        r = w.rng
        out = []

        def ch(rel, fn, what):
            def make():
                path = w.p(rel)
                if not os.path.lexists(path) or os.path.islink(path):
                    return None
                old = stat.S_IMODE(os.lstat(path).st_mode)
                new = fn(old)
                if new == old:
                    return None
                e = Edit("mode", f"{what}: {rel} {old:04o} -> {new:04o}")
                w.chmod(e, rel, new)
                return e
            return make

        out.append(ch("bin/emit.sh", lambda m: m & ~0o111, "a started program loses its execute bit"))
        out.append(ch("bin/emit.sh", lambda m: m | 0o100, "a started program gets its execute bit"))
        libs, tests, datas = self.libs(w), self.tests(w), self.datas(w)
        if libs:
            out.append(ch(r.choice(libs), lambda m: 0, "a module that may no longer be read"))
            out.append(ch(r.choice(libs), lambda m: m | 0o111, "a module gets the execute bit"))
        readers = [re.sub(r"tests/t(\d+)\.test\.ts", r"data/d\1.json", t) for t in self.readers(w, 1)]
        readers = [d for d in readers if w.is_file(d)]
        if readers:
            out.append(ch(r.choice(readers), lambda m: 0, "a data file that may no longer be read"))
        out.append(ch("data/words.txt", lambda m: 0, "the text data file may no longer be read"))
        if tests:
            out.append(ch(r.choice(tests), lambda m: 0, "a test file that may no longer be read"))
        out.append(ch("data", lambda m: m & ~0o444, "the data directory may no longer be listed"))
        out.append(ch("out", lambda m: m & ~0o222, "the directory that tests write into may no longer be written"))
        outs = [f"out/{n}" for n in w.ls("out", r"t\d+\.txt") if w.is_file(f"out/{n}")]
        if outs:
            out.append(ch(r.choice(outs), lambda m: m & ~0o222, "a file that a test writes may no longer be written"))
        out.append(ch("bin/count.js", lambda m: 0, "the program that node starts may no longer be read"))
        out.append(ch("src/shared.ts", lambda m: 0, "the target of the link may no longer be read"))
        if datas:
            out.append(ch(r.choice(datas), lambda m: m | 0o111, "a data file gets the execute bit"))
        return out

    def _variable(self, w):
        out = []

        def setv(value, what):
            def make():
                if w.env.get("FOURTH_MODE") == value:
                    return None
                e = Edit("variable", f"{what}: FOURTH_MODE={'(unset)' if value is None else repr(value)}")
                w.setenv(e, "FOURTH_MODE", value)
                return e
            return make

        out.append(setv("x", "the variable that tests read, another value"))
        out.append(setv("plain", "the variable that tests read, the value that they expect"))
        out.append(setv("", "the variable that tests read, empty"))
        out.append(setv(None, "the variable that tests read, unset"))
        return out

    def _missing(self, w):
        r = w.rng
        out = []

        def make_path(rel, text, what):
            def make():
                if w.exists(rel) or w.blocked(rel):
                    return None
                e = Edit("missing", f"{what}: {rel} made")
                top = rel.split("/")
                # keep the first path that is not there yet, so that the undo removes all that was made
                first = w.first_new(rel)
                w.touching(e, first)
                w.write(rel, text)
                return e
            return make

        out.append(make_path("data/absent.txt", "here\n", "the path that a test looks for and does not find"))
        libs = self.libs(w)
        if libs:
            lib = r.choice(libs)
            body = w.read(lib) or ""
            changed = re.sub(r"= (\d+);", lambda m: f"= {int(m.group(1)) + 5};", body, count=1)
            stem = lib[:-3]
            # one of the paths that the import looks at, so that names made in src/ are not most of the walk
            out.append(r.choice([
                make_path(stem, changed, "a file without extension where the import looks first (it wins)"),
                make_path(stem + ".tsx", changed, "a .tsx beside the module (it wins)"),
                make_path(stem + ".mts", changed, "a .mts beside the module (it wins)"),
                make_path(stem + ".js", changed, "a .js beside the module (the .ts still wins)"),
                make_path(stem + "/index.ts", changed, "a directory of the module's name (the .ts still wins)")]))
        if self.outer:
            def nearer():
                rel = "../node_modules"
                if w.exists(rel):
                    return None
                e = Edit("missing", f"a nearer node_modules/fourpkg above the project joins (V=\"inner\"): {rel}/fourpkg made")
                w.touching(e, rel)
                w.write(f"{rel}/fourpkg/package.json", '{"name": "fourpkg", "main": "index.js"}\n')
                w.write(f"{rel}/fourpkg/index.js", 'export const V = "inner";\n')
                return e
            out += [nearer, nearer]
        out.append(make_path("bunfig.toml", '[test]\npreload = ["./data/preload.ts"]\n', "bunfig.toml that bun looks for, with a preload that is not there"))
        out.append(make_path("data/preload.ts", 'process.env.FOURTH_MODE = "x";\n', "a preload file (used only where bunfig.toml names it)"))
        return out


# ---------------------------------------------------------------------------------------------------------------------
# The toy scene: the engine's toy plug-in and its project of one file, with its own rule as the oracle.


class ToyScene:
    name = "toy"
    kinds = ("change", "add", "remove", "rename", "link", "mode", "variable", "missing")
    writes = None

    def __init__(self):
        self.serial = 0

    def make(self, root):
        os.makedirs(root, exist_ok=True)
        with open(os.path.join(root, "lines.txt"), "w") as f:
            f.write("one\ntwo\n")

    def test_files(self, root):
        return ["count", "first", "upper"]

    def unit_file(self, unit):
        return unit

    def oracle(self, root, env, logdir):
        """What the toy's units give, by the rule of the toy, read from the files alone."""
        lines = read_bytes(os.path.join(root, "lines.txt"))
        try:
            text = "" if lines is None else open(os.path.join(root, "lines.txt")).read()
        except OSError:
            text = ""
        upper_path = os.path.join(root, "upper.txt")
        writable = not os.path.lexists(upper_path) or os.access(upper_path, os.W_OK)
        files = {"upper": {"result": "pass" if writable else "fail", "tests": {}},
                 "count": {"result": "pass" if writable else "fail", "tests": {}},
                 "first": {"result": "pass" if text.splitlines() else "fail", "tests": {}}}
        expect = {"upper.txt": text.upper()} if writable else {}
        return {"files": files, "exit": 0, "took_s": 0, "problems": [], "stdout": json.dumps(expect), "stderr": ""}

    def unit_result(self, oracle, unit):
        got = oracle["files"].get(unit)
        return (got["result"], unit) if got else ("absent", unit)

    def edit(self, w, kind):
        r = w.rng
        self.serial += 1
        n = self.serial
        exists = w.exists("lines.txt")
        if kind == "change":
            if not exists or os.path.islink(w.p("lines.txt")):
                return None
            old = w.read("lines.txt")
            if old is None:
                return None
            choice = r.randrange(3)
            new = ["first%d\n" % n + "".join(old.splitlines(True)[1:]), old + "more %d\n" % n, old][choice]
            e = Edit("change", ["lines.txt: another first line", "lines.txt: one more line", "lines.txt: the same bytes, written again"][choice])
            w.touching(e, "lines.txt")
            w.write("lines.txt", new)
            return e
        if kind == "add":
            if not exists:
                e = Edit("add", "lines.txt made again")
                w.touching(e, "lines.txt")
                w.write("lines.txt", "added %d\nline\n" % n)
                return e
            e = Edit("add", "other.txt, which no unit reads")
            w.touching(e, "other.txt")
            w.write("other.txt", "%d\n" % n)
            return e
        if kind == "remove":
            target = r.choice(["lines.txt", "upper.txt"])
            if not w.exists(target):
                return None
            e = Edit("remove", target)
            w.touching(e, target)
            os.unlink(w.p(target))
            return e
        if kind == "rename":
            if not exists or w.exists("lines.old"):
                return None
            e = Edit("rename", "lines.txt -> lines.old")
            w.touching(e, "lines.txt", "lines.old")
            os.rename(w.p("lines.txt"), w.p("lines.old"))
            return e
        if kind == "link":
            e = Edit("link", "lines.txt as a link to alt%d.txt" % n)
            w.touching(e, "alt%d.txt" % n, "lines.txt")
            w.write("alt%d.txt" % n, r.choice(["one\ntwo\n", "alt %d\n" % n]))
            if w.exists("lines.txt"):
                os.unlink(w.p("lines.txt"))
            os.symlink("alt%d.txt" % n, w.p("lines.txt"))
            return e
        if kind == "mode":
            target = r.choice(["lines.txt", "upper.txt"])
            if not w.exists(target) or os.path.islink(w.p(target)):
                return None
            e = Edit("mode", f"{target} may no longer be {'read' if target == 'lines.txt' else 'written'}")
            w.chmod(e, target, 0 if target == "lines.txt" else 0o444)
            return e
        if kind == "variable":
            e = Edit("variable", "TOYVAR, which no unit reads")
            w.setenv(e, "TOYVAR", str(n) if r.random() < 0.7 else None)
            return e
        if kind == "missing":
            e = Edit("missing", "lines.txt/ path below a file that is not there: made as other.d/x")
            w.touching(e, "other.d")
            w.write("other.d/x", "x\n")
            return e
        return None


# ---------------------------------------------------------------------------------------------------------------------
# Runs


class Runner:
    def __init__(self, args):
        self.args = args
        self.engine = args.engine
        self.plugin = shlex.split(args.plugin)
        if args.bare_env:
            self.base_env = {"PATH": args.path}
        else:
            self.base_env = {"PATH": args.path, "HOME": args.home, "TMPDIR": args.tmp, "LANG": "C.UTF-8"}
        self.step_files = {}  # step -> the record files that its incremental run added to the walk's store

    def env(self, walk_env):
        e = dict(self.base_env)
        e.update(walk_env)
        return e

    def give(self):
        out = []
        for v in self.args.give:
            out += ["--give", v]
        return out

    def engine_run(self, root, store, step, walk_env, logdir, tag):
        cmd = [self.engine, "run", "--store", store, "--root", root, "--by", f"step={step}",
               *shlex.split(self.args.engine_opts), *self.give(), "--", *self.plugin]
        env = self.env(walk_env)
        if self.args.profile:
            env["INCREMENTAL_PROFILE"] = "1"
        t0 = time.time()
        try:
            p = subprocess.run(cmd, cwd=os.path.dirname(root), env=env, capture_output=True, text=True,
                               timeout=self.args.run_timeout)
            code, out, err = p.returncode, p.stdout, p.stderr
        except subprocess.TimeoutExpired as e:
            code, out, err = "timeout", (e.stdout or b"").decode(errors="replace") if isinstance(e.stdout, bytes) else (e.stdout or ""), "timeout"
        took = time.time() - t0
        with open(os.path.join(logdir, f"{tag}.out"), "w") as f:
            f.write(out)
        with open(os.path.join(logdir, f"{tag}.err"), "w") as f:
            f.write(err)
        units, other = {}, []
        for line in out.splitlines():
            m = LINE.match(line)
            if not m:
                other.append(line)
                continue
            verdict, unit, reason = m.groups()
            fm = FROM.match(reason)
            units[unit] = {"verdict": verdict, "reason": reason, "from": int(fm.group(1)) if fm else None, "line": line}
        return {"exit": code, "units": units, "other": other, "stderr": err, "took_s": round(took, 3), "cmd": cmd}

    def note_records(self, store, step, before):
        """Notes which record files the run of this step added; gives the listing of now."""
        try:
            now_files = set(os.listdir(os.path.join(store, "records")))
        except FileNotFoundError:
            now_files = set()
        self.step_files[step] = sorted(now_files - before)
        return now_files

    def record_of_step(self, store, unit, step, scratch):
        """The record of `unit` that the run of `step` made, also where it is no longer among the 16 newest that
        `show` lists: `show` on a store that holds only the record files of that step."""
        files = self.step_files.get(step)
        if not files:
            return None
        tmp = os.path.join(scratch, f"show-{step}")
        if not os.path.isdir(tmp):
            os.makedirs(os.path.join(tmp, "records"))
            for name in os.listdir(store):
                if name not in ("records", "objects", "layers", "stamps"):
                    src = os.path.join(store, name)
                    if os.path.isdir(src):
                        shutil.copytree(src, os.path.join(tmp, name))
                    else:
                        shutil.copy2(src, os.path.join(tmp, name))
            for f in files:
                src = os.path.join(store, "records", f)
                if os.path.exists(src):
                    shutil.copy2(src, os.path.join(tmp, "records", f))
        recs = self.show(tmp, [unit]).get(unit, [])
        recs = [r for r in recs if str(r.get("by", {}).get("step")) == str(step)]
        return recs[0] if recs else None

    def show(self, store, units):
        if not units:
            return {}
        p = subprocess.run([self.engine, "show", "--store", store, *units], capture_output=True, text=True,
                           env=self.base_env, timeout=300)
        out = {}
        for line in p.stdout.splitlines():
            try:
                rec = json.loads(line)
            except json.JSONDecodeError:
                continue
            out.setdefault(rec.get("unit"), []).append(rec)
        return out


def normal(value, normalize):
    text = json.dumps(value, sort_keys=True)
    return TIMES.sub("<t>", text) if normalize else text


def rights_probe(where):
    """True where this user is bound by file rights: a file with no rights can't be read."""
    path = os.path.join(where, "no-rights-probe")
    with open(path, "w") as f:
        f.write("secret\n")
    os.chmod(path, 0)
    try:
        open(path).read()
        readable = True
    except PermissionError:
        readable = False
    os.chmod(path, 0o600)
    os.unlink(path)
    return os.getuid() != 0 and not readable, readable


def freeze(root):
    """Makes everything below root readable by its owner, so that the Job's archive can hold it, and first writes each
    mode that this changes to root/modes.json (the modes of the kept workspaces are part of the evidence)."""
    changed = {}
    for top, dirs, files in os.walk(root):
        for name in dirs + files:
            p = os.path.join(top, name)
            if os.path.islink(p):
                continue
            st = os.lstat(p)
            mode = stat.S_IMODE(st.st_mode)
            need = 0o700 if stat.S_ISDIR(st.st_mode) else 0o600
            if mode & need != need:
                changed[os.path.relpath(p, root)] = f"{mode:04o}"
                os.chmod(p, mode | need)
                if stat.S_ISDIR(st.st_mode):
                    pass
    with open(os.path.join(root, "modes.json"), "w") as f:
        json.dump(changed, f, indent=0, sort_keys=True)


def at_path(fixed, other, fn):
    """Runs fn while a copy of `other` stands at the path `fixed`, so that both runs see one absolute path; then
    `other` holds what the run left there. Copies, not renames, so that `other` may lie on another file system."""
    parked = fixed + ".parked"
    os.rename(fixed, parked)
    try:
        copy_exact(other, fixed)
        try:
            return fn()
        finally:
            remove_tree(other)
            copy_exact(fixed, other)
            remove_tree(fixed)
    finally:
        os.rename(parked, fixed)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--scene", choices=("ts", "toy"), required=True)
    ap.add_argument("--plugin", required=True, help="the plug-in's command, as one shell-quoted string")
    ap.add_argument("--engine", required=True)
    ap.add_argument("--engine-opts", default="", help="more options of `run`, such as '--watch --jobs 8'")
    ap.add_argument("--give", action="append", default=[], help="a variable that the engine gives the plug-in")
    ap.add_argument("--steps", type=int, required=True)
    ap.add_argument("--seed", type=int, required=True)
    ap.add_argument("--out", required=True, help="a new directory for the walk, its logs and kept workspaces")
    ap.add_argument("--maker", help="make_project.py, for the ts scene")
    ap.add_argument("--tests", type=int, default=100)
    ap.add_argument("--undo", type=float, default=0.3, help="the chance that a step undoes the newest edit")
    ap.add_argument("--depth", type=int, default=5, help="at this many edits that stand, the step undoes one")
    ap.add_argument("--ignore", action="append", default=[], help="a pattern of paths in the workspace not compared")
    ap.add_argument("--path", default=os.environ.get("PATH", "/usr/bin:/bin"))
    ap.add_argument("--home", default=None)
    ap.add_argument("--run-timeout", type=int, default=900)
    ap.add_argument("--keep-all", action="store_true", help="keep the workspaces of every step")
    ap.add_argument("--profile", action="store_true", help="INCREMENTAL_PROFILE=1 for the engine")
    ap.add_argument("--stop-after", type=int, default=0, help="end after this many steps with a wrong keep (0: never)")
    ap.add_argument("--bare-env", action="store_true", help="the engine gets PATH and the walk's variables alone (env -i)")
    ap.add_argument("--ws", help="the directory that holds the project (OUT/ws if not given); nothing else is written there")
    ap.add_argument("--outer", action="store_true", help="ts: a package fourpkg two directories above the project, a "
                    "test that imports it, and the edit that makes a nearer node_modules/fourpkg join and go")
    ap.add_argument("--force", action="append", default=[], help="KIND=TEXT: step i draws an edit of KIND whose text "
                    "holds TEXT, for the i-th --force")
    ap.add_argument("--weights", default="change=4,mode=1.5", help="weights of the kinds, the others 1")
    ap.add_argument("--no-gate", action="store_true", help="start without the gate on the untouched project")
    args = ap.parse_args()

    out = os.path.abspath(args.out)
    os.makedirs(out)
    args.tmp = os.path.join(out, "tmp")
    os.makedirs(args.tmp)
    args.home = args.home or os.path.join(out, "home")
    os.makedirs(args.home, exist_ok=True)
    scene = TsScene(args.maker, args.tests, args.outer) if args.scene == "ts" else ToyScene()
    rng = random.Random(args.seed)
    ws = os.path.abspath(args.ws) if args.ws else os.path.join(out, "ws")
    os.makedirs(ws, exist_ok=True)  # may be made before, so that its parent's listing holds still during the walk
    if os.listdir(ws):
        sys.exit(f"walk: {ws} is not empty")
    W = os.path.join(ws, "project")
    store = os.path.join(out, "store")
    scene.make(W)
    walker = Walker(W, rng)
    runner = Runner(args)
    weights = {k: 1.0 for k in scene.kinds}
    for part in filter(None, args.weights.split(",")):
        k, v = part.split("=")
        weights[k] = float(v)
    runner = Runner(args)
    log = open(os.path.join(out, "walk.log"), "a")
    steps_file = open(os.path.join(out, "steps.jsonl"), "a")

    def say(text):
        print(text, flush=True)
        log.write(text + "\n")
        log.flush()

    bound, readable = rights_probe(out)
    uid = os.getuid()
    rights = "known" if bound else "UNKNOWN"
    say(f"walk {now()} scene={args.scene} seed={args.seed} steps={args.steps} uid={uid} (id -u of the walk itself)")
    say(f"rights probe: a file with mode 0000 {'can still' if readable else 'can not'} be read by uid {uid}: "
        f"mode steps are {'checked' if bound else 'UNKNOWN (root, or rights do not bind this user) and never counted as passed'}")
    say(f"engine {args.engine} {hashlib.sha256(open(args.engine, 'rb').read()).hexdigest()}")
    say(f"plug-in: {args.plugin}")
    say(f"engine options: {args.engine_opts or '(none)'}; --give {' '.join(args.give) or '(none)'}; PATH {args.path}")
    say(f"the project: {W}; the store, the logs and the copies: {out}; kind weights {json.dumps(weights)}")

    # The gate: on the untouched project, plain bun test passes every file, and the first run runs every unit and ends 0.
    expected = scene.test_files(W)
    logdir0 = os.path.join(out, "steps", "0000")
    os.makedirs(logdir0)
    if args.scene == "ts" and not args.no_gate:
        gate_dir = os.path.join(out, "gate")
        os.makedirs(gate_dir)
        g = os.path.join(gate_dir, "project")
        copy_exact(W, g)
        genv = {"PATH": args.path}
        go = at_path(W, g, lambda: scene.oracle(W, genv, gate_dir))  # at the project's own path: what lies above counts
        bad = [f for f, v in go["files"].items() if v["result"] != "pass"]
        say(f"gate: plain bun test on the untouched project: {go['totals']} over {go['ran_across']} files "
            f"({len(expected)} test files in the project), exit {go['exit']}, failing files {bad[:10]}")
        remove_tree(gate_dir)
        if bad or go["ran_across"] != len(expected) or go["totals"].get("fail", 0) != 0 or go["exit"] != 0:
            say("GATE FAILED: plain bun test does not pass the untouched project; the walk does not start. stderr tail:\n"
                + go["stderr"][-2000:])
            sys.exit(3)
    first = runner.engine_run(W, store, 0, walker.env, logdir0, "incremental")
    record_files = runner.note_records(store, 0, set())
    nran = sum(1 for u in first["units"].values() if u["verdict"] == "ran")
    say(f"step 0: first run, exit {first['exit']}, {len(first['units'])} units, {nran} ran, {first['took_s']} s")
    if not first["units"]:
        say("the first run named no unit: the plug-in does not work here. stderr:\n" + first["stderr"][-3000:])
        sys.exit(2)
    if args.scene == "ts" and not args.no_gate and (first["exit"] != 0 or nran != len(expected) or len(first["units"]) != len(expected)):
        say(f"GATE FAILED: the first run of the engine does not run all {len(expected)} units and end 0; the walk does "
            f"not start. Lines that are not `ran`: {[l['line'][:200] for l in first['units'].values() if l['verdict'] != 'ran'][:10]}")
        sys.exit(3)

    stack = []
    counts = {"steps": 0, "wrong_keeps": 0, "steps_with_wrong_keep": 0, "changed_answer": 0, "changed_nothing": 0,
              "kept_ran": 0, "nothing_changed_results": 0, "left_out": 0, "disagree_after_run": 0,
              "oracle_vs_nothing": 0, "unknown_mode_steps": 0, "oracle_problems": 0, "undo": 0, "unjudged": 0}
    wrong_by_class, ran_reasons, signal_by_unit, other_reasons, signal_unchanged_steps = {}, {}, {}, {}, set()
    by_kind = {k: {"steps": 0, "changed": 0, "wrong": 0, "undo": 0, "kept": 0, "ran": 0, "no_keep_steps": 0} for k in scene.kinds}
    by_sub = {}
    keeps = {"kept": 0, "ran": 0, "steps_with_no_keep": 0, "no_keep_steps_by_reason": {}}
    def results(nrun, recs):
        outmap = {}
        for u, v in nrun["units"].items():
            rr = recs.get(u, [])
            outmap[u] = (v["verdict"], normal(rr[0].get("outputs"), True) if rr and v["verdict"] == "ran" else None)
        return outmap

    # the first run had an empty store, so it is the run from nothing of step 0
    prev_nothing, prev_inc, prev_oracle = results(first, runner.show(store, sorted(first["units"]))), first["units"], None
    wrong_steps = 0
    for step in range(1, args.steps + 1):
        logdir = os.path.join(out, "steps", f"{step:04d}")
        os.makedirs(logdir)
        # 1. the edit
        forced = args.force[step - 1] if step - 1 < len(args.force) else None
        undo = (not forced) and stack and (len(stack) >= args.depth or rng.random() < args.undo)
        if undo:
            edit = stack.pop()
            walker.undo(edit)
            kind, what = edit.kind, f"undo of step {edit.step}: {edit.what}"
            counts["undo"] += 1
            by_kind[kind]["undo"] += 1
        else:
            edit = None
            for _ in range(400 if forced else 50):
                kind = forced.split("=", 1)[0] if forced else rng.choices(scene.kinds, [weights[k] for k in scene.kinds])[0]
                edit = scene.edit(walker, kind)
                if edit is not None and forced and forced.split("=", 1)[1] not in edit.what:
                    walker.undo(edit)
                    edit = None
                    continue
                if edit is not None:
                    break
            if edit is None:
                say(f"step {step}: no edit applies{' for --force ' + forced if forced else ''}; stop")
                break
            edit.step = step
            stack.append(edit)
            what = edit.what
        sub = what.split("undo of step ", 1)[-1].split(": ", 1)[-1] if undo else what
        sub = ("undo: " if undo else "") + (sub.rsplit(": ", 1)[0] if ": " in sub else sub)
        by_kind[kind]["steps"] += 1
        desc = f"[{kind}] {what}"
        walk_env = dict(walker.env)
        # copies, before anything runs
        C0 = os.path.join(logdir, "before")
        copy_exact(W, C0)
        store_before = os.path.join(logdir, "store-before")
        if os.path.isdir(store):
            copy_exact(store, store_before)
        F = os.path.join(logdir, "nothing")
        P = os.path.join(logdir, "plain")
        copy_exact(C0, F)
        copy_exact(C0, P)
        # 2. the incremental run
        inc = runner.engine_run(W, store, step, walk_env, logdir, "incremental")
        record_files = runner.note_records(store, step, record_files)
        W_pic = picture(W, args.ignore)
        # 3. the run from nothing, at the same path
        fresh_store = os.path.join(logdir, "fresh-store")
        nothing = at_path(W, F, lambda: runner.engine_run(W, fresh_store, step, walk_env, logdir, "nothing"))
        F_pic = picture(F, args.ignore)
        # 4. plain bun test (or the toy's rule), at the same path
        oracle_env = {"PATH": args.path}
        for v in args.give:
            if v in walk_env:
                oracle_env[v] = walk_env[v]
            elif v in runner.base_env:
                oracle_env[v] = runner.base_env[v]
        oracle = at_path(W, P, lambda: scene.oracle(W, oracle_env, logdir))
        with open(os.path.join(logdir, "plain.err"), "w") as f:
            f.write(oracle["stderr"])
        with open(os.path.join(logdir, "plain.out"), "w") as f:
            f.write(oracle["stdout"])
        if oracle["problems"]:
            counts["oracle_problems"] += 1
        # 5. the comparison
        kept = sorted(u for u, v in inc["units"].items() if v["verdict"] in KEPT)
        walk_records = runner.show(store, kept)
        fresh_records = runner.show(fresh_store, sorted(nothing["units"]))
        written_by = {}
        for rel in set(W_pic) | set(F_pic):
            if scene.writes:
                m = scene.writes[0].match(rel)
                if m:
                    written_by.setdefault(m.expand(scene.writes[1]), []).append(rel)
        wrong, unjudged = [], []
        mode_unknown = kind == "mode" and not bound
        for u in kept:
            iu, nu = inc["units"][u], nothing["units"].get(u)
            reasons = []  # (class, text); classes: nothing, outputs, files, oracle; "unknown" is the judge's own gap
            if nu is None:
                reasons.append(("nothing", "the run from nothing does not name this unit"))
            elif nu["verdict"] != "ran":
                reasons.append(("nothing", f"the run from nothing ends it `{nu['verdict']}`"))
            # the record that was kept, by the step that made it
            recs = walk_records.get(u, [])
            used = [r for r in recs if str(r.get("by", {}).get("step")) == str(iu["from"])] if iu["from"] is not None else []
            if iu["from"] is not None and not used:
                found = runner.record_of_step(store, u, iu["from"], os.path.join(logdir, "show"))
                used = [found] if found else []
            fresh = fresh_records.get(u, [])
            outputs_same = None
            if iu["from"] is None:
                reasons.append(("unknown", "the kept line names no step, so the kept record is not known"))
            elif not used:
                reasons.append(("unknown", f"no record of step {iu['from']} found in the store of the walk"))
            elif fresh and nu is not None and nu["verdict"] == "ran":
                a, b = used[0].get("outputs"), fresh[0].get("outputs")
                outputs_same = normal(a, True) == normal(b, True)
                if not outputs_same:
                    reasons.append(("outputs", f"its outputs differ: kept {json.dumps(a)[:400]} / from nothing {json.dumps(b)[:400]}"))
            # files of the workspace that this unit writes: its record's path outputs, and the scene's rule
            paths = set()
            for rec in used[:1] + fresh[:1]:
                for o in (rec.get("outputs") or {}).values():
                    if isinstance(o, dict) and "path" in o:
                        pth = o["path"][0] if isinstance(o["path"], list) else o["path"]
                        if isinstance(pth, list):  # a place and a path below it; the root place is ""
                            pth = "/".join(str(x) for x in pth if x)
                        paths.add(str(pth))
            f_ = scene.unit_file(u)
            paths |= set(written_by.get(f_, []))
            for rel in sorted(paths):
                a, b = W_pic.get(rel), F_pic.get(rel)
                if (a and a[:2]) != (b and b[:2]):
                    reasons.append(("files", f"{rel} differs: after the incremental run {a and a[:2]}, from nothing {b and b[:2]}"))
            res, which = scene.unit_result(oracle, u)
            if res not in ("pass", None):
                reasons.append(("oracle", f"plain {'bun test' if args.scene == 'ts' else 'rule of the toy'} says {res} ({which})"))
            classes = sorted({c for c, _ in reasons if c != "unknown"})
            entry = {"unit": u, "kept": iu["line"], "nothing": nu["line"] if nu else None, "oracle": res,
                     "classes": classes, "outputs_same": outputs_same, "reasons": [t for _, t in reasons]}
            if classes:
                wrong.append(entry)
            elif reasons:
                unjudged.append(entry)
        # units that the run from nothing names and the incremental run does not
        left_out = sorted(set(nothing["units"]) - set(inc["units"]))
        # units that the incremental run ran, and whose end differs from the run from nothing
        disagree = []
        for u, iu in inc["units"].items():
            nu = nothing["units"].get(u)
            if iu["verdict"] in ("ran", "failed") and nu and nu["verdict"] in ("ran", "failed") and nu["verdict"] != iu["verdict"]:
                disagree.append(f"{u}: incremental {iu['verdict']}, from nothing {nu['verdict']}")
        # the run from nothing against the oracle
        vs_oracle = []
        for u, nu in nothing["units"].items():
            res, which = scene.unit_result(oracle, u)
            if res is None:
                continue
            ok = nu["verdict"] == "ran"
            if ok != (res == "pass"):
                vs_oracle.append(f"{u}: from nothing {nu['verdict']}, oracle {res}")
        # did this step change an answer?
        now_nothing = results(nothing, fresh_records)
        oracle_now = {f: v["result"] for f, v in oracle["files"].items()}
        changed_units = []
        if prev_nothing is not None:
            for u in sorted(set(now_nothing) | set(prev_nothing)):
                if now_nothing.get(u) != prev_nothing.get(u):
                    changed_units.append(u)
        kept_then_ran = sorted(u for u, v in inc["units"].items()
                               if v["verdict"] in ("ran", "failed") and prev_inc.get(u, {}).get("verdict") in KEPT)
        oracle_changed = prev_oracle is not None and oracle_now != prev_oracle
        changed = bool(changed_units or kept_then_ran)
        prev_nothing, prev_inc, prev_oracle = now_nothing, inc["units"], oracle_now
        counts["steps"] += 1
        if changed:
            counts["changed_answer"] += 1
            by_kind[kind]["changed"] += 1
        else:
            counts["changed_nothing"] += 1
        if changed_units:
            counts["nothing_changed_results"] += 1
        if kept_then_ran:
            counts["kept_ran"] += 1
        if left_out:
            counts["left_out"] += 1
        if disagree:
            counts["disagree_after_run"] += 1
        if vs_oracle:
            counts["oracle_vs_nothing"] += 1
        verdicts = {}
        for v in inc["units"].values():
            verdicts[v["verdict"]] = verdicts.get(v["verdict"], 0) + 1
        nverdicts = {}
        for v in nothing["units"].values():
            nverdicts[v["verdict"]] = nverdicts.get(v["verdict"], 0) + 1
        ores = {}
        for v in oracle["files"].values():
            ores[v["result"]] = ores.get(v["result"], 0) + 1
        nkept = sum(1 for v in inc["units"].values() if v["verdict"] in KEPT)
        nran = sum(1 for v in inc["units"].values() if v["verdict"] in ("ran", "failed"))
        keeps["kept"] += nkept
        keeps["ran"] += nran
        by_kind[kind]["kept"] += nkept
        by_kind[kind]["ran"] += nran
        s = by_sub.setdefault(f"[{kind}] {sub}", {"steps": 0, "kept": 0, "ran": 0, "changed": 0, "wrong": 0, "no_keep": 0})
        s["steps"] += 1
        s["kept"] += nkept
        s["ran"] += nran
        s["changed"] += int(changed)
        s["wrong"] += len(wrong)
        if nkept == 0:
            keeps["steps_with_no_keep"] += 1
            by_kind[kind]["no_keep_steps"] += 1
            s["no_keep"] += 1
            # the most common reason of the runs in this step, as the engine names the question
            reasons_here = {}
            for v in inc["units"].values():
                m = re.search(r"(\{\"[a-z_]+\":.*?\}) was ", v["reason"]) or re.search(r"(record may miss something: [^:]+)", v["reason"])
                key = m.group(1)[:80] if m else v["reason"][:60]
                reasons_here[key] = reasons_here.get(key, 0) + 1
            top = max(reasons_here.items(), key=lambda kv: kv[1])[0] if reasons_here else "no unit"
            nk = keeps["no_keep_steps_by_reason"]
            nk[top] = nk.get(top, 0) + 1
        status = "UNKNOWN (rights do not bind this user)" if mode_unknown else (f"WRONG KEEPS {len(wrong)}" if wrong else "ok")
        if mode_unknown:
            counts["unknown_mode_steps"] += 1
        say(f"step {step} {desc} | kept {nkept} ran {nran} | incremental {verdicts} {inc['took_s']}s exit {inc['exit']} | "
            f"from nothing {nverdicts} {nothing['took_s']}s | plain {ores} {oracle['took_s']}s | changed: {'yes' if changed else 'no'}"
            f"{' (' + str(len(changed_units)) + ' results, ' + str(len(kept_then_ran)) + ' kept then ran)' if changed else ''}"
            f"{' oracle-changed' if oracle_changed else ''} | {status}")
        for wk in wrong:
            say(f"WRONG KEEP step {step} {desc}: unit {wk['unit']} [{'+'.join(wk['classes'])}]: incremental `{wk['kept']}`; "
                f"from nothing `{wk['nothing']}`; oracle {wk['oracle']}; " + "; ".join(wk["reasons"]))
        for wk in unjudged:
            say(f"UNJUDGED step {step} {desc}: unit {wk['unit']}: from nothing and the oracle agree with the keep, and "
                f"the kept record could not be compared: " + "; ".join(wk["reasons"]))
        # why units ran in the incremental run, in classes, and the runs for a signal by unit
        for u, v in inc["units"].items():
            if v["verdict"] not in ("ran", "failed"):
                continue
            r = v["reason"]
            cls = ("no record" if "has no record" in r else "signal" if "signal:" in r
                   else "record not used" if "is not used" in r else "an answer changed" if " was " in r and ", and is " in r
                   else "other")
            ran_reasons[cls] = ran_reasons.get(cls, 0) + 1
            if cls == "signal":
                signal_by_unit[u] = signal_by_unit.get(u, 0) + 1
                if not changed_units:
                    signal_unchanged_steps.add(step)
            if cls in ("record not used", "other"):
                other_reasons[r[:160]] = other_reasons.get(r[:160], 0) + 1
        if left_out:
            say(f"LEFT OUT step {step}: the run from nothing names {len(left_out)} units that the incremental run does not: {left_out[:10]}")
        if disagree:
            say(f"DISAGREE step {step}: {disagree[:10]}")
        if vs_oracle:
            say(f"ORACLE step {step}: the run from nothing and the oracle differ: {vs_oracle[:10]}")
        if oracle["problems"]:
            say(f"ORACLE-PROBLEM step {step}: {oracle['problems'][:5]}")
        if inc["exit"] not in (0, 1) or nothing["exit"] not in (0, 1):
            say(f"ENGINE-EXIT step {step}: incremental {inc['exit']}, from nothing {nothing['exit']}: "
                f"{inc['stderr'][-500:]!r} / {nothing['stderr'][-500:]!r}")
        if wrong and not mode_unknown:
            counts["wrong_keeps"] += len(wrong)
            counts["steps_with_wrong_keep"] += 1
            by_kind[kind]["wrong"] += len(wrong)
            for wk in wrong:
                key = "+".join(wk["classes"])
                wrong_by_class[key] = wrong_by_class.get(key, 0) + 1
        if unjudged:
            counts["unjudged"] += len(unjudged)
        record = {"step": step, "kind": kind, "edit": what, "undo": bool(undo), "env": walk_env,
                  "incremental": {u: v["line"] for u, v in inc["units"].items()}, "incremental_exit": inc["exit"],
                  "incremental_other": inc["other"], "incremental_s": inc["took_s"],
                  "nothing": {u: v["line"] for u, v in nothing["units"].items()}, "nothing_exit": nothing["exit"],
                  "nothing_s": nothing["took_s"], "oracle": oracle_now, "oracle_exit": oracle["exit"],
                  "oracle_s": oracle["took_s"], "oracle_problems": oracle["problems"],
                  "wrong": wrong, "unjudged": unjudged, "mode_unknown": mode_unknown, "changed": changed, "changed_units": changed_units,
                  "kept_then_ran": kept_then_ran, "oracle_changed": oracle_changed, "left_out": left_out,
                  "disagree": disagree, "vs_oracle": vs_oracle}
        steps_file.write(json.dumps(record) + "\n")
        steps_file.flush()
        if wrong:
            wrong_steps += 1
            copy_exact(W, os.path.join(logdir, "after-incremental"))
            copy_exact(store, os.path.join(logdir, "store-after"))
            with open(os.path.join(logdir, "README"), "w") as f:
                f.write(f"step {step} {desc}\nbefore/: the workspace after the edit, before any run\n"
                        "store-before/: the walk's store before the incremental run (reproduce with it and before/)\n"
                        "after-incremental/, store-after/: after the incremental run\n"
                        "nothing/, fresh-store/: the run from nothing\nplain/: plain bun test\n"
                        f"variables of the walk: {json.dumps(walk_env)}\n"
                        f"command: {' '.join(shlex.quote(c) for c in inc['cmd'])}\n")
        elif not args.keep_all:
            for d in (C0, store_before, F, P, fresh_store, os.path.join(logdir, "show")):
                remove_tree(d)
        if args.stop_after and wrong_steps >= args.stop_after:
            say(f"stop after {wrong_steps} steps with a wrong keep (--stop-after)")
            break

    kinds_seen = {k: v for k, v in by_kind.items()}
    missing_kinds = [k for k, v in by_kind.items() if v["steps"] == 0]
    undo_kinds = [k for k, v in by_kind.items() if v["undo"] > 0]
    summary = {"end": now(), "uid": uid, "rights": rights, "seed": args.seed, "scene": args.scene,
               "plugin": args.plugin, "engine_opts": args.engine_opts, "give": args.give, "path": args.path,
               "project": W, **counts, "wrong_by_class": wrong_by_class, "keeps": keeps, "by_kind": kinds_seen,
               "kinds_never_drawn": missing_kinds, "kinds_undone": undo_kinds, "by_edit": by_sub,
               "ran_reasons": ran_reasons, "signal_by_unit": signal_by_unit,
               "steps_with_a_signal_run_and_no_changed_result": sorted(signal_unchanged_steps),
               "other_reasons": dict(sorted(other_reasons.items(), key=lambda kv: -kv[1])[:30])}
    with open(os.path.join(out, "summary.json"), "w") as f:
        json.dump(summary, f, indent=1)
    say("summary " + json.dumps(summary))
    say(f"KEEPS: {keeps['kept']} units kept and {keeps['ran']} ran over {counts['steps']} steps; "
        f"{keeps['steps_with_no_keep']} steps kept nothing, by the main reason: {json.dumps(keeps['no_keep_steps_by_reason'])}")
    for k, v in by_kind.items():
        say(f"KIND {k}: {v['steps']} steps ({v['undo']} undo), {v['changed']} changed an answer, kept {v['kept']}, "
            f"ran {v['ran']}, {v['no_keep_steps']} steps kept nothing, {v['wrong']} wrong keeps")
    if counts["steps"] == 0 or counts["changed_answer"] == 0:
        say("RESULT UNKNOWN: no step changed an answer, so the walk shows nothing")
    elif counts["wrong_keeps"]:
        say(f"RESULT {counts['wrong_keeps']} WRONG KEEPS in {counts['steps_with_wrong_keep']} steps, by class "
            f"{json.dumps(wrong_by_class)}; {counts['unjudged']} keeps the judge could not compare")
    else:
        say(f"RESULT 0 wrong keeps in {counts['steps']} steps; {counts['changed_answer']} steps changed an answer; "
            f"{counts['unjudged']} keeps the judge could not compare"
            f"{'; mode steps UNKNOWN' if not bound else ''}")
    freeze(out)


if __name__ == "__main__":
    main()
