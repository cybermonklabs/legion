#!/usr/bin/env python3
"""Judges one traced `bazel test` of one target by the "Traced run" rules of check c-key
(Verification v19 of INFRA-8856): each file the test spawn opened outside its sandbox, /tmp,
/proc, /sys and /dev must be in a place the check lists.

  ckey-trace.py [--trace FILE] [--files-txt FILE] [--checkout DIR] [--live] [--host-runtime DIR]
                [--opens-tsv FILE] [--examples N] JOB_DIR TARGET

JOB_DIR is one job's directory of the tester's traced run: info.txt, host-runtime/,
runner-files.json, dpkg-db.tar.gz, dpkg-query.tsv, dpkg-conffiles.txt, realpaths.tsv,
mountinfo.txt, name-service.txt. JOB_DIR/TARGET holds runfiles-MANIFEST and the trace
(trace.txt, or trace.txt.zst, which is streamed through `zstd -dc`).

Exits 1 when an open of the test spawn fails, 0 when none does, 2 for a usage or data error. An open
that only --live can judge (a directory of declared runfiles) is unverified without it: it neither
passes nor fails, and the exit code ignores it.
"""
import argparse
import io
import json
import os
import posixpath
import re
import subprocess
import sys
import tarfile
from collections import Counter, defaultdict

LEADER = re.compile(r"^(\d+)(?:<([^>]*)>)? +\d+\.\d+ (.*)$")
RESUMED = re.compile(r"^<\.\.\. (\w+) resumed>(.*)$")
# Greedy arguments: the result is the last ") = " of the line, after every quoted argument.
CALL = re.compile(r"^(\w+)\((.*)\) += (-?\d+|\?)(?:<((?:[^>\\]|\\.)*)>)?(.*)$")
TOKEN = re.compile(r'"(?:[^"\\]|\\.)*"(?:\.\.\.)?|<(?:[^>\\]|\\.)*>|[\[\]{}()]|, ')
STRING = re.compile(r'^"((?:[^"\\]|\\.)*)"(?:\.\.\.)?$')
FD = re.compile(r"^(AT_FDCWD|-?\d+)(?:<((?:[^>\\]|\\.)*)>)?$")
ESCAPE = re.compile(r"\\(x[0-9a-fA-F]{2}|[0-7]{1,3}|.)")
NSPID = re.compile(r"/\* (\d+) in strace's PID NS \*/")
HEX64 = re.compile(r"[0-9a-f]{64}")
SANDBOX_DIR = re.compile(r"^(/.*/sandbox/linux-sandbox/\d+)/")
MOUNTINFO_ESCAPE = re.compile(r"\\([0-7]{3})")
MANIFEST_ESCAPE = re.compile(r"\\([snb])")
EVIDENCE_PATH = re.compile(r"/[^\s,]*")

CLONES = {"clone", "clone3", "fork", "vfork"}
# The index of the path argument; a nonzero index has the directory descriptor before it.
OPENS = {"open": 0, "creat": 0, "openat": 1, "openat2": 1}
EXECS = {"execve": 0, "execveat": 1}
PSEUDO = ("/proc", "/sys", "/dev")
SHELLS = {"sh", "bash", "dash"}
MERGED = ("/bin/", "/sbin/", "/lib/", "/lib64/", "/lib32/", "/libx32/")
SIMPLE_ESCAPES = {"n": "\n", "t": "\t", "r": "\r", "v": "\v", "f": "\f", "a": "\a", "b": "\b", "e": "\x1b"}

PASS, FAIL, UNVERIFIED_VERDICT = "pass", "FAIL", "unverified"
TOOLING = "Bazel sandbox tooling (linux-sandbox, process-wrapper)"
LISTING_KEYED = "a listing a host-runtime.json keys"
LISTING_DECLARED = "a listing of declared files"
UNVERIFIED = "unverified: needs --live"
ANCESTOR = "an ancestor whose names host-runtime.json records"
ANCESTOR_IN_OB = "an ancestor in the output base whose resolver names are absent or declared"
IMAGE_DIR = "a directory of the image"
# The names Bun's resolver reads in each directory it walks (MODULE.bazel's dispatch_e2e_host).
RESOLVER_NAMES = ("jsconfig.json", "node_modules", "package.json", "tsconfig.json")
CATEGORIES = (
    "/proc, /sys, /dev",
    "sandbox (requested path)",
    "/tmp (hermetic, requested path)",
    "own-network.sh name file, after its bind",
    "runfiles",
    ANCESTOR,
    ANCESTOR_IN_OB,
    LISTING_DECLARED,
    "host-runtime.json",
    LISTING_KEYED,
    "runner key (runner-files.json)",
    "runner key (dpkg source of a runner tool)",
    "runner key (files.txt)",
    "pyc of a passing .py",
    "image",
    IMAGE_DIR,
    "run-identity file",
    "file or ps started by test-setup.sh",
    TOOLING,
)


def _escape(match):
    code = match.group(1)
    if code[0] == "x":
        return chr(int(code[1:], 16))
    if code[0] in "01234567":
        return chr(int(code, 8))
    return SIMPLE_ESCAPES.get(code, code)


def unescape(text):
    """strace's C escapes, over a line read as latin-1, as the UTF-8 path they spell."""
    if "\\" in text:
        text = ESCAPE.sub(_escape, text)
    if text.isascii():
        return text
    return text.encode("latin-1").decode("utf-8", "surrogateescape")


def split_args(text):
    args, depth, start = [], 0, 0
    for match in TOKEN.finditer(text):
        token = match.group()
        if token == ", ":
            if depth == 0:
                args.append(text[start:match.start()])
                start = match.end()
        elif token in ("[", "{", "("):
            depth += 1
        elif token in ("]", "}", ")"):
            depth -= 1
    args.append(text[start:])
    return args


def string_arg(arg):
    match = STRING.match(arg.strip())
    return unescape(match.group(1)) if match else None


def fd_arg(arg):
    match = FD.match(arg.strip())
    if not match:
        return None, None
    return match.group(1), (unescape(match.group(2)) if match.group(2) is not None else None)


