"""names.py <before list> <after list>...: compares the test names that the programs list. The control leaves the last list out."""
import collections, re, sys
def read(p): return [l.strip() for l in open(p, errors="replace") if re.fullmatch(r"(Test|Fuzz|Example)\w*", l.strip())]
b, parts = read(sys.argv[1]), [read(p) for p in sys.argv[2:]]
for what, a in (("all", sum(parts, [])), ("control, without the last list", sum(parts[:-1], []))):
    twice = [n for n, c in collections.Counter(a).items() if c > 1]
    print(f"{what}: {len(b)} names before, {len(a)} after ({' + '.join(str(len(p)) for p in parts)}); lost {len(set(b) - set(a))} {sorted(set(b) - set(a))[:30]}; new {sorted(set(a) - set(b))}; twice {twice}")
if not b or not all(parts): print("UNKNOWN: a program listed nothing")
