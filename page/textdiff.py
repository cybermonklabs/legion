"""textdiff.py <run.log of main> <run.log of the head>: the page's lines before the press; the link may be the only new text."""
import collections, json, sys
LINK = "What others can still see"
def texts(path):
    out = {}
    for line in open(path, errors="replace"):
        part = line.strip().split("|", 4)
        if part[:2] == ["ASKS", "TEXT"]:
            out[part[3]] = collections.Counter(json.loads(part[4]))
    return out
old, new = texts(sys.argv[1]), texts(sys.argv[2])
bad = set(old) != set(new) or not new
for name in sorted(set(old) & set(new)):
    added, gone = new[name] - old[name], old[name] - new[name]
    want = {} if "mia@" in name else {LINK: 1}
    ok = dict(added) == want and not gone
    bad |= not ok
    print("GOOD" if ok else "BAD ", name, "new:", dict(added), "gone:", dict(gone))
print("TEXT", len(new), "pages,", "differs" if bad else "the link is the only new text")
sys.exit(1 if bad else 0)
