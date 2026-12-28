"""found.py <log before> <log after>: what the vet said of each file, by file and rule, before and after. A file of api/integration counts under its name in api."""
import collections, re, sys
def read(p):
    found, setting = collections.defaultdict(set), None
    for l in open(p, errors="replace"):
        if m := re.match(r"(host|darwin_arm64):(\S*):$", l): setting = m[1][:6] + "/" + ("B" if "testhooks" in m[2] else "A" if m[2] else "none"); continue
        if m := re.match(r"(?:nogo: .*? |(?:\S*/)?)(packages/envoy/internal/dispatch/api/\S+?\.go):\d+(?::\d+)?: (.*)", l):
            r = re.search(r"\((\w+)\)$", m[2]); found[m[1].replace("/integration/", "/").split("/api/", 1)[1], r[1] if r else "no rule"].add(setting or "build")
        elif ("that no vet reads" in l or "does not vet" in l) and "$label" not in l: found[re.sub(r".*/", "", l.split(".go:")[0]) + ".go", "vet reads"].add("build")
    return found
b, a = read(sys.argv[1]), read(sys.argv[2])
print(len(b), "file and rule before,", len(a), "after" + ("" if b and a else "  (a side said nothing)"))
for k in sorted(set(b) | set(a)):
    x, y = b.get(k), a.get(k); print("  " + ("same " if x == y else "both " if x and y else "LOST " if x else "NEW  "), *k, "|", " ".join(sorted(x or ["-"])), "->", " ".join(sorted(y or ["-"])))
