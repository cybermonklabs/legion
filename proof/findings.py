"""Compare the findings of the two trees, and list for each analyzer where it reports."""
import collections, re, sys
old, new = [open(p).read().splitlines() for p in sys.argv[1:3]]
print("RESULT findings: base %d, change %d, identical: %s" % (len(old), len(new), old == new))
for line in sorted(set(old) - set(new))[:20]: print("ONLY-BASE", line[:300])
for line in sorted(set(new) - set(old))[:20]: print("ONLY-CHANGE", line[:300])
def table(lines):
    found = collections.defaultdict(collections.Counter)
    for line in lines:
        m = re.match(r"(\S+?):\d+(?::\d+)?: .*\((\w+)\)$", line)
        if not m: continue
        name = m[1].rsplit("/", 1)[-1]
        where = "external test" if name.startswith("external") else "internal test" if name.startswith("internal") else "test file" if name.endswith("_test.go") else "library"
        found[m[2]][where] += 1
    return found
a, b = table(old), table(new)
names = re.findall(r'"(\w+)"', open(sys.argv[3]).read().split("VET_ANALYZERS = [")[1].split("]")[0]) + ["testmainrun", "pggatewalk", "barriercensus"]
rules = re.findall(r'"(\w+)"', open(sys.argv[4]).read().split("CODE_RULES = [")[1].split("]")[0])
alias = {"composite": "composites", "copylock": "copylocks"}
for title, group in (("VET", names), ("RULE", rules)):
    silent = [n for n in group if alias.get(n, n) not in a]
    for n in group:
        k = alias.get(n, n)
        if k in a or k in b: print(title, n, "base", dict(a[k]), "change", "same" if a[k] == b[k] else dict(b[k]))
    print("RESULT", title, "analyzers that report:", len(group) - len(silent), "of", len(group), "silent in both:", [n for n in silent if alias.get(n, n) not in b])
for line in new:
    if "Logf" in line: print("THROUGH-FACTS", line[-200:])
