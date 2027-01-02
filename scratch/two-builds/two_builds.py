"""c-two-builds for snoozes and pinned items: the build before and the head serve one database, through the migrations.

two_builds.py <older server> <newer server> [control]
"""
import itertools, json, random, sys, threading, time
from datetime import datetime, timedelta, timezone
from rig import *

old, new = sys.argv[1], sys.argv[2]
control = len(sys.argv) > 3
bad, slowest, refused = [], {}, []
LINK = "[@Bob](dispatch://person/bob@example.com) [@Carol](dispatch://person/carol@example.com)"
READS = ["/api/v2/me/inbox", "/api/v2/me/inbox?shape=counts", "/api/v2/me/marks?limit=100", "/api/v2/me/marks?kind=ask&limit=100",
         "/api/v1/me/state", "/api/v1/me/agents/state", "/api/v2/me/asks/waiting-count", "/api/v1/inbox"] + [
         f"/api/v2/me/threads?kind=reply,agent&state={s}" for s in ("unread", "inbox", "dismissed")]


def check(label, ok, detail=""):
    print(("ok   " if ok else "FAIL ") + label + ("" if ok else "\n       " + str(detail)[:1500]), flush=True)
    if not ok: bad.append(label)


def until(hours): return (datetime.now(timezone.utc) + timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")


def reads(rig, who):
    out = {}
    for p in READS:
        code, raw = rig.send("GET", p, None, who)
        body = json.loads(raw) if raw else None
        if isinstance(body, dict): body.pop("as_of", None); body.pop("as_of_event", None)
        out[p] = (code, body)
    return out


def differing(x, y): return [(p, json.dumps(x[p])[:500], json.dumps(y[p])[:500]) for p in x if x[p] != y[p]]


def agree(label, a, b, people=(ALICE, BOB, CAROL)):
    for who in people:
        x, y = reads(a, who), reads(b, who)
        check(f"{label}: both builds answer {who} alike", x == y and all(v[0] == 200 for v in x.values()), differing(x, y) or [(p, v) for p, v in x.items() if v[0] != 200])


def write(rig, build, *request, allow=()):
    at = time.monotonic(); code, raw = rig.send(*request); took = time.monotonic() - at
    slowest[build] = max(slowest.get(build, (0, "")), (took, f"{request[0]} {request[1]}"))
    if code >= 300 and code not in allow: refused.append((build, request[0], request[1], request[3], code, raw[:300]))
    if took > 3: refused.append((build, request[0], request[1], request[3], f"{took:.1f} s"))
    return code, raw


def marks(rig, who, kind):
    return {m["id"]: m for m in rig.ok("GET", f"/api/v2/me/marks?kind={kind}&limit=100", None, who)["items"]}


def same_time(x, y): return x is not None and datetime.fromisoformat(x.replace("Z", "+00:00")) == datetime.fromisoformat(y.replace("Z", "+00:00"))


def apart(rig):
    return rig.sql("""select coalesce(string_agg(x, '; '), 'none') from (
        select 'snooze of ' || coalesce(o.login, n.login) || ' on ' || coalesce(o.ask_id, n.thread_id) as x from user_ask_snooze o
        full join (select login, thread_id, snoozed_until from user_threads where snoozed_until is not null) n on (n.login, n.thread_id) = (o.login, o.ask_id)
        where n.snoozed_until is distinct from o.snoozed_until
        union all select 'pins of ' || login || ' on ' || issue_key from user_issue_state where pinned_items is distinct from dismissed) a""")


def snooze(rig, build, who, ask, when): return write(rig, build, "PATCH", f"/api/v2/me/marks/ask/{ask}", {"snoozed_until": when}, who)
def pin(rig, build, who, items): return write(rig, build, "PUT", f"/api/v1/me/issues/{a.issue['OPEN']}/state", {"dismissed": items}, who)


a = Rig(old, "near_control" if control else "near_two", loosen=False)
try:
    a.people()
    check("the older build knows neither new column", a.sql("select count(*) from information_schema.columns where (table_name, column_name) in (('user_threads','snoozed_until'),('user_issue_state','pinned_items'))") == "0")
    seen = {}
    for name in ("unread", "read", "dismissed"):
        root = a.comment(BOB, f"A {name} thread")["id"]; a.comment(ALICE, "A reply", reply_to=root); seen[name] = root
    a.ok("PATCH", f"/api/v2/me/marks/thread/{seen['read']}", {"read_through": a.now()}, BOB)
    a.ok("PATCH", f"/api/v2/me/marks/thread/{seen['dismissed']}", {"dismissed": True, "version": a.row(BOB, seen["dismissed"])["version"]}, BOB)
    questions = {"no part, on an issue": a.ask(ALICE, "Which door?"), "no part, on a document": a.ask(ALICE, "Whose page?", "document"), "a part": a.ask(ALICE, "Which key?")}
    a.comment(BOB, "The red one", ask_id=questions["a part"]); a.comment(ALICE, "Sure?", ask_id=questions["a part"])
    spare = a.ask(ALICE, "Which lamp?")
    first = until(30)
    for ask in questions.values(): a.ok("PATCH", f"/api/v2/me/marks/ask/{ask}", {"snoozed_until": first}, BOB)
    a.talk(BOB, "A conversation")
    a.ok("PUT", "/api/v1/me/agents/s1/state", {"read_through": a.now(), "pinned": True}, BOB)
    a.ok("PUT", f"/api/v1/me/issues/{a.issue['OPEN']}/state", {"pinned": True, "dismissed": ["pinned_items:comment:one", "pinned_items:ask:two"]}, BOB)
    was = {w: reads(a, w) for w in (ALICE, BOB, CAROL)}

    stop, during = threading.Event(), []
    def writes_through_the_migration():
        for n in itertools.count():
            if stop.is_set(): return
            snooze(a, "older, while it migrates", CAROL, spare, until(20 + n % 5)); pin(a, "older, while it migrates", CAROL, [f"pinned_items:comment:{n}"]); during.append(n)
    writer = threading.Thread(target=writes_through_the_migration); writer.start()
    b = Rig(new, a.name, loosen=False, fresh=False)
    b.issue, b.doc = a.issue, a.doc
    try:
        stop.set(); writer.join()
        check(f"the older build wrote {2 * len(during)} marks while the head migrated and started", len(during) > 1 and not refused, refused)
        for w in (ALICE, BOB): check(f"the head answers {w} what the older build did before", reads(b, w) == was[w], differing(reads(b, w), was[w]))
        check("the old and the new places are equal after the migrations", apart(b) == "none", apart(b))
        check("Bob's three snoozes stand in the new place", b.sql("select count(*) from user_threads where login = 'bob@example.com' and snoozed_until is not null") == "3")
        if control:
            b.sql("drop trigger user_ask_snooze_moves_to_threads on user_ask_snooze")
            snooze(a, "older", BOB, spare, until(9))
            check("CONTROL: without the trigger, the older build shows its snooze", spare in marks(a, BOB, "ask"))
            check("CONTROL: and the head lacks it", spare not in marks(b, BOB, "ask"), marks(b, BOB, "ask"))
            check("CONTROL: and the comparison of the builds fails", reads(a, BOB) != reads(b, BOB))
            sys.exit(1 if bad else 0)
        for one, two, label in ((a, b, "older"), (b, a, "head")):
            for what, ask in questions.items():
                when = until(40 if label == "older" else 50); snooze(one, label, BOB, ask, when)
                for rig, build in ((a, "older"), (b, "head")): check(f"{label} puts aside a question ({what}): the {build} build shows the new time", same_time(marks(rig, BOB, "ask").get(ask, {}).get("snoozed_until"), when), marks(rig, BOB, "ask").get(ask))
            agree(f"{label} put three questions aside", a, b)
            for what, ask in questions.items():
                snooze(one, label, BOB, ask, None); check(f"{label} takes one back ({what}): neither build shows it", ask not in marks(a, BOB, "ask") and ask not in marks(b, BOB, "ask"))
            agree(f"{label} took three questions back", a, b)
            when = until(60)
            write(one, label, "PATCH", "/api/v2/me/marks", {"items": [{"kind": "ask", "id": q, "snoozed_until": when} for q in questions.values()]}, BOB)
            check(f"{label} puts three aside in one request: both builds show them", all(same_time(marks(r, BOB, "ask").get(q, {}).get("snoozed_until"), when) for r in (a, b) for q in questions.values()))
            pin(one, label, BOB, [f"pinned_items:comment:{label}"])
            check(f"{label} pins an item: both builds show it", all(r.ok("GET", "/api/v1/me/state", None, BOB)[a.issue["OPEN"]]["dismissed"] == [f"pinned_items:comment:{label}"] for r in (a, b)))
            pin(one, label, BOB, [])
            check(f"{label} empties the list: both columns are empty", b.sql("select pinned_items::text || dismissed::text from user_issue_state where login = 'bob@example.com'") == "[][]")
            pin(one, label, BOB, ["pinned_items:comment:one"])
            one.comment(ALICE, "One more", reply_to=seen["unread"]); write(one, label, "PATCH", f"/api/v2/me/marks/thread/{seen['read']}", {"read_through": one.now()}, BOB)
            write(one, label, "PUT", "/api/v1/me/agents/s1/state", {"pinned": label == "head"}, BOB)
            agree(f"{label} wrote a reply, a read time and an agent's pin", a, b)
            check(f"{label}: the old and the new places are equal", apart(b) == "none", apart(b))

        pool, ends, counts = [a.ask(ALICE, f"Question {n}?", "document" if n % 3 == 0 else "issue", force=True) for n in range(6)], time.monotonic() + 30, {}
        def crowd(number, rig, build, what):
            rng = random.Random(number)
            while time.monotonic() < ends:
                ask = rng.choice(pool); who = (BOB, CAROL)[number % 2]; where = "document" if pool.index(ask) % 3 == 0 else "issue"
                path = f"/api/v2/issues/{a.issue['OPEN']}/comments" if where == "issue" else f"/api/v2/artifacts/{a.doc}/comments"
                if what == "one": snooze(rig, build, who, ask, rng.choice((None, until(rng.randint(5, 90)))))
                elif what == "many": write(rig, build, "PATCH", "/api/v2/me/marks", {"items": [{"kind": "ask", "id": q, "snoozed_until": rng.choice((None, until(rng.randint(5, 90))))} for q in rng.sample(pool, 4)]}, who)
                elif what == "mention": write(rig, build, "POST", path, {"body": f"{LINK} look {rng.random()}", "ask_id": ask}, rng.choice((ALICE, DAVE)))
                elif what == "say": write(rig, build, "POST", path, {"body": f"I say {rng.random()}", "ask_id": ask}, who)
                elif what == "answer": write(rig, build, "POST", f"/api/v1/asks/{rig.ask(ALICE, f'Short {rng.random()}?', force=True)}/answer", {"text": "Yes.", "expected_edited_at": None}, BOB)
                elif what == "pin": pin(rig, build, who, rng.choice(([], [f"pinned_items:comment:{rng.randint(0, 9)}"])))
                counts[build, what] = counts.get((build, what), 0) + 1
        kinds = ("one", "one", "many", "many", "mention", "say", "answer", "pin")
        crew = [threading.Thread(target=crowd, args=(n, rig, build, what)) for n, ((rig, build), what) in enumerate(itertools.product(((a, "older"), (b, "head")), kinds))]
        for t in crew: t.start()
        for t in crew: t.join()
        print("     writes at once:", ", ".join(f"{k[0]} {k[1]} {v}" for k, v in sorted(counts.items())))
        check("no write of either build was refused or took over 3 seconds", not refused, refused[:6])
        print("     slowest:", "; ".join(f"{k}: {v[0]:.2f} s ({v[1]})" for k, v in slowest.items()))
        check("the old and the new places are equal after the crowd", apart(b) == "none", apart(b))
        agree("after the crowd", a, b)
        print("     deadlocks that PostgreSQL counted:", b.sql("select deadlocks from pg_stat_database where datname = current_database()"))
        logged = [l[:300] for r in (a, b) for l in open(r.logpath) if '"severity":"ERROR"' in l and "search coverage" not in l]
        check("no build logged an error", not logged, logged[:4])

        a.stop()
        held = {w: reads(b, w) for w in (ALICE, BOB, CAROL)}
        b.sql("""begin; drop function user_threads_snooze_states_old() cascade; drop function user_ask_snooze_moves_to_threads() cascade;
            drop function user_issue_state_pins_agree() cascade; drop table user_ask_snooze; alter table user_issue_state drop column dismissed; commit""")
        for w in held: check(f"with the old places gone the head answers {w} as before", reads(b, w) == held[w], differing(reads(b, w), held[w]))
        for ask in (questions["no part, on an issue"], questions["a part"]):
            snooze(b, "head, old places gone", BOB, ask, None); check("and takes a snooze back", ask not in marks(b, BOB, "ask"))
            when = until(70); snooze(b, "head, old places gone", BOB, ask, when); check("and puts a question aside", same_time(marks(b, BOB, "ask").get(ask, {}).get("snoozed_until"), when))
        pin(b, "head, old places gone", BOB, ["pinned_items:comment:last"])
        check("and pins an item", b.ok("GET", "/api/v1/me/state", None, BOB)[a.issue["OPEN"]]["dismissed"] == ["pinned_items:comment:last"])
        write(b, "head, old places gone", "POST", f"/api/v1/asks/{questions['a part']}/answer", {"text": "The red one.", "expected_edited_at": None}, BOB)
        check("and no write was refused", not refused, refused[:6])
    finally: b.stop()
finally:
    try: a.close()
    except Exception: sql(ADMIN, f"drop database if exists {a.db} with (force)")
print(f"two builds: {len(bad)} failed"); sys.exit(1 if bad else 0)
