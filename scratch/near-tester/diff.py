"""The same random requests to two builds, each on a database of its own. Every answer, event and stored mark must be the same.
diff.py <binary before> <binary after> <name> <seed> <steps> [break]
With "break", the newer database loses one trigger's work at half the steps, so the run must report differences."""
import json, random, re, sys
from datetime import datetime, timedelta, timezone
from rig import *

before, after, name, seed, steps = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4]), int(sys.argv[5])
broken = len(sys.argv) > 6
rng = random.Random(seed)
PEOPLE = (ALICE, BOB, CAROL, DAVE)
UUID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
TIME = re.compile(r"\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:?\d\d)?)?")
kept = set()          # the times of snoozes, which stay as they are
bad, done, orders = [], {}, {}


class Side:
    def __init__(self, rig): self.rig, self.ids, self.thing = rig, {}, {}
    def name(self, label, made): self.thing[label] = made; self.ids[made] = f"#{label}"
    def plain(self, text):
        def uid(m): return self.ids.get(m.group(0), "#")
        def at(m):
            try: t = datetime.fromisoformat(m.group(0).replace("Z", "+00:00")).astimezone(timezone.utc)
            except ValueError: return m.group(0)
            return "UNTIL " + t.isoformat() if t.isoformat() in kept else "TIME"
        return re.sub(r"\b1[789]\d{11}\b", "0", TIME.sub(at, UUID.sub(uid, text)))   # event ids and milliseconds: each database counts from its own start


def link(who): return f"[@{who.split('@')[0].title()}](dispatch://person/{who})"
def fill(value, side):
    """A request names a thing of both sides by a label, and a time by NOW."""
    if isinstance(value, dict): return {fill(k, side): fill(v, side) for k, v in value.items()}
    if isinstance(value, (list, tuple)): return [fill(v, side) for v in value]
    if callable(value): return value(side)
    if isinstance(value, str): return re.sub(r"<([^<>]+)>", lambda m: str(side.thing.get(m.group(1), m.group(0))), value)
    return value


def both(what, method, path, body=None, who=None, save=None, quiet=False):
    got = []
    for side in sides:
        code, raw = side.rig.send(method, fill(path, side), fill(body, side) if body is not None else None, who)
        if save and code < 300: side.name(save, save_of(json.loads(raw)))
        got.append((code, side.plain(raw)))
    done[what, got[0][0]] = done.get((what, got[0][0]), 0) + 1
    if got[0] != got[1] and strip(got[0]) == strip(got[1]) and strip(got[0], False) != strip(got[1], False):
        x, y = (json.dumps(strip(g, False)[1]) for g in got); at = next(i for i, (p, q) in enumerate(zip(x, y)) if p != q); orders[path.split("?")[0]] = orders.get(path.split("?")[0], 0) + 1
        if orders[path.split("?")[0]] == 1: print(f"ORDER step {step} {what} {path} as {who}: before ...{x[max(0, at - 120):at + 160]}\n   after ...{y[max(0, at - 120):at + 160]}", flush=True)
    if got[0] != got[1] and strip(got[0]) != strip(got[1]):
        bad.append(what); print(f"DIFF step {step} {what}: {method} {path} {json.dumps(body, default=str)[:200]} as {who}\n   before {got[0][0]} {around(got)[0]}\n   after  {got[1][0]} {around(got)[1]}", flush=True)
    return got[0][0]


def save_of(made): return (made.get("artifact") or made.get("ask") or made.get("comment") or made).get("id") or made.get("key")
def strip(answer, sort=True):
    try: body = json.loads(answer[1])
    except ValueError: return answer
    def go(v):
        if isinstance(v, dict): return {k: go(x) for k, x in v.items() if k not in ("as_of", "as_of_event", "next_cursor", "cursor", "build", "version_name", "advice")}
        if isinstance(v, list): return sorted((go(x) for x in v), key=lambda x: json.dumps(x, sort_keys=True)) if sort else [go(x) for x in v]
        return v
    return answer[0], go(body)
