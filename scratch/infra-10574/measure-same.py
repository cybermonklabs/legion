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


for key in sys.argv[1:]:
    flat = read(f"/api/v1/issues/{key}/comments")
    report(f"{key} whole list, {len(flat)} rows", flat, whole(f"/api/v2/issues/{key}/comments"))
    artifacts = sorted({c["anchor"]["artifact_id"] for c in flat if c.get("anchor")})[:2]
    for artifact in artifacts:
        report(f"{key} artifact= list", read(f"/api/v1/issues/{key}/comments?artifact={artifact}"),
               whole(f"/api/v2/issues/{key}/comments", f"&artifact={artifact}"))
    for query in ["limit=100", "limit=20&person=in", "limit=20&person=none"] + [f"limit=100&artifact={a}" for a in artifacts]:
        before, pages, threads = None, 0, 0
        while True:
            at = "" if before is None else f"&before={quote(before)}"
            old = read(f"/api/v1/issues/{key}/comments?order=activity&{query}{at}")
            new = read(f"/api/v2/issues/{key}/comment-threads?{query}{at}")
            items = new["items"]
            mapped = {
                "before": f"{items[-1]['last_activity_at']},{items[-1]['id']}" if items and new["total"] > len(items) else None,
                "remaining": new["total"] - len(items),
                "threads": [{"comment": split(i)[0], "last_activity_at": i["last_activity_at"], "replies": split(i)[1]} for i in items],
            }
            found = sorted(set(differs(old, mapped)))
            pages, threads, before = pages + 1, threads + len(items), old["before"]
            if found or before is None or pages == 6:
                break
        print(json.dumps({"what": f"{key} threads {query}", "pages": pages, "threads": threads, "same": not found, "differences": found[:8]}), flush=True)
    roots = [c for c in flat if c.get("reply_to")][:1] + [c for c in flat if c.get("anchor")][:1] + flat[-1:]
    for comment in roots:
        old, new = read(f"/api/v1/comments/{comment['id']}"), read(f"/api/v2/comments/{comment['id']}")
        row, replies = split(new)
        report(f"{key} one comment ({sorted(set(new) - set(row))})", old, {"comment": row, "replies": replies})
missing = m["get"]
for target in ["/api/v1/comments/00000000-0000-4000-8000-000000000000", "/api/v2/comments/00000000-0000-4000-8000-000000000000", "/api/v1/comments/nope", "/api/v2/comments/nope"]:
    try:
        read(target)
    except SystemExit as error:
        print(str(error)[:260])
