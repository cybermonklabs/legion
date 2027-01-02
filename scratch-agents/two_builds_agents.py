"""c-two-builds for the release that moves the marks on agents: the release before and the head serve one database, through the migration.
Usage: two_builds_agents.py <older binary> <head binary> [control]. control drops the trigger that carries a pin of the older build."""
import json, sys, threading
from rig import *
old, new = sys.argv[1], sys.argv[2]; control = sys.argv[3:] == ["control"]; bad = []; slowest = [0, ""]; writes = [0]
def check(label, ok, detail=""):
    print(("ok   " if ok else "FAIL ") + label + ("" if ok else "\n       " + str(detail)[:1500]), flush=True)
    if not ok: bad.append(label)
KINDS = ("issue", "agent", "document", "thread", "message", "ask")
READS = ["/api/v1/me/agents/state", "/api/v2/me/inbox", "/api/v2/me/inbox?shape=counts"] + [f"/api/v2/me/marks?kind={k}&limit=100" for k in KINDS]
READS += [f"/api/v2/me/threads?kind=reply,agent&state={s}" for s in ("unread", "inbox", "dismissed")] + [f"/api/v1/me/replies?kind=reply,agent&state={s}" for s in ("unread", "inbox", "dismissed")]
def reads(rig, who=BOB):
    out = {}
    for p in READS:
        code, raw = rig.send("GET", p, None, who)
        body = json.loads(raw)
        if isinstance(body, dict): body.pop("as_of", None)
        out[p] = (code, body)
    return out
def write(rig, label, method, path, body, who=BOB):
    began = time.time(); code, raw = rig.send(method, path, body, who); took = time.time() - began; writes[0] += 1
    if took > slowest[0]: slowest[:] = [took, label]
    if code >= 300 or took > 3: check(f"{label}: {method} {path} {json.dumps(body)} answers under 300 within 3 s", False, f"{code} in {took:.2f} s: {raw[:400]}")
    return json.loads(raw) if raw and code < 300 else None
def agent(rig, label, session, **body): return write(rig, label, "PUT", f"/api/v1/me/agents/{session}/state", body)
def states(rig): return rig.ok("GET", "/api/v1/me/agents/state", None, BOB)
def differing(one, two): return {p: (one[p], two[p]) for p in one if one[p] != two[p]}
def alike(label, a, b):
    for who in (ALICE, BOB):
        one, two = reads(a, who), reads(b, who)
        check(f"{label}: both builds give {who} the same {len(READS)} answers, each 200", one == two and all(v[0] == 200 for v in one.values()), differing(one, two) or one)
APART = """select count(*) from user_agents held full join (select * from user_agent_read full join user_agent_state using (login, session_id)
  full join user_agent_pin using (login, session_id)) older using (login, session_id)
  where (held.read_through, held.cleared_before, held.pinned_at) is distinct from (older.read_through, older.cleared_before, older.pinned_at)"""
NAMING = r"""select coalesce(string_agg(p.proname, ', ' order by p.proname), 'none') from pg_proc p where pronamespace = 'public'::regnamespace
  and p.prosrc ~ '\muser_agent_(read|state|pin)\M' and replace(p.prosrc, 'user_agent_state.updated', '') ~ '\muser_agent_(read|state|pin)\M'"""
