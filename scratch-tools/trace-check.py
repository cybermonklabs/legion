#!/usr/bin/env python3
"""Scratch (INFRA-8856 traced run, Verification v12 c-key): read one test's
`strace -f -e trace=%file,%process,unshare` log and name every file the run opened, or executed,
outside the places the check allows, with the process that opened it:

- the target's sandbox: Bazel's output base (its sandbox, execroot and external repositories, which
  hold the target's declared files and declared tools' runfiles), the sandbox's private /tmp, and
  relative paths, which name files under the process's working directory in the sandbox;
- /proc, /sys and /dev;
- a file a host-runtime.json the target holds keys (each --host-runtime), and a directory of a tree
  one of them keys and watches (each --tree);
- the runner key on main (--runner, the runner value printed as JSON): a file runtime-inputs' runner
  mode hashes, a program it keys by name and bytes, or a file dpkg names a package for whose source
  package and version equal those of the package of a binary or library the runner key holds, and
  that is no conffile of it; a python3 .pyc passes when its source .py passes;
- for --mode container, a file of the image: a path outside the job's bind mounts (/__w, /__t,
  /__e, /github/home);
- /etc/hosts and /etc/resolv.conf, only when the opening process descends from a process whose
  unshare made a mount namespace, after both binds over them in it;
- the run-identity file (--identity), the one listed exception.

A path is compared by its real path on the machine the run was on. Only calls that succeeded count:
an open that failed read nothing. It prints a summary by place, then every file outside them, and
exits 1 when there is one.
"""

import argparse
import collections
import functools
import json
import os
import re
import shutil
import subprocess
import sys

OPENS = {"open", "openat", "openat2", "creat", "execve", "execveat"}
FORKS = {"clone", "clone3", "fork", "vfork"}
CALL = re.compile(r"^(?P<pid>\d+)\s+(?P<name>\w+)\((?P<args>.*)\)\s+=\s+(?P<ret>-?\d+|\?)")
UNFINISHED = re.compile(r"^(?P<pid>\d+)\s+(?P<name>\w+)\((?P<args>.*) <unfinished \.\.\.>$")
RESUMED = re.compile(r"^(?P<pid>\d+)\s+<\.\.\. (?P<name>\w+) resumed>(?P<rest>.*)\)\s+=\s+(?P<ret>-?\d+|\?)")
QUOTED = re.compile(r'"((?:[^"\\]|\\.)*)"')
BIND_MOUNTS = ("/__w", "/__t", "/__e", "/github/home")
NAME_FILES = ("/etc/hosts", "/etc/resolv.conf")
NAME_FILE_REALS = {name: os.path.realpath(name) for name in NAME_FILES}


def unescape(text):
    return bytes(text, "utf-8").decode("unicode_escape").encode("latin-1").decode("utf-8", "replace")


def calls(log):
    """Each (index, pid, call, args, ret) of the log, an unfinished call joined to its resume."""
    pending = {}
    for index, raw in enumerate(open(log, encoding="utf-8", errors="replace")):
        line = raw.rstrip("\n")
        m = UNFINISHED.match(line)
        if m:
            pending[m["pid"]] = (m["name"], m["args"])
            continue
        m = RESUMED.match(line)
        if m:
            name, args = pending.pop(m["pid"], (m["name"], ""))
            yield index, m["pid"], name, args + m["rest"], m["ret"]
            continue
        m = CALL.match(line)
        if m:
            yield index, m["pid"], m["name"], m["args"], m["ret"]


class Processes:
    """The process tree, each process's program, and each mount namespace's binds over the name
    files, read from the log in its order."""

    def __init__(self):
        self.parent = {}
        self.program = {}
        self.namespace_root = {}  # pid -> the pid whose unshare made its mount namespace
        self.bound = collections.defaultdict(set)  # namespace root pid -> name files bound

    def see(self, pid, name, args, ret):
        ok = ret not in ("?",) and not ret.startswith("-")
        if name in FORKS and ok:
            self.parent[ret] = pid
            self.program.setdefault(ret, self.program.get(pid, "?"))
            if pid in self.namespace_root:
                self.namespace_root[ret] = self.namespace_root[pid]
        elif name == "unshare" and ok and "CLONE_NEWNS" in args:
            # A new mount namespace is a copy of its maker's, binds included.
            inherited = set(self.bound[self.namespace_root[pid]]) if pid in self.namespace_root else set()
            self.namespace_root[pid] = pid
            self.bound[pid] = inherited
        elif name.startswith("execve") and (ok or ret == "?"):
            q = QUOTED.search(args)
            if q:
                self.program[pid] = os.path.basename(unescape(q.group(1)))
        elif name in ("mount", "move_mount") and ok and pid in self.namespace_root:
            # mount(2) names the source then the target; util-linux's libmount may bind with the
            # new API instead, open_tree(2) then move_mount(2), whose target is its quoted path.
            # mount(8) canonicalizes its target first, so a bind over /etc/resolv.conf names the
            # file the link resolves to (/run/systemd/resolve/stub-resolv.conf on a runner).
            paths = [unescape(q) for q in QUOTED.findall(args)]
            if name == "move_mount" or "MS_BIND" in args:
                for name_file, real in NAME_FILE_REALS.items():
                    if name_file in paths or real in paths:
                        self.bound[self.namespace_root[pid]].add(name_file)

    def inside(self, pid):
        """Whether pid is in a mount namespace whose binds over both name files had happened."""
        root = self.namespace_root.get(pid)
        return root is not None and self.bound[root] >= set(NAME_FILES)


