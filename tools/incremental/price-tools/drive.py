"""drive.py WORK TOOLCHAIN LAKESIDE AFTER BEFORE PROJECT ROUNDS: builds PROJECT (lean/test/native) with `leanplug run --jobs 1`,
then for each round edits `sumTo` in Fast.A (so that its `c.o` and the link of the library run again, and nothing else native)
and builds once with each variant: plain (recorder off), before (the recorder without the repair), after (with it). Prints the
medians of the scratch price marks of each native step, and of the whole run."""
import json, os, pathlib, shutil, statistics, subprocess, sys, time

W, TC, LAKESIDE, AFTER, BEFORE, PROJECT = map(lambda p: pathlib.Path(p).resolve(), sys.argv[1:7])
ROUNDS = int(sys.argv[7])
sys.path.insert(0, str(pathlib.Path("lean/test").resolve()))
import run_edits  # noqa: E402

tree, store = W / "tree", W / "store"
shutil.rmtree(W, ignore_errors=True)
W.mkdir(parents=True)
shutil.copytree(PROJECT, tree, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
env = run_edits.settings(
    HOME=str(W), PATH=f"{TC}/bin:/usr/local/bin:/usr/bin:/bin", LEAN_SYSROOT=str(TC), LAKE_ARTIFACT_CACHE="false",
    LAKESIDE=str(LAKESIDE), XDG_CACHE_HOME=str(W / "cache"), LAKE_CACHE_DIR=str(W / "cache/lake"),
)
SUM = tree / "Fast/A.lean"
flip = [7]


def edit():
    """A value of the modulus that no build had before, so that Fast.A's C file is new and nothing is kept."""
    import re
    text = SUM.read_text()
    assert len(re.findall(r"s := s \+ i % \d+", text)) == 1, f"no sumTo line in {SUM}"
    flip[0] += 1
    SUM.write_text(re.sub(r"s := s \+ i % \d+", f"s := s + i % {flip[0]}", text))


def run(binary, plain, label):
    profile = W / f"profile.{label}"
    profile.unlink(missing_ok=True)
    e = env | {"INCREMENTAL_PROFILE": str(profile)} | ({"LAKESIDE_PRICE_PLAIN": "1"} if plain else {})
    load = open("/proc/loadavg").read().split()[0]
    began = time.monotonic()
    done = subprocess.run([str(binary), "run", "--store", str(store), "--root", str(tree), "--jobs", "1"], cwd=tree, env=e,
                          capture_output=True, text=True, timeout=1200)
    took = time.monotonic() - began
    said = done.stdout + done.stderr
    if done.returncode != 0:
        print(said[-3000:])
        sys.exit(f"{label}: leanplug ended with {done.returncode}")
    prices = [json.loads(line[6:]) for line in said.splitlines() if line.startswith("PRICE ")]
    lines = [line for line in profile.read_text().splitlines() if line.startswith("{")] if profile.exists() else []
    whole = json.loads(lines[-1])["profile"] if lines else {}
    ran = [line for line in said.splitlines() if line.startswith("ran ")]
    return {"took": took, "load": float(load), "prices": prices, "whole": whole, "ran": ran}


first = run(AFTER, False, "first")
print(f"from nothing: {first['took']:.1f} s, {len(first['prices'])} native steps ran")
variants = [("plain", AFTER, True), ("before", BEFORE, False), ("after", AFTER, False)]
got = {name: [] for name, _, _ in variants}
for r in range(ROUNDS):
    for name, binary, plain in variants[r % 3:] + variants[:r % 3]:
        edit()
        one = run(binary, plain, name)
        got[name].append(one)
        if r == 0:
            print(f"{name}: units that ran: {[line.split()[1] for line in one['ran']]}; native: {[p['unit'] for p in one['prices']]}")
print("loads:", {name: [round(one["load"], 1) for one in runs] for name, runs in got.items()})

med = lambda values: statistics.median(values) if values else float("nan")
ms = lambda ns: ns / 1e6
units = sorted({p["unit"] for runs in got.values() for one in runs for p in one["prices"]})
table = {}
for name, runs in got.items():
    for unit in units:
        rows = [p for one in runs for p in one["prices"] if p["unit"] == unit]
        keys = sorted({k for row in rows for k in row if k not in ("unit", "plain")})
        table[(name, unit)] = {k: med([row[k] for row in rows]) for k in keys} | {"n": len(rows)}
print("--- the median of each mark, by unit and variant (ns, counts, bytes)")
for (name, unit), row in table.items():
    print(f"{unit} {name}: " + json.dumps(row))
print("--- the price of each native step, ms CPU (median of rounds)")
for unit in units:
    plain = table[("plain", unit)]
    for name in ("before", "after"):
        t = table[(name, unit)]
        if t["n"] == 0 or plain["n"] == 0:
            print(f"{unit} {name}: UNKNOWN, no sample (plain {plain['n']}, {name} {t['n']})")
            continue
        own = t["self_cpu_ns"] - plain["self_cpu_ns"]
        tool = t["children_cpu_ns"] - plain["children_cpu_ns"]
        scans_out = t["scan_cpu_ns"] - t["scan_cpu_in_stops_ns"]
        hash_out = t["hash_cpu_ns"] - t["hash_cpu_in_stops_ns"]
        parts = t["start_cpu_ns"] + t["stop_cpu_ns"] + t["end_cpu_ns"] + t["read_cpu_ns"]
        print(f"{unit} {name}: price {ms(own + tool):.1f} = in leanplug {ms(own):.1f} + in the tool {ms(tool):.1f}; wall "
              f"{ms(t['wall_ns'] - plain['wall_ns']):.1f}")
        print(f"   start {ms(t['start_cpu_ns']):.1f} (wall {ms(t['start_wall_ns']):.1f}; stops during it {t['stops_during_start']})")
        stops = t["stops"] or 1
        print(f"   stops {t['stops']:.0f}: {ms(t['stop_cpu_ns']):.1f} CPU, {t['stop_cpu_ns'] / stops / 1e3:.0f} us CPU and "
              f"{t['stop_wall_ns'] / stops / 1e3:.0f} us wall each; of it hashing {ms(t['hash_cpu_in_stops_ns']):.1f}, scans "
              f"{ms(t['scan_cpu_in_stops_ns']):.1f}")
        print(f"   hashing: {t['hashes']:.0f} files, {t['hash_bytes'] / 1e6:.1f} MB, {ms(t['hash_cpu_ns']):.1f} CPU "
              f"({ms(hash_out):.1f} outside stops)")
        print(f"   /proc scans: {t['scans']:.0f}, {ms(t['scan_cpu_ns']):.1f} CPU ({ms(scans_out):.1f} after the tool ended)")
        print(f"   end, after the tool ended: {ms(t['end_cpu_ns']):.1f} CPU (wall {ms(t['end_wall_ns']):.1f}); of it kill "
              f"{ms(t['kill_cpu_ns']):.1f}, save of the digests {ms(t['save_cpu_ns']):.1f}")
        print(f"   reading what the recorder saw into the record: {ms(t['read_cpu_ns']):.1f} CPU (wall {ms(t['read_wall_ns']):.1f}); "
              f"engine hashing in the step {t['engine_hashes']:.0f} files, {t['engine_hash_bytes'] / 1e6:.1f} MB, "
              f"{ms(t['engine_hash_cpu_ns']):.1f} CPU")
        print(f"   not explained in leanplug: {ms(own - parts):.1f}; samples {t['n']} (plain {plain['n']})")
print("--- whole runs: CPU s (self user+system, children user+system), wall s; median")
whole = {}
for name, runs in got.items():
    pick = lambda one, k: sum(one["whole"].get(k, {}).values()) if isinstance(one["whole"].get(k), dict) else float("nan")
    own, kids = med([pick(one, "cpu_s") for one in runs]), med([pick(one, "children_cpu_s") for one in runs])
    steps = med([sum(p["self_cpu_ns"] for p in one["prices"]) / 1e9 for one in runs])
    whole[name] = (own, kids, steps)
    print(f"{name}: self {own:.3f}, children {kids:.3f}, wall {med([one['took'] for one in runs]):.2f}; self within the native steps {steps:.3f}")
for name in ("before", "after"):
    (o, k, s), (po, pk, ps) = whole[name], whole["plain"]
    print(f"{name} - plain: self {1e3 * (o - po):.0f} ms (of it within the native steps {1e3 * (s - ps):.0f} ms, outside them "
          f"{1e3 * ((o - s) - (po - ps)):.0f} ms), children {1e3 * (k - pk):.0f} ms")
print("profile of one run of each variant:")
for name, runs in got.items():
    print(name, json.dumps(runs[-1]["whole"])[:1500])
