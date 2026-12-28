"""pairs.py <tree> <before> <after>: reads <arm>-read.log and <arm>-lints.log (aquery, text) and compares the pairs of file and setting that a
lint whose findings the vet test reads looks at. A test's lint is given all test files and takes those of its own side by their package clause. A file of
api/integration counts under its name in api."""
import collections, pathlib, re, sys
tree = pathlib.Path(sys.argv[1]); API = "packages/envoy/internal/dispatch/api/"
def actions(p):
    ins = None
    for l in open(p, errors="replace"):
        l = l.replace(" (TreeArtifact)", "")
        if m := re.match(r"\s+Inputs: \[(.*)\]", l): ins = m[1].split(", ")
        elif (m := re.match(r"\s+Outputs: \[(.*)\]", l)) and ins is not None: yield ins, m[1].split(", "); ins = None
clause = {}
def external(f):
    if f not in clause: clause[f] = bool(re.search(r"^package \w+_test\b", (tree / f if (tree / f).exists() else tree / f.replace("/api/", "/api/integration/")).read_text(), re.M))
    return clause[f]
def pairs(arm):
    lint = {}
    for ins, outs in actions(arm + "-lints.log"):
        for o in outs:
            if o.endswith("_nogo"): lint[o] = {f for f in ins if re.fullmatch(re.escape(API) + r"(integration/)?[^/]+\.go", f)}
    out, unknown = collections.defaultdict(set), []
    for ins, outs in actions(arm + "-read.log"):
        v = re.search(r"variant-\d+", outs[0])[0]
        for d in ins:
            if not d.endswith("_nogo"): continue
            if d not in lint: unknown.append(d); continue
            side = True if d.endswith(".external_nogo") else False if d.endswith(".internal_nogo") else None
            out[v] |= {f.replace("/integration/", "/") for f in lint[d] if side is None or external(f) == side}
    return out, unknown
(b, ub), (a, ua) = pairs(sys.argv[2]), pairs(sys.argv[3])
if ub or ua: print("UNKNOWN, no lint found for", ub[:3], ua[:3])
if not b or not a or not all(b.values()): print("UNKNOWN, nothing read")
for v in sorted(set(b) | set(a)):
    print(v, len(b[v]), "files before,", len(a[v]), "after | lost", sorted(b[v] - a[v]), "| new", sorted(a[v] - b[v]))
