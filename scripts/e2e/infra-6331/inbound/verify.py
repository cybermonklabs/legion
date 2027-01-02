#!/usr/bin/env python3
"""Judge one rig.py run of c-controller-inbound. Exit 0 when every expectation holds, 64 otherwise.

Expectations (the check's expected outcome):
- each feed card, each person's message and the board request reaches the controller's session as it
  came: Envoy stored a copy on the controller's agent subject, the transcript holds an envoy-message
  card carrying its whole text, and the model received it (it is in the last model request);
- the unaddressed agent comment and the GitHub event: no copy on the controller's subject, none in
  the transcript, none in any model request, and Dispatch named no controller destination;
- no daemon wake: nothing was published on the controller's Legion notice subject before the planted
  one, and the planted wake shows the reader sees one when it is there.
"""
import json
import os
import re
import sys

run = sys.argv[1]
R = json.load(open(f"{run}/readings.json"))
sid = R["session"]["id"]
own = f"notifications.agent.{sid}"
mark = R["marker"]


def lines(path):
    return [json.loads(l) for l in open(path) if l.strip()] if os.path.exists(path) else []


def transcript_entries(directory):
    out = []
    for root, _, files in os.walk(directory):
        for name in sorted(files):
            if name.endswith(".jsonl"):
                for l in open(os.path.join(root, name), errors="replace"):
                    try:
                        out.append(json.loads(l))
                    except Exception:
                        pass
    return out


def entry_text(e):
    c = e.get("content")
    if c is None and isinstance(e.get("message"), dict):
        c = e["message"].get("content")
    if isinstance(c, str):
        return c
    if isinstance(c, list):
        return "\n".join(p.get("text", "") for p in c if isinstance(p, dict))
    return json.dumps(c)


stream = lines(f"{run}/stream.jsonl")
requests = lines(f"{run}/model-requests.jsonl")
entries = transcript_entries(f"{run}/transcripts")
failures = []
report = {"session": sid, "marker": mark, "inputs": [], "own_subject_copies": []}

for m in stream:
    if m.get("subject") == own:
        try:
            env = json.loads(m["data"])
        except Exception:
            env = {}
        report["own_subject_copies"].append({"seq": m["seq"], "source": env.get("source"), "topic": env.get("topic"),
                                             "summary": (env.get("payload_summary") or "")[:160]})

last_index = len(requests) - 1


def strings(value, out):
    if isinstance(value, str):
        out.append(value)
    elif isinstance(value, dict):
        for v in value.values():
            strings(v, out)
    elif isinstance(value, list):
        for v in value:
            strings(v, out)
    return out


request_text = [(r["index"], "\n".join(strings(r["body"].get("messages") if isinstance(r["body"], dict) else r["body"], []))) for r in requests]


def needles(item, envelope):
    """What the input carried, as the session must show it: a feed card's whole Dispatch event (its
    text, both lines, as one quoted value, its changes, its source write and its event id), a
    person's body verbatim, the board request's words verbatim."""
    if item["kind"] != "feed":
        return [item["text"]]
    out = [json.dumps(item["text"]), "controller.feed", envelope.get("event_id", "<no envelope>")]
    try:
        event = json.loads(envelope["payload"])
        feed = event["payload"]
        out += [feed["write"]["event_type"], f"event_id: {feed['write']['event_id']}"]
        for change in feed["changes"]:
            out += [str(v) for v in change.values()]
    except Exception:
        out.append("<undecodable envelope payload>")
    return out


