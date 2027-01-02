"""What the third reader found missing. extra.py <older server> <newer server> <name>"""
import contextlib, io, os, sys
here = os.path.dirname(os.path.abspath(__file__)); text = open(os.path.join(here, "more.py")).read()
exec(compile(text[:text.index("a = Rig(old, name, loosen=False); a.seat")], "more.py", "exec"))

THREADS = "/api/v2/me/threads?kind=reply&limit=100&state="
def lists(r, who, t): return [s for s in ("unread", "inbox", "dismissed") if t in json.dumps(r.ok("GET", THREADS + s, None, who))]
def same_places(label):
    """Every snooze of everybody: the old place and the new one hold the same, whoever wrote it."""
    n = a.sql("select count(*) from (select login, ask_id, snoozed_until from user_ask_snooze) o full join (select login, thread_id, snoozed_until from user_threads where snoozed_until is not null) n on (n.login, n.thread_id) = (o.login, o.ask_id) where n.snoozed_until is distinct from o.snoozed_until")
    check(f"{label}: no snooze stands in one place alone", n == "0", n)
def counts_of(r, who):
    """What each list counts of the questions of the agent s1 for this person."""
    found = {}
    for path in ("/api/v2/agents?include=asks", "/api/v2/me/asks/by-session"):
        if "include" in path and b.send("GET", path, None, who)[0] == 400: continue   # main took this key away after 107.0.0
        got = r.ok("GET", path, None, who); items = got.get("items", got) if isinstance(got, dict) else got
        mine = [i for i in (items if isinstance(items, list) else [{"id": k, "value": v} for k, v in items.items()]) if "s1" in [i.get("id"), i.get("session_id"), i.get("session")]]
        found[path] = [{k: v for k, v in i.items() if "ask" in k or k in ("value", "count", "waiting", "open")} for i in mine]
    found["waiting"] = r.ok("GET", "/api/v2/me/asks/waiting-count", None, who); return found
def holding(r, hold):
    """Bob's part in a question is held by another session, and he ends his snooze of it. Returns the code and the time."""
    t = ask(f"Hold {r.seat} {hold}?", rig=r); say(r, "hold", BOB, t, P["issue"], "I am in"); snooze(r, "hold", BOB, t, until()); holder = Session(r); holder.do("begin")
    assert holder.one(f"select 'held' from user_threads where login = '{BOB}' and thread_id = '{t}' for update") == "held"
    holder.p.stdin.write(f"select pg_sleep({hold});\ncommit;\n"); holder.p.stdin.flush(); began = time.monotonic(); code, raw = r.send("PATCH", f"/api/v2/me/marks/ask/{t}", {"snoozed_until": None}, BOB); took = time.monotonic() - began
    holder.p.stdout.readline(); holder.end(); r.ok("PATCH", f"/api/v2/me/marks/ask/{t}", {"snoozed_until": None}, BOB); snoozes[BOB, t] = None; return code, took
def event_of(r, t, who, people=()):
    """The newest event that a comment of this question wrote."""
    say(r, "events", who, t, P["issue"], "One more", people); return a.sql("select to_jsonb(e)::text from events e where to_jsonb(e)::text like '%' || :'t' || '%' order by id desc limit 1", t=t)
def sender(): return a.sql("select holder from duty_holds where name = 'push-sender' and expires_at > now()")
def subscribe(r):
    h = {"Content-Type": "application/json", "X-Dispatch-User": BOB, "Origin": r.base}
    body = {"endpoint": PUSH + "/bob", "keys": {"p256dh": "BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU", "auth": "AAECAwQFBgcICQoLDA0ODw"}, "device_label": "Tester"}
    with urllib.request.urlopen(urllib.request.Request(r.base + "/api/v2/me/push-subscriptions", method="POST", headers=h, data=json.dumps(body).encode()), timeout=30) as got: return got.status

