"""Compares the single comment read for old messages, of issues and of agents, GETs only. Run under `dispatch proxy`."""
import json
import sys

m = {}
exec(compile(open("/legion/scratch/infra-10574-measure/same.py").read().split("\nfor key in sys.argv[1:]:")[0], "same.py", "exec"), m)
read, differs, split = m["read"], m["differs"], m["split"]


def compare(what, ids):
    found, missing = [], 0
    for one in ids:
        try:
            old, new = read(f"/api/v1/comments/{one}"), read(f"/api/v2/comments/{one}")
        except SystemExit as error:
            missing += 1
            if missing == 1:
                print(what, str(error)[:200])
            continue
        row, replies = split(new)
        found += differs(old, {"comment": row, "replies": replies})
    print(json.dumps({"what": what, "messages": len(ids), "missing": missing, "same": not found, "differences": sorted(set(found))[:8]}), flush=True)


sessions = set()
for key in sys.argv[1:]:
    rows = read(f"/api/v2/issues/{key}/messages?limit=100")["items"]
    compare(f"{key} old messages", [r["id"] for r in rows])
    for r in rows:
        for who in [r.get("author")] + [d.get("target") for d in r.get("deliveries") or []]:
            text = json.dumps(who)
            for part in text.replace('"', " ").replace(":", " ").split():
                if len(part) == 36 and part.count("-") == 4:
                    sessions.add(part)
print("sessions", len(sessions))
for sid in sorted(sessions)[:12]:
    for path in (f"/api/v2/agents/{sid}/messages?limit=100", f"/api/v2/agents/{sid}/comments?limit=100"):
        try:
            rows = read(path)["items"]
        except SystemExit as error:
            print(path, str(error)[:200])
            continue
        if rows:
            compare(path, [r["id"] for r in rows])
