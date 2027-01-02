"""c-two-builds: the build before and the head on one database, through the migrations. The drive keeps its own list of every mark that a server
took, and holds both builds and both places to that list, so a mark that both builds lost counts as lost.
shared.py <older server> <newer server> <name>
"""
import itertools, json, random, sys, threading, time
from datetime import datetime, timedelta, timezone
from rig import *

old, new, name = sys.argv[1:4]
bad, refused, slowest, counts, lock = [], [], {}, {}, threading.Lock()
EVE, FAY = "eve@example.com", "fay@example.com"
PEOPLE = (ALICE, BOB, CAROL, DAVE, EVE, FAY)
snoozes, pins, parts = {}, {}, set()
SECONDS = float(os.environ.get("CROWD_SECONDS", "40"))


def check(label, ok, detail=""):
    print(("ok   " if ok else "FAIL ") + label + ("" if ok else "\n       " + str(detail)[:1800]), flush=True)
    if not ok: bad.append(label)
    return ok
def link(who): return f"[@{who.split('@')[0].title()}](dispatch://person/{who})"
def moment(text): return datetime.fromisoformat(text.replace("Z", "+00:00")).astimezone(timezone.utc)
def until(hours=None): return (datetime.now(timezone.utc) + timedelta(seconds=random.randint(3600 * 3, 3600 * 90) if hours is None else hours * 3600)).strftime("%Y-%m-%dT%H:%M:%SZ")


def write(rig, phase, what, method, path, body, who, allow=()):
    at = time.monotonic()
    try: code, raw = rig.send(method, path, body, who)
    except Exception as e: code, raw = 0, repr(e)
    took = time.monotonic() - at; key = (phase, rig.seat, what)
    with lock:
        counts.setdefault(key, []).append(took)
        if code not in allow and not 200 <= code < 300: refused.append((*key, method, path, json.dumps(body)[:160], who, code, raw[:260]))
        if took > 3: refused.append((*key, method, path, f"{took:.1f} s"))
    return code, raw


def snooze(rig, phase, who, ask, when, what="snooze"):
    code, _ = write(rig, phase, what, "PATCH", f"/api/v2/me/marks/ask/{ask}", {"snoozed_until": when}, who)
    if code == 200: snoozes[who, ask] = when
def several(rig, phase, who, wanted):
    code, _ = write(rig, phase, "several snoozes", "PATCH", "/api/v2/me/marks", {"items": [{"kind": "ask", "id": a, "snoozed_until": w} for a, w in wanted.items()]}, who)
    if code == 200: snoozes.update({(who, a): w for a, w in wanted.items()})
def pin(rig, phase, who, issue, items, route=0):
    method, path, body = (("PUT", f"/api/v1/me/issues/{issue}/state", {"dismissed": items}), ("PATCH", f"/api/v2/me/marks/issue/{issue}", {"pinned_items": items}))[route]
    code, _ = write(rig, phase, "pins", method, path, body, who)
    if code == 200: pins[who, issue] = items
def say(rig, phase, who, ask, place, text, people=()):
    code, _ = write(rig, phase, "mention" if people else "comment", "POST", f"/api/v2/{place}/comments", {"body": text + " " + " ".join(link(p) for p in people), "ask_id": ask}, who)
    if code == 201:
        with lock:
            if who: parts.add((who, ask))
            parts.update((p, ask) for p in people if p != who)


def marks_of(rig, who, kind):
    found, offset = {}, 0
    while True:
        page = rig.ok("GET", f"/api/v2/me/marks?kind={kind}&limit=100&offset={offset}", None, who); found.update({m["id"]: m for m in page["items"]}); offset += 100
        if offset >= page["total"]: return found


