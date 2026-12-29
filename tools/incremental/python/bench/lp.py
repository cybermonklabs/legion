"""Makes the project of 32 stages and runs `pivot repro` in it, for one tree of Pivot at a time.

Shared by bench.py and by hand: `lp.py make KIND DIR`, `lp.py repro KIND DIR [options]`.
"""
import hashlib, json, os, pathlib, shutil, subprocess, sys, time

D = pathlib.Path(__file__).resolve().parent.parent
CUT = pathlib.Path("/work/tmp/pivot-cut")
VENV = CUT / "pivot/.venv/bin"
FIXTURE = CUT / "pivot/incremental/fixture"
KINDS = {
    "today": CUT / "base",  # Pivot at 4ebd654, its own code
    "trial": CUT / "frozen/j",  # the trial at b580e03, the engine a program
    "program": D / "pivot",  # the same in the tree that has both forms, so that each finds the other's records
    "library": D / "pivot",  # the engine a module of Pivot's own process
}
ENGINE = D / "bin/incremental-engine"


def env(kind, home, more=None):
    src = KINDS[kind] / "packages"
    e = {k: os.environ[k] for k in ("LANG", "TMPDIR") if k in os.environ}
    e |= {
        "HOME": str(home), "PATH": f"{VENV}:/usr/local/bin:/usr/bin:/bin",
        "PYTHONPATH": f"{src}/pivot/src:{src}/pivot-tui/src",
        "PIVOT_INCREMENTAL_ENGINE": str(ENGINE),
        "GIT_CONFIG_GLOBAL": str(D / "tools/gitconfig"),
    }
    if kind == "library":
        e |= {"LP_FORM": "library", "LP_LIB": str(D / "bin/incremental_python.so")}
    return e | (more or {})


def sh(e, cwd, *argv, ok=True):
    began = time.monotonic()
    done = subprocess.run([str(a) for a in argv], cwd=cwd, env=e, capture_output=True, text=True)
    took = time.monotonic() - began
    if ok and done.returncode:
        raise SystemExit(f"{argv} in {cwd}: {done.returncode}\n{done.stdout[-3000:]}\n{done.stderr[-3000:]}")
    return done, took


def outputs(root):
    return {
        str(p.relative_to(root)): hashlib.sha256(p.read_bytes()).hexdigest()
        for p in sorted((root / "data/demo").rglob("*")) if p.is_file()
    }


def make(kind, base, more=None, remote="cut"):
    """The project, before its first run. Gives its directory and its environment."""
    home = base / "home"
    home.mkdir(parents=True)
    e = env(kind, home, more)
    root = base / "a" / "project"
    shutil.copytree(FIXTURE, root)
    (root / ".gitignore").write_text("/data/demo/\n__pycache__/\n")
    sh(e, root, "git", "init", "-q", ".")
    pivot = VENV / "pivot"
    sh(e, root, pivot, "init")
    for key, value in (("cache.dir", base / "cache"), ("remotes.origin", f"s3://{remote}/{kind}"), ("default_remote", "origin")):
        sh(e, root, pivot, "config", "set", key, value)
    sh(e, root, "git", "add", "-A")
    sh(e, root, "git", "commit", "-qm", "project")
    return root, e


def repro(e, root, *more, command=None):
    """One run: what became of each stage, the seconds, and the whole output."""
    done, took = sh(e, root, *(command or [VENV / "pivot"]), "repro", "--jsonl", *more)
    how = {}
    for line in done.stdout.splitlines():
        event = json.loads(line)
        if event.get("type") == "stage_complete":
            how[event["stage"]] = (event["status"], event.get("reason", ""))
    return how, took, done


if __name__ == "__main__":
    what, kind, base = sys.argv[1], sys.argv[2], pathlib.Path(sys.argv[3]).resolve()
    if what == "make":
        print(make(kind, base)[0])
    else:
        how, took, done = repro(env(kind, base / "home"), base / "a/project", *sys.argv[4:])
        ran = [name for name, (status, _) in how.items() if status == "ran"]
        print(f"{took:.2f} s, {len(ran)} of {len(how)} ran")
        for name in ran[:3]:
            print("  ", name, how[name][1][:200])
        print(done.stderr[-1500:])