VIEWS = r"select coalesce(string_agg(viewname, ', '), 'none') from pg_views where schemaname = 'public' and definition ~ '\muser_agent_(read|state|pin)\M'"
a = Rig(old, "twobuilds_agents", loosen=False)
try:
    a.people()
    print("     on the older schema, functions that name an old table: " + a.sql(NAMING) + "; views: " + a.sql(VIEWS))
    check("the older build has no table user_agents", a.sql("select to_regclass('public.user_agents') is null") == "t")
    def thread(text):
        root = a.comment(BOB, text)["id"]; a.comment(ALICE, "Seen", reply_to=root); return root
    unread, read, dismissed = thread("Unread"), thread("Read"), thread("Dismissed")
    write(a, "older", "PATCH", f"/api/v2/me/marks/thread/{read}", {"read_through": a.now()})
    write(a, "older", "PATCH", f"/api/v2/me/marks/thread/{dismissed}", {"dismissed": True, "version": a.row(BOB, dismissed)["version"]})
    snoozed = a.ask(ALICE, "Who lights it?", asked_of=BOB)
    write(a, "older", "PATCH", f"/api/v2/me/marks/ask/{snoozed}", {"snoozed_until": "2126-01-07T00:00:00Z"})
    write(a, "older", "PATCH", f"/api/v2/me/marks/issue/{a.issue['OPEN']}", {"pinned": True, "last_read_seq": 1, "pinned_items": ["pinned_items:event:1"]})
    a.talk(BOB, "A conversation that Bob read"); agent(a, "older", "s1", read_through=a.now())
    a.talk(BOB, "A conversation with one unread reply")
    agent(a, "older", "ses_pinned", pinned=True); agent(a, "older", "ses_read", read_through=a.now()); agent(a, "older", "ses_cleared", cleared_before=a.now())
    was = {w: reads(a, w) for w in (ALICE, BOB)}
    held = was[BOB]["/api/v1/me/agents/state"][1]
    check("before the migration Bob has one unread reply of s1, its read time, a pin, a read time and a clear",
          held["s1"]["unread_replies"] == 1 and "read_through" in held["s1"] and "pinned_at" in held["ses_pinned"] and "read_through" in held["ses_read"] and "cleared_before" in held["ses_cleared"], held)
    b = Rig(new, "twobuilds_agents", loosen=False, fresh=False)
    try:
        b.issue = a.issue
        print("     on the head's schema, functions that name an old table: " + b.sql(NAMING) + "; views: " + b.sql(VIEWS))
        check("the head made the table user_agents", b.sql("select count(*) from user_agents") == "4", b.sql("select count(*) from user_agents"))
        for w in (ALICE, BOB): check(f"the head answers {w} what the older build did before the migration", reads(b, w) == was[w], differing(reads(b, w), was[w]))
        alike("after the migration", a, b)
        if control: b.sql("drop trigger user_agents_from_old_table on user_agent_pin")
        for one, two, label in ((a, b, "older"), (b, a, "head")):
            shown = lambda: states(two)
            new_session = f"ses_of_{label}"
            agent(one, label, new_session, pinned=True)
            check(f"a pin of the {label} build stands on the other", "pinned_at" in shown().get(new_session, {}), shown())
            agent(one, label, new_session, read_through=a.now())
            check(f"a read time of the {label} build stands on the other", "read_through" in shown().get(new_session, {}), shown())
            agent(one, label, new_session, cleared_before=a.now())
            check(f"a clear of the {label} build stands on the other", "cleared_before" in shown().get(new_session, {}), shown())
            agent(one, label, new_session, pinned=False)
            check(f"the {label} build takes the pin back on both", "pinned_at" not in shown().get(new_session, {"pinned_at": 1}), shown())
            agent(one, label, new_session + "_2", pinned=True); agent(two, label, new_session + "_2", pinned=False)
            check(f"a pin of the {label} build that the other takes back leaves no mark", new_session + "_2" not in states(one) and new_session + "_2" not in shown(), (states(one), shown()))
            one.talk(BOB, f"Asked through the {label} build")
            check(f"an answer that came through the {label} build is unread on the other", shown()["s1"]["unread_replies"] >= 1, shown()["s1"])
            agent(one, label, "s1", read_through=a.now())
            check(f"and read on both once the {label} build read it", shown()["s1"]["unread_replies"] == 0 == states(one)["s1"]["unread_replies"], shown()["s1"])
            agent(one, label, "s1", pinned=True)
            write(one, label, "PATCH", f"/api/v2/me/marks/thread/{unread}", {"read_through": a.now()})
            write(one, label, "PATCH", f"/api/v2/me/marks/thread/{read}", {"dismissed": True, "version": a.row(BOB, read)["version"]})
            write(one, label, "PATCH", f"/api/v2/me/marks/ask/{snoozed}", {"snoozed_until": "2126-02-07T00:00:00Z"})
            write(one, label, "PATCH", f"/api/v2/me/marks/issue/{a.issue['HID']}", {"pinned": label == "older"})
            alike(f"after the writes of the {label} build", a, b)
            write(one, label, "PATCH", f"/api/v2/me/marks/thread/{read}", {"dismissed": False, "version": a.row(BOB, read)["version"]})
        def work(rig, label, turn):
            for i in range(25):
                session = f"ses_both_{i % 3}"
                body = [{"read_through": a.now()}, {"cleared_before": a.now()}, {"pinned": True}, {"pinned": False}][(i + turn) % 4]
                agent(rig, f"{label} beside the other", session, **body)
        workers = [threading.Thread(target=work, args=(rig, label, turn)) for rig, label in ((a, "older"), (b, "head")) for turn in range(4)]
        for w in workers: w.start()
        for w in workers: w.join()
        alike("after 200 writes of both builds at one time on three agents", a, b)
        check("no row of user_agents differs from the three older tables", b.sql(APART) == "0", b.sql(APART))
        errors = [l for r in (a, b) for l in open(r.logpath) if '"severity":"ERROR"' in l and "search coverage" not in l]; check("no build logged an error", not errors, errors[:4])
        print(f"     {writes[0]} writes, the slowest took {slowest[0]:.2f} s ({slowest[1]})")
    finally: b.stop()
finally: a.close()
print(f"two builds: {len(bad)} failed"); sys.exit(1 if bad else 0)
