"""count.py <aquery jsonproto>: each GoCompilePkg action with its output and its number of Go sources."""
import json
import sys

d = json.load(open(sys.argv[1]))
fragments = {f["id"]: f for f in d["pathFragments"]}
paths = {}


def path(i):
    if i not in paths:
        f = fragments[i]
        paths[i] = (path(f["parentId"]) + "/" if f.get("parentId") else "") + f["label"]
    return paths[i]


artifacts = {a["id"]: a["pathFragmentId"] for a in d["artifacts"]}
sets = {s["id"]: s for s in d["depSetOfFiles"]}


def files(roots):
    seen, stack, found = set(), list(roots), set()
    while stack:
        i = stack.pop()
        if i in seen:
            continue
        seen.add(i)
        s = sets[i]
        found.update(s.get("directArtifactIds", []))
        stack += s.get("transitiveDepSetIds", [])
    return found


names = {}
for a in d["actions"]:
    sources = 0
    for i in files(a.get("inputDepSetIds", [])):
        f = artifacts[i]
        if f not in names:
            names[f] = fragments[f]["label"].endswith(".go")
        sources += names[f]
    print(sources, path(artifacts[a["outputIds"][0]]), sep="\t")
