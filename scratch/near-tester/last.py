"""What the fourth reader found missing. last.py <older server> <newer server> <name>"""
import os, sys
here = os.path.dirname(os.path.abspath(__file__)); text = open(os.path.join(here, "extra.py")).read()
exec(compile(text[:text.index("\na = Rig(old, name, loosen=False); a.seat")], "extra.py", "exec"))

def places_of(who, t):
    row = a.row(who, t); old_ = a.sql("select extract(epoch from snoozed_until)::bigint from user_ask_snooze where login = :'l' and ask_id = :'a'", l=who, a=t); w = snoozes.get((who, t))
    return row, str(int(moment(row["snoozed_until"]).timestamp())) if row and row["snoozed_until"] else "", old_, str(int(moment(w).timestamp())) if w else ""
def unread_in_both(who, t): return [t in json.dumps(r.ok("GET", THREADS + "unread", None, who)) for r in (a, b)] == [True, True]
def meets_an_answer(one, other, act, first):
    """Carol put the question aside. At one moment she ends that or sets it later through one build, and Bob's answer through another names her. Both wait at her row, which the drive holds."""
    t = ask(f"Answer meets {one.seat} {other.seat} {act} {first}?", asked_of=BOB); snooze(one, "answer beside", CAROL, t, until()); n = len(refused); holder, watch = Session(a), Session(a); holder.do("begin")
    got = holder.one(f"select 'held' from user_threads where login = '{CAROL}' and thread_id = '{t}' for update"); codes = {}
    def answer(): codes["answer"] = write(other, "answer beside", "answer", "POST", f"/api/v1/asks/{t}/answer", {"text": f"Yes {link(CAROL)}", "expected_edited_at": None}, BOB)
    jobs = {"mark": threading.Thread(target=snooze, args=(one, "answer beside", CAROL, t, None if act == "end" else until())), "answer": threading.Thread(target=answer)}
    for k in (first, "mark" if first == "answer" else "answer"):
        want = int(watch.one(WAITING)) + 1; jobs[k].start(); by = time.monotonic() + 1
        while int(watch.one(WAITING)) < want and time.monotonic() < by: time.sleep(.02)
    both_wait = sum(j.is_alive() for j in jobs.values()) == 2 and int(watch.one(WAITING)) >= 1; holder.do("commit"); freed = time.monotonic(); [j.join() for j in jobs.values()]; took.append(time.monotonic() - freed); holder.end(); watch.end()
    row, new_, old_, want = places_of(CAROL, t); right = got == "held" and both_wait and len(refused) == n and row and row["unread"] and row["read_through"] and new_ == old_ == want and unread_in_both(CAROL, t)
    return [] if right else [(one.seat, other.seat, act, first, "both waited", both_wait, "new", new_, "old", old_, "want", want, "refused", refused[n:], row)]
def first_of_both(one, other, n):
    """No row yet: a first snooze and a first mention of the same person at one moment."""
    t = ask(f"First of both {one.seat} {other.seat} {n}?"); jobs = [threading.Thread(target=snooze, args=(one, "first of both", BOB, t, until())), threading.Thread(target=say, args=(other, "first of both", ALICE, t, P["issue"], "Do you know,", (BOB,)))]
    if n % 2: jobs.reverse()
    [j.start() for j in jobs]; [j.join() for j in jobs]; row, new_, old_, want = places_of(BOB, t)
    return [] if row and row["unread"] and new_ == old_ == want != "" and unread_in_both(BOB, t) else [(one.seat, other.seat, "new", new_, "old", old_, "want", want, row)]
def waits(rows): return sum(s["waiting_on_you"] for s in rows)
def by_session(r, who): return [s for s in r.ok("GET", "/api/v2/me/asks/by-session", None, who)["sessions"] if "s1" in json.dumps(s)]
def named_by(r, t, who, people=()):
    say(r, "events", who, t, P["issue"], "One more", people); return json.loads(a.sql("select coalesce(to_jsonb(e) -> 'payload' -> 'thread_logins', 'null')::text from events e where to_jsonb(e)::text like '%' || :'t' || '%' and to_jsonb(e)->>'type' = 'comment.created' order by id desc limit 1", t=t) or "null")

