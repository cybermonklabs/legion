"""table.py FILE...: what the trial counted, for each file; and with more than one, what each program has in the first and in the last."""
import collections, sys
NAMES = {0: "read", 2: "open", 4: "stat", 6: "lstat", 13: "rt_sigaction", 16: "ioctl", 21: "access", 41: "socket", 42: "connect", 56: "clone", 57: "fork", 58: "vfork", 59: "execve", 62: "kill", 63: "uname", 72: "fcntl", 73: "flock", 76: "truncate", 79: "getcwd", 80: "chdir", 81: "fchdir", 82: "rename", 83: "mkdir", 84: "rmdir", 86: "link", 87: "unlink", 88: "symlink", 89: "readlink", 90: "chmod", 137: "statfs", 157: "prctl", 186: "gettid", 200: "tkill", 204: "sched_getaffinity", 217: "getdents64", 234: "tgkill", 257: "openat", 258: "mkdirat", 262: "newfstatat", 263: "unlinkat", 264: "renameat", 265: "linkat", 266: "symlinkat", 267: "readlinkat", 268: "fchmodat", 269: "faccessat", 280: "utimensat", 302: "prlimit64", 316: "renameat2", 332: "statx", 435: "clone3", 434: "pidfd_open", 439: "faccessat2"}
def read(path):
    head, hits, notes, again, stops, below, kinds, refused = {}, collections.Counter(), collections.Counter(), collections.Counter(), collections.Counter(), [], collections.Counter(), {}
    for line in open(path, errors="replace"):
        w = line.rstrip("\n").split("\t")
        if w[0] == "inside":
            prog = "test binary" if w[1].endswith(".test") else w[1]
            hits[prog] += int(w[3]); notes[prog] += int(w[4]); again[prog] += int(w[5]); kinds[w[2], "again"] += int(w[3]); kinds[w[2], "note"] += int(w[4])
        elif w[0] == "stopped":
            stops["test binary" if w[1].endswith(".test") else w[1], NAMES.get(int(w[2]), w[2]), w[3]] += int(w[4])
        elif w[0] == "told": stops["test binary" if w[1].endswith(".test") else w[1], "told: " + w[2], "told"] += int(w[3])
        elif w[0] == "noted_below" and len(w) == 3: below.append((int(w[2]), w[1]))
        elif w[0] == "refused": refused[w[1]] = int(w[2])
        elif len(w) == 2: head[w[0]] = w[1]
    return head, hits, notes, again, stops, below, kinds, refused
def summed(paths, to):
    """the tables of many units as one"""
    sums = collections.Counter()
    for path in paths:
        for line in open(path, errors="replace"):
            w = line.rstrip("\n").split("\t")
            if w[0] == "moved": sums["moved", w[1][:200]] += 1; continue
            if w[0] == "compared":
                for i, n in enumerate(w[2:]): sums["compared", w[1], i] += int(n)
                continue
            if w[0] == "inside":
                for i, n in enumerate(w[3:]): sums["inside", w[1], w[2], i] += int(n)
                continue
            try: sums[(*w[:-1],)] += float(w[-1]) * (1 if not w[0].endswith("_each") else 0)
            except ValueError: pass
    with open(to, "w") as out:
        rows = collections.defaultdict(dict)
        for key, n in sums.items():
            if key[0] in ("compared", "inside"): rows[key[:-1]][key[-1]] = int(n)
            elif key[0] == "moved": out.write(f"moved\t{key[1]}\t\n")
            else: out.write("\t".join(key) + f"\t{int(n)}\n")
        for key, by in rows.items(): out.write("\t".join(key) + "\t" + "\t".join(str(by.get(i, 0)) for i in range(3)) + "\n")
def main():
    if sys.argv[1] == "--sum":
        summed(sys.argv[3:], sys.argv[2]); sys.argv[1:] = [sys.argv[2]]
    for path in sys.argv[1:]:
        head, hits, notes, again, stops, below, kinds, refused = read(path)
        total = sum(hits.values()) + sum(notes.values()) + sum(stops.values())
        print(f"== {path.split('/')[-1]}: {head} refused {refused}")
        print(f"   all calls {total}; inside without a note {sum(hits.values())}, inside with a note {sum(notes.values())} (of them own and as before {sum(again.values())}), stopped {sum(stops.values())}")
        progs = collections.Counter()
        for p in set(hits) | set(notes) | {k[0] for k in stops}: progs[p] = hits[p] + notes[p] + sum(n for k, n in stops.items() if k[0] == p)
        print("   program | calls | inside, no note | inside, a note | stopped | sent by the page | told by a stop | at a place of its own | no page")
        for p, n in progs.most_common(16):
            by = [sum(v for k, v in stops.items() if k[0] == p and k[2] == w) for w in ("sent", "told", "own", "nopage")]
            print(f"   {p} | {n} | {hits[p]} | {notes[p]} | {sum(by)} | " + " | ".join(map(str, by)))
        calls = collections.Counter()
        for (p, nr, w), n in stops.items(): calls[nr, w] += n
        print("   what stops:", ", ".join(f"{nr} {'' if w == 'sent' else '(' + w + ') '}{n}" for (nr, w), n in calls.most_common(24)))
        print("   what stops at a place of its own or without a page:", ", ".join(f"{p} {nr} ({w}) {n}" for (p, nr, w), n in stops.most_common(400) if w in ("own", "nopage"))[:900])
        print("   inside:", ", ".join(f"{k} {kinds[k, 'again']}+{kinds[k, 'note']}" for k in sorted({k for k, _ in kinds})))
        print("   what the program saw and what the recorder found, kind: same, own and another, another:", "; ".join(" ".join(l.rstrip("\n").split("\t")[1:]) for l in open(path, errors="replace") if l.startswith("compared")))
        print("   moved:", "; ".join(l.rstrip("\n").split("\t")[1] for l in open(path, errors="replace") if l.startswith("moved"))[:2500])
        print("   noted below:", ", ".join(f"{w} {n}" for n, w in sorted(below, reverse=True)[:14]))
main()
