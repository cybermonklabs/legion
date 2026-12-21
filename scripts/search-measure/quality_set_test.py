"""Neutral frozen-set fixtures shared by the retained search-measure tests."""

import gzip
import hashlib
import json


ISSUE = "ACME-42"
ITEM = "issue:ACME-1"
DOC = "doc:00000000-0000-0000-0000-000000000002"
DOC_SLUG = "docslug:ACME-2/parcel-notes"
CLASS_RULE = {
    "order": ["key", "exact", "question", "long", "short"],
    "key": r"python re.search(r'\b(' + '|'.join(projects) + r')-\d{1,9}\b', text, re.I), "
           "projects = the project keys that `dispatch projects` lists when the set is frozen: ACME BETA",
    "exact": r"""'"' in text or re.search(r'[/_]|--', text)""",
    "question": r'''text.endswith('?') or re.match(r"^(what|where|when)\b", text, re.I)''',
    "long": "len(text.split()) >= 5",
    "short": "otherwise",
}


def header(version=1, frozen=True):
    meta = {
        "version": version, "judge_model": "claude-opus-5-5", "judge_prompt": "judge-prompt.md",
        "grades": "0 to 3", "held_out_rule": "sha256('infra-4896-set-v1:'+id) even",
        "pool": "search and reference items", "class_rule": CLASS_RULE,
    }
    if frozen:
        meta["frozen_at"] = "2026-01-01T00:00:00Z"
    if version >= 2:
        meta.update(based_on={"version": 1}, note="Context added")
    if version >= 3:
        meta["judge_prompt_hash"] = "6288ad93f06f"
    return meta


def agent(qid="A001", **changes):
    row = {
        "id": qid, "part": "a", "text": "parcel delivery", "cut": False,
        "class": "short", "filters": {}, "caller": "agent", "held_out": held_out(qid),
        "host": "example.invalid", "unreadable": [DOC_SLUG], "opened": [ITEM, DOC, DOC_SLUG],
        "pool": {ITEM: 3, DOC: 1}, **changes,
    }
    if "opened" not in changes:
        row["opened"] = [key for key in row["opened"] if key in row["pool"] or key in row["unreadable"]]
    return row


def person(qid="P001"):
    return {"id": qid, "part": "b", "text": "Where is my parcel", "cut": False,
            "class": "question", "filters": {}, "caller": "person", "held_out": held_out(qid),
            "unreadable": [], "named": [ITEM], "pool": {ITEM: 2}}


def held_out(qid):
    return int(hashlib.sha256(f"infra-4896-set-v1:{qid}".encode()).hexdigest(), 16) % 2 == 0


def context(found=True):
    return {"text": "A parcel must arrive by noon.", "found": found, "session_id": "session-one",
            "call_id": "call-one", "called_at": "2026-01-01T00:00:00Z", "matches": 1}


def json_lines(*records):
    return "".join(json.dumps(record) + "\n" for record in records).encode()


def data(*rows, meta=None):
    return gzip.compress(json_lines({"meta": header() if meta is None else meta}, *rows))


def sourced(row, asked_at="2026-12-01T10:00:00.250Z", source="transcript call session-one/call-one"):
    """A row of set version 3 or later: version 2's row with its asking time and source."""
    return {**row, "context": context(), "asked_at": asked_at, "source": source}