a = Rig(old, name, loosen=False); a.seat = "older"; base = a; b = None; took = []
try:
    a.people(); issue = a.issue["OPEN"]; [a.ok("GET", "/api/v2/me/inbox", None, who) for who in (EVE, FAY)]
    P = {"issue": f"issues/{issue}", "document": f"artifacts/{a.doc}", "hidden": f"issues/{a.issue['HID']}"}; asks = {}
    def ask(text, place="issue", rig=None, by=ALICE, **fields):
        made = (rig or a).ok("POST", f"/api/v2/{P.get(place, place)}/asks", {"question": text, "force": True, **fields}, by)["id"]; asks[made] = P.get(place, place); return made
    a.filled(); b = Rig(new, name, loosen=False, fresh=False); b.seat = "newer"; b.issue, b.doc = a.issue, a.doc
    for one, other, seat in ((a, b, "the older build"), (b, a, "the head")):
        wrong = [w for r in (a, b) for act in ("end", "replace") for first in ("answer", "mark") for w in meets_an_answer(one, r, act, first)]
        check(f"{seat}: 8 meetings of Carol's snooze or its end with Bob's answer that names her: the thread is unread in both servers, and both places hold what was answered", not wrong, "\n       ".join(map(str, wrong[:4]))); print(f"       the longest: both answered {max(took):.2f} s after the row was free")
        wrong = [w for r in (a, b) for n in range(10) for w in first_of_both(one, r, n)]
        check(f"{seat}: 20 times a first snooze beside a first mention, with no row before: unread in both servers, and both places hold the snooze", not wrong, "\n       ".join(map(str, wrong[:3])))
        before = [by_session(r, BOB) for r in (a, b)]; t = ask(f"Of the agent {seat}?", by=None, asked_of=BOB); open_ = [by_session(r, BOB) for r in (a, b)]; snooze(one, "by session", BOB, t, until()); aside = [by_session(r, BOB) for r in (a, b)]; snooze(other, "by session", BOB, t, None); again = [by_session(r, BOB) for r in (a, b)]
        print("       by session, open:", json.dumps(open_[1])[:300], "| put aside:", json.dumps(aside[1])[:300]); check(f"{seat}: the questions by session: the agent's question counts in both servers, not once Bob has put it aside, and again after", open_[0] == open_[1] and open_[0] and aside[0] == aside[1] and before[0] == before[1] and waits(aside[0]) == waits(before[0]) == waits(open_[0]) - 1 and again == open_, (before, open_, aside, again)); snooze(one, "by session", BOB, t, until())
        t = ask(f"Event {seat}?"); snooze(one, "events", DAVE, t, until()); say(a, "events", BOB, t, P["issue"], "I am in")
        alone = [named_by(r, t, ALICE) for r in (a, b)]; after = named_by(other, t, ALICE, (DAVE,)); check(f"{seat}: the event's own list of people: Bob, who takes part, and not Dave, who put it aside; Dave too after a mention", all(x and BOB in x and DAVE not in x for x in alone) and after and {BOB, DAVE} <= set(after), (alone, after))
        # the lock of the issue, which the head's snooze takes too
        t1, t2 = ask(f"Lock {seat} 1?"), ask(f"Lock {seat} 2?"); snooze(one, "issue's lock", BOB, t1, until()); holder = Session(a); holder.do("begin"); holder.one(f"select 'held' from user_threads where login = '{BOB}' and thread_id = '{t1}' for update")
        job = threading.Thread(target=other.send, args=("POST", f"/api/v2/{P['issue']}/comments", {"body": f"Do you know, {link(BOB)}", "ask_id": t1}, ALICE)); job.start(); time.sleep(1); holder.p.stdin.write("select pg_sleep(3);\ncommit;\n"); holder.p.stdin.flush(); began = time.monotonic()
        code, raw = one.send("PATCH", f"/api/v2/me/marks/ask/{t2}", {"snoozed_until": (w := until())}, CAROL); waited = time.monotonic() - began; snoozes[CAROL, t2] = w if code == 200 else snoozes.get((CAROL, t2)); holder.p.stdout.readline(); job.join(); holder.end()
        check(f"{seat}: Carol puts one question of an issue aside while a comment in another question of it stays open 3 s: it is taken", code == 200, (code, raw[:200])); print(f"       {seat} answered {code} after {waited:.2f} s")
        truth(f"{seat}, after all of this", [a, b]); same_places(f"{seat}, after all of this")
    check("no write was refused or took over 3 s", not refused, "\n       ".join(map(str, refused[:6]))); refused = []
    # one list of pins: never empty, and then one more write through each build
    last, ends = {}, time.monotonic() + 5
    def both_pin(rig, n):
        k = 0
        while time.monotonic() < ends:
            k += 1; items = [f"pinned_items:comment:{rig.seat}{n}-{k}"]; code, _ = write(rig, "one list", "pins", "PATCH", f"/api/v2/me/marks/issue/{issue}", {"pinned_items": items}, DAVE)
            if code == 200: last[rig.seat, n] = items
    def pins_now(): return [r.ok("GET", "/api/v1/me/state", None, DAVE)[issue]["dismissed"] for r in (a, b)] + [json.loads(a.sql(f"select {c}::text from user_issue_state where login = :'l' and issue_key = :'i'", l=DAVE, i=issue)) for c in ("dismissed", "pinned_items")]
    crew = [threading.Thread(target=both_pin, args=(r, n)) for r in (a, b) for n in range(3)]; [t.start() for t in crew]; [t.join() for t in crew]
    got = pins_now(); check("both builds write one list of pins at once, never an empty one: the last answered write of one writer stands in both servers and both columns", got[0] in last.values() and len(last) == 6 and all(g == got[0] for g in got) and not refused, (got, last, refused[:3]))
    for r in (a, b, a):
        items = [f"pinned_items:comment:after {r.seat} {random.randint(0, 9999)}"]; pin(r, "one list", DAVE, issue, items, route=1); got = pins_now(); check(f"and one more write through {r.seat} stands everywhere", got == [items] * 4, got)
    b.sql("alter table user_issue_state disable trigger user"); kept = list(bad); pin(a, "control", DAVE, issue, ["pinned_items:comment:lost"], route=1); got = pins_now(); b.sql("alter table user_issue_state enable trigger user"); check("CONTROL: without the trigger of the pins, one more write through older does not stand everywhere", got != [["pinned_items:comment:lost"]] * 4, got); pin(a, "control", DAVE, issue, ["pinned_items:comment:back"], route=1)
    # a private project
    hid = {r.seat: ask(f"Hidden {r.seat}?", "hidden") for r in (a, b)}; [snooze(r, "private", who, hid[r.seat], until()) for r in (a, b) for who in (ALICE, BOB)]; was = a.sql("select visibility || ' ' || coalesce(owner, '') from projects where key = 'HID'").split(" ")
    b.sql("update projects set owner = 'alice@example.com', visibility = 'private' where key = 'HID'"); time.sleep(6)
    sees = {(r.seat, who): sorted(k for k in marks_of(r, who, "ask") if k in hid.values()) for r in (a, b) for who in (ALICE, BOB)}; tried = [r.send("PATCH", f"/api/v2/me/marks/ask/{t}", {"snoozed_until": until()}, BOB)[0] for r in (a, b) for t in hid.values()]
    check("a project made private: its owner sees both of her snoozes in both servers, and Bob, who is no member, sees none and is refused alike", all(sees[s, ALICE] == sorted(hid.values()) and sees[s, BOB] == [] for s in ("older", "newer")) and len(set(tried)) == 1 and tried[0] >= 400, (sees, tried)); print("       Bob is answered", tried)
    snooze(a, "private", ALICE, hid["newer"], until()); snooze(b, "private", ALICE, hid["older"], None); b.sql(f"update projects set owner = nullif('{was[1]}', ''), visibility = '{was[0]}' where key = 'HID'"); time.sleep(6); truth("the project is open again", [a, b]); same_places("the project is open again")
    # a document with a question that somebody put aside
    for r in (a, b):
        for where in ("projects/OPEN", f"issues/{issue}"):
            doc = r.ok("POST", f"/api/v1/{where}/artifacts", {"name": f"gone-{r.seat}-{where[0]}.md", "content": "# G\n\nStep.\n"}, ALICE)["artifact"]; slug = doc["id"]; fields = {"anchor": {"artifact": doc["slug"], "quote": "Step"}} if where[0] == "i" else {}
            t = ask("On it?", P["issue"] if where[0] == "i" else f"artifacts/{slug}", rig=r, **fields); snooze(r, "remove", BOB, t, until()); code, raw = r.send("DELETE", f"/api/v1/artifacts/{slug}", None, ALICE); print(f"       {r.seat} removes a document of {where} with a question put aside: {code} {json.loads(raw).get('code') if raw.startswith('{') else raw[:80]}")
    truth("after the tries to remove a document", [a, b]); same_places("after the tries to remove a document"); check("no write was refused or took over 3 s since", not refused, "\n       ".join(map(str, refused[:6])))
    logged = [(r.seat, l) for r in (a, b) for l in r.errors()]; check("no server logged an error", not logged, logged[:4])
finally:
    for r in (b, a):
        if r:
            try: r.stop()
            except Exception: pass
    sql(ADMIN, f"drop database if exists tester_10516_{name} with (force)")
print(f"last: {len(bad)} failed"); sys.exit(1 if bad else 0)