def strings(value):
    if isinstance(value, dict):
        for k, v in value.items():
            yield k
            yield from strings(v)
    elif isinstance(value, list):
        for v in value:
            yield from strings(v)
    elif isinstance(value, str):
        yield value


def keyed(paths):
    out = set()
    for p in paths:
        if p.startswith("/"):
            out.add(p)
            out.add(os.path.realpath(p))
    return out


def programs(value, name=None, out=None):
    """{sha256: names} of each program a runner value keys by name ({"bytes": sha256, ...})."""
    out = {} if out is None else out
    if isinstance(value, dict):
        if name and isinstance(value.get("bytes"), str):
            out.setdefault(value["bytes"], set()).add(name)
        for key, child in value.items():
            programs(child, key, out)
    return out


@functools.lru_cache(maxsize=None)
def sha256(path):
    import hashlib

    digest = hashlib.sha256()
    try:
        with open(path, "rb") as handle:
            for block in iter(lambda: handle.read(1 << 20), b""):
                digest.update(block)
    except OSError:
        return None
    return digest.hexdigest()


class Dpkg:
    """dpkg's answers: the package that owns a path, its source package and version, and its
    conffiles."""

    def __init__(self):
        self.available = shutil.which("dpkg") is not None

    @functools.lru_cache(maxsize=None)
    def owners(self, path):
        """The packages dpkg names for a path: one for a file, each that ships a directory."""
        if not self.available:
            return ()
        candidates = [path, os.path.realpath(path)]
        for p in list(candidates):
            if p.startswith("/usr/lib/") or p.startswith("/usr/bin/") or p.startswith("/usr/sbin/"):
                candidates.append(p[len("/usr"):])
        for p in candidates:
            result = subprocess.run(["dpkg", "-S", p], capture_output=True, text=True)
            for line in result.stdout.splitlines():
                packages, _, owned = line.partition(": ")
                if owned.strip() == p and "diversion" not in packages:
                    return tuple(package.strip() for package in packages.split(","))
        return ()

    def owner(self, path):
        owners = self.owners(path)
        return owners[0] if len(owners) == 1 else None

    @functools.lru_cache(maxsize=None)
    def source(self, package):
        result = subprocess.run(
            ["dpkg-query", "-W", "-f", "${source:Package} ${source:Version}", package],
            capture_output=True,
            text=True,
        )
        return result.stdout.strip() or None

    @functools.lru_cache(maxsize=None)
    def conffiles(self, package):
        result = subprocess.run(["dpkg-query", "-W", "-f", "${Conffiles}", package], capture_output=True, text=True)
        return {line.split()[0] for line in result.stdout.splitlines() if line.strip()}