def truth(label, rigs, newer=True):
    """Each server and each place against the list of the drive."""
    wrong = []
    for rig in rigs:
        for who in PEOPLE:
            shown = {a: moment(m["snoozed_until"]) for a, m in marks_of(rig, who, "ask").items()}; want = {a: moment(w) for (p, a), w in snoozes.items() if p == who and w}
            if shown != want: wrong.append((rig.seat, who, "snoozes", {k: (str(shown.get(k)), str(want.get(k))) for k in shown.keys() | want.keys() if shown.get(k) != want.get(k)}))
            states = rig.ok("GET", "/api/v1/me/state", None, who); got = {k: v["dismissed"] for k, v in states.items()}
            for (p, issue), items in pins.items():
                if p == who and got.get(issue) != items: wrong.append((rig.seat, who, "pins of " + issue, got.get(issue), items))
    places = {"user_ask_snooze": "select login || ' ' || ask_id || ' ' || extract(epoch from snoozed_until)::bigint from user_ask_snooze"}
    if newer: places["user_threads"] = "select login || ' ' || thread_id || ' ' || extract(epoch from snoozed_until)::bigint from user_threads where snoozed_until is not null"
    want = {f"{p} {a} {int(moment(w).timestamp())}" for (p, a), w in snoozes.items() if w}
    for place, query in places.items():
        held = set(filter(None, rigs[0].sql(query).split("\n")))
        if held != want: wrong.append((place, "has alone", sorted(held - want)[:5], "lacks", sorted(want - held)[:5]))
    if newer:
        odd = rigs[0].sql("select count(*) from user_issue_state where pinned_items is distinct from dismissed")
        if odd != "0": wrong.append(("user_issue_state", "rows whose two columns differ", odd))
    if parts:
        held = set(filter(None, rigs[0].sql("select login || ' ' || thread_id from user_threads where read_through is not null and kind = 'ask'").split("\n")))
        lost = {f"{p} {a}" for p, a in parts} - held
        if lost: wrong.append(("people who wrote or were named and have no part", sorted(lost)[:5]))
        extra = {h for h in held if h.split(" ")[0] in (EVE,)}
        if extra: wrong.append(("Eve only put questions aside, and has a part in", sorted(extra)[:5]))
    return check(f"{label}: every mark that a server took stands in {' and '.join(r.seat for r in rigs)} and in {' and '.join(places)}: {sum(1 for w in snoozes.values() if w)} snoozes, {len(pins)} lists of pins, {len(parts)} parts", not wrong, "\n       ".join(map(str, wrong[:6])))


LEAVE_OUT = set(sys.argv[4:])      # names of fields that another change adds between the two builds
def without(body):
    if isinstance(body, dict): return {k: without(v) for k, v in body.items() if k not in LEAVE_OUT}
    return [without(v) for v in body] if isinstance(body, list) else body
asks = {}          # id -> place
def reads(rig, who):
    out = {}
    paths = ["/api/v2/me/inbox", "/api/v2/me/inbox?shape=counts", "/api/v1/inbox", "/api/v2/me/marks?limit=100", "/api/v1/me/state", "/api/v1/me/agents/state", "/api/v2/me/asks/waiting-count", "/api/v2/projects/OPEN/asks/waiting-count", "/api/v2/me/asks/by-session", "/api/v2/me/answers"]
    paths += [f"/api/v2/me/marks?kind={k}&limit=100" for k in ("issue", "agent", "document", "thread", "message", "ask")] + [f"/api/v2/me/threads?kind=reply,agent&state={s}" for s in ("unread", "inbox", "dismissed")]
    for p in paths:
        code, raw = rig.send("GET", p, None, who); body = json.loads(raw) if raw else None
        if isinstance(body, dict): body.pop("as_of", None); body.pop("as_of_event", None)
        if LEAVE_OUT: body = without(body)
        out[p] = (code, body)
    return out
def listed(rig, who, ask):
    """The Inbox lists a question that is put aside with its time, and filters none: 'absent', None, or the time."""
    found = [i["ask"] for i in rig.ok("GET", "/api/v2/me/inbox", None, who)["items"] if i.get("kind") == "ask" and i["ask"]["id"] == ask]
    return "absent" if not found else found[0]["snoozed_until"] and moment(found[0]["snoozed_until"])
def apart(x, y, at=""):
    """Every place where two answers differ, each with both values."""
    if isinstance(x, dict) and isinstance(y, dict):
        for k in sorted(x.keys() | y.keys()):
            if k not in x or k not in y: yield f"{at}/{k}", x.get(k, "(none)"), y.get(k, "(none)")
            else: yield from apart(x[k], y[k], f"{at}/{k}")
    elif isinstance(x, (list, tuple)) and isinstance(y, (list, tuple)):
        if len(x) != len(y): yield f"{at} length", len(x), len(y)
        for n, (p, q) in enumerate(zip(x, y)): yield from apart(p, q, f"{at}/{n}")
    elif x != y: yield at, x, y
def differing(x, y):
    found = {}
    for place, p, q in apart(x, y): found.setdefault(re.sub(r"/\d+(?=/|$| )", "/*", place), []).append((p, q))
    return "\n       ".join(f"{place}: {len(v)} times, first {json.dumps(v[0][0])[:160]} <> {json.dumps(v[0][1])[:160]}" for place, v in found.items())
def alike(label, a, b):
    for who in PEOPLE[:5]:
        x, y = reads(a, who), reads(b, who)
        check(f"{label}: both servers answer {who.split('@')[0]} alike in {len(x)} reads, each 200", x == y and all(v[0] == 200 for v in x.values()), differing(x, y) or [(p, v) for p, v in x.items() if v[0] != 200][:3])