def around(got):
    x, y = (json.dumps(strip(g)[1] if isinstance(strip(g), tuple) else g, sort_keys=True) for g in got)
    at = next((i for i, (p, q) in enumerate(zip(x, y)) if p != q), min(len(x), len(y)))
    return x[max(0, at - 250):at + 250], y[max(0, at - 250):at + 250]


READS = ["/api/v2/me/inbox", "/api/v2/me/inbox?shape=counts", "/api/v1/inbox", "/api/v2/me/marks?limit=100", "/api/v2/me/marks?kind=ask&limit=100", "/api/v2/me/marks?kind=thread&limit=100",
         "/api/v1/me/state", "/api/v1/me/agents/state", "/api/v2/me/asks/waiting-count", "/api/v2/me/asks/by-session", "/api/v2/projects/OPEN/asks/waiting-count", "/api/v2/me/answers",
         "/api/v2/agents?include=asks", "/api/v2/issues/<issue>/asks", "/api/v2/issues/<issue>/ask-threads", "/api/v2/issues/<issue>/comment-threads"] + [
         f"/api/v2/me/threads?kind=reply,agent&state={s}" for s in ("unread", "inbox", "dismissed")] + [f"/api/v1/me/replies?kind=reply&state={s}" for s in ("unread", "inbox", "dismissed")]


def compare(label):
    for who in PEOPLE:
        for p in READS: both("GET " + p.split("?")[0], "GET", p, None, who)
    stored = []
    for side, newer in zip(sides, (False, True)):
        part = "where read_through is not null" if newer else ""
        rows = {
            "threads that give a part": f"select jsonb_build_object('login', login, 'thread', thread_id, 'kind', kind, 'project', project_key, 'issue', issue_key, 'document', artifact_id, 'unread', unread, 'replied', replied_at is not null, 'last', last_reply_id, 'dismissed', dismissed_at is not null, 'version', version)::text from user_threads {part} order by thread_id, login",
            "the old table of snoozes": "select jsonb_build_object('login', login, 'ask', ask_id, 'until', to_char(snoozed_until at time zone 'utc', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"'), 'project', project_key)::text from user_ask_snooze order by ask_id, login",
            "the states of issues, old column": "select jsonb_build_object('login', login, 'issue', issue_key, 'pinned', pinned, 'read', last_read_seq, 'items', dismissed, 'seq', seq, 'project', project_key)::text from user_issue_state order by login, issue_key",
            "the documents read": "select jsonb_build_object('login', login, 'document', artifact_id, 'version', version)::text from user_document_reads order by artifact_id, login",
            "the events": "select jsonb_build_object('type', type, 'project', project_key, 'issue', issue_key, 'actor', actor, 'payload', payload)::text from events order by id",
        }
        stored.append({k: sorted(side.plain(side.rig.sql(q)).split("\n")) for k, q in rows.items()})
    for what in stored[0]:
        x, y = stored[0][what], stored[1][what]
        if x != y:
            bad.append(what); only = [l for l in x if l not in y][:3], [l for l in y if l not in x][:3]
            print(f"DIFF step {step} {label}: {what}: {len(x)} rows before, {len(y)} after\n   only before {only[0]}\n   only after  {only[1]}"[:2500], flush=True)
    sick = sides[1].rig.sql("""select string_agg(x, '; ') from (
        select 'snooze ' || coalesce(o.login, n.login) || ' ' || coalesce(o.ask_id, n.thread_id) x from user_ask_snooze o full join (select login, thread_id, snoozed_until from user_threads where snoozed_until is not null) n
          on (n.login, n.thread_id) = (o.login, o.ask_id) where n.snoozed_until is distinct from o.snoozed_until
        union all select 'pins ' || login || ' ' || issue_key from user_issue_state where dismissed is distinct from pinned_items
        union all select 'place of ' || t.thread_id from user_threads t join asks a on a.id = t.thread_id left join issues i on i.key = a.issue_key left join artifacts d on d.id = a.artifact_id
          where t.snoozed_until is not null and (t.issue_key is distinct from a.issue_key or t.artifact_id is distinct from a.artifact_id or t.project_key is distinct from coalesce(i.project_key, d.project_key))) q""")
    if sick: bad.append("old and new places"); print(f"DIFF step {step} {label}: the two places of the newer database differ: {sick[:600]}", flush=True)