def argv_arg(arg):
    arg = arg.strip()
    if not arg.startswith("[") or not arg.endswith("]"):
        return []
    return [s for s in (string_arg(a) for a in split_args(arg[1:-1])) if s is not None]


def decoration(deco):
    """The path of strace's -y name of a returned descriptor, or None for a pipe, socket and such."""
    if deco is None:
        return None
    path = unescape(deco)
    if path.endswith(" (deleted)"):
        path = path[: -len(" (deleted)")]
    return path if path.startswith("/") else None


def norm(path):
    path = posixpath.normpath(path)
    return "/" + path.lstrip("/") if path.startswith("//") else path


def under(path, top):
    return path is not None and (path == top or path.startswith(top + "/"))


def parents(path):
    """Each proper ancestor of an absolute path, but /."""
    path = posixpath.dirname(path)
    while path not in ("", "/"):
        yield path
        path = posixpath.dirname(path)


def usr_forms(path):
    """The path and its /usr-merge spelling: dpkg records a file under the spelling its package shipped."""
    if path.startswith("/usr/") and path[4:].startswith(MERGED):
        return (path, path[4:])
    if path.startswith(MERGED):
        return (path, "/usr" + path)
    return (path,)


def pyc_source(path):
    directory, name = posixpath.split(path)
    if posixpath.basename(directory) == "__pycache__":
        return posixpath.join(posixpath.dirname(directory), name.split(".", 1)[0] + ".py")
    return path[:-1]


def clone_child(ret, tail):
    if ret == "?" or ret.startswith("-"):
        return None
    match = NSPID.search(tail)
    return int(match.group(1)) if match else int(ret)


def die(message):
    print(f"ckey-trace: {message}", file=sys.stderr)
    sys.exit(2)