def crowd(phase, rigs, stop, seconds=None):
    """Writers that each own their rows, so the last answer of each says what must stand, beside others that write the same rows for other reasons."""
    ends = time.monotonic() + seconds if seconds else None; running = lambda: not stop.is_set() and (ends is None or time.monotonic() < ends)
    pool = list(asks); crew = []
    def own(n, rig, who, mine):
        r = random.Random(f"{phase}{n}")
        while running():
            if r.random() < .5: snooze(rig, phase, who, r.choice(mine), r.choice((None, until(), until())))
            else: several(rig, phase, who, {a: r.choice((None, until(), until())) for a in r.sample(mine, min(len(mine), 3))})
    def same(n, rig, who, ask):      # two servers write one row: the end is one of the two, and equal in both places
        while running(): write(rig, phase, "snooze of one row by both", "PATCH", f"/api/v2/me/marks/ask/{ask}", {"snoozed_until": random.choice((None, until()))}, who)
    def talk(n, rig):
        r = random.Random(f"t{phase}{n}")
        while running():
            ask = r.choice(pool)
            if r.random() < .5: say(rig, phase, r.choice((BOB, CAROL)), ask, asks[ask], f"I say {n}")
            else: say(rig, phase, r.choice((ALICE, DAVE, None)), ask, asks[ask], f"Look {n}", r.choice(((BOB,), (CAROL,), (BOB, CAROL, FAY))))
    def reader(n, rig, who):
        r = random.Random(f"r{phase}{n}")
        while running():
            ask = r.choice(pool); kind = r.randrange(5)
            if kind == 0: write(rig, phase, "read a thread", "PATCH", f"/api/v2/me/marks/thread/{ask}", {"read_through": datetime.now(timezone.utc).isoformat()}, who)
            elif kind == 1:
                shown = json.loads(rig.send("GET", "/api/v2/me/threads?kind=reply&state=inbox", None, who)[1]).get("items", [])
                for t in shown[:3]: write(rig, phase, "dismiss a thread", "PATCH", f"/api/v2/me/marks/thread/{t['thread_id']}", {"dismissed": True, "version": t["version"]}, who)
            elif kind == 2: write(rig, phase, "restore a thread", "PATCH", f"/api/v2/me/marks/thread/{ask}", {"dismissed": False}, who)
            elif kind == 3: write(rig, phase, "read the Inbox", "POST", "/api/v1/me/inbox/read", {"read_through": datetime.now(timezone.utc).isoformat()}, who)
            else: write(rig, phase, "see the Inbox", "GET", "/api/v2/me/inbox", None, who)
    def answers(n, rig):
        k = 0
        while running():
            k += 1; place = f"issues/{base.issue['OPEN']}" if k % 2 else f"artifacts/{base.doc}"
            code, raw = write(rig, phase, "ask", "POST", f"/api/v2/{place}/asks", {"question": f"Short {n} {k}?", "force": True, "asked_of": BOB}, ALICE)
            if code != 201: continue
            ask = json.loads(raw)["id"]
            jobs = [threading.Thread(target=snooze, args=(rig if k % 3 else rigs[-1 - rigs.index(rig)], phase, BOB, ask, until())), threading.Thread(target=write, args=(rig, phase, "answer", "POST", f"/api/v1/asks/{ask}/answer", {"text": f"Yes {link(CAROL)}", "expected_edited_at": None}, BOB))]
            for j in jobs: j.start()
            for j in jobs: j.join()
            with lock: parts.add((BOB, ask)); parts.add((CAROL, ask))
    def pinner(n, rig, who, issue):
        r = random.Random(f"p{phase}{n}")
        while running(): pin(rig, phase, who, issue, r.choice(([], [f"pinned_items:comment:{r.randint(0, 99)}"], [f"pinned_items:ask:{r.randint(0, 99)}", "pinned_items:comment:z"])), r.randrange(2)); time.sleep(.01)
    def edits(n, rig):
        k = 0
        while running():
            k += 1; ask = random.choice(pool)
            write(rig, phase, "edit a question", "PATCH", f"/api/v2/asks/{ask}", {"question": f"Question {n} {k}, now?"}, ALICE, allow=(409,)); time.sleep(.05)
    seats = len(rigs); thirds = [pool[i::4] for i in range(4)]; jobs = []
    for n, (who, mine) in enumerate([(BOB, thirds[0]), (BOB, thirds[1]), (CAROL, thirds[0]), (CAROL, thirds[1]), (EVE, thirds[0]), (EVE, thirds[1]), (ALICE, thirds[2]), (DAVE, thirds[2])]): jobs.append((own, n, rigs[n % seats], who, mine))
    for n in range(4): jobs.append((talk, n, rigs[n % seats]))
    for n, who in enumerate((BOB, CAROL, EVE, BOB)): jobs.append((reader, n, rigs[n % seats], who))
    for n in range(2): jobs.append((answers, n, rigs[n % seats])); jobs.append((edits, n, rigs[n % seats]))
    for n, who in enumerate((BOB, CAROL, BOB, CAROL)): jobs.append((pinner, n, rigs[n % seats], who, base.issue["OPEN"] if n < 2 else base.second))
    for n in range(2): jobs.append((same, n, rigs[n % seats], DAVE, contested))
    crew = [threading.Thread(target=j[0], args=j[1:]) for j in jobs]
    for t in crew: t.start()
    return crew
