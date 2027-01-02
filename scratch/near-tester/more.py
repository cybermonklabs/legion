"""What shared.py could not see: a first mention of a person who only put a question aside, marks on threads and agents held to the drive's own list,
a snooze or its end that meets a mention, both builds on one list of pins, the older build alone on the new schema, push, and the head started again without the old places.
more.py <older server> <newer server> <name>"""
import base64, os, secrets, sys
here = os.path.dirname(os.path.abspath(__file__)); text = open(os.path.join(here, "shared.py")).read()
exec(compile(text[:text.index("a = Rig(old, name, loosen=False)")], "shared.py", "exec"))

pushed = []
class Receiver(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_POST(self): self.rfile.read(int(self.headers.get("Content-Length") or 0)); pushed.append(time.monotonic()); self.send_response(201); self.send_header("Content-Length", "0"); self.end_headers()
receiver = ThreadingHTTPServer(("127.0.0.1", 0), Receiver); threading.Thread(target=receiver.serve_forever, daemon=True).start(); PUSH = f"http://127.0.0.1:{receiver.server_port}"
key = os.path.join(os.environ["TMPDIR"], "push-key"); open(key, "w").write(base64.urlsafe_b64encode(b"\x01" + secrets.token_bytes(31)).decode().rstrip("=")); os.chmod(key, 0o600)
os.environ["RIG_ENV"] = json.dumps({"DISPATCH_PUSH_VAPID_KEY_FILE": key, "DISPATCH_PUSH_ENDPOINT_ORIGINS": PUSH})

def asks_of_agents(r, who): return r.send("GET", "/api/v2/agents?include=asks", None, who)
told, agent = {}, {}
def threads_hold(label, rigs, quiet=False):
    """Each thread of the drive's list on each server: read, unread, dismissed, and the agent's read time and pin."""
    wrong = []
    for r in rigs:
        for who in {w for w, _ in told}:
            marks = marks_of(r, who, "thread"); unread = json.dumps(r.ok("GET", "/api/v2/me/threads?kind=reply&state=unread&limit=100", None, who)); gone = json.dumps(r.ok("GET", "/api/v2/me/threads?kind=reply&state=dismissed&limit=100", None, who))
            for (w, t), state in told.items():
                if w != who: continue
                got = (t in unread, t in gone, marks.get(t, {}).get("dismissed"))
                if got != {"unread": (True, False, False), "read": (False, False, False), "dismissed": (False, True, True)}[state]: wrong.append((r.seat, who, t, state, "got unread, listed as dismissed, mark", got))
        for who, want in agent.items():
            s = r.ok("GET", "/api/v1/me/agents/state", None, who).get("s1") or {}
            if bool(s.get("pinned_at")) != want["pinned"] or not s.get("read_through") or moment(s["read_through"]) != moment(want["read_through"]): wrong.append((r.seat, who, "the agent", {k: s.get(k) for k in ("pinned_at", "read_through")}, want))
    if quiet: return wrong
    return check(f"{label}: {len(told)} threads and {len(agent)} agents stand on both servers as they were marked", not wrong, "\n       ".join(map(str, wrong[:5])))

def pushes(writer, sender, a, ask, lapse):
    """Bob's browser takes push. A question that waits on him is sent, a snooze takes it back, and its end sends it again."""
    def until_(what, holds, seconds=100):
        began = time.monotonic()
        while time.monotonic() - began < seconds:
            if holds(): return round(time.monotonic() - began, 1)
            time.sleep(.25)
        return None
    waits = lambda: a.sql("select count(*) from push_waits where login = :'l' and ask_id = :'a'", l=BOB, a=t) == "1"
    n = len(pushed); t = ask(f"Push {writer.seat} {sender} {lapse}?", rig=writer, asked_of=BOB); sent = until_("sent", lambda: len(pushed) > n and waits())
    snooze(writer, "push", BOB, t, until(1 / 45) if lapse else until()); back = until_("taken back", lambda: not waits()); n = len(pushed); time.sleep(4); calm = len(pushed) == n
    if not lapse: snooze(writer, "push", BOB, t, None)
    again = until_("again", lambda: len(pushed) > n and waits(), 200)
    check(f"push, {writer.seat} writes and {sender} sends{', the snooze ends by itself' if lapse else ''}: a question that waits is pushed, a snooze withholds it, and its end pushes it again", sent is not None and back is not None and calm and again is not None, f"sent {sent}, taken back {back}, calm {calm}, again {again}")
    print(f"       sent after {sent} s, taken back after {back} s, pushed again after {again} s"); snooze(writer, "push", BOB, t, until())

a = Rig(old, name, loosen=False); a.seat = "older"; base = a; b = None
try:
    a.people(); issue = a.issue["OPEN"]; [a.ok("GET", "/api/v2/me/inbox", None, who) for who in (EVE, FAY)]
    base.second = a.ok("POST", "/api/v1/issues", {"project": "OPEN", "title": "The second list", "force": True}, ALICE)["key"]; P = {"issue": f"issues/{issue}", "document": f"artifacts/{a.doc}"}; asks = {}
    def ask(text, place="issue", rig=None, **fields):
        made = (rig or a).ok("POST", f"/api/v2/{P[place]}/asks", {"question": text, "force": True, **fields}, ALICE)["id"]; asks[made] = P[place]; return made
    a.filled(); b = Rig(new, name, loosen=False, fresh=False); b.seat = "newer"; b.issue, b.doc, b.second = a.issue, a.doc, base.second
    if sys.argv[4:] == ["meet"]:
        for turn in range(3):
            for one in (a, b):
                for r in (a, b):
                    for act in ("end", "replace"):
                        for first in ("mention", "mark"): w = beside(a, one, r, act, first, ask); check(f"meeting {turn}: {one.seat} marks, {r.seat} mentions, {act}, {first} first: row held {meetings[-1][0]:.2f} s, both ended {meetings[-1][1]:.2f} s after it, the last wait ended {meetings[-1][2]:.2f} s after it", not w, w)
        print("the longest wait after the row was free:", max(meetings, key=lambda m: m[2]))
        for one in (a, b):
            began = len(refused); kept = list(bad); w = beside(a, one, a, "end", "mark", ask, hold=11); said = [r for r in refused[began:] if r[2] == "snooze"]; bad[:] = kept
            print(f"CONTROL: the drive holds the row 11 s, {one.seat} ends the snooze: held {meetings[-1][0]:.2f} s, both ended {meetings[-1][1]:.2f} s after it; the end of the snooze got", [x[-2:] if len(x) > 7 else x[-1:] for x in said]); print("       its log:", [l[:330] for l in one.errors()[-1:]])
        raise SystemExit(1 if bad else 0)
    for one, other, seat in ((a, b, "the older build"), (b, a, "the head")):
        # a first mention, where the person has a snooze and no part
        wrong = []
        for names in (a, b):
            for place in P:
                t = ask(f"First {seat} {names.seat} {place}?", place); snooze(one, "more", BOB, t, until()); alone = a.row(BOB, t); listed_before = [t in json.dumps(r.ok("GET", "/api/v2/me/threads?kind=reply,agent&state=inbox&limit=100", None, BOB)) for r in (a, b)]
                say(names, "more", ALICE, t, P[place], "Do you know,", (BOB,)); row = a.row(BOB, t)
                lists = [(t in json.dumps(r.ok("GET", "/api/v2/me/threads?kind=reply&state=unread&limit=100", None, BOB)), any(i.get("thread", {}).get("thread_id") == t for i in r.ok("GET", "/api/v2/me/inbox", None, BOB)["items"]), marks_of(r, BOB, "ask").get(t, {}).get("snoozed_until") is not None) for r in (a, b)]
                if not (alone and alone["read_through"] is None and listed_before == [False, False] and row["unread"] and row["snoozed_until"] == alone["snoozed_until"] and lists == [(True, True, True)] * 2): wrong.append((names.seat, place, alone, listed_before, row, lists))
        check(f"{seat} puts a question aside in which Bob has no part: it lists no thread, and the first mention through either build gives an unread thread in both Inboxes and keeps the snooze, 4 questions", not wrong, "\n       ".join(map(str, wrong[:2])))
        # marks on threads and the agent against the drive's list
        made = {}
        for state in ("unread", "read", "dismissed"):
            root = a.comment(BOB, f"{seat} {state}")["id"]; a.comment(ALICE, "A reply", reply_to=root); made[state] = root; told[BOB, root] = "unread"
        threads_hold(f"{seat}: three new threads", [a, b])
        write(one, "more", "read a thread", "PATCH", f"/api/v2/me/marks/thread/{made['read']}", {"read_through": a.now()}, BOB); told[BOB, made["read"]] = "read"
        write(one, "more", "dismiss a thread", "PATCH", f"/api/v2/me/marks/thread/{made['dismissed']}", {"dismissed": True, "version": a.row(BOB, made["dismissed"])["version"]}, BOB); told[BOB, made["dismissed"]] = "dismissed"
        a.talk(BOB, f"Hello {seat}"); at = a.now(); write(one, "more", "the agent's state", "PUT", "/api/v1/me/agents/s1/state", {"read_through": at, "pinned": one is b}, BOB); agent[BOB] = {"read_through": at, "pinned": one is b}
        threads_hold(f"{seat} marks one read, one dismissed, and the agent read and {'pinned' if one is b else 'not pinned'}", [a, b])
        at = a.now(); write(one, "more", "the agent's state", "PUT", "/api/v1/me/agents/s1/state", {"read_through": at, "pinned": one is a}, BOB); agent[BOB] = {"read_through": at, "pinned": one is a}
        a.comment(ALICE, "One more", reply_to=made["read"]); told[BOB, made["read"]] = "unread"; write(one, "more", "restore a thread", "PATCH", f"/api/v2/me/marks/thread/{made['dismissed']}", {"dismissed": False}, BOB); told[BOB, made["dismissed"]] = "read"
        threads_hold(f"{seat} puts the dismissed thread back, a new reply comes, and the pin turns", [a, b])
        for who in (ALICE, BOB):
            x, y = asks_of_agents(a, who), asks_of_agents(b, who); check(f"{seat}: both list the agents with their questions alike for {who.split('@')[0]}", x[0] == y[0] == 200 and json.loads(x[1]).get("items", x[1]) == json.loads(y[1]).get("items", y[1]), (x, y))
        # a snooze, a later one and its end in threads of each kind, and where each meets a mention
        q = {}
        for state in ("unread", "read", "dismissed"):
            q[state] = t = ask(f"{seat} part {state}?"); say(a, "more", BOB, t, P["issue"], "I am in"); a.comment(ALICE, "Good", ask_id=t)
            if state == "read": a.ok("PATCH", f"/api/v2/me/marks/thread/{t}", {"read_through": a.now()}, BOB)
        parts_stay(one, seat, a, q)
        wrong = [w for r in (a, b) for act in ("end", "replace") for first in ("mention", "mark") for w in beside(a, one, r, act, first, ask)]
        check(f"{seat}: a snooze or its end that meets a mention of the same person: the mention gives the part, and both places hold what was answered, 8 meetings", not wrong, "\n       ".join(map(str, wrong[:3])))
        truth(f"{seat}: after all of this", [a, b])
    check("no write was refused or took over 3 s", not refused, "\n       ".join(map(str, refused[:6]))); refused = []
    # both builds on one list of pins
    ends = time.monotonic() + 5
    def both_pin(rig, n):
        while time.monotonic() < ends: write(rig, "one list", "pins", "PATCH", f"/api/v2/me/marks/issue/{issue}", {"pinned_items": [f"pinned_items:comment:{rig.seat}{n}{random.randint(0, 9999)}"] * random.randint(0, 1)}, DAVE)
    crew = [threading.Thread(target=both_pin, args=(r, n)) for r in (a, b) for n in range(3)]; [t.start() for t in crew]; [t.join() for t in crew]
    got = [r.ok("GET", "/api/v1/me/state", None, DAVE)[issue]["dismissed"] for r in (a, b)]; check("both builds write one list of pins at once: both show the same list, and both columns are equal", got[0] == got[1] and a.sql("select count(*) from user_issue_state where pinned_items is distinct from dismissed") == "0" and not refused, (got, refused[:3]))
    # push: each build as the one that sends
    def subscribe(r):
        h = {"Content-Type": "application/json", "X-Dispatch-User": BOB, "Origin": r.base}
        body = {"endpoint": PUSH + "/bob", "keys": {"p256dh": "BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU", "auth": "AAECAwQFBgcICQoLDA0ODw"}, "device_label": "Tester"}
        with urllib.request.urlopen(urllib.request.Request(r.base + "/api/v2/me/push-subscriptions", method="POST", headers=h, data=json.dumps(body).encode()), timeout=30) as got: return got.status
    a.stop(); check("Bob's browser turns push on", subscribe(b) == 200)
    ask_b = lambda text, rig=None, **f: ask(text, rig=b, **f)
    pushes(b, "the head", b, ask_b, False); pushes(b, "the head", b, ask_b, True)
    a.start(); pushes(a, "the head", b, ask, False)
    b.stop(); time.sleep(8)
    # the older build alone on the new schema
    alone = {s: ask(f"Alone {s}?") for s in ("set", "moved", "ended")}
    for t in alone.values(): snooze(a, "the older build alone", BOB, t, until())
    snooze(a, "the older build alone", BOB, alone["moved"], until()); snooze(a, "the older build alone", BOB, alone["ended"], None); pin(a, "the older build alone", BOB, issue, ["pinned_items:comment:older alone"])
    pushes(a, "the older build", a, ask, False); b.start(); pushes(b, "the older build", a, ask, False)
    truth("the older build alone on the new schema, and the head back", [a, b]); threads_hold("the older build alone on the new schema, and the head back", [a, b])
    check("no write was refused or took over 3 s since", not refused, "\n       ".join(map(str, refused[:6]))); refused = []
    # controls of the new comparisons
    def undone(what, undo, redo): b.sql(undo); said = threads_hold("", [a, b], quiet=True); b.sql(redo); check(f"CONTROL: {what}: the comparison fails", bool(said)); print("       it says:", str(said[:1])[:260])
    gone = next(t for (w, t), s in told.items() if s == "read"); told[BOB, gone] = "dismissed"; write(b, "control", "dismiss a thread", "PATCH", f"/api/v2/me/marks/thread/{gone}", {"dismissed": True, "version": a.row(BOB, gone)["version"]}, BOB); threads_hold("one dismissed for the controls", [a, b])
    undone("a dismissal that was answered and not stored", f"create table kept as select dismissed_at from user_threads where login = '{BOB}' and thread_id = '{gone}'; update user_threads set dismissed_at = null where login = '{BOB}' and thread_id = '{gone}'", f"update user_threads set dismissed_at = (select dismissed_at from kept) where login = '{BOB}' and thread_id = '{gone}'; drop table kept")
    write(b, "control", "the agent's state", "PUT", "/api/v1/me/agents/s1/state", {"pinned": True}, BOB); agent[BOB]["pinned"] = True
    undone("an agent's pin that was answered and not stored", "create table kept as table user_agent_pin; delete from user_agent_pin", "insert into user_agent_pin select * from kept; drop table kept"); threads_hold("repaired", [a, b])
    def broken(what, old_text, new_text, act):
        whole = b.sql("select pg_get_functiondef('public.user_ask_snooze_moves_to_threads()'::regprocedure)")
        if whole.count(old_text) != 1: return check(f"CONTROL: {what}: the text stands once", False, whole.count(old_text))
        b.sql(whole.replace(old_text, new_text)); import io, contextlib; quiet = io.StringIO(); kept = list(bad)
        try:
            with contextlib.redirect_stdout(quiet): failed = act()
        finally: b.sql(whole)
        bad[:] = kept; check(f"CONTROL: {what}: the same check fails", bool(failed), quiet.getvalue()[:900])
    def stays(): n = len(bad); parts_stay(a, "control", a, {"dismissed": q["dismissed"]}); return len(bad) > n
    broken("the older build's end of a snooze also clears the dismissal", "update user_threads set snoozed_until = null", "update user_threads set snoozed_until = null, dismissed_at = null", stays)
    broken("the older build's snooze also clears the dismissal", "do update set snoozed_until = excluded.snoozed_until", "do update set snoozed_until = excluded.snoozed_until, dismissed_at = null", stays)
    broken("the older build's end of a snooze looks only once", "    delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null;\n    update user_threads",
           "    if exists (select from user_threads where login = old.login and thread_id = old.ask_id and read_through is null) then delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null; return null; end if;\n    update user_threads",
           lambda: beside(a, a, b, "end", "mention", ask))
    logged = [(r.seat, l) for r in (a, b) for l in r.errors()]; check("no server logged an error", not logged, logged[:4])
    # the old places go, and the head starts again
    refused = []
    a.stop(); b.sql("update user_threads set snoozed_until = null where snoozed_until is not null and not exists (select from user_ask_snooze o where (o.login, o.ask_id) = (login, thread_id))"); held = {who: reads(b, who) for who in PEOPLE[:5]}; b.stop()
    b.sql("begin; drop function user_threads_snooze_states_old() cascade; drop function user_ask_snooze_moves_to_threads() cascade; drop function user_issue_state_pins_agree() cascade; drop table user_ask_snooze; alter table user_issue_state drop column dismissed; commit"); b.start()
    for who in PEOPLE[:5]: now = reads(b, who); check(f"with the old places gone and the head started again, it answers {who.split('@')[0]} as before", now == held[who], differing(now, held[who]))
    t = ask("After the end?", rig=b); snooze(b, "gone", BOB, t, until()); pin(b, "gone", BOB, issue, ["pinned_items:comment:gone"]); m = marks_of(b, BOB, "ask").get(t, {}).get("snoozed_until"); p = b.ok("GET", "/api/v1/me/state", None, BOB)[issue]["dismissed"]
    check("and it still takes a snooze and a pin", m and moment(m) == moment(snoozes[BOB, t]) and p == ["pinned_items:comment:gone"] and not refused, (m, p, refused[:3]))
finally:
    for r in (b, a):
        if r:
            try: r.stop()
            except Exception: pass
    sql(ADMIN, f"drop database if exists tester_10516_{name} with (force)")
print(f"more: {len(bad)} failed"); sys.exit(1 if bad else 0)
