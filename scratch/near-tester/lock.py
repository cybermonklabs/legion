"""Does a comment on an issue wait for a snooze in it that waits for the lock of the project? lock.py <older server> <newer server> <name>"""
import os, sys
here = os.path.dirname(os.path.abspath(__file__)); text = open(os.path.join(here, "last.py")).read()
exec(compile(text[:text.index("\na = Rig(old, name, loosen=False); a.seat")], "last.py", "exec"))
a = Rig(old, name, loosen=False); a.seat = "older"; base = a; b = None; took = []
HOLD = 4
try:
    a.people(); issue = a.issue["OPEN"]; [a.ok("GET", "/api/v2/me/inbox", None, who) for who in (EVE, FAY)]
    second = a.ok("POST", "/api/v1/issues", {"project": "OPEN", "title": "The second list", "force": True}, ALICE)["key"]; P = {"issue": f"issues/{issue}", "second": f"issues/{second}"}; asks = {}
    def ask(text, place="issue", rig=None, by=ALICE, **fields):
        made = (rig or a).ok("POST", f"/api/v2/{P[place]}/asks", {"question": text, "force": True, **fields}, by)["id"]; asks[made] = P[place]; return made
    a.filled(); b = Rig(new, name, loosen=False, fresh=False); b.seat = "newer"; b.issue, b.doc = a.issue, a.doc
    for one in (a, b):
        for says in (a, b):
            t1, t2 = ask(f"Row {one.seat} {says.seat}?"), ask(f"Project {one.seat} {says.seat}?", "second"); snooze(one, "lock", BOB, t1, until()); done = {}
            def timed(key, rig, *args):
                at = time.monotonic(); code, raw = rig.send(*args); done[key] = (code, round(time.monotonic() - at, 2))
            holder, watch = Session(a), Session(a); holder.do("begin"); holder.one(f"select 'held' from user_threads where login = '{BOB}' and thread_id = '{t1}' for update")
            first = threading.Thread(target=timed, args=("the snooze that waits at the row and holds the project", a, "PATCH", f"/api/v2/me/marks/ask/{t1}", {"snoozed_until": until()}, BOB)); first.start(); time.sleep(.7)
            then = threading.Thread(target=timed, args=("the snooze in the second issue", one, "PATCH", f"/api/v2/me/marks/ask/{t2}", {"snoozed_until": until()}, CAROL)); then.start(); time.sleep(.7); print("       waits now:", watch.one(BLOCKED)[:420])
            holder.p.stdin.write(f"select pg_sleep({HOLD});\ncommit;\n"); holder.p.stdin.flush(); timed("a comment in the second issue", says, "POST", f"/api/v2/{P['second']}/comments", {"body": "Just a word"}, ALICE)
            holder.p.stdout.readline(); first.join(); then.join(); holder.end(); watch.end(); check(f"{one.seat} snoozes, {says.seat} comments: all three are taken", all(200 <= v[0] < 300 for v in done.values()), done); print("      ", json.dumps(done))
finally:
    for r in (b, a):
        if r:
            try: r.stop()
            except Exception: pass
    sql(ADMIN, f"drop database if exists tester_10516_{name} with (force)")
print(f"lock: {len(bad)} failed"); sys.exit(1 if bad else 0)