for item in R["inputs"]:
    tok = item["token"]
    want = item["expected_in_session"]
    copies = [m for m in stream if tok in m.get("data", "")]
    on_own = [m for m in copies if m.get("subject") == own]
    envelope = json.loads(on_own[0]["data"]) if on_own else {}
    need = needles(item, envelope)
    shown = [e for e in entries if (e.get("type") == "custom_message" and e.get("customType") == "envoy-message")
             or (e.get("type") == "message" and (e.get("message") or {}).get("role") == "user")]
    cards = [e for e in shown if tok in entry_text(e)]
    whole = [e for e in cards if all(n in entry_text(e) for n in need)]
    any_entry = [e for e in entries if tok in json.dumps(e)]
    req = [i for i, t in request_text if tok in t]
    whole_req = [i for i, t in request_text if all(n in t for n in need)]
    row = {"label": item["label"], "kind": item["kind"], "expected": want, "answer": item["answer_status"],
           "stream_subjects": sorted({m["subject"] for m in copies}), "copies_on_controller_subject": len(on_own),
           "session_entries": len(cards), "session_entry_kinds": sorted({e.get("customType") or (e.get("message") or {}).get("role") for e in cards}),
           "session_entries_as_it_came": len(whole), "transcript_entries_any": len(any_entry),
           "model_requests": len(req), "first_model_request": req[0] if req else None,
           "in_last_model_request": bool(req) and req[-1] == last_index,
           "model_requests_as_it_came": len(whole_req), "last_model_request_as_it_came": bool(whole_req) and whole_req[-1] == last_index,
           "needles": need}
    if cards:
        row["session_text"] = entry_text(cards[0])[:1500]
    report["inputs"].append(row)
    if want is True:
        problems = []
        if len(on_own) < 1:
            problems.append("no copy on the controller's agent subject")
        if len(cards) < 1:
            problems.append("not in the transcript as a card or a user turn")
        elif len(whole) < 1:
            problems.append("the transcript's entry does not carry what the input carried")
        if not req:
            problems.append("in no model request")
        elif not row["in_last_model_request"]:
            problems.append(f"not in the last model request ({last_index}); last seen in {req[-1]}")
        if not row["last_model_request_as_it_came"]:
            problems.append("the last model request does not carry what the input carried")
        if problems:
            failures.append(f"{item['label']}: " + "; ".join(problems))
    elif want is False:
        problems = []
        if on_own:
            problems.append(f"{len(on_own)} copies on the controller's agent subject")
        if any_entry:
            problems.append(f"{len(any_entry)} transcript entries")
        if req:
            problems.append(f"{len(req)} model requests")
        if problems:
            failures.append(f"{item['label']}: " + "; ".join(problems))

tables = R.get("delivery_tables") or {}


def post_id(item):
    m = re.search(r'"id": "([0-9a-f-]{36})"', item.get("answer") or "")
    return m.group(1) if m else None


for item, row in zip(R["inputs"], report["inputs"]):
    pid = post_id(item) if item["kind"] in ("person", "agent", "controller's own") else None
    if pid is None:
        continue
    row["dispatch_post_id"] = pid
    row["dispatch_deliveries"] = [
        {"table": t, "target": x.get("target"), "session_id": x.get("session_id"), "state": x.get("state"),
         "reason": x.get("reason"), "accepted_as": x.get("accepted_as")}
        for t in ("comment_deliveries", "delivery_intents", "message_deliveries")
        for x in (tables.get(t) if isinstance(tables.get(t), list) else [])
        if pid in (x.get("comment_id"), x.get("post_id"), x.get("message_id"))]
    if item["label"] == "A-UNADDRESSED":
        named = [d for d in row["dispatch_deliveries"] if (d["session_id"] == sid) or "controller" in (d["target"] or "")]
        if named:
            failures.append(f"A-UNADDRESSED: Dispatch recorded deliveries to the controller: {named}")

a = next((i for i in R["inputs"] if i["label"] == "A-UNADDRESSED"), None)
if a is not None:
    rows = [e for e in R.get("dispatch_events", []) if a["token"] in json.dumps(e.get("payload"))]
    report["agent_comment_events"] = [{"id": e["id"], "type": e["type"], "published_destinations": e.get("published_destinations")} for e in rows]
    named = [e for e in rows if any(sid in d or "controller" in d for d in (e.get("published_destinations") or []))]
    if named:
        failures.append(f"A-UNADDRESSED: Dispatch published it to a controller destination: {named}")

wakes = R.get("notice_subject_messages") or []
report["notice_subject_messages_before_plant"] = len(wakes)
legion_cards = [e for e in entries if e.get("type") == "custom_message" and "notifications.legion." in json.dumps(e)]
report["legion_notice_cards_before_plant"] = len(legion_cards)
if wakes or legion_cards:
    failures.append(f"daemon wake: {len(wakes)} stream messages on the notice subject, {len(legion_cards)} transcript cards")
plant = R.get("planted_wake") or {}
report["planted_wake"] = plant
if not (plant.get("in_stream") and plant.get("in_session")):
    failures.append(f"instrument: the planted wake was not seen (stream {plant.get('in_stream')}, session {plant.get('in_session')}), so 'no wake' proves nothing")

report["model_requests"] = len(requests)
report["failures"] = failures
json.dump(report, open(f"{run}/verdict.json", "w"), indent=1)
for row in report["inputs"]:
    print(json.dumps({k: v for k, v in row.items() if k not in ("session_text", "needles")}))
print(f"own-subject copies: {len(report['own_subject_copies'])}; notice-subject messages before plant: {len(wakes)}; planted wake: {plant}")
for f in failures:
    print("FAIL " + f)
print("VERDICT " + ("pass" if not failures else "fail"))
sys.exit(0 if not failures else 64)