class Job:
    """The places the check lists, from the job's and the target's files."""

    def __init__(self, job_dir, target, files_txt, checkout, live, host_runtime_dir=None):
        self.job_dir, self.target, self.live = job_dir, target, live
        self.host_runtime_dir = host_runtime_dir or os.path.join(job_dir, "host-runtime")
        info = {}
        for line in open(os.path.join(job_dir, "info.txt")):
            key, sep, value = line.rstrip("\n").partition("=")
            if sep:
                info[key] = value
        for key in ("output_base", "install_base", "identity_file"):
            if not info.get(key):
                die(f"info.txt names no {key}")
        self.output_base = info["output_base"]
        self.install_base = info["install_base"]
        self.identity = info["identity_file"]
        self.workspace = info.get("GITHUB_WORKSPACE")
        self.execution_root = info.get("execution_root")
        self.tooling = {self.install_base + "/linux-sandbox", self.install_base + "/process-wrapper"}
        self.bun_deps = re.compile(re.escape(self.output_base + "/external/") + r"(?:[^/]*\+)?bun_deps(?:/|$)")
        self.output_base_dirs = {self.output_base + suffix for suffix in ("", "/sandbox", "/sandbox/linux-sandbox",
                                                                          "/external", "/execroot")}
        if self.execution_root:
            self.output_base_dirs.add(self.execution_root)
        self.read_manifest(os.path.join(job_dir, target, "runfiles-MANIFEST"))
        self.read_mounts(os.path.join(job_dir, "mountinfo.txt"))
        self.read_name_service(os.path.join(job_dir, "name-service.txt"))
        self.listing_roots, self.listing_json = (self.read_chromium(checkout) if checkout else ([], None))
        self.directories = set()
        self.undeclared_under = {}
        self.undeclared_names = {}
        self.bun_dirs = set()
        self.listed = {}
        if files_txt:
            self.key_files = self.read_files_txt(files_txt)
            self.runner_files = self.executables = None
        else:
            self.key_files = None
            runner = json.load(open(os.path.join(job_dir, "runner-files.json")))
            self.runner_files = set(runner["files"])
            self.executables = set(runner["executables"])
            self.runner_identity = (runner.get("identity"), runner.get("equal"))
        self.owners = {}
        self.sources = {}
        self.key_sources = set()
        self.conffiles = set()

    def read_manifest(self, path):
        self.runfiles = set()
        self.held = []
        self.held_sections = {}
        self.host_runtime = set()
        self.ancestors = set()
        self.ancestors_json = []
        self.tree_roots = {}
        with open(path, encoding="utf-8", errors="surrogateescape") as manifest:
            for line in manifest:
                line = line.rstrip("\n")
                escaped = line.startswith(" ")
                left, _, right = (line[1:] if escaped else line).partition(" ")
                if escaped:
                    left, right = (MANIFEST_ESCAPE.sub(lambda m: {"s": " ", "n": "\n", "b": "\\"}[m.group(1)], s) for s in (left, right))
                if right:
                    self.runfiles.add(right)
                repo, _, rest = left.partition("/")
                if rest == "host-runtime.json" and repo not in self.held:
                    held = os.path.join(self.host_runtime_dir, repo + ".json")
                    if not os.path.exists(held):
                        die(f"the target holds {left}, but {held} is missing")
                    self.held.append(repo)
                    runtime = json.load(open(held))
                    self.held_sections[repo] = {k for k, v in runtime.items() if isinstance(v, dict)}
                    self.keyed(runtime)
                    recorded = {norm(e["dir"]) for e in runtime.get("ancestors", []) if isinstance(e, dict)
                                and isinstance(e.get("dir"), str) and isinstance(e.get("names"), dict)}
                    if recorded:
                        self.ancestors |= recorded
                        self.ancestors_json.append(repo)
                    # A root the host lacked (null) keys no listing: a directory found under it
                    # now is one the json never saw.
                    trees = runtime.get("trees")
                    for root, files in (trees.items() if isinstance(trees, dict) else ()):
                        self.tree_roots[norm(root)] = repo if isinstance(files, dict) else None
        self.runfile_parents = {d for p in self.runfiles for d in parents(p)}
        self.key_parents = {d for p in self.host_runtime for d in parents(p)}

    def keyed(self, value):
        if isinstance(value, dict):
            for key, item in value.items():
                if key.startswith("/") and isinstance(item, str) and HEX64.fullmatch(item):
                    self.host_runtime.add(key)
                else:
                    self.keyed(item)
        elif isinstance(value, list):
            for item in value:
                self.keyed(item)

    def read_mounts(self, path):
        self.container = False
        self.binds = []
        for line in open(path, encoding="utf-8", errors="surrogateescape"):
            fields = line.split()
            if "-" not in fields:
                continue
            dash = fields.index("-")
            root, point = (MOUNTINFO_ESCAPE.sub(lambda m: chr(int(m.group(1), 8)), f) for f in fields[3:5])
            source = fields[dash + 2] if len(fields) > dash + 2 else ""
            if point == "/__w":
                self.container = True
            # A mount of a host directory or file: part of a host file system, or of a host tmpfs.
            if point != "/" and (root != "/" or source.startswith("/dev/")):
                self.binds.append(point)
        self.binds.sort(key=len, reverse=True)

    def bind_of(self, path):
        for point in self.binds:
            if under(path, point):
                return point
        return None

    def read_name_service(self, path):
        self.names = {"/etc/hosts": "/etc/hosts", "/etc/resolv.conf": "/etc/resolv.conf"}
        for line in open(path):
            if line.startswith("resolv.conf resolves to "):
                self.names[line[len("resolv.conf resolves to "):].strip()] = "/etc/resolv.conf"

    @staticmethod
    def read_files_txt(path):
        """The files of platform-identity.sh --manifest's files.txt: `<sha256>  <path>` and
        `link:<target>  <path>` lines. Its search-dir and library-dir lines name directories, which
        the runner key does not hold."""
        files = set()
        for line in open(path, encoding="utf-8", errors="surrogateescape"):
            line = line.rstrip("\n")
            # sha256sum marks a name holding a backslash or a newline with a leading backslash.
            escaped = line.startswith("\\")
            if escaped:
                line = line[1:]
            head, sep, name = line.partition("  ")
            if not sep or not (HEX64.fullmatch(head) or head.startswith("link:")):
                continue
            if escaped:
                name = re.sub(r"\\(.)", lambda m: "\n" if m.group(1) == "n" else m.group(1), name)
            files.add(name)
        return files

    def in_runfiles(self, path):
        while path not in ("", "/"):
            if path in self.runfiles:
                return True
            path = posixpath.dirname(path)
        return False

    def read_chromium(self, checkout):
        """The directory roots whose whole trees a held host-runtime.json keys, and the repositories
        it is held through. bazel/chromium.bzl's _files runs `find -L` over each root of a section's
        list and watch_trees each directory root, so the listing of every directory under one is in
        the json's digests; a root the json keys as a file is no directory."""
        text = open(os.path.join(checkout, "bazel", "chromium.bzl")).read()
        if '"find", "-L"' not in text or "rctx.watch_tree(" not in text:
            die(f"{checkout}/bazel/chromium.bzl lists no root with find -L and watch_tree; it keys no whole tree")
        lists = dict(re.findall(r'"(\w+)": _hashes\(rctx, _files\(rctx, (_[A-Z]+)\b', text))
        roots, held = [], []
        for repo, sections in self.held_sections.items():
            for section in sorted(sections & lists.keys()):
                match = re.search(rf"^{lists[section]} = \[(.*?)\]", text, re.M | re.S)
                if not match:
                    die(f"{checkout}/bazel/chromium.bzl: no list {lists[section]}")
                roots += [r for r in re.findall(r'"([^"]*)"', match.group(1)) if r not in self.host_runtime]
                if repo not in held:
                    held.append(repo)
        return roots, held

    def repository_of(self, path):
        """The root of the repository a path is in: an external repository, the workspace, or the
        execution root, which holds the generated files."""
        external = self.output_base + "/external/"
        if path.startswith(external):
            return external + path[len(external):].split("/", 1)[0]
        for root in (self.workspace, self.execution_root):
            if root and under(path, root):
                return root
        return None

    def undeclared_listed(self, directory):
        """None when every file `find -L` lists under the directory on this machine is a declared
        runfile, by its path or its real path; else why not."""
        if directory not in self.listed:
            found = subprocess.run(["find", "-L", directory, "-type", "f", "-print0"], capture_output=True)
            if found.returncode != 0:
                said = found.stderr.decode("utf-8", "replace").strip().splitlines()
                self.listed[directory] = f"find -L could not list it ({said[0] if said else f'exit {found.returncode}'})"
            else:
                files = [os.fsdecode(f) for f in found.stdout.split(b"\0") if f]
                undeclared = [f for f in files if not (self.in_runfiles(f) or self.in_runfiles(os.path.realpath(f)))]
                self.listed[directory] = (f"{len(undeclared)} of the {len(files)} files under it are no declared runfile, "
                                          f"e.g. {undeclared[0]}" if undeclared else None)
        return self.listed[directory]

    def declared_listing(self, directory):
        """Directory rule (b), a tree of declared runfiles: its listing is in the key when every
        file under it is a declared runfile. A file the trace opened under it that is none shows it
        is not; only `find -L` on the runner can show that every file is."""
        seen = self.undeclared_under.get(directory)
        if seen:
            return None, f"the trace opened {seen} under it, which is no declared runfile"
        if not self.live:
            return UNVERIFIED, None
        why = self.undeclared_listed(directory)
        return (LISTING_DECLARED, None) if why is None else (None, why)

    def output_base_ancestor(self, directory):
        """Directory rule (d), an ancestor at or under the output base: Bun's resolver reads the
        resolver names in it, and no json records them there, so each one present must be declared:
        its real path a runfile, or for a directory, every file under it."""
        seen = self.undeclared_names.get(directory)
        if seen:
            return None, f"the trace opened {seen} is no declared runfile"
        if not self.live:
            return UNVERIFIED, None
        for name in RESOLVER_NAMES:
            entry = os.path.join(directory, name)
            if not os.path.exists(entry):
                continue
            if os.path.isdir(entry):
                why = self.undeclared_listed(entry)
                if why:
                    return None, f"{entry} is in it: {why}"
            elif not self.in_runfiles(os.path.realpath(entry)):
                return None, f"{entry} is in it and is no declared runfile"
        return ANCESTOR_IN_OB, None

    def load_dpkg(self, wanted):
        """dpkg's owners of the wanted paths (as `dpkg -S` names them), each package's source
        package and version, the conffiles, and the sources of the runner tools' packages."""
        for executable in self.executables:
            wanted.update(usr_forms(executable))
        owners = defaultdict(set)
        with tarfile.open(os.path.join(self.job_dir, "dpkg-db.tar.gz"), "r:gz") as db:
            for member in db:
                if not (member.name.startswith("info/") and member.name.endswith(".list")):
                    continue
                package = member.name[len("info/"):-len(".list")]
                for raw in db.extractfile(member):
                    path = raw.rstrip(b"\n").decode("utf-8", "surrogateescape")
                    if path in wanted:
                        owners[path].add(package)
        self.owners = owners
        for line in open(os.path.join(self.job_dir, "dpkg-query.tsv"), encoding="utf-8", errors="surrogateescape"):
            fields = line.rstrip("\n").split("\t")
            if len(fields) == 6:
                self.sources[fields[0]] = (fields[4], fields[5])
        for line in open(os.path.join(self.job_dir, "dpkg-conffiles.txt"), encoding="utf-8", errors="surrogateescape"):
            if line.startswith(" /"):
                words = line[1:].rstrip("\n").split(" ")
                if words[-1] in ("obsolete", "newconffile", "remove-on-upgrade"):
                    words.pop()
                self.conffiles.add(" ".join(words[:-1]))
        self.unowned_executables = []
        for executable in self.executables:
            packages = {p for form in usr_forms(executable) for p in owners.get(form, ())}
            if not packages:
                self.unowned_executables.append(executable)
            self.key_sources.update(self.sources[p] for p in packages if p in self.sources)

    def runner_key(self, path):
        forms = usr_forms(path)
        if self.key_files is not None:
            return "runner key (files.txt)" if any(f in self.key_files for f in forms) else None
        if path in self.runner_files:
            return "runner key (runner-files.json)"
        if any(f in self.conffiles for f in forms):
            return None
        for form in forms:
            for package in self.owners.get(form, ()):
                if self.sources.get(package) in self.key_sources:
                    return "runner key (dpkg source of a runner tool)"
        return None

    def is_directory(self, path):
        """A path some open in the trace made with O_DIRECTORY, or a proper ancestor of a path a
        held json keys."""
        return path in self.directories or path in self.key_parents

    def place_directory(self, path, requested):
        """The closed list of directory rules: (a) under a root a held json keys whole, (b) a tree
        of declared runfiles, (c) an ancestor above the output base a held json records, (d) an
        ancestor at or under the output base that Bun's resolver walks, and in the container, a
        directory of the image, whose digest the key holds. A directory above the output base that
        Bun's resolver walks passes only by (c). No other place holds a directory."""
        above = path == "/" or self.output_base.startswith(path + "/")
        if above and path in self.ancestors:
            return ANCESTOR, None
        if above and path in self.bun_dirs:
            return None, "directory above the output base that Bun's resolver walks and no held host-runtime.json's ancestors records"
        if not above:
            if path in self.output_base_dirs or path in self.bun_dirs or (
                    path.startswith(self.output_base + "/external/") and self.repository_of(path) == path):
                return self.output_base_ancestor(path)
            if (path in self.runfile_parents or self.in_runfiles(path)) and self.repository_of(path):
                return self.declared_listing(path)
            roots = self.listing_roots + [root for root, repo in self.tree_roots.items() if repo]
            if any(under(p, root) for root in roots for p in (path, requested)):
                return LISTING_KEYED, None
        if self.container and not self.bind_of(path):
            return IMAGE_DIR, None
        if above:
            return None, "directory above the output base that no held host-runtime.json's ancestors records"
        if self.bun_deps.match(path):
            return None, "@bun_deps directory that no directory rule passes"
        if self.container:
            return None, f"directory under bind mount {self.bind_of(path)} that no directory rule passes"
        return None, "directory that no directory rule passes"

    def place(self, path, requested=None):
        """The listed place that holds a real path, or (None, why none does)."""
        if self.is_directory(path):
            return self.place_directory(path, requested)
        if self.in_runfiles(path):
            return "runfiles", None
        if self.bun_deps.match(path):
            return None, "@bun_deps file outside the target's runfiles"
        if self.container:
            bind = self.bind_of(path)
            if bind:
                return None, f"under bind mount {bind}, outside the sandbox and the runfiles"
        # A host-runtime.json keys a name with the sha256 of the bytes it resolves to (its
        # /usr/share/zoneinfo/UTC has /etc/localtime's digest), so a keyed requested path holds the file.
        if path in self.host_runtime or requested in self.host_runtime:
            return "host-runtime.json", None
        key = self.runner_key(path)
        if key:
            return key, None
        if path.endswith(".pyc") and self.place(pyc_source(path))[0]:
            return "pyc of a passing .py", None
        if self.container:
            return "image", None
        return None, "in no listed place"


