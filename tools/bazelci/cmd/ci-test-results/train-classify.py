"""Classifies each comment of the train issue with the pinned ci-reading.py version 23 copy's own
train_lines, one comment at a time, so each result keeps its comment's identity.

argv[1] is the copy, which the caller checked against its pinned hash; importing it runs no reading,
since its main runs only as __main__. stdin holds the train issue's comments as `dispatch api`
answers them. stdout is one JSON list, a result for each comment in order: "line" with v23's kind,
pull request, head and time; "no_head" (READY or STACKED naming a pull request but no full head
SHA) with the kind and pull request v23's own pattern matches and v23's time; "no_pr"; "none" for a
comment that is no train comment; or "error" when v23 cannot read the comment."""
import importlib.util
import json
import re
import sys
from datetime import datetime, timezone

spec = importlib.util.spec_from_file_location("ci_reading_v23", sys.argv[1])
v23 = importlib.util.module_from_spec(spec)
spec.loader.exec_module(v23)

# train_lines counts a no-head comment with this pattern, written inline; the copy's own compiled
# code holds it, so the kind and pull request the public SHA-less line names come from that match.
NO_HEAD = [c for c in v23.train_lines.__code__.co_consts if isinstance(c, str) and c.startswith(r"\s*(READY|STACKED)")]
if len(NO_HEAD) != 1:
    sys.exit(f"version 23's train_lines holds {len(NO_HEAD)} no-head patterns, not 1")


class Cached:
    """One comment, served as v23's cached Dispatch read, so train_lines makes no call."""

    def __init__(self, comments):
        self.comments = comments

    def _file(self, key):
        return None

    def _load(self, path):
        return self.comments

    def stamp(self, *args):
        pass


def iso(t):
    return None if t is None else datetime.fromtimestamp(t, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def classify(c):
    got = v23.train_lines(Cached([c]))
    if got["error"]:
        return {"result": "error", "error": got["error"]}
    if got["lines"]:
        t, kind, pr, head = got["lines"][0]
        return {"result": "line", "kind": kind, "pr": str(pr), "head": head, "time": iso(t)}
    if got["no_head"]:
        body = c.get("body") or ""
        m = re.match(NO_HEAD[0], body)
        number = body[m.end(1):m.end(0)].strip().removeprefix("#")
        return {"result": "no_head", "kind": m.group(1), "pr": str(int(number)), "time": iso(v23.ts(c.get("created_at")))}
    if got["no_pr"]:
        return {"result": "no_pr"}
    return {"result": "none"}


comments = json.load(sys.stdin)
if not isinstance(comments, list):
    sys.exit("the comments are no JSON list")
results = []
for c in comments:
    ident = c.get("id") if isinstance(c, dict) else None
    try:
        r = classify(c)
    except Exception as e:  # v23's own read of this comment fails, so no public line can stand for it
        r = {"result": "error", "error": f"{type(e).__name__}: {e}"}
    r["id"] = ident if isinstance(ident, str) else json.dumps(ident)
    results.append(r)
json.dump(results, sys.stdout)
