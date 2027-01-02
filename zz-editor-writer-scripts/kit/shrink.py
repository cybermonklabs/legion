"""shrink.py <side> <rows.jsonl> <out.jsonl> <seeds> <rounds>: the shortest texts that keep each fault."""
import json, os, subprocess, sys, collections
import judge
side, rows, out, seeds, rounds = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4]), int(sys.argv[5])
W = os.environ["TMPDIR"] + "/planner/work"
def sig(r):
    j = judge.judge(r)
    if j is None: return None
    s = tuple(sorted(k for k, v in j.items() if v != "same"))
    return s or None
known = {}
def probe(texts):
    todo = [t for t in dict.fromkeys(texts) if t not in known]
    if not todo: return
    if len(todo) > 1500:
        for i in range(0, len(todo), 1500): probe(todo[i:i+1500])
        return
    a, b = f"{W}/shrink-{side}.in", f"{W}/shrink-{side}.out"
    with open(a, "w") as f:
        for n, t in enumerate(todo): f.write(json.dumps({"id": str(n), "md": t}) + "\n")
    subprocess.run(["bash", W + "/run.sh", a, b], env={**os.environ, "SIDE": side}, check=True)
    for r in judge.load(b).values(): known[r["md"]] = sig(r)
groups = collections.defaultdict(list)
for r in judge.load(rows).values():
    s = sig(r)
    if s: groups[s].append(r["md"])
picked = []
for s, texts in groups.items():
    texts.sort(key=len)
    n = max(6, seeds * len(texts) // sum(map(len, groups.values())))
    step = max(1, len(texts) // n)
    picked += [(s, t) for t in texts[:len(texts) * 2 // 3 + 1][::step][:n]]
print(len(groups), "signatures", len(picked), "seeds", file=sys.stderr)
state = [[s, t] for s, t in picked]
def variants(t, size):
    lines = t.split("\n")
    if size is None:
        for i in range(len(lines)): yield "\n".join(lines[:i] + lines[i+1:])
        for i in range(len(lines)): 
            yield "\n".join(lines[:i]); yield "\n".join(lines[i:])
    else:
        for i in range(0, len(t), size): yield t[:i] + t[i+size:]
plan = [None, None, 16, 8, None, 4, 2, 1, 1, 1, 1, 1][:rounds]
for n, size in enumerate(plan):
    batch = []
    for s, t in state: batch += list(variants(t, size))
    probe(batch)
    for x in state:
        good = [v for v in variants(x[1], size) if v and known.get(v) == x[0]]
        if good: x[1] = min(good, key=len)
    print("round", n, size, "texts", len(set(batch)), "mean", sum(len(t) for _, t in state) / len(state), file=sys.stderr, flush=True)
    uniq = {}
    for s, t in state: uniq[t] = s
    state = [[s, t] for t, s in uniq.items()]
    json.dump(sorted(state, key=lambda x: (len(x[1]), x[1])), open(out, "w"), indent=0)