def settle(rig):   # the contested row: take what stands
    held = rig.sql("select coalesce(to_char(max(snoozed_until) at time zone 'utc', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"'), '') from user_ask_snooze where login = :'l' and ask_id = :'a'", l=DAVE, a=contested); snoozes[DAVE, contested] = held or None


def but_the_snooze(row): return row and {k: v for k, v in row.items() if k != "snoozed_until"}
def parts_stay(rig, seat, a, questions):
    """A snooze, a later one and its end, each through one build, in a thread that Bob read, has not read and dismissed."""
    for state, t in questions.items():
        snooze(rig, "parts stay", BOB, t, None); row = a.row(BOB, t)
        if state == "dismissed" and not row["dismissed_at"]: write(rig, "parts stay", "dismiss", "PATCH", f"/api/v2/me/marks/thread/{t}", {"dismissed": True, "version": row["version"]}, BOB)
        was = a.row(BOB, t); steps = []
        for when in (until(), until(), None): snooze(rig, "parts stay", BOB, t, when); steps.append(a.row(BOB, t))
        check(f"{seat}: a snooze, another and its end leave a thread that Bob has {state} as it was", bool(was["read_through"]) and bool(was["dismissed_at"]) == (state == "dismissed") and all(but_the_snooze(s) == but_the_snooze(was) for s in steps)
              and [s["snoozed_until"] is not None for s in steps] == [True, True, False], (was, steps))
class Session:
    """One lasting psql session: a new psql for each look takes seconds on a busy machine."""
    def __init__(self, rig):
        self.p = subprocess.Popen(["psql", rig.dsn, "-XqAt", "-v", "ON_ERROR_STOP=1"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)
    def one(self, q): self.p.stdin.write(q.rstrip(";") + ";\n"); self.p.stdin.flush(); return self.p.stdout.readline().strip()
    def do(self, q): self.p.stdin.write(q.rstrip(";") + ";\n\\echo done\n"); self.p.stdin.flush(); assert self.p.stdout.readline().strip() == "done"
    def end(self): self.p.stdin.write("\\q\n"); self.p.stdin.flush(); self.p.wait(30)
WAITING = "select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'"
BLOCKED = "select coalesce(json_agg(json_build_object('pid', pid, 'by', pg_blocking_pids(pid), 'since', round(extract(epoch from clock_timestamp() - query_start)::numeric, 2), 'query', left(regexp_replace(query, '\\s+', ' ', 'g'), 110)))::text, '[]') from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'"
meetings = []
def beside(a, one, other, act, first, ask, hold=0):
    """Bob's snooze alone, and then at one moment (the second of two writes of one server may wait inside that server, so what counts is that neither has its answer while the row is held): through one build a later snooze or its end, and through another a comment that names him. Both queue at a row that the drive holds, in the order given. Returns what is wrong."""
    t = ask(f"Beside {one.seat} {other.seat} {act} {first}?"); snooze(one, "beside a mention", BOB, t, until()); n = len(refused); holder, watch = Session(a), Session(a)
    holder.do("begin"); got = holder.one(f"select 'held' from user_threads where login = '{BOB}' and thread_id = '{t}' for update"); began = time.monotonic()
    jobs = {"mark": threading.Thread(target=snooze, args=(one, "beside a mention", BOB, t, None if act == "end" else until())), "mention": threading.Thread(target=say, args=(other, "beside a mention", ALICE, t, asks[t], "Do you know,", (BOB,)))}
    for k in (first, "mark" if first == "mention" else "mention"):
        want = int(watch.one(WAITING)) + 1; jobs[k].start(); by = time.monotonic() + 1
        while int(watch.one(WAITING)) < want and time.monotonic() < by: time.sleep(.02)
    seen = int(watch.one(WAITING)); queued = sum(j.is_alive() for j in jobs.values()) if seen >= (1 if one is other else 2) else 0; time.sleep(max(0, hold - (time.monotonic() - began))); held_for = time.monotonic() - began; holder.do("commit"); freed = time.monotonic(); after = []
    longest = (0, "")
    while any(j.is_alive() for j in jobs.values()):
        who = watch.one(BLOCKED); since = time.monotonic() - freed
        if who != "[]": longest = (since, who)
        if who != "[]" and since > 3: after.append((round(since, 2), who))
        time.sleep(.05)
    [j.join() for j in jobs.values()]; ended = time.monotonic() - freed; holder.end(); watch.end(); meetings.append((held_for, ended, *longest))
    row = a.row(BOB, t); old = a.sql("select extract(epoch from snoozed_until)::bigint from user_ask_snooze where login = :'l' and ask_id = :'a'", l=BOB, a=t); want = snoozes[BOB, t]
    want = str(int(moment(want).timestamp())) if want else ""; now = old if row and "snoozed_until" not in row else str(int(moment(row["snoozed_until"]).timestamp())) if row and row["snoozed_until"] else ""
    listed = [t in json.dumps(r.ok("GET", "/api/v2/me/threads?kind=reply&state=unread&limit=100", None, BOB)) for r in {one, other}]
    right = all(listed) and row and row["unread"] and got == "held" and queued >= 2 and not after and len(refused) == n and row and row["read_through"] and row["replied_at"] and now == old == want
    return [] if right else [(one.seat, other.seat, act, first, got, f"{queued} waited", f"the drive held the row {held_for:.2f} s, both ended {ended:.2f} s after it", "still blocked over 3 s after it:", after[:2] + after[-1:], "new", now, "old", old, "want", want, "refused", refused[n:], "listed as unread", listed, row)]


a = Rig(old, name, loosen=False); a.seat = "older"; base = a
try:
    a.people(); issue = a.issue["OPEN"]
    for who in (EVE, FAY): a.ok("GET", "/api/v2/me/inbox", None, who)
    base.second = a.ok("POST", "/api/v1/issues", {"project": "OPEN", "title": "The second list", "force": True}, ALICE)["key"]
    notes = a.ok("POST", f"/api/v1/issues/{issue}/artifacts", {"name": "notes.md", "content": "# N\n\nOne.\n"}, ALICE)["artifact"]["slug"]
    P = {"issue": f"issues/{issue}", "document": f"artifacts/{a.doc}", "document of an issue": f"issues/{issue}", "hidden": f"issues/{a.issue['HID']}"}
    def ask(text, place="issue", rig=None, **fields):
        made = (rig or a).ok("POST", f"/api/v2/{P[place]}/asks", {"question": text, "force": True, **({"anchor": {"artifact": notes, "quote": "One"}} if place == "document of an issue" else {}), **fields}, ALICE)["id"]; asks[made] = P[place]; return made
    print("     versions:", a.sql("select max(version) from schema_migrations") if a.sql("select to_regclass('schema_migrations')") else "?")
    # the marks of the check's words
    seen = {}
    for state in ("unread", "read", "dismissed"):
        root = a.comment(BOB, f"A {state} thread")["id"]; a.comment(ALICE, "A reply", reply_to=root); seen[state] = root
    a.ok("PATCH", f"/api/v2/me/marks/thread/{seen['read']}", {"read_through": a.now()}, BOB); a.ok("PATCH", f"/api/v2/me/marks/thread/{seen['dismissed']}", {"dismissed": True, "version": a.row(BOB, seen["dismissed"])["version"]}, BOB)
    q = {"no part": ask("No part?"), "on a document": ask("On a document?", "document"), "on a document of an issue": ask("On an issue's document?", "document of an issue"), "waits on Bob": ask("Waits on Bob?", asked_of=BOB), "in another project": ask("In the other project?", "hidden")}
    for state in ("unread", "read", "dismissed"):
        q["a part, " + state] = t = ask(f"A part, {state}?"); say(a, "start", BOB, t, P["issue"], "I am in"); a.comment(ALICE, "Good", ask_id=t)
        if state == "read": a.ok("PATCH", f"/api/v2/me/marks/thread/{t}", {"read_through": a.now()}, BOB)
        if state == "dismissed": a.ok("PATCH", f"/api/v2/me/marks/thread/{t}", {"dismissed": True, "version": a.row(BOB, t)["version"]}, BOB)
    q["answered"] = ask("Answered later?"); q["lapsed"] = ask("Lapsed?", asked_of=BOB)
    for t in q.values(): snooze(a, "start", BOB, t, until())
    for t in list(q.values())[::2]: snooze(a, "start", EVE, t, until())
    a.ok("POST", f"/api/v1/asks/{q['answered']}/answer", {"text": "Yes.", "expected_edited_at": None}, ALICE)
    lapses = until(1 / 1200); snooze(a, "start", BOB, q["lapsed"], lapses)
    talks = [a.talk(BOB, f"A conversation {n}")[0] for n in range(2)]
    a.ok("PUT", "/api/v1/me/agents/s1/state", {"read_through": a.now(), "pinned": True}, BOB); a.talk(BOB, "One more, unread")
    a.ok("PUT", f"/api/v1/me/issues/{issue}/state", {"pinned": True, "last_read_seq": 4}, BOB); pin(a, "start", BOB, issue, ["pinned_items:comment:one", "pinned_items:ask:two"]); pin(a, "start", CAROL, base.second, ["pinned_items:comment:<é>"], 1)
    a.ok("PUT", f"/api/v1/me/documents/{a.doc}/read", {"version": 1}, BOB)
    contested = ask("Whose row?")
    for n in range(12): ask(f"More {n}?", ("issue", "document", "document of an issue")[n % 3])
    check("the older schema has neither new column", a.sql("select count(*) from information_schema.columns where (table_name, column_name) in (('user_threads','snoozed_until'),('user_issue_state','pinned_items'))") == "0")
    truth("before the migration", [a], newer=False)
    while datetime.now(timezone.utc) < moment(lapses) + timedelta(seconds=1): time.sleep(.2)   # a count changes when a snooze ends
    hold = {who: reads(a, who) for who in PEOPLE}; whole = a.sql("select jsonb_agg(to_jsonb(u) order by login, thread_id) from user_threads u")

    # a quiet upgrade of a copy: no answer changes
    a.filled(); a.stop(); sql(ADMIN, f"drop database if exists tester_10516_{name}_copy with (force)"); sql(ADMIN, f"create database tester_10516_{name}_copy template {a.db}"); a.start()
    copy = Rig(new, name + "_copy", loosen=False, fresh=False); copy.seat = "newer"
    for who in PEOPLE[:5]:
        now = reads(copy, who); check(f"a quiet upgrade: the head answers {who.split('@')[0]} what the older build did", now == hold[who], differing(now, hold[who]))
    strip = "- 'snoozed_until'"
    check("a quiet upgrade changes no value of a row that stood in user_threads", copy.sql(f"select jsonb_agg(to_jsonb(u) {strip} order by login, thread_id) from user_threads u where read_through is not null") == whole)
    truth("a quiet upgrade", [copy]); copy.close()

    # the upgrade under load
    a.filled(); stop = threading.Event(); crew = crowd("while it migrates", [a], stop)
    time.sleep(3); began = time.monotonic(); b = Rig(new, name, loosen=False, fresh=False); b.seat = "newer"; b.issue, b.doc, b.second = a.issue, a.doc, base.second; took = time.monotonic() - began
    try:
        time.sleep(2); stop.set(); [t.join() for t in crew]; settle(a)
        print(f"     the head migrated and answered after {took:.1f} s; the older build took {sum(len(v) for k, v in counts.items() if k[0] == 'while it migrates')} requests meanwhile")
        check("while the head migrated, no write of the older build was refused or took over 3 s", not refused, "\n       ".join(map(str, refused[:6]))); migration, refused = refused, []
        truth("after the upgrade under load", [a, b]); alike("after the upgrade under load", a, b)

        # each build writes, in turn
        for one, two, seat in ((a, b, "the older build"), (b, a, "the head")):
            other = [t for t in q.values()]
            for t in other: snooze(one, "in turn", BOB, t, until())
            truth(f"{seat} puts {len(other)} questions aside", [a, b]); alike(f"{seat} put them aside", a, b)
            t = q["waits on Bob"]; got = [listed(r, BOB, t) for r in (a, b)]; check(f"{seat}: both Inboxes list the question that waits on Bob as put aside until that time", got == [moment(snoozes[BOB, t])] * 2, (got, snoozes[BOB, t]))
            say(one, "in turn", ALICE, q["no part"], P["issue"], "Do you know,", (BOB,)); say(two, "in turn", DAVE, q["on a document"], P["document"], "And you,", (BOB, EVE) if False else (BOB,))
            for what in ("no part", "on a document"):
                row = a.row(BOB, q[what]); check(f"{seat}: a mention in a question put aside ({what}) is unread, and the snooze stays", bool(row["unread"]) and row["snoozed_until"] is not None, row)
                check(f"{seat}: both servers list it as unread", all(q[what] in json.dumps(r.ok("GET", "/api/v2/me/threads?kind=reply&state=unread", None, BOB)) for r in (a, b)))
            was = {t: a.row(BOB, t) for t in q.values()}
            several(two, "in turn", BOB, {t: None for t in list(q.values())[:5]})
            for t in list(q.values())[5:]: snooze(one, "in turn", BOB, t, None)
            left = {t: a.row(BOB, t) for t in q.values()}; same = lambda r: r and {k: v for k, v in r.items() if k != "snoozed_until"}
            check(f"{seat}: taken back, each row with a part is as it was, and no other is left", all((same(left[t]) == same(was[t])) if was[t]["read_through"] else left[t] is None for t in was), [(was[t], left[t]) for t in was if was[t]["read_through"] and same(left[t]) != same(was[t]) or not was[t]["read_through"] and left[t]])
            truth(f"{seat}: questions taken back", [a, b]); alike(f"{seat}: questions taken back", a, b)
            got = [listed(r, BOB, q["waits on Bob"]) for r in (a, b)]; check(f"{seat}: both Inboxes list the question that waits on Bob with no snooze again", got == [None, None], got)
            for route in (0, 1):
                for items in (["pinned_items:comment:" + seat], [], ["a", "b"]): pin(one, "in turn", BOB, issue, items, route); pin(one, "in turn", CAROL, issue, items[::-1], route); truth(f"{seat} pins {items}", [a, b])
            write(one, "in turn", "other states", "PUT", f"/api/v1/me/issues/{issue}/state", {"pinned": seat == "the head", "last_read_seq": 9}, BOB); write(one, "in turn", "other states", "PATCH", f"/api/v2/me/marks/document/{a.doc}", {"read_version": 1}, BOB)
            write(one, "in turn", "other states", "PUT", "/api/v1/me/agents/s1/state", {"read_through": one.now(), "pinned": seat == "the head"}, BOB); one.comment(ALICE, "One more", reply_to=seen["read"])
            row = a.row(BOB, seen["unread"]); write(one, "in turn", "dismiss", "PATCH", f"/api/v2/me/marks/thread/{seen['unread']}", {"dismissed": True, "version": row["version"]}, BOB); write(two, "in turn", "restore", "PATCH", f"/api/v2/me/marks/thread/{seen['dismissed']}", {"dismissed": False}, BOB)
            truth(f"{seat}: pins, a state, a document, an agent, a dismissal", [a, b]); alike(f"{seat}: pins, a state, a document, an agent, a dismissal", a, b)
            snooze(one, "in turn", BOB, q["lapsed"], until(1 / 1800)); snooze(one, "in turn", EVE, q["lapsed"], until()); time.sleep(3)
            got = [listed(r, BOB, q["lapsed"]) for r in (a, b)]; check(f"{seat}: both Inboxes list a question whose snooze ended by itself, with the time that passed or none", got[0] == got[1] != "absent" and (got[0] is None or got[0] < datetime.now(timezone.utc)), got); truth(f"{seat}: a snooze ended by itself", [a, b])
        for one, two, seat in ((a, b, "the older build"), (b, a, "the head")):
            parts_stay(one, seat, a, {s: q["a part, " + s] for s in ("unread", "read", "dismissed")})
            wrong = [w for other in (a, b) for act in ("end", "replace") for first in ("mention", "mark") for w in beside(a, one, other, act, first, ask)]
            check(f"{seat}: a snooze or its end that meets a mention of the same person: the mention gives the part, and both places hold what was answered, 8 meetings", not wrong, "\n       ".join(map(str, wrong[:3])))
        truth("after the meetings with a mention", [a, b])
        check("no write in turn was refused or took over 3 s", not refused, "\n       ".join(map(str, refused[:6]))); refused = []

        # both at once
        before = b.sql("select deadlocks || ' ' || xact_rollback from pg_stat_database where datname = current_database()")
        crew = crowd("both at once", [a, b], threading.Event(), SECONDS); [t.join() for t in crew]; settle(a); time.sleep(1)
        after = b.sql("select deadlocks || ' ' || xact_rollback from pg_stat_database where datname = current_database()")
        print("     deadlocks and rollbacks before", before, "after", after)
        check(f"both at once: of {sum(len(v) for k, v in counts.items() if k[0] == 'both at once')} requests none was refused or took over 3 s", not refused, "\n       ".join(map(str, refused[:8]))); refused = []
        truth("after both wrote at once", [a, b]); alike("after both wrote at once", a, b)

        # the older build goes away and comes back, as after a return to it
        a.stop(); snooze(b, "the head alone", BOB, q["no part"], until()); pin(b, "the head alone", BOB, issue, ["pinned_items:comment:alone"]); a.start()
        truth("the older build starts again on the new schema", [a, b]); alike("the older build starts again on the new schema", a, b)
        snooze(a, "the older build again", BOB, q["on a document"], until()); snooze(a, "the older build again", BOB, q["no part"], None); pin(a, "the older build again", BOB, issue, []); truth("the older build writes again", [a, b])
        logged = [(r.seat, l) for r in (a, b) for l in r.errors()]
        check("no server logged an error", not logged, f"{len(logged)}: " + "\n       ".join(map(str, logged[:5])))

        # the controls: each trigger off, one write, and the same comparison must fail
        def control(table, trigger, act, what):
            b.sql(f"alter table {table} disable trigger {trigger}"); act(); held, kept_bad = len(bad), list(bad)
            import io, contextlib; quiet = io.StringIO()
            with contextlib.redirect_stdout(quiet): passed = truth("control", [a, b])
            bad[:] = kept_bad; said = [l.strip() for l in quiet.getvalue().split("\n")[1:3]]
            b.sql(f"alter table {table} enable trigger {trigger}"); check(f"CONTROL: without {trigger}, {what}: the comparison fails", not passed, quiet.getvalue()); print("       it says:", " | ".join(said)[:330])
        t, u = q["no part"], q["a part, read"]
        control("user_ask_snooze", "user_ask_snooze_moves_to_threads", lambda: snooze(a, "control", BOB, t, until()), "the older build puts a question aside"); snooze(b, "control", BOB, t, None); snooze(a, "control", BOB, t, None); b.sql("delete from user_ask_snooze where login = :'l' and ask_id = :'a'", l=BOB, a=t); truth("repaired", [a, b])
        control("user_threads", "user_threads_snooze_states_old_set", lambda: snooze(b, "control", BOB, t, until()), "the head puts a question aside"); snooze(b, "control", BOB, t, until()); truth("repaired", [a, b])
        control("user_threads", "user_threads_snooze_states_old_removed", lambda: snooze(b, "control", EVE, q["lapsed"], None), "the head takes a snooze alone back"); b.sql("delete from user_ask_snooze where login = :'l' and ask_id = :'a'", l=EVE, a=q["lapsed"]); truth("repaired", [a, b])
        snooze(b, "control", BOB, u, until()); control("user_threads", "user_threads_snooze_states_old_ended", lambda: snooze(b, "control", BOB, u, None), "the head takes a snooze back in a row with a part"); b.sql("delete from user_ask_snooze where login = :'l' and ask_id = :'a'", l=BOB, a=u); truth("repaired", [a, b])
        control("user_issue_state", "user_issue_state_pins_agree", lambda: pin(a, "control", BOB, issue, ["old alone"]), "the older build pins an item"); pin(a, "control", BOB, issue, ["both"]); pin(b, "control", BOB, issue, ["both"]); pin(b, "control", BOB, issue, ["both 2"]); truth("repaired", [a, b])
        refused = []

        def broken(what, old_text, new_text, act):
            """The trigger's function of the older build with one edit: the act must fail, and holds again with the function as it was."""
            whole = b.sql("select pg_get_functiondef('public.user_ask_snooze_moves_to_threads()'::regprocedure)")
            if whole.count(old_text) != 1: return check(f"CONTROL: {what}: the text stands once", False, whole.count(old_text))
            b.sql(whole.replace(old_text, new_text)); import io, contextlib; quiet = io.StringIO(); kept = list(bad)
            try:
                with contextlib.redirect_stdout(quiet): failed = act()
            finally: b.sql(whole)
            bad[:] = kept; check(f"CONTROL: {what}: the same check fails", bool(failed), quiet.getvalue()[:900])
        def stays(): n = len(bad); parts_stay(a, "control", a, {"dismissed": q["a part, dismissed"]}); return len(bad) > n
        broken("the older build's end of a snooze also clears the dismissal", "update user_threads set snoozed_until = null", "update user_threads set snoozed_until = null, dismissed_at = null", stays)
        broken("the older build's snooze also clears the dismissal", "do update set snoozed_until = excluded.snoozed_until", "do update set snoozed_until = excluded.snoozed_until, dismissed_at = null", stays)
        broken("the older build's end of a snooze looks only once", "    delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null;\n    update user_threads",
               "    if exists (select from user_threads where login = old.login and thread_id = old.ask_id and read_through is null) then delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null; return null; end if;\n    update user_threads",
               lambda: beside(a, a, b, "end", "mention", ask))
        b.sql("update user_threads set snoozed_until = null where snoozed_until is not null and not exists (select from user_ask_snooze o where (o.login, o.ask_id) = (login, thread_id))"); refused = []; truth("repaired", [a, b])

        # the old places go
        a.stop(); held = {who: reads(b, who) for who in PEOPLE}
        b.sql("begin; drop function user_threads_snooze_states_old() cascade; drop function user_ask_snooze_moves_to_threads() cascade; drop function user_issue_state_pins_agree() cascade; drop table user_ask_snooze; alter table user_issue_state drop column dismissed; commit")
        for who in PEOPLE[:5]: now = reads(b, who); check(f"with the old places gone, the head answers {who.split('@')[0]} as before", now == held[who], differing(now, held[who]))
        stop = threading.Event(); crew = crowd("old places gone", [b], stop, 8); [x.join() for x in crew]
        check(f"with the old places gone, of {sum(len(v) for k, v in counts.items() if k[0] == 'old places gone')} requests none was refused or took over 3 s", not refused, "\n       ".join(map(str, refused[:8])))
        rows = set(filter(None, b.sql("select login || ' ' || thread_id || ' ' || extract(epoch from snoozed_until)::bigint from user_threads where snoozed_until is not null and not (login = :'l' and thread_id = :'a')", l=DAVE, a=contested).split("\n")))
        want = {f"{p} {x} {int(moment(w).timestamp())}" for (p, x), w in snoozes.items() if w and (p, x) != (DAVE, contested)}; check("with the old places gone, every snooze that the head took stands", rows == want, (sorted(rows - want)[:4], sorted(want - rows)[:4]))
        logged = b.errors(); check("and the head logged no error", not logged, logged[:4])
    finally: b.stop()
finally:
    try: a.close()
    except Exception: sql(ADMIN, f"drop database if exists {a.db} with (force)")
for (phase, seat, what), took in sorted(counts.items()):
    took.sort(); print(f"     {phase:20} {seat:6} {what:28} n={len(took):5} median={took[len(took) // 2]:.3f} p95={took[int(len(took) * .95)]:.3f} max={took[-1]:.3f}")
print(f"shared: {len(bad)} failed"); sys.exit(1 if bad else 0)