class Proc:
    __slots__ = ("pid", "spawn", "ancestry", "prog", "script", "names", "ran", "cwd", "ns", "ns_since", "setup_tool")


class Spawn:
    def __init__(self, kind, pid, line, sandbox, timeout, hermetic_tmp, command):
        self.kind, self.pid, self.line, self.sandbox = kind, pid, line, sandbox
        self.timeout, self.hermetic_tmp, self.command = timeout, hermetic_tmp, command
        self.opens = []
        self.processes = 1


class Open:
    __slots__ = ("line", "pid", "comm", "ancestry", "syscall", "req", "res", "directory", "setup_tool", "tooling", "ns",
                 "real", "verdict", "why")

    def __init__(self, line, pid, comm, ancestry, syscall, req, res, directory, setup_tool, tooling, ns):
        self.line, self.pid, self.comm, self.ancestry, self.syscall = line, pid, comm, ancestry, syscall
        self.req, self.res, self.directory = req, res, directory
        self.setup_tool, self.tooling, self.ns = setup_tool, tooling, ns
        self.real = res

    def chain(self):
        return " < ".join(f"{comm}[{pid}]" for pid, comm in ((self.pid, self.comm),) + self.ancestry)


class Trace:
    """The process trees of the test spawn and the test.xml spawn, and what their processes opened."""

    def __init__(self, job):
        self.job = job
        self.spawns = []
        self.procs = {}
        self.born = set()
        self.orphans = defaultdict(list)
        self.pending = {}
        self.binds = defaultdict(lambda: defaultdict(list))
        self.namespaces = []

    def read(self, stream):
        for lineno, line in enumerate(stream, 1):
            match = LEADER.match(line)
            if not match:
                continue
            pid, comm, rest = int(match.group(1)), match.group(2) or "", match.group(3)
            if rest.endswith("<unfinished ...>"):
                self.pending[pid] = (lineno, rest[: -len("<unfinished ...>")])
                continue
            start, text = lineno, rest
            resumed = RESUMED.match(rest)
            if resumed:
                head = self.pending.pop(pid, None)
                if head is None:
                    text = resumed.group(1) + "(" + resumed.group(2)
                else:
                    start, text = head[0], head[1] + resumed.group(2)
            elif rest.startswith("+++"):
                self.pending.pop(pid, None)
            self.event(pid, comm, start, lineno, text)

    def event(self, pid, comm, start, end, text):
        proc = self.procs.get(pid)
        if proc is not None:
            self.spawn_event(proc, comm, start, end, text)
            return
        if text.startswith("execve(") and "linux-sandbox" in text and self.root(pid, comm, start, text):
            return
        # A child's first lines can come before its parent's clone returns: kept until it does.
        if self.spawns and pid not in self.born:
            self.orphans[pid].append((comm, start, end, text))
            return
        if text.startswith("+++"):
            self.born.discard(pid)
        elif text.startswith(("clone", "fork", "vfork")):
            match = CALL.match(text)
            if match and match.group(1) in CLONES:
                child = clone_child(match.group(3), match.group(5))
                if child is not None:
                    self.born.add(child)
                    self.orphans.pop(child, None)

    def root(self, pid, comm, line, text):
        match = CALL.match(text)
        if not match or match.group(3) != "0":
            return False
        args = split_args(match.group(2))
        path = string_arg(args[0])
        if path != self.job.install_base + "/linux-sandbox" or len(args) < 2:
            return False
        argv = argv_arg(args[1])
        if "--" not in argv:
            return False
        options, command = argv[1:argv.index("--")], argv[argv.index("--") + 1:]
        kind = {"test-setup.sh": "test", "generate-xml.sh": "test.xml"}.get(posixpath.basename(command[0]) if command else "")
        if kind is None:
            return False
        sandbox = timeout = None
        for flag, value in zip(options, options[1:]):
            if flag == "-w" and SANDBOX_DIR.match(value + "/") and sandbox is None:
                sandbox = SANDBOX_DIR.match(value + "/").group(1)
            elif flag == "-T":
                timeout = value
        if sandbox is None:
            print(f"ckey-trace: line {line}: a {kind} spawn names no sandbox directory; not judged", file=sys.stderr)
            return False
        hermetic_tmp = any(
            options[i] == "-M" and under(options[i + 1], sandbox) and options[i + 2:i + 4] == ["-m", "/tmp"]
            for i in range(len(options) - 3)
        )
        spawn = Spawn(kind, pid, line, sandbox, timeout, hermetic_tmp, command)
        self.spawns.append(spawn)
        self.orphans.pop(pid, None)
        proc = Proc()
        proc.pid, proc.spawn, proc.ancestry = pid, spawn, ()
        proc.prog, proc.script, proc.names, proc.ran = path, None, {"linux-sandbox"}, {"linux-sandbox"}
        proc.cwd, proc.ns, proc.ns_since, proc.setup_tool = None, None, 0, False
        self.procs[pid] = proc
        self.record(proc, comm, line, "execve", path, None, False)
        return True

    def absolute(self, proc, path, base):
        if path.startswith("/"):
            return norm(path)
        base = base or proc.cwd
        return norm(base + "/" + path) if base else path

    def record(self, proc, comm, line, syscall, req, res, directory):
        in_ns = proc.ns if proc.ns is not None and line > proc.ns_since else None
        proc.spawn.opens.append(Open(line, proc.pid, comm, proc.ancestry, syscall, req, res, directory,
                                     proc.setup_tool, proc.prog in self.job.tooling, in_ns))

    def spawn_event(self, proc, comm, start, end, text):
        if text.startswith("+++"):
            del self.procs[proc.pid]
            self.born.discard(proc.pid)
            return
        match = CALL.match(text)
        if not match:
            return
        name, args_text, ret, deco, tail = match.groups()
        failed = ret == "?" or ret.startswith("-")
        if name in OPENS:
            args = split_args(args_text)
            index, base = OPENS[name], None
            if index:
                fd, base = fd_arg(args[0])
                if fd == "AT_FDCWD" and base:
                    proc.cwd = base
            path = string_arg(args[index]) if len(args) > index else None
            if not failed and path is not None:
                directory = len(args) > index + 1 and "O_DIRECTORY" in args[index + 1]
                self.record(proc, comm, start, name, self.absolute(proc, path, base), decoration(deco), directory)
        elif name in EXECS:
            if ret != "0":
                return
            args = split_args(args_text)
            index, base = EXECS[name], None
            if index:
                base = fd_arg(args[0])[1]
            path = string_arg(args[index]) if len(args) > index else None
            if path is None:
                return
            argv = argv_arg(args[index + 1]) if len(args) > index + 1 else []
            req = self.absolute(proc, path, base)
            # A script run as `bash script` (as `#!/usr/bin/env bash` makes env run it) is the script's process.
            running = proc.script or proc.prog
            proc.prog, proc.script = req, None
            if argv and posixpath.basename(argv[0]) in SHELLS and len(argv) > 1 and not argv[1].startswith("-"):
                proc.script = self.absolute(proc, argv[1], None)
            proc.names = {posixpath.basename(req)} | ({posixpath.basename(proc.script)} if proc.script else set())
            proc.ran |= proc.names
            proc.setup_tool = (posixpath.basename(req) in ("file", "ps") and posixpath.basename(running) == "test-setup.sh"
                               and under(running, proc.spawn.sandbox))
            self.record(proc, comm, start, name, req, None, False)
        elif name in CLONES:
            if not failed:
                self.attach(proc, comm, start, clone_child(ret, tail))
        elif failed:
            return
        elif name == "chdir":
            path = string_arg(args_text)
            if path is not None and (path.startswith("/") or proc.cwd):
                proc.cwd = self.absolute(proc, path, None)
        elif name == "fchdir":
            base = fd_arg(args_text)[1]
            if base:
                proc.cwd = base
        elif name == "mount":
            args = split_args(args_text)
            if len(args) >= 4 and "MS_BIND" in args[3] and "MS_REMOUNT" not in args[3]:
                target = string_arg(args[1])
                if target is not None and proc.ns is not None and start > proc.ns_since:
                    label = self.job.names.get(self.absolute(proc, target, None))
                    if label:
                        self.binds[proc.ns][label].append(end)
        elif name == "unshare":
            if "CLONE_NEWNS" in args_text and "unshare" in proc.names and "own-network.sh" in proc.ran:
                proc.ns, proc.ns_since = (proc.pid, end), end
                self.namespaces.append((proc.spawn, proc.pid, end))
        elif name == "setns":
            args = split_args(args_text)
            if "CLONE_NEWNS" in args_text or (len(args) > 1 and args[1].strip() == "0" and "mnt:" in args[0]):
                proc.ns = None

    def attach(self, parent, comm, line, pid):
        child = Proc()
        child.pid, child.spawn = pid, parent.spawn
        child.ancestry = ((parent.pid, comm),) + parent.ancestry
        child.prog, child.script, child.names, child.ran = parent.prog, parent.script, parent.names, set(parent.names)
        child.cwd, child.setup_tool = parent.cwd, False
        if parent.ns is not None and line > parent.ns_since:
            child.ns, child.ns_since = parent.ns, line
        else:
            child.ns, child.ns_since = None, 0
        self.procs[pid] = child
        self.born.add(pid)
        parent.spawn.processes += 1
        for event in self.orphans.pop(pid, ()):
            self.event(pid, *event)


