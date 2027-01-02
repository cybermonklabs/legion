# sum-links5b.py <links5b.log>: each reported hold of row 5b by kind of statement, in ms. Anything it cannot name is printed as it is.
import re, sys, collections
KINDS = [
    ("old links out of block_refs", r"delete from (public\.)?block_refs"),
    ("new links into block_refs", r"insert into (public\.)?block_refs"),
    ("update of block_refs", r"update (public\.)?block_refs"),
    ("read of block_refs", r"from (public\.)?block_refs"),
    ("excerpts", r"reference_excerpt"),
    ("old edges out of the graph", r"delete from (public\.)?graph_tuples|deleted|removed"),
    ("new edges and their events", r"graph_tuple|graph_events|insert into (public\.)?events"),
    ("blocks", r"artifact_blocks|block_texts"),
    ("commit", r"^commit"),
]
holds = collections.OrderedDict(); other = collections.Counter()
for line in open(sys.argv[1], errors="replace"):
    m = re.match(r"(\d+) (\w+)\| .*?SPENT hold (\d+) of (\d+), held (\S+): (\S+) between=(\w+) ?(.*)", line)
    if not m:
        if re.search(r"LOCK LINKS|=== |panic|FAIL|_test\.go", line) or "LOCK ROW" in line and "the pass" in line: print(re.sub(r" of 1,900 paragraphs that replace 1,900 paragraphs full of links, in batches of 2000", "", line.rstrip())[:200])
        continue
    turn, side, n, of, held, took, between, sql = m.groups()
    def ms(s):
        t = 0.0
        for v, u in re.findall(r"([\d.]+)(ms|µs|us|m|s)", s): t += float(v) * {"ms": 1, "µs": .001, "us": .001, "s": 1000, "m": 60000}[u]
        return t
    kind = "between statements" if between == "true" else next((k for k, p in KINDS if re.search(p, sql, re.I)), None)
    if kind is None: kind = "other"; other[sql[:120]] += ms(took)
    h = holds.setdefault((turn, side, len(holds) if False else None, n, of, held), collections.Counter()); h[kind] += ms(took)
for (turn, side, _, n, of, held), parts in holds.items():
    print(f"\n{turn} {side}: hold {n} of {of}, {held}, named {sum(parts.values()):.0f} ms")
    for k, v in parts.most_common(): print(f"   {v:7.0f}  {k}")
print("\nother:"); [print(f"   {v:7.0f}  {k}") for k, v in other.most_common(15)]