def main():
    a = argparse.ArgumentParser()
    a.add_argument("--log", required=True)
    a.add_argument("--mode", choices=["host", "container"], required=True)
    a.add_argument("--output-base", required=True)
    a.add_argument("--host-runtime", action="append", default=[])
    a.add_argument("--tree", action="append", default=[])
    a.add_argument("--runner")
    a.add_argument("--identity")
    args = a.parse_args()

    runtime = set()
    for f in args.host_runtime:
        runtime |= keyed(strings(json.load(open(f))))
    runner_value = json.load(open(args.runner)) if args.runner else {}
    runner = keyed(strings(runner_value))
    named = programs(runner_value)
    identity = {os.path.realpath(args.identity)} if args.identity else set()
    base = os.path.realpath(args.output_base)
    trees = {os.path.realpath(t) for t in args.tree}
    keyed_dirs = set()
    for p in runtime:
        d = os.path.dirname(p)
        while d not in ("", "/") and d not in keyed_dirs:
            keyed_dirs.add(d)
            d = os.path.dirname(d)

    dpkg = Dpkg()
    held_sources = set()
    if args.mode == "host" and dpkg.available:
        held = {p for p in runner if os.path.isfile(p)}
        for digest, names in named.items():
            for name in names:
                found = shutil.which(name)
                if found and sha256(os.path.realpath(found)) == digest:
                    held.add(os.path.realpath(found))
        for p in held:
            package = dpkg.owner(p)
            if package:
                held_sources.add(dpkg.source(package))

    def runner_key(real, path):
        if real in runner or path in runner:
            return "LEGION_RUNNER_TOOLS (a file runtime-inputs hashes)"
        if os.path.isfile(real) and any(
            os.path.realpath(shutil.which(name) or "/nonexistent") == real for name in named.get(sha256(real), ())
        ):
            return "LEGION_RUNNER_TOOLS (a program it keys by name, these bytes)"
        source = real
        if "/__pycache__/" in real and real.endswith(".pyc"):
            directory, file = real.split("/__pycache__/")
            source = os.path.join(directory, file.split(".")[0] + ".py")
        if os.path.isdir(real):
            if any(dpkg.source(package) in held_sources for package in dpkg.owners(real)):
                return "the runner key (dpkg: a directory a held program's source package ships)"
            return None
        package = dpkg.owner(source) if dpkg.available else None
        if package and dpkg.source(package) in held_sources:
            conffiles = dpkg.conffiles(package)
            if source not in conffiles and path not in conffiles:
                return "the runner key (dpkg: the source package and version of a held program)" + (
                    ", a .pyc of a passing .py" if source != real else ""
                )
        return None

    tree = Processes()
    places = collections.Counter()
    outside = collections.defaultdict(set)
    for _index, pid, call, call_args, ret in calls(args.log):
        tree.see(pid, call, call_args, ret)
        if call not in OPENS:
            continue
        if ret == "?" and call.startswith("execve"):
            ret = "0"
        if ret == "?" or int(ret) < 0:
            continue
        q = QUOTED.search(call_args)
        if not q:
            continue
        path = unescape(q.group(1))
        directory = "O_DIRECTORY" in call_args
        who = f"{tree.program.get(pid, '?')}[{pid}]"
        if not path.startswith("/"):
            places["relative (the process's directory in the sandbox)"] += 1
            continue
        real = os.path.realpath(path)
        if path in NAME_FILES or real in {os.path.realpath(n) for n in NAME_FILES}:
            if tree.inside(pid):
                places["a name file inside own-network.sh's mount namespace, after its binds"] += 1
            else:
                outside[f"{path} (outside own-network.sh's mount namespace)"].add(f"{call} by {who}")
            continue
        if directory and (base + "/").startswith(real.rstrip("/") + "/"):
            places["an ancestor directory of the output base (O_DIRECTORY)"] += 1
        elif real.startswith(base + "/") or path.startswith(args.output_base + "/"):
            places["output base (sandbox, execroot, external)"] += 1
        elif real.startswith("/tmp/") or path.startswith("/tmp/"):
            places["/tmp (the sandbox's own)"] += 1
        elif real.split("/")[1:2] in (["proc"], ["sys"], ["dev"]):
            places["/proc, /sys, /dev"] += 1
        elif real in identity:
            places["run-identity file"] += 1
        elif real in runtime or path in runtime:
            places["a host-runtime.json the target holds"] += 1
        elif os.path.isdir(real) and (real in keyed_dirs or any(real == t or real.startswith(t + "/") for t in trees)):
            places["a directory of a tree a host-runtime.json keys and watches"] += 1
        elif args.mode == "container" and not any(
            real == m or real.startswith(m + "/") or path == m or path.startswith(m + "/") for m in BIND_MOUNTS
        ):
            places["the image (outside the bind mounts)"] += 1
        elif args.mode == "host" and (place := runner_key(real, path)):
            places[place] += 1
        else:
            outside[real].add(f"{call} {path} by {who}")
    for place, count in sorted(places.items()):
        print(f"{count:8d}  {place}")
    print(f"{len(outside):8d}  files outside every allowed place")
    for real in sorted(outside):
        digest = sha256(real) if os.path.isfile(real) else "directory or none"
        print(f"OUTSIDE {real} sha256={digest}  ({'; '.join(sorted(outside[real]))})")
    return 1 if outside else 0


if __name__ == "__main__":
    sys.exit(main())
