"""Judge the rows that run.sh writes: judge.py <rows.jsonl> [<rows at the base.jsonl>]

One row is one text. The counts are of texts that the server stores.
"""
import base64
import json, sys, collections

ANCHOR = lambda mark: mark["type"].startswith("proof") or mark["type"] in ("dispatchAsk", "dispatch_ask")

def norm(node, spread=True):
    out = {"type": node["type"]}
    if "text" in node:
        out["text"] = node["text"]
    attrs = {k: v for k, v in (node.get("attrs") or {}).items() if k != "blockId" and (spread or k != "spread") and v is not None}
    if attrs:
        out["attrs"] = attrs
    marks = sorted((m for m in node.get("marks") or [] if not ANCHOR(m)), key=lambda m: json.dumps(m, sort_keys=True))
    if marks:
        out["marks"] = marks
    children = [norm(c, spread) for c in node.get("content") or []]
    if node["type"] == "table" and children:
        width = len(children[0].get("content", []))
        for row in children[1:]:
            cells = row.setdefault("content", [])
            for like in children[0].get("content", [])[len(cells):] if cells else []:
                cells.append({"type": "table_cell", "attrs": {**like.get("attrs", {})}, "content": [{"type": "paragraph"}]})
    joined = []
    for child in children:
        if joined and "text" in child and "text" in joined[-1] and child.get("marks") == joined[-1].get("marks"):
            joined[-1] = {**joined[-1], "text": joined[-1]["text"] + child["text"]}
        else:
            joined.append(child)
    if joined:
        out["content"] = joined
    return out

def same(a, b):
    if a is None or b is None:
        return "none"
    if norm(a) == norm(b):
        return "same"
    return "spread" if norm(a, False) == norm(b, False) else "diff"

def judge(r):
    g = r.get("g")
    if not g:
        return None
    pm = r.get("pm")
    return {
        "read": same(g, pm),
        "editor text, read by the editor": same(pm, r.get("wback")),
        "editor text, read by Go": same(pm, r.get("gew")),
        "Go text, read by the editor": same(g, r.get("gwback")),
        "Go text, read by Go": same(g, r.get("ggw")),
    }

def shown(r):
    """The text as Dispatch shows it where it was sent: Go's display read against the editor's read-only reading."""
    return same(r.get("gdisplay"), r.get("ro"))

def load(path):
    rows = {}
    for r in map(json.loads, open(path, encoding="utf-8")):
        if isinstance(r.get("gdisplay"), str):
            r["gdisplay"] = json.loads(base64.b64decode(r["gdisplay"]))
        rows[r["id"]] = r
    return rows

if __name__ == "__main__":
    rows = load(sys.argv[1])
    counts = collections.Counter()
    for r in rows.values():
        j = judge(r)
        counts["texts"] += 1
        if j is None:
            counts["refused by the server"] += 1
            if shown(r) != "same":
                counts[f"refused by the server, shown text: {shown(r)}"] += 1
            continue
        if shown(r) != "same":
            counts[f"shown text: {shown(r)}"] += 1
        for k, v in j.items():
            if v != "same":
                counts[f"{k}: {v}"] += 1
    for k, v in sorted(counts.items()):
        print(f"{v:7} {k}")
    if len(sys.argv) > 2:
        base = load(sys.argv[2])
        alike = changed = stored = shown_alike = shown_changed = 0
        for id, b in base.items():
            r = rows.get(id)
            jb = judge(b)
            if shown(b) == "same":
                shown_alike += 1
                if norm(b["gdisplay"]) != norm(r["gdisplay"]):
                    shown_changed += 1
                    print("shown otherwise:", id, json.dumps(b["md"])[:120])
            if (jb is None) != (judge(r) is None):
                stored += 1
                print("stored at one side only:", id, json.dumps(b["md"])[:120])
            if jb is None or any(v != "same" for v in jb.values()):
                continue
            alike += 1
            if b["w"] != r["w"] or b["gw"] != r["gw"] or norm(b["g"]) != norm(r["g"]) or norm(b["pm"]) != norm(r["pm"]):
                changed += 1
                print("changed:", id, json.dumps(b["md"])[:120])
        print(f"{shown_alike:7} shown alike at the base\n{shown_changed:7} of them shown otherwise")
        print(f"{alike:7} alike at the base\n{changed:7} of them changed\n{stored:7} stored at one side only")
