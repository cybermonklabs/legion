"""Count the actions in aquery's text output, or compare two of them."""
import collections, re, sys


def actions(path):
    fields = {}
    for line in open(path):
        if line.startswith("action "):
            if fields:
                yield fields
            fields = {}
        elif m := re.match(r"  (Mnemonic|Target|Configuration|ActionKey): (.*)", line):
            fields[m[1]] = m[2].strip()
    if fields:
        yield fields


def outside(target):
    return re.match(r"@@?[^/]", target) is not None


if sys.argv[1] == "count":
    nogo, configs, seen = collections.Counter(), {}, set()
    total = collections.Counter()
    for a in actions(sys.argv[2]):
        total[a["Mnemonic"]] += 1
        if a["Mnemonic"] == "RunNogo":
            side = "third-party" if outside(a["Target"]) else "ours"
            nogo[side] += 1
            configs.setdefault(side, collections.Counter())[a["Configuration"]] += 1
            seen.add((side, a["Target"]))
    print("COUNT steps", dict(total))
    print("COUNT RunNogo", sum(nogo.values()), dict(nogo), "different targets", dict(collections.Counter(s for s, _ in seen)))
    for side, c in configs.items():
        print("COUNT configurations", side, len(c), c.most_common(6))
else:
    old, new = (collections.Counter((a["Mnemonic"], a["Target"], a["Configuration"], a.get("ActionKey")) for a in actions(p)) for p in sys.argv[2:])
    gone, come = old - new, new - old
    for mnemonic in sorted({k[0] for k in old | new}):
        print("COMPARE", mnemonic, "same", sum(n for k, n in (old & new).items() if k[0] == mnemonic),
              "only old", sum(n for k, n in gone.items() if k[0] == mnemonic), "only new", sum(n for k, n in come.items() if k[0] == mnemonic))
    for k in sorted(k for k in gone if k[0] != "RunNogo")[:10]:
        print("ONLY OLD", *k)
    for k in sorted(k for k in come if k[0] != "RunNogo")[:10]:
        print("ONLY NEW", *k)
