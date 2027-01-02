"""Compares old and new answers row by row, GETs only. Run under `dispatch proxy`."""
import json
import sys
from urllib.parse import quote

path = "/legion/scratch/infra-10574-measure/measure.py"
m = {}
exec(compile(open(path).read().rsplit("\nmain()", 1)[0], path, "exec"), m)


def read(target):
    return m["parsed"](m["get"](target))[0]


def differs(old, new, at=""):
    if type(old) is not type(new):
        return [f"{at}: {json.dumps(old)[:80]} -> {json.dumps(new)[:80]}"]
    if isinstance(old, dict):
        out = []
        for key in sorted(set(old) | set(new)):
            if key not in old:
                out.append(f"{at}.{key}: only new")
            elif key not in new:
                out.append(f"{at}.{key}: only old")
            else:
                out += differs(old[key], new[key], f"{at}.{key}")
        return out
    if isinstance(old, list):
        if len(old) != len(new):
            return [f"{at}: {len(old)} rows -> {len(new)} rows"]
        return [d for i, (a, b) in enumerate(zip(old, new)) for d in differs(a, b, f"{at}[]")]
    return [] if old == new else [f"{at}: {json.dumps(old)[:80]} -> {json.dumps(new)[:80]}"]


def split(thread):
    row = {k: v for k, v in thread.items() if k not in ("replies", "last_activity_at", "blocks", "suggestion_decision")}
    return row, thread["replies"]


def report(what, old, new):
    found = sorted(set(differs(old, new)))
    print(json.dumps({"what": what, "same": not found, "differences": found[:8]}), flush=True)


def whole(base, query=""):
    rows, offset = [], 0
    while True:
        page = read(f"{base}?limit=200&offset={offset}{query}")
        rows += page["items"]
        offset += 200
        if offset >= page["total"]:
            return rows


found = 0
for project in sys.argv[1:]:
    offset = 0
    while found < 6 and offset < 3000:
        page = read(f"/api/v2/projects/{project}/artifacts?limit=100&offset={offset}")
        for a in page["items"]:
            if a.get("kind") != "doc" or a.get("issue_key") or a.get("session_id") or found >= 6:
                continue
            old = read(f"/api/v1/artifacts/{a['id']}/comments")
            if old:
                found += 1
                report(f"{project} {a['slug']}, {len(old)} rows", old, whole(f"/api/v2/artifacts/{a['id']}/comments"))
        offset += 100
        if offset >= page["total"]:
            break
print("documents with comments compared:", found)