class Judge:
    def __init__(self, job, trace):
        self.job, self.trace = job, trace
        self.realpaths = {}

    def early(self, ev, spawn):
        """Steps 1, 2 and 4: the pseudo file systems, the sandbox, /tmp and the name files."""
        q, r = ev.req, ev.res
        for top in PSEUDO:
            if under(q, top) or under(r, top):
                return PASS, "/proc, /sys, /dev"
        if under(q, spawn.sandbox):
            return PASS, "sandbox (requested path)"
        if spawn.hermetic_tmp and under(q, "/tmp"):
            return PASS, "/tmp (hermetic, requested path)"
        label = self.job.names.get(q) or self.job.names.get(r)
        if label:
            if ev.ns is None:
                return FAIL, f"{label} opened outside own-network.sh's mount namespace"
            if any(end < ev.line for end in self.trace.binds[ev.ns][label]):
                return PASS, "own-network.sh name file, after its bind"
            return FAIL, f"{label} opened before own-network.sh's bind over it"
        return None

    def late(self, ev):
        """Step 3 on the resolved path, then step 5."""
        if self.job.identity in (ev.req, ev.real):
            return PASS, "run-identity file"
        category, why = self.job.place(ev.real, ev.req)
        if category and category != UNVERIFIED:
            return PASS, category
        if not self.job.is_directory(ev.real):
            if ev.setup_tool:
                return PASS, "file or ps started by test-setup.sh"
            if ev.tooling:
                return PASS, TOOLING
        if category == UNVERIFIED:
            return UNVERIFIED_VERDICT, UNVERIFIED
        return FAIL, why

    def run(self):
        rest = []
        for spawn in self.trace.spawns:
            for ev in spawn.opens:
                verdict = self.early(ev, spawn)
                if verdict:
                    ev.verdict, ev.why = verdict
                else:
                    rest.append(ev)
        execs = {ev.req for ev in rest if ev.res is None and ev.req.startswith("/")}
        if execs:
            with open(os.path.join(self.job.job_dir, "realpaths.tsv"), encoding="utf-8", errors="surrogateescape") as tsv:
                for line in tsv:
                    path, _, real = line.rstrip("\n").partition("\t")
                    if path in execs:
                        self.realpaths[path] = real
        self.unresolved = set()
        for ev in rest:
            if ev.res is None:
                ev.real = self.realpaths.get(ev.req)
                if ev.real is None:
                    self.unresolved.add(ev.req)
                    ev.real = ev.req
        job = self.job
        job.directories = {ev.res for spawn in self.trace.spawns for ev in spawn.opens if ev.directory and ev.res}
        # Bun's resolver walk: each directory a `bun` process opened as a directory.
        job.bun_dirs = {ev.res for spawn in self.trace.spawns for ev in spawn.opens
                        if ev.directory and ev.res and ev.comm == "bun"}
        # The undeclared files the trace shows: under a directory of declared runfiles, they fail
        # rule (b); as a resolver name in a directory, or under its node_modules, they fail rule (d).
        for spawn in self.trace.spawns:
            for ev in spawn.opens:
                real = ev.real
                if not real or not real.startswith("/") or job.is_directory(real) or job.in_runfiles(real):
                    continue
                for path in {ev.req, real}:
                    if posixpath.basename(path) in RESOLVER_NAMES:
                        job.undeclared_names.setdefault(
                            posixpath.dirname(path), f"its {posixpath.basename(path)}, whose real path {real}")
                at = real.find("/node_modules/")
                while at != -1:
                    job.undeclared_names.setdefault(real[:at], f"{real} under its node_modules, which")
                    at = real.find("/node_modules/", at + 1)
                if job.repository_of(real):
                    for directory in parents(real):
                        if directory in job.runfile_parents:
                            job.undeclared_under.setdefault(directory, real)
        if self.job.key_files is None:
            wanted = set()
            for ev in rest:
                wanted.update(usr_forms(ev.real))
                if ev.real.endswith(".pyc"):
                    wanted.update(usr_forms(pyc_source(ev.real)))
            self.job.load_dpkg(wanted)
        for ev in rest:
            ev.verdict, ev.why = self.late(ev)