a = Rig(old, name, loosen=False); a.seat = "older"; base = a; b = None
try:
    a.people(); issue = a.issue["OPEN"]; [a.ok("GET", "/api/v2/me/inbox", None, who) for who in (EVE, FAY)]
    P = {"issue": f"issues/{issue}", "document": f"artifacts/{a.doc}"}; asks = {}
    def ask(text, place="issue", rig=None, by=ALICE, **fields):
        made = (rig or a).ok("POST", f"/api/v2/{P[place]}/asks", {"question": text, "force": True, **fields}, by)["id"]; asks[made] = P[place]; return made
    a.filled(); subscribe(a); code, took = holding(a, 11)
    check("before the change, the older build's end of a snooze does not wait at the row of the thread: held 11 s, answered 200 in under 3 s", code == 200 and took < 3, (code, took)); print(f"       answered {code} after {took:.2f} s")
    b = Rig(new, name, loosen=False, fresh=False); b.seat = "newer"; b.issue, b.doc = a.issue, a.doc
    for r in (a, b):
        for hold in (2, 11):
            code, took = holding(r, hold); check(f"after it, {r.seat} ends a snooze while another session holds the row {hold} s: {'200' if hold == 2 else '500 at the limit of 10 s'}", code == (200 if hold == 2 else 500) and abs(took - min(hold, 10)) < 2, (code, took)); print(f"       answered {code} after {took:.2f} s")
    refused = []
    for one, other, seat in ((a, b, "the older build"), (b, a, "the head")):
        # the questions of an agent
        before = [counts_of(r, BOB) for r in (a, b)]; t = ask(f"Of the agent {seat}?", by=None, asked_of=BOB); open_ = [counts_of(r, BOB) for r in (a, b)]; snooze(one, "agent's question", BOB, t, until()); aside = [counts_of(r, BOB) for r in (a, b)]
        others = [counts_of(r, CAROL) for r in (a, b)]; snooze(other, "agent's question", BOB, t, None); again = [counts_of(r, BOB) for r in (a, b)]
        if one is a: print("       open, as Bob sees it:", json.dumps(open_[1])[:500]); print("       put aside:            ", json.dumps(aside[1])[:500])
        check(f"{seat} puts aside a question that an agent asked Bob: both servers count it, then not, and count it again after {other.seat} ends the snooze", before[0] == before[1] and open_[0] == open_[1] != before[0] and aside[0] == aside[1] and aside[0]["waiting"] == before[0]["waiting"] != open_[0]["waiting"] and aside[0] != open_[0] and again == open_ and others[0] == others[1], (before, open_, aside, again))
        snooze(one, "agent's question", BOB, t, until())
        # everything dismissed, read and put back at one press, beside snoozes alone
        alone = [ask(f"Alone {seat} {p}?", p) for p in P for _ in range(2)]; [snooze(one if n % 2 else other, "press", BOB, t, until()) for n, t in enumerate(alone)]; kept = {t: a.row(BOB, t) for t in alone}
        check(f"{seat}: a snooze alone stands in none of the three lists of threads", not [x for r in (a, b) for t in alone for x in lists(r, BOB, t)] and all(v["read_through"] is None and v["dismissed_at"] is None for v in kept.values()), kept)
        for press, body, path, method, state in (("dismisses everything", lambda: {"filter": {}, "set": {"dismissed_through": a.now()}}, "/api/v2/me/marks", "PATCH", "dismissed"), ("puts everything back", lambda: {"filter": {}, "set": {"dismissed": False}}, "/api/v2/me/marks", "PATCH", "read"),
                ("reads everything", lambda: {"filter": {}, "set": {"read_through": a.now()}}, "/api/v2/me/marks", "PATCH", "read"), ("dismisses by type", lambda: {"type": ["question", "comment", "message"], "dismiss_through": a.now()}, "/api/v1/me/inbox/dismiss-by-type", "POST", "dismissed"), ("reads by type", lambda: {"type": ["question", "comment", "message"], "read_through": a.now()}, "/api/v1/me/inbox/read-by-type", "POST", "read")):
            if state == "dismissed" or press.startswith("reads"):
                root = a.comment(BOB, f"{seat} {press}")["id"]; a.comment(ALICE, "A reply", reply_to=root)
                if press.startswith("dismisses"): told.clear()
                told[BOB, root] = "unread"; threads_hold(f"{seat}, before it {press}", [a, b])
            code, raw = write(one, "press", press, method, path, body(), BOB); dismissed = {k for k, v in told.items() if v == "dismissed"}
            for k in told: told[k] = "dismissed" if press.startswith("reads") and k in dismissed else state
            threads_hold(f"{seat} {press}", [a, b]); now = {t: a.row(BOB, t) for t in alone}; check(f"{seat} {press}: the rows with a snooze alone are untouched", now == kept and code == 200, [(now[t], kept[t]) for t in alone if now[t] != kept[t]][:1] or raw[:300])
        truth(f"{seat}, after the presses", [a, b]); told.clear()
        # an answer that names a person who put the question aside, and who an event names
        t = ask(f"Answer {seat}?", asked_of=BOB); snooze(one, "answer", CAROL, t, until()); had = a.row(CAROL, t)
        code, raw = write(other, "answer", "answer", "POST", f"/api/v1/asks/{t}/answer", {"text": f"Yes {link(CAROL)}", "expected_edited_at": None}, BOB); row = a.row(CAROL, t); got = [lists(r, CAROL, t) for r in (a, b)]
        check(f"{seat} puts a question aside for Carol, and an answer through {other.seat} names her: an unread thread in both servers, and her snooze as it was", had["read_through"] is None and row["unread"] and row["read_through"] and got == [["unread", "inbox"]] * 2 and row["snoozed_until"] == had["snoozed_until"] and code < 300, (had, row, got, raw[:200])); same_places(f"{seat}, after the answer")
        t = ask(f"Event {seat}?"); snooze(one, "events", DAVE, t, until()); [say(a, "events", w, t, P["issue"], "I am in") for w in (BOB,)]
        for r in (a, b): e = event_of(r, t, ALICE); check(f"{seat} puts a question aside for Dave alone: the event of a comment through {r.seat} names Bob, who takes part, and not Dave", BOB in e and DAVE not in e, e[:600])
        e = event_of(other, t, ALICE, (DAVE,)); check(f"{seat}: and after a mention through {other.seat} it names Dave", DAVE in e, e[:600])
        wrong = [w for r in (a, b) for act in ("end", "replace") for first in ("mention", "mark") for w in beside(a, one, r, act, first, ask)]
        check(f"{seat}: 8 meetings of a snooze or its end with a mention: an unread thread in the servers that wrote, and both places hold what was answered", not wrong, "\n       ".join(map(str, wrong[:3]))); print(f"       the longest: both answered {max(m[1] for m in meetings):.2f} s after the row was free, the last wait in PostgreSQL ended after {max(m[2] for m in meetings):.2f} s")
    check("no write was refused or took over 3 s", not refused, "\n       ".join(map(str, refused[:6]))); refused = []
    # both builds on one list of pins: what stands is the last answered write of one of the writers
    last, ends = {}, time.monotonic() + 5
    def both_pin(rig, n):
        while time.monotonic() < ends:
            items = [f"pinned_items:comment:{rig.seat}{n}{random.randint(0, 9999)}"] * random.randint(0, 1); code, _ = write(rig, "one list", "pins", "PATCH", f"/api/v2/me/marks/issue/{issue}", {"pinned_items": items}, DAVE)
            if code == 200: last[rig.seat, n] = items
    crew = [threading.Thread(target=both_pin, args=(r, n)) for r in (a, b) for n in range(3)]; [t.start() for t in crew]; [t.join() for t in crew]
    got = [r.ok("GET", "/api/v1/me/state", None, DAVE)[issue]["dismissed"] for r in (a, b)]; check("both builds write one list of pins at once: what stands is the last answered write of one of the six writers, in both servers", got[0] == got[1] and got[0] in last.values() and len(last) == 6 and not refused, (got, last, refused[:3]))
    # push: who sends is read from the database
    first = sender(); pushes(a, "the older build", a, ask, False); pushes(b, "the older build", a, ask, False); check("the older build, which was there first, sent both", first and sender() == first, (first, sender()))
    a.stop(); time.sleep(1); ask_b = lambda text, rig=None, **f: ask(text, rig=b, **f); pushes(b, "the head", b, ask_b, False); second = sender(); a.start(); pushes(a, "the head", b, ask, False); check("the head, once alone, sent both of these", second and second != first and sender() == second, (first, second, sender()))
    a.sql("alter table user_ask_snooze disable trigger user"); kept = list(bad); quiet = io.StringIO()
    with contextlib.redirect_stdout(quiet): t = ask("Push without the trigger?", asked_of=BOB); time.sleep(8); snooze(a, "control", BOB, t, until()); time.sleep(8); waits = a.sql("select count(*) from push_waits where login = :'l' and ask_id = :'a'", l=BOB, a=t)
    a.sql("alter table user_ask_snooze enable trigger user"); bad[:] = kept; check("CONTROL: without the triggers of the old table, the head's push does not learn of the older build's snooze", waits == "1", waits); snooze(a, "control", BOB, t, None); snooze(a, "control", BOB, t, until()); refused = []
    # the older build alone on the new schema
    b.stop(); told.clear(); t1, t2, t3 = (ask(f"Alone again {n}?") for n in range(3)); snooze(a, "the older build alone", BOB, t1, until()); say(a, "the older build alone", ALICE, t1, P["issue"], "Do you know,", (BOB,)); told[BOB, t1] = "unread"
    for t, s in ((t2, "read"), (t3, "dismissed")):
        snooze(a, "the older build alone", BOB, t, until()); say(a, "the older build alone", ALICE, t, P["issue"], "Do you know,", (BOB,)); v = a.row(BOB, t)["version"]; write(a, "the older build alone", s, "PATCH", f"/api/v2/me/marks/thread/{t}", {"read_through": a.now()} if s == "read" else {"dismissed": True, "version": v}, BOB); told[BOB, t] = s
    snooze(a, "the older build alone", BOB, t3, None); a.talk(BOB, "Hello alone"); at = a.now(); write(a, "the older build alone", "the agent's state", "PUT", "/api/v1/me/agents/s1/state", {"read_through": at, "pinned": True}, BOB); agent[BOB] = {"read_through": at, "pinned": True}
    write(a, "the older build alone", "read", "PATCH", "/api/v2/me/marks/document/" + a.doc, {"read_version": 1}, BOB); b.start(); threads_hold("the older build alone took mentions, a read, a dismissal and the agent's marks, and the head is back", [a, b]); truth("the older build alone took snoozes and an end, and the head is back", [a, b]); same_places("the older build alone, and the head back")
    check("no write was refused or took over 3 s since", not refused, "\n       ".join(map(str, refused[:6])))
    # the control of the meetings: both places must differ, no other fault counts
    whole = b.sql("select pg_get_functiondef('public.user_ask_snooze_moves_to_threads()'::regprocedure)"); o = "    delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null;\n    update user_threads"; assert whole.count(o) == 1
    b.sql(whole.replace(o, "    if exists (select from user_threads where login = old.login and thread_id = old.ask_id and read_through is null) then delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null; return null; end if;\n    update user_threads")); kept = list(bad)
    said = beside(a, a, b, "end", "mention", ask); b.sql(whole); bad[:] = kept; w = said[0] if said else (); apart_ = bool(w) and w[w.index("new") + 1] != w[w.index("old") + 1]
    check("CONTROL: the older build's end of a snooze looks only once: the new place keeps a snooze that the old one has no more", apart_, str(said)[:500])
    logged = [(r.seat, l) for r in (a, b) for l in r.errors() if '"sqlstate":"57014"' not in l]; check("no server logged an error but for the rows that the drive held 11 s", not logged, logged[:4]); check("and of those there is one for each server", [sum('"sqlstate":"57014"' in l for l in r.errors()) for r in (a, b)] == [1, 1], [len(r.errors()) for r in (a, b)])
finally:
    for r in (b, a):
        if r:
            try: r.stop()
            except Exception: pass
    sql(ADMIN, f"drop database if exists tester_10516_{name} with (force)")
print(f"extra: {len(bad)} failed"); sys.exit(1 if bad else 0)
