"""Cases of the reader with the engine's program itself: two checkouts with one store."""

import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile

BIN = pathlib.Path("/work/tmp/lean-close/reader-scratch2/target/debug")
ENGINE, MARKED = BIN / "incremental-engine", BIN / "marked-plugin"

PLUGIN = r'''
import json, os, subprocess, sys
def say(x): print(json.dumps(x), flush=True)
say({"plugin": {"speaks": 3, "name": "sh", "version": "1"}})
for line in sys.stdin:
    r = json.loads(line)
    if "answer" in r:
        out = []
        for q in r["answer"]["questions"]:
            out.append({"value": [{"unit": "u"}]} if "units" in q else {"value": {}} if "asks" in q else "yes")
        say({"answers": out})
    elif "run" in r:
        subprocess.run(sys.argv[1], shell=True, check=True)
        say({"ran": {"unit": "u", "ended": "done", "outputs": {"o": {"path": "out"}}, "asked": [{"file": "in.c"}], "complete": True, "observed_by": "plug-in"}})
        say({"done": r["run"]["id"]})
'''


def run(root, store, *rest, cwd=None, env=None):
    done = subprocess.run([str(ENGINE), "run", "--store", str(store), "--root", str(root), *rest], cwd=cwd, env=env, capture_output=True, text=True, check=False)
    return (done.stdout + done.stderr).strip()


def show(store, unit):
    done = subprocess.run([str(ENGINE), "show", "--store", str(store), unit], capture_output=True, text=True, check=False)
    return [json.loads(line) for line in done.stdout.splitlines()]


def fresh_dir():
    return pathlib.Path(tempfile.mkdtemp(prefix="reader-", dir="/work/tmp/lean-close/reader-scratch2"))


def logical_directory(command):
    """The project is reached through a link, and a tool writes where it is as the shell says it ($PWD)."""
    top = fresh_dir()
    for name in "ab":
        (top / "real" / name).mkdir(parents=True)
        (top / "real" / name / "in.c").write_text("int f(void) { return 1; }\n")
    (top / "link").symlink_to("real")
    (top / "plugin.py").write_text(PLUGIN)
    said = []
    for name in "ab":
        at = top / "link" / name
        env = os.environ | {"PWD": str(at)}
        said.append(run(".", top / "store", "--", sys.executable, str(top / "plugin.py"), command, cwd=at, env=env))
    kept = (top / "real/b/out").read_bytes()
    wrong = str(top / "link/a").encode() in kept
    print(f"PWD through a link, {command!r}:\n  a: {said[0]}\n  b: {said[1]}\n  b/out holds the path of a: {wrong}")
    shutil.rmtree(top)
    return wrong


def watched_whole_path():
    """A watched unit reads a file of the project by its whole path."""
    top = fresh_dir()
    for name in "ab":
        (top / name).mkdir()
        (top / name / "in.txt").write_text("one\n")
        (top / name / "read.sh").write_text(f"cat {top}/a/in.txt\n")
    unit = "u=shell:. ./read.sh"
    said = [run(top / name, top / "store", "--watch", "--", str(MARKED), unit) for name in "ab"]
    asked = [q for q, _ in show(top / "store", "u")[0]["asked"] if "in.txt" in json.dumps(q) or "place" in q]
    (top / "a/in.txt").write_text("two\n")
    said.append(run(top / "b", top / "store", "--watch", "--", str(MARKED), unit))
    kept = [r["outputs"] for r in show(top / "store", "u")][0]
    new = run(top / "b", top / "store2", "--watch", "--", str(MARKED), unit)
    now = show(top / "store2", "u")[0]["outputs"]
    print(f"watched, whole path:\n  a: {said[0]}\n  b: {said[1]}\n  asked: {asked}\n  after an edit of a/in.txt, b: {said[2]}\n  kept {kept}\n  a new run in b ({new}) gives {now}")
    shutil.rmtree(top)
    return kept != now


def watched_walk_up():
    """A watched unit looks for a file in each directory above it, as tools look for their settings."""
    top = fresh_dir()
    for name in ("x", "y"):
        (top / name / "project").mkdir(parents=True)
        (top / name / "project/in.txt").write_text("one\n")
    (top / "y/settings").write_text("of y\n")
    find = 'd=$(/bin/pwd); while [ -n "$d" ]; do if [ -e "$d/settings" ]; then cat "$d/settings"; exit; fi; d=${d%/*}; done; echo none'
    unit = f"u=shell:{find}"
    said = [run(top / name / "project", top / "store", "--watch", "--", str(MARKED), unit) for name in ("x", "y")]
    asked = [q for q, _ in show(top / "store", "u")[0]["asked"] if "settings" in json.dumps(q) or "place" in q]
    kept = show(top / "store", "u")[0]["outputs"]
    new = run(top / "y/project", top / "store2", "--watch", "--", str(MARKED), unit)
    now = show(top / "store2", "u")[0]["outputs"]
    print(f"watched, looks above:\n  x: {said[0]}\n  y: {said[1]}\n  asked: {asked}\n  kept {kept}\n  a new run in y ({new}) gives {now}")
    shutil.rmtree(top)
    return kept != now


def main():
    results = {
        "logical directory, by a shell": logical_directory('echo "$PWD" > out'),
        "logical directory, by gcc -g": logical_directory("gcc -g -c in.c -o out") if shutil.which("gcc") else None,
        "watched, whole path": watched_whole_path(),
        "watched, looks above": watched_walk_up(),
    }
    print("wrong keeps:", results)


main()