def group_prefix(path, spawn, output_base):
    """The prefix a failure is grouped under: one external repository, one top directory of the
    output base, one node_modules tree, or the first three components of a host path."""
    if path == "/" or spawn.sandbox.startswith(path + "/"):
        return f"the ancestors of {spawn.sandbox}"
    parts = path.split("/")
    if under(path, output_base) and path != output_base:
        rest = path[len(output_base) + 1:].split("/")
        return output_base + "/" + "/".join(rest[:2] if rest[0] == "external" else rest[:1])
    if "node_modules" in parts:
        return "/".join(parts[: parts.index("node_modules") + 1])
    return "/".join(parts[:4])


def next_component(path, prefix):
    if not path.startswith(prefix + "/"):
        return path
    return prefix + "/" + path[len(prefix) + 1:].split("/", 1)[0]


def report_spawn(spawn, job, trace, examples, out):
    counts = Counter(ev.why for ev in spawn.opens if ev.verdict == PASS)
    failures = [ev for ev in spawn.opens if ev.verdict == FAIL]
    command = " ".join(spawn.command[:2])
    print(f"{spawn.kind} spawn: {spawn.sandbox}/ (pid {spawn.pid}, line {spawn.line}, -T {spawn.timeout or '-'}, "
          f"{'hermetic /tmp' if spawn.hermetic_tmp else 'no hermetic /tmp'}), command {command}", file=out)
    print(f"  {spawn.processes} processes, {len(spawn.opens)} successful opens and execs", file=out)
    for spawn_, pid, line in trace.namespaces:
        if spawn_ is spawn:
            binds = trace.binds[(pid, line)]
            said = ", ".join(f"{label} at line {', '.join(map(str, ends))}" for label, ends in sorted(binds.items())) or "none"
            print(f"  own-network.sh's unshare: pid {pid}, line {line}; binds over the name files: {said}", file=out)
    print("  passing:", file=out)
    for category in CATEGORIES:
        if counts[category]:
            print(f"    {counts[category]:7d}  {category}", file=out)
    if counts[TOOLING]:
        print(f"    note: the check's words do not name Bazel's sandbox tooling; its {counts[TOOLING]} opens pass here"
              " only because the brief says so, and no other listed place holds them", file=out)
    unverified = Counter(ev.real for ev in spawn.opens if ev.verdict == UNVERIFIED_VERDICT)
    if unverified:
        print(f"  unverified (needs --live): {sum(unverified.values())} opens of {len(unverified)} directories that "
              f"only a listing on the runner can judge ({LISTING_DECLARED}, or {ANCESTOR_IN_OB}); these neither pass "
              "nor fail, and the exit code ignores them", file=out)
        for directory, count in unverified.most_common(12):
            print(f"    {count:7d}  {directory}", file=out)
        if len(unverified) > 12:
            print(f"    … {len(unverified) - 12} more directories, each in --opens-tsv", file=out)
    if not failures:
        print("  failing: none", file=out)
        return 0, sum(unverified.values())
    groups = defaultdict(list)
    for ev in failures:
        # A reason naming the undeclared file it found is grouped without that file.
        why = EVIDENCE_PATH.sub("…", ev.why) if "no declared runfile" in ev.why else ev.why
        groups[(why, group_prefix(ev.real or ev.req, spawn, job.output_base))].append(ev)
    print(f"  failing: {len(failures)} opens in {len(groups)} groups", file=out)
    for (why, prefix), evs in sorted(groups.items(), key=lambda item: (-len(item[1]), item[0])):
        paths = {}
        for ev in evs:
            paths.setdefault(ev.real, ev)
        comms = Counter(ev.comm for ev in evs).most_common(4)
        directories = sum(ev.directory for ev in evs)
        print(f"    FAIL {len(evs)} opens of {len(paths)} paths under {prefix}: {why}", file=out)
        print(f"      by {', '.join(f'{c} {n}' for c, n in comms)}"
              f"{f'; {directories} of the opens are O_DIRECTORY' if directories else ''}", file=out)
        below = Counter(next_component(ev.real or ev.req, prefix) for ev in evs)
        if len(below) > 1:
            print(f"      most under: {', '.join(f'{p} {n}' for p, n in below.most_common(4))}", file=out)
        for ev in sorted(paths.values(), key=lambda ev: (ev.directory, ev.line))[:examples]:
            print(f"      line {ev.line} {ev.syscall} {ev.real}", file=out)
            if ev.req != ev.real:
                print(f"        requested {ev.req}", file=out)
            print(f"        by {ev.chain()}", file=out)
            if ev.why != why:
                print(f"        because {ev.why}", file=out)
    return len(failures), sum(unverified.values())


