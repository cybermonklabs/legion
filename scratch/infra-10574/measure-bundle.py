"""Compares the batched read at its two addresses, kind by kind, GETs only. Run under `dispatch proxy`."""
import json
import sys
from urllib.parse import quote, urlencode

base = "/legion/scratch/infra-10574-measure/"
m = {}
exec(compile(open(base + "same.py").read().split("\nfor key in sys.argv[1:]:")[0], "same.py", "exec"), m)
read, differs = m["read"], m["differs"]


def batch(version, reads):
    page = read(f"/api/{version}/reference-reads?" + urlencode([("read", r) for r in reads]))
    return page


def compare(kind, olds, news=None, back=lambda body: body):
    news = news or olds
    a, b = batch("v1", olds), batch("v2", news)
    found = [] if {k: a[k] for k in ("limit", "offset", "total")} == {k: b[k] for k in ("limit", "offset", "total")} else ["envelope"]
    statuses = []
    for old, new, path in zip(a["items"], b["items"], news):
        statuses.append(f'{old["status"]}/{new["status"]}')
        if new["read"] != path:
            found.append("read: " + new["read"])
        o = {k: v for k, v in old.items() if k not in ("read", "body")}
        n = {k: v for k, v in new.items() if k not in ("read", "body")}
        found += differs(o, n, "member")
        found += differs(old["body"], back(new["body"]) if new["status"] == 200 else new["body"], "body")
    print(json.dumps({"kind": kind, "members": len(news), "statuses": sorted(set(statuses)), "same": not found,
                      "differences": sorted(set(found))[:8]}), flush=True)


key = sys.argv[1]
none = "00000000-0000-4000-8000-000000000000"
comments = read(f"/api/v2/issues/{key}/comments?limit=40")["items"]
asks = read(f"/api/v2/issues/{key}/asks?limit=8")["items"]
artifacts = read(f"/api/v2/issues/{key}/artifacts?limit=4")["items"]
project = key.split("-")[0]
documents, offset = [], 0
while len(documents) < 4 and offset < 2000:
    documents += [d for d in read(f"/api/v2/projects/{project}/artifacts?limit=200&offset={offset}")["items"] if d["issue_key"] is None]
    offset += 200
slugs = [d["slug"] for d in documents[:6]]
blocks = [f"dispatch://{key}/spec#b-{c['anchor']['block_id']}" for c in comments if (c.get("anchor") or {}).get("block_id")][:4]
targets = [f"dispatch://{key}", f"dispatch://{key}/spec", *blocks]
ids = [c["id"] for c in comments]
chosen = [i for i in {*ids[:6], *ids[-6:], *(c["reply_to"] for c in comments if c["reply_to"])} if i][:18] + [none]
single = lambda version: [f"/api/{version}/comments/{i}" for i in chosen]


def old_form(body):
    replies = body.pop("replies")
    return {"comment": body, "replies": replies}


compare("comments", single("v1"), single("v2"), old_form)
compare("asks", [f"/api/v1/asks/{a['id']}" for a in asks] + [f"/api/v1/asks/{none}"])
compare("issue summaries", [f"/api/v1/issues/{k}/summary" for k in (key, "INFRA-10465", f"{project}-999999")])
compare("document summaries", [f"/api/v1/projects/{project}/artifacts/{quote(s, safe='')}/summary" for s in slugs + ["no-such-document"]])
compare("reference targets", ["/api/v1/reference-targets?" + urlencode({"ref": t}) for t in targets + [f"dispatch://{project}/artifact/no-such"]])
compare("references", ["/api/v1/references?" + urlencode({"to": t}) for t in targets])
compare("references of a node", ["/api/v1/references?" + urlencode({"to": t, "view": "node"}) for t in targets])
compare("questions", ["/api/v1/references/questions?" + urlencode({"id": i, "kind": k}) for k, i in
        [("artifact", a["id"]) for a in artifacts[:4]] + [("comment", i) for i in ids[:4]] + [("ask", a["id"]) for a in asks[:3]]])
compare("agent artifacts", [f"/api/v1/agents/{s}/artifacts/{slug}" for s, slug in [("01a2d491-fd28-74d4-b1ff-ec7dd621d124", "none")]])
compare("architecture", [f"/api/v1/projects/{p}/architecture" for p in (project, "NOSUCH")])