def until():
    t = datetime.now(timezone.utc).replace(microsecond=0) + timedelta(minutes=rng.randint(60, 9000)); kept.add(t.isoformat())
    return t.strftime("%Y-%m-%dT%H:%M:%SZ")
NOW = lambda side: side.rig.now()
def version_of(label, who, off=0): return lambda side: (side.rig.row(who, side.thing[label]) or {"version": 0})["version"] + off


step = 0
sides = [Side(Rig(before, name + "_before", loosen=False)), Side(Rig(after, name + "_after", loosen=False))]
try:
    for side in sides:
        side.rig.people(); side.thing.update(issue=side.rig.issue["OPEN"], hid=side.rig.issue["HID"], doc=side.rig.doc)
        side.name("doc", side.rig.doc)
    both("issue", "POST", "/api/v1/issues", {"project": "OPEN", "title": "Another list", "force": True}, ALICE, save="issue2")
    both("document", "POST", "/api/v1/issues/<issue>/artifacts", {"name": "notes.md", "content": "# N\n\nOne.\n\nTwo.\n"}, ALICE, save="issuedoc")
    seen0 = sides[0].rig.sql("select visibility || '|' || coalesce(owner, '') from projects where key = 'HID'").split("|"); talks = []
    places = {"issue": "issues/<issue>", "issue2": "issues/<issue2>", "doc": "artifacts/<doc>", "issuedoc": "issues/<issue>", "hid": "issues/<hid>"}
    asks, roots, comments, private = {}, {}, [], False
    for step in range(1, steps + 1):
        who = rng.choice(PEOPLE); other = rng.choice(PEOPLE); n = step
        if broken and step == steps // 2: sides[1].rig.sql("alter table user_threads disable trigger user_threads_snooze_states_old_set")
        op = rng.choices(
            ["ask", "root", "say", "mention", "snooze", "unsnooze", "many", "read", "dismiss", "restore", "press", "by type", "answer", "end", "asked of", "edit", "pins", "state", "bad", "document", "agent", "private", "issue", "remove", "delete", "hidden", "check-in", "lapse", "talk", "message"],
            [8, 4, 12, 8, 18, 9, 9, 6, 8, 4, 2, 2, 4, 2, 2, 2, 8, 4, 6, 3, 2, 1, 2, 3, 2, 4, 1, 2, 1, 3])[0]
        if op == "ask" or not asks:
            place = rng.choice(list(places)); body = {"question": f"Question {n}?", "force": True}
            if place == "issuedoc": body["anchor"] = {"artifact": "<issuedoc>", "quote": "One"}
            if rng.random() < .6: body["asked_of"] = rng.choice(PEOPLE)
            if place.endswith("issue2") and rng.random() < .3: body["options"] = ["Red", "Blue"]
            if both("ask", "POST", f"/api/v2/{places[place]}/asks", body, rng.choice((ALICE, DAVE, None)), save=f"ask{n}") < 300: asks[f"ask{n}"] = place
            continue
        ask = rng.choice(list(asks)); place = places[asks[ask]]; mark = f"/api/v2/me/marks/ask/<{ask}>"
        if op == "root":
            place = rng.choice(list(places))
            if both("comment", "POST", f"/api/v2/{places[place]}/comments", {"body": f"Thread {n}", **({"anchor": {"artifact": "<issuedoc>", "quote": "Two"}} if place == "issuedoc" else {})}, who, save=f"root{n}") < 300: roots[f"root{n}"] = place
        elif op in ("say", "mention"):
            text = f"Words {n}" + (f" for {link(other)} and {link(rng.choice(PEOPLE))}" if op == "mention" else ""); by = rng.choice((who, None)) if op == "say" else who
            if roots and rng.random() < .3: root = rng.choice(list(roots)); body, place = {"body": text, "reply_to": f"<{root}>"}, places[roots[root]]
            else: body = {"body": text, "ask_id": f"<{ask}>"}
            if both(op, "POST", f"/api/v2/{place}/comments", body, by, save=f"said{n}") < 300: comments.append((f"said{n}", by))
        elif op == "snooze": both(op, "PATCH", mark, {"snoozed_until": until()}, who)
        elif op == "unsnooze": both(op, "PATCH", mark, {"snoozed_until": None}, who)
        elif op == "many":
            items = [{"kind": "ask", "id": f"<{a}>", "snoozed_until": rng.choice((until(), None))} for a in rng.sample(list(asks), min(len(asks), rng.randint(1, 5)))]
            if rng.random() < .5: items.append({"kind": "thread", "id": f"<{ask}>", "read_through": NOW})
            if rng.random() < .3: items.append({"kind": "thread", "id": f"<{rng.choice(list(asks))}>", "dismissed": True, "version": version_of(ask, who)})
            if rng.random() < .3: items.append({"kind": "issue", "id": "<issue>", "pinned_items": [f"pinned_items:ask:{n}"]})
            if rng.random() < .3: items.append({"kind": "document", "id": "<doc>", "read_version": n})
            if rng.random() < .2: items.append({"kind": "ask", "id": f"<{ask}>", "snoozed_until": until()})
            rng.shuffle(items); both(op, "PATCH", "/api/v2/me/marks", {"items": items}, who)
        elif op in ("read", "dismiss", "restore"):
            thread = rng.choice([*roots, *asks]); path = f"/api/v2/me/marks/thread/<{thread}>"
            if op == "read": both(op, *rng.choice((("PATCH", path), ("PUT", f"/api/v1/me/threads/<{thread}>/read"))), {"read_through": NOW}, who)
            elif op == "dismiss" and rng.random() < .5: both(op, "PATCH", path, {"dismissed": True, "version": version_of(thread, who, rng.choice((0, 0, 0, 1)))}, who)
            elif op == "dismiss": both(op, "POST", "/api/v1/me/inbox/dismiss", {"threads": [f"reply:<{thread}>"], "seen_replies": {f"reply:<{thread}>": {"version": version_of(thread, who)}}}, who)
            else: both(op, *rng.choice((("PATCH", path, {"dismissed": False}), ("POST", "/api/v1/me/inbox/dismiss", {"threads": [f"reply:<{thread}>"], "restore": True}))), who)
        elif op == "press": both(op, *rng.choice((("POST", "/api/v1/me/inbox/read", {"read_through": NOW}), ("PATCH", "/api/v2/me/marks", {"filter": {}, "set": {"read_through": NOW}}), ("PATCH", "/api/v2/me/marks", {"filter": {}, "set": {"dismissed": False}}))), who)
        elif op == "by type":
            verb, through = rng.choice((("dismiss", "dismiss_through"), ("read", "read_through")))
            both(op, "POST", f"/api/v1/me/inbox/{verb}-by-type", {"type": ["question", "comment", "message"], through: NOW}, who)
        elif op == "answer":
            def edited(side): return json.loads(side.rig.send("GET", f"/api/v1/asks/{side.thing[ask]}", None, ALICE)[1])["ask"].get("edited_at")
            both(op, "POST", f"/api/v1/asks/<{ask}>/answer", {"text": f"Answer {n} " + rng.choice(("", link(other))), "expected_edited_at": edited}, who)
        elif op == "end": both(op, "POST", f"/api/v1/asks/<{ask}>/{rng.choice(('resolve', 'decline'))}", {"reason": f"Over {n}"}, who)
        elif op == "asked of": both(op, "PUT", f"/api/v1/asks/<{ask}>/asked-of", {"asked_of": other}, ALICE)
        elif op == "edit": both(op, "PATCH", f"/api/v2/asks/<{ask}>", {"question": f"Question {n} now?"}, rng.choice((ALICE, None)))
        elif op == "pins":
            pins = rng.choice(([], [f"pinned_items:comment:{n}"], [f"pinned_items:ask:{n}", "pinned_items:comment:<&>é", "x"]))
            issue = rng.choice(("issue", "issue2", "hid"))
            if rng.random() < .5: both(op, "PUT", f"/api/v1/me/issues/<{issue}>/state", {"dismissed": pins}, who)
            else: both(op, "PATCH", f"/api/v2/me/marks/issue/<{issue}>", {"pinned_items": pins}, who)
        elif op == "state": both(op, "PUT", f"/api/v1/me/issues/<{rng.choice(('issue', 'issue2'))}>/state", rng.choice(({"pinned": True}, {"pinned": False, "last_read_seq": n}, {"seq": rng.randint(0, n)}, {"dismissed": None, "pinned": True}, {"dismissed": ["b"], "pinned": True, "last_read_seq": 3, "seq": n})), who)
        elif op == "bad":
            both(op, *rng.choice((("PATCH", mark, {"snoozed_until": "2020-01-01T00:00:00Z"}), ("PATCH", mark, {}), ("PATCH", mark, {"snoozed_until": "soon"}), ("PATCH", mark, {"snoozed_until": 7}), ("PATCH", "/api/v2/me/marks/ask/00000000-0000-4000-8000-000000000001", {"snoozed_until": until()}),
                ("PATCH", "/api/v2/me/marks/ask/nonsense", {"snoozed_until": None}), ("PATCH", "/api/v2/me/marks/ask/<doc>", {"snoozed_until": until()}), ("PATCH", "/api/v2/me/marks/thread/<doc>", {"read_through": NOW}), ("PATCH", "/api/v2/me/marks/issue/NONE-1", {"pinned_items": ["a"]}),
                ("PATCH", "/api/v2/me/marks/issue/<issue>", {"pinned_items": "a"}), ("PATCH", "/api/v2/me/marks/issue/<issue>", {"pinned_items": [1]}), ("PUT", "/api/v1/me/issues/<issue>/state", {"dismissed": {"a": 1}}), ("PATCH", mark, {"snoozed_until": "9999-12-31T23:59:59Z"}), ("PATCH", mark, {"snoozed_until": "2031-01-01T00:00:00+14:00"}),
                ("PATCH", "/api/v2/me/marks", {"items": [{"kind": "ask", "id": f"<{ask}>", "snoozed_until": until()}, {"kind": "ask", "id": "00000000-0000-4000-8000-000000000001", "snoozed_until": None}]}),
                ("PATCH", "/api/v2/me/marks", {"items": [{"kind": "ask", "id": f"<{ask}>", "snoozed_until": "2020-01-01T00:00:00Z"}, {"kind": "issue", "id": "<issue>", "pinned_items": ["lost"]}]}))), rng.choice((who, who, None)))
        elif op == "document":
            if rng.random() < .5: both(op, "PUT", f"/api/v1/me/documents/<{rng.choice(('doc', 'issuedoc'))}>/read", {"version": rng.randint(-1, 9)}, who)
            else: both(op, "PATCH", "/api/v2/me/marks/document/<doc>", {"read_version": n}, who)
        elif op == "agent": both(op, "PUT", "/api/v1/me/agents/s1/state", rng.choice(({"pinned": True}, {"pinned": False}, {"read_through": NOW}, {"cleared_before": NOW})), who)
        elif op == "private":
            private = not private
            for side in sides: side.rig.sql("update projects set owner = 'alice@example.com', visibility = 'private' where key = 'HID'" if private else f"update projects set owner = nullif('{seen0[1]}', ''), visibility = '{seen0[0]}' where key = 'HID'")
        elif op == "hidden" and private and any(p == "hid" for p in asks.values()):
            ask = rng.choice([a for a, p in asks.items() if p == "hid"])
            both(op, *rng.choice((("PATCH", f"/api/v2/me/marks/ask/<{ask}>", {"snoozed_until": rng.choice((until(), None))}), ("PATCH", f"/api/v2/me/marks/thread/<{ask}>", {"read_through": NOW}), ("PATCH", f"/api/v2/me/marks/thread/<{ask}>", {"dismissed": False}), ("GET", f"/api/v2/me/marks/ask/<{ask}>", None),
                ("GET", f"/api/v2/me/marks/thread/<{ask}>", None), ("POST", "/api/v1/me/inbox/dismiss", {"threads": [f"reply:<{ask}>"], "restore": True}), ("PATCH", "/api/v2/me/marks", {"items": [{"kind": "ask", "id": f"<{ask}>", "snoozed_until": until()}, {"kind": "thread", "id": f"<{ask}>", "read_through": NOW}]}))), rng.choice((BOB, CAROL)))
        elif op == "issue": both(op, "PATCH", "/api/v1/issues/<issue2>", {"status": rng.choice(("done", "todo", "backlog", "in_progress")), "reason": "Because."}, ALICE)
        elif op == "remove":
            both(op, "POST", "/api/v1/projects/OPEN/artifacts", {"name": f"gone{n}.md", "content": "# G\n\nStep.\n"}, ALICE, save=f"gone{n}")
            both(op, "POST", f"/api/v2/artifacts/<gone{n}>/comments", {"body": "On it"}, who, save=f"ongone{n}"); both(op, "POST", f"/api/v2/artifacts/<gone{n}>/comments", {"body": "And I", "reply_to": f"<ongone{n}>"}, other)
            if rng.random() < .7: both(op, "POST", f"/api/v2/artifacts/<gone{n}>/asks", {"question": "On it?", "force": True}, ALICE, save=f"askgone{n}"); both(op, "PATCH", f"/api/v2/me/marks/ask/<askgone{n}>", {"snoozed_until": until()}, other)
            both("remove the document", "DELETE", f"/api/v1/artifacts/<gone{n}>", None, ALICE)
        elif op == "delete" and comments:
            said, by = comments.pop(rng.randrange(len(comments))); both(op, "DELETE", f"/api/v2/comments/<{said}>", None, by)
        elif op == "check-in" and any(p == "issue" for p in roots.values()):
            both(op, "PATCH", "/api/v2/issues/<issue>", {"check_in": rng.choice((None, {"thread_id": f"<{rng.choice([r for r, p in roots.items() if p == 'issue'])}>", "session_id": "s1"}))}, ALICE)
        elif op == "lapse":
            for side in sides: side.rig.sql("update user_ask_snooze set snoozed_until = '2026-12-31T00:00:00Z' where login = :'l' and ask_id = :'a'", l=who, a=side.thing[ask])
            kept.add("2026-12-31T00:00:00+00:00")
        elif op == "talk":
            said = []
            for side in sides:
                try: root, reply = side.rig.talk(who, f"Conversation {n}"); side.name(f"talk{n}", root); side.name(f"reply{n}", reply); said.append("took the reply")
                except RuntimeError as e: said.append(side.plain(str(e)))
            done["talk", said[0][:60]] = done.get(("talk", said[0][:60]), 0) + 1
            if said[0] != said[1]: bad.append("talk"); print(f"DIFF step {step} talk as {who}: {said}")
            elif said[0] == "took the reply": talks.append((n, who))
        elif op == "message" and talks:
            t, whose = rng.choice(talks); body = rng.choice(({"dismissed": True, "newest_reply": f"<reply{t}>", "unread_replies": [f"<reply{t}>"]}, {"dismissed": False}))
            both(op, "PATCH", f"/api/v2/me/marks/message/<talk{t}>", body, rng.choice((whose, whose, other)))
        if step % 15 == 0: compare("after every 15 steps")
        if len(bad) > 12: print("too many differences; stopping"); break
    compare("at the end")
    for side in sides:
        errors = side.rig.errors()
        if errors: print(f"     errors in the log of {side.rig.name}: {len(errors)}: {errors[:3]}")
    print("     requests by answer:", ", ".join(f"{k[0]} {k[1]}: {v}" for k, v in sorted(done.items()) if not k[0].startswith("GET")))
    print("     reads by answer:", ", ".join(f"{k[0][4:]} {k[1]}: {v}" for k, v in sorted(done.items()) if k[0].startswith("GET")))
    print("     answers that differ in their order alone:", orders)
    print("     rows at the end: with a snooze", sides[1].rig.sql("select count(*) filter (where snoozed_until is not null) || ', without a part ' || count(*) filter (where read_through is null) || ', of ' || count(*) from user_threads"))
finally:
    for side in sides:
        try: side.rig.close()
        except Exception as e: print("close:", e)
print(f"diff seed {seed}: {len(bad)} differences in {step} steps{' (with a trigger off: there must be some)' if broken else ''}")
sys.exit(0 if bool(bad) == broken else 1)