def open_trace(path):
    if path.endswith(".zst"):
        unzip = subprocess.Popen(["zstd", "-dc", "--", path], stdout=subprocess.PIPE)
        return unzip, io.TextIOWrapper(unzip.stdout, encoding="latin-1", newline="\n")
    return None, open(path, encoding="latin-1", newline="\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("job_dir", metavar="JOB_DIR")
    parser.add_argument("target", metavar="TARGET")
    parser.add_argument("--trace", help="the trace, if not JOB_DIR/TARGET/trace.txt or trace.txt.zst")
    parser.add_argument("--files-txt", metavar="FILE",
                        help="judge the runner key as after #10275: a file is in it when it is a line of FILE, the "
                             "files.txt that platform-identity.sh --manifest writes (instead of runner-files.json and dpkg)")
    parser.add_argument("--opens-tsv", metavar="FILE", help="write every judged open, passing or failing, to FILE")
    parser.add_argument("--examples", type=int, default=3, metavar="N", help="example paths per failure group (3)")
    parser.add_argument("--checkout", metavar="DIR",
                        help="the repository root whose bazel/chromium.bzl names the roots a held host-runtime.json "
                             "keys whole trees of; without it no directory passes as such a listing")
    parser.add_argument("--live", action="store_true",
                        help="run on the runner that made the trace: list each directory of a repository the test "
                             "opened with find -L, and pass it when every file under it is a declared runfile")
    parser.add_argument("--host-runtime", metavar="DIR",
                        help="read the held host-runtime.json files from DIR/<repository>.json instead of "
                             "JOB_DIR/host-runtime")
    args = parser.parse_args()

    trace_path = args.trace
    if trace_path is None:
        for name in ("trace.txt", "trace.txt.zst"):
            if os.path.exists(os.path.join(args.job_dir, args.target, name)):
                trace_path = os.path.join(args.job_dir, args.target, name)
                break
        else:
            die(f"no trace.txt or trace.txt.zst in {os.path.join(args.job_dir, args.target)}")
    try:
        job = Job(args.job_dir, args.target, args.files_txt, args.checkout, args.live, args.host_runtime)
        trace = Trace(job)
        unzip, stream = open_trace(trace_path)
        with stream:
            trace.read(stream)
        if unzip is not None and unzip.wait() != 0:
            die(f"zstd -dc {trace_path} exited {unzip.returncode}")
        tests = [s for s in trace.spawns if s.kind == "test"]
        if not tests:
            die(f"{trace_path}: no linux-sandbox spawn of test-setup.sh under {job.install_base}")
        judge = Judge(job, trace)
        judge.run()
    except (OSError, ValueError, KeyError, tarfile.TarError) as error:
        die(f"cannot read the data: {error}")

    out = sys.stdout
    status_file = os.path.join(args.job_dir, args.target, "status")
    status = open(status_file).read().strip() if os.path.exists(status_file) else "unknown"
    print(f"target {args.target} in {args.job_dir} ({'container' if job.container else 'host runner'}); "
          f"trace {trace_path}; bazel test exited {status}", file=out)
    print(f"  host-runtime.json the target holds: {', '.join(job.held) or 'none'} ({len(job.host_runtime)} keyed paths"
          f"{', from ' + args.host_runtime if args.host_runtime else ''})", file=out)
    if job.ancestors_json:
        print(f"  {ANCESTOR}: {' '.join(sorted(job.ancestors))} (held through {', '.join(job.ancestors_json)})", file=out)
    else:
        print(f"  {ANCESTOR}: none, no held host-runtime.json has an ancestors list", file=out)
    if job.key_files is not None:
        print(f"  runner key: after #10275, the {len(job.key_files)} paths of {args.files_txt}", file=out)
    else:
        print(f"  runner key: before #10275, runner-files.json ({len(job.runner_files)} paths, identity "
              f"{job.runner_identity[0]}, equal to LEGION_RUNNER_TOOLS: {job.runner_identity[1]}) and the files of "
              f"{len(job.key_sources)} source packages of its {len(job.executables)} programs and libraries "
              f"({len(job.unowned_executables)} of them no package's), conffiles left out", file=out)
    if not args.checkout:
        print(f"  {LISTING_KEYED} (bazel/chromium.bzl): off, no --checkout", file=out)
    elif job.listing_json:
        print(f"  {LISTING_KEYED} (bazel/chromium.bzl): directories under {' '.join(job.listing_roots)} "
              f"(held through {', '.join(job.listing_json)})", file=out)
    else:
        print(f"  {LISTING_KEYED} (bazel/chromium.bzl): off, the target holds no host-runtime.json that "
              "bazel/chromium.bzl writes", file=out)
    if job.tree_roots:
        print(f"  {LISTING_KEYED} (a json's trees): " + ", ".join(
            f"{root} (held through {repo})" if repo else f"{root} (absent on the host, keys no listing)"
            for root, repo in sorted(job.tree_roots.items())), file=out)
    print(f"  {LISTING_DECLARED} and {ANCESTOR_IN_OB}: "
          f"{'listed on this machine (--live)' if args.live else 'not listed, no --live: such opens are unverified'}",
          file=out)
    print("  a directory passes only by those two, by a listing a host-runtime.json keys, as an ancestor whose names "
          f"host-runtime.json records{', or as a directory of the image outside the bind mounts' if job.container else ''}"
          "; one above the output base that Bun's resolver walks only as such an ancestor", file=out)
    walked_above = sorted(d for d in job.bun_dirs if d == "/" or job.output_base.startswith(d + "/"))
    walked_in = sum(1 for d in job.bun_dirs if under(d, job.output_base))
    print(f"  Bun's resolver walk (directories a bun process opened): {' '.join(walked_above) or 'none'} above the "
          f"output base; {walked_in} at or under it", file=out)
    if job.container:
        print(f"  bind mounts (mountinfo.txt): {' '.join(sorted(job.binds))}", file=out)
    if judge.unresolved:
        print(f"  {len(judge.unresolved)} executed programs have no line in realpaths.tsv; judged by their requested path", file=out)
    failing = unverified = 0
    for spawn in tests:
        spawn_failing, spawn_unverified = report_spawn(spawn, job, trace, args.examples, out)
        failing += spawn_failing
        unverified += spawn_unverified
    for spawn in trace.spawns:
        if spawn.kind != "test":
            print("information only, never failing the run:", file=out)
            report_spawn(spawn, job, trace, args.examples, out)
    if args.opens_tsv:
        try:
            with open(args.opens_tsv, "w", encoding="utf-8", errors="surrogateescape") as tsv:
                tsv.write("spawn\tline\tverdict\tcategory or reason\tsyscall\tO_DIRECTORY\tpid\tchain\trequested\tresolved\n")
                for spawn in trace.spawns:
                    for ev in spawn.opens:
                        tsv.write(f"{spawn.kind}\t{ev.line}\t{ev.verdict}\t{ev.why}\t{ev.syscall}\t{int(ev.directory)}\t"
                                  f"{ev.pid}\t{ev.chain()}\t{ev.req}\t{ev.real}\n")
        except OSError as error:
            die(f"cannot write {args.opens_tsv}: {error}")
    if failing:
        print(f"result: FAIL, {failing} failing opens in the test spawn"
              f"{f' ({unverified} more unverified)' if unverified else ''}", file=out)
    elif unverified:
        print(f"result: pass, but {unverified} opens are unverified (needs --live) and the exit code ignores them", file=out)
    else:
        print("result: pass", file=out)
    return 1 if failing else 0


if __name__ == "__main__":
    sys.exit(main())
