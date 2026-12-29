#!/usr/bin/env python3
"""timing.py: plain `bun test` against incremental-engine with a plug-in, one after the other on one machine
. Three cases, each side in turn, the order swapped on every run:

  from-nothing    a fresh copy of the project; the engine with an empty store
  nothing-changed the same copy again; the engine with the store of its last run
  one-changed     one test file gets one more comment line before each run; the same edit on both sides' copies

Each time is a difference of two clock reads (time.time_ns, the clock that `date -u` reads) around the command.
"""

import argparse
import json
import os
import shlex
import shutil
import signal
import statistics
import subprocess
import sys
import time

# Python's own SIGINT handler is installed without SA_RESTART; the engine's recorder reads that of a process beside the
# units as a `signal:` gap (2026-12-29). With SA_RESTART this script is no such process.
signal.siginterrupt(signal.SIGINT, False)


def iso(ns):
    return time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(ns / 1e9)) + ".%03dZ" % ((ns // 1_000_000) % 1000)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--engine", required=True)
    ap.add_argument("--plugin", required=True)
    ap.add_argument("--engine-opts", default="")
    ap.add_argument("--give", action="append", default=[])
    ap.add_argument("--maker", required=True)
    ap.add_argument("--tests", type=int, default=100)
    ap.add_argument("--runs", type=int, default=7)
    ap.add_argument("--changed", default="tests/t000.test.ts")
    ap.add_argument("--out", required=True)
    ap.add_argument("--label", default="")
    ap.add_argument("--cases", default="from-nothing,nothing-changed,one-changed")
    ap.add_argument("--bare-env", action="store_true", help="the engine gets PATH alone, as `env -i PATH=...`")
    ap.add_argument("--per-file-jobs", type=int, default=0,
                    help="also time `bun test --no-orphans ./FILE`, one process per test file, this many at a time, no engine")
    ap.add_argument("--beside-at", type=int, default=-1,
                    help="before this run of nothing-changed, make one file in the directory that holds the project")
    args = ap.parse_args()
    out = os.path.abspath(args.out)
    os.makedirs(out)
    home = os.path.join(out, "home")
    tmp = os.path.join(out, "tmp")
    os.makedirs(home)
    os.makedirs(tmp)
    env = {"PATH": os.environ["PATH"]} if args.bare_env else {"PATH": os.environ["PATH"], "HOME": home, "TMPDIR": tmp, "LANG": "C.UTF-8"}
    bun_env = {"PATH": os.environ["PATH"]}
    for v in args.give:
        if v in env:
            bun_env[v] = env[v]
    give = []
    for v in args.give:
        give += ["--give", v]
    pristine = os.path.join(out, "pristine")
    subprocess.run([sys.executable, "-I", args.maker, pristine, str(args.tests)], check=True, stdout=subprocess.DEVNULL)
    log = open(os.path.join(out, "timing.jsonl"), "a")

    def timed(side, case, run, cmd, cwd, e):
        t0 = time.time_ns()
        p = subprocess.run(cmd, cwd=cwd, env=e, capture_output=True, text=True, timeout=1800)
        t1 = time.time_ns()
        rec = {"side": side, "case": case, "run": run, "ms": round((t1 - t0) / 1e6, 1), "start": iso(t0),
               "end": iso(t1), "exit": p.returncode}
        if side == "engine":
            verdicts = {}
            for line in p.stdout.splitlines():
                w = line.split(" ", 1)[0]
                if w in ("ran", "kept", "restored", "failed"):
                    verdicts[w] = verdicts.get(w, 0) + 1
                elif line.startswith("cannot run"):
                    verdicts["cannot run"] = verdicts.get("cannot run", 0) + 1
            rec["verdicts"] = verdicts
            for line in p.stderr.splitlines():
                if line.startswith('{"profile"'):
                    rec["profile"] = json.loads(line)["profile"]
        else:
            last = [l for l in p.stderr.splitlines() if l.startswith("Ran ")]
            rec["bun"] = last[-1] if last else p.stderr[-200:]
        if p.returncode not in (0,) and not (side == "engine" and p.returncode == 1):
            rec["stderr"] = p.stderr[-800:]
        log.write(json.dumps(rec) + "\n")
        log.flush()
        print(json.dumps({k: v for k, v in rec.items() if k != "profile"}), flush=True)
        return rec

    def copy(name):
        dst = os.path.join(out, name)
        if os.path.exists(dst):
            shutil.rmtree(dst)
        shutil.copytree(pristine, dst, symlinks=True)
        return dst

    def engine_cmd(root, store):
        return [args.engine, "run", "--store", store, "--root", root, *shlex.split(args.engine_opts), *give, "--",
                *shlex.split(args.plugin)]

    eng_env = dict(env)
    eng_env["INCREMENTAL_PROFILE"] = "1"
    results = []
    cases = args.cases.split(",")
    print(f"timing {iso(time.time_ns())} label={args.label!r} engine options: {args.engine_opts or '(none)'} "
          f"--give {' '.join(args.give) or '(none)'}; plug-in: {args.plugin}; {args.tests} test files; "
          f"{args.runs} runs of each case; uid {os.getuid()}; cpus {os.cpu_count()}", flush=True)
    def per_file_cmd():
        # the plug-in's own command for one unit (bun-test-plugin.ts line 139), without its marks and without the engine
        return ["sh", "-c", f"printf '%s\\n' tests/*.test.ts | xargs -P {args.per_file_jobs} -I{{}} bun test --no-orphans ./{{}}"]

    def turns(r, sides):
        k = r % len(sides)
        for side in sides[k:] + sides[:k]:
            side()

    if "from-nothing" in cases:
        for r in range(args.runs):
            def bun_side():
                b = copy("fn-bun")
                results.append(timed("bun", "from-nothing", r, ["bun", "test"], b, bun_env))

            def engine_side():
                e = copy("fn-engine")
                store = os.path.join(out, "fn-store")
                if os.path.exists(store):
                    shutil.rmtree(store)
                results.append(timed("engine", "from-nothing", r, engine_cmd(e, store), out, eng_env))

            def per_file_side():
                p = copy("fn-per-file")
                results.append(timed("per-file", "from-nothing", r, per_file_cmd(), p, bun_env))

            turns(r, [bun_side, engine_side] + ([per_file_side] if args.per_file_jobs else []))
    if "nothing-changed" in cases or "one-changed" in cases:
        b = copy("warm-bun")
        e = copy("warm-engine")
        pf = copy("warm-per-file")
        store = os.path.join(out, "warm-store")
        if os.path.exists(store):
            shutil.rmtree(store)
        first = subprocess.run(engine_cmd(e, store), cwd=out, env=eng_env, capture_output=True, text=True)
        second = subprocess.run(engine_cmd(e, store), cwd=out, env=eng_env, capture_output=True, text=True)
        kept = sum(1 for l in second.stdout.splitlines() if l.startswith(("kept", "restored")))
        not_kept = [l[:300] for l in second.stdout.splitlines() if l.split(" ", 1)[0] in ("ran", "failed")]
        print(f"warm-up: first run exit {first.returncode}, second run exit {second.returncode}, {kept} kept", flush=True)
        for l in not_kept:
            print(f"warm-up, second run, not kept: {l}", flush=True)
        if "nothing-changed" in cases:
            for r in range(args.runs):
                if r == args.beside_at:
                    open(os.path.join(out, "beside.txt"), "w").close()
                sides = [lambda: results.append(timed("bun", "nothing-changed", r, ["bun", "test"], b, bun_env)),
                         lambda: results.append(timed("engine", "nothing-changed", r, engine_cmd(e, store), out, eng_env))]
                if args.per_file_jobs:
                    sides.append(lambda: results.append(timed("per-file", "nothing-changed", r, per_file_cmd(), pf, bun_env)))
                turns(r, sides)
        if "one-changed" in cases:
            for r in range(args.runs):
                for root in (b, e, pf):
                    with open(os.path.join(root, args.changed), "a") as f:
                        f.write(f"// timing run {r}\n")
                sides = [lambda: results.append(timed("bun", "one-changed", r, ["bun", "test"], b, bun_env)),
                         lambda: results.append(timed("engine", "one-changed", r, engine_cmd(e, store), out, eng_env))]
                if args.per_file_jobs:
                    sides.append(lambda: results.append(timed("per-file", "one-changed", r, per_file_cmd(), pf, bun_env)))
                turns(r, sides)
    # Only now: a file made in `out` changes the listing of the directory that holds each project, and every unit of bun
    # rests on that listing.
    if "nothing-changed" in cases or "one-changed" in cases:
        for name, p in (("warmup-first", first), ("warmup-second", second)):
            with open(os.path.join(out, name + ".out"), "w") as f:
                f.write(p.stdout)
            with open(os.path.join(out, name + ".err"), "w") as f:
                f.write(p.stderr)
    table = {}
    for rec in results:
        table.setdefault((rec["case"], rec["side"]), []).append(rec["ms"])
    summary = []
    for (case, side), ms in sorted(table.items()):
        row = {"case": case, "side": side, "n": len(ms), "median_ms": statistics.median(ms), "min_ms": min(ms),
               "max_ms": max(ms), "engine_opts": args.engine_opts if side == "engine" else None, "label": args.label}
        summary.append(row)
        print("TIME " + json.dumps(row), flush=True)
    with open(os.path.join(out, "summary.json"), "w") as f:
        json.dump(summary, f, indent=1)


if __name__ == "__main__":
    main()
