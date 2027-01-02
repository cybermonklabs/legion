"""The migrations on as many rows as production holds and ten times as many, beside a server of the older build that serves people.
scale.py <older> <head> <name>"""
import json, random, re, sys, threading, time
from rig import *

old, new, name = sys.argv[1:4]; bad = []
def check(label, ok, detail=""):
    print(("ok   " if ok else "FAIL ") + label + ("" if ok else "\n       " + str(detail)[:1800]), flush=True)
    if not ok: bad.append(label)
SEED = """begin; set local session_replication_role = replica;
insert into comments (issue_key, author, body, project_key) select :'issue', '{"kind":"session","id":"s1"}', 'Bulk ' || n, 'OPEN' from generate_series(1, :many::int / 10) n;
insert into asks (issue_key, author, question, project_key) select :'issue', '{"kind":"session","id":"s1"}', 'Bulk ' || n, 'OPEN' from generate_series(1, :snoozes::int) n;
insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, subject_project, target_project_keys, target_owner_required, copied_project_keys, copied_owner_required)
  select 'p' || l || '@example.com', id, 'comment', 'OPEN', issue_key, now() - interval '1 day', now(), 'OPEN', '{}', false, '{}', false from comments, generate_series(1, 10) l where body like 'Bulk %';
insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, subject_project, target_project_keys, target_owner_required, copied_project_keys, copied_owner_required)
  select 'bob@example.com', id, 'ask', 'OPEN', issue_key, now(), 'OPEN', '{}', false, '{}', false from asks where question like 'Bulk %' and random() < .5;
insert into user_ask_snooze (login, ask_id, snoozed_until, project_key) select l, id, now() + interval '20 days', 'OPEN' from asks, unnest(array['bob@example.com','carol@example.com']) l where question like 'Bulk %';
insert into user_issue_state (login, issue_key, dismissed, project_key) select 'p' || n || '@example.com', :'issue', '["pinned_items:comment:x"]', 'OPEN' from generate_series(1, :many::int / 10) n;
commit; vacuum analyze user_threads; vacuum analyze user_ask_snooze; vacuum analyze user_issue_state; analyze asks; analyze comments;"""
for many, snoozes in ((21600, 2000), (216000, 10000)):
    a = Rig(old, f"{name}{many}", loosen=False)
    try:
        a.people(); a.sql(SEED, issue=a.issue["OPEN"], many=str(many), snoozes=str(snoozes))
        print(f"=== rows: " + a.sql("select 'user_threads ' || (select count(*) from user_threads) || ', snoozes ' || (select count(*) from user_ask_snooze) || ', user_issue_state ' || (select count(*) from user_issue_state)"))
        a.filled(); ids = a.sql("select id from asks where question like 'Bulk %' limit 400").split("\n"); stop = threading.Event(); took, refused = {}, []
        def worker(n):
            r = random.Random(n); who = (BOB, CAROL, DAVE)[n % 3]
            while not stop.is_set():
                ask = r.choice(ids[n::8]); k = r.randrange(5)
                what, method, path, body = (("snooze", "PATCH", f"/api/v2/me/marks/ask/{ask}", {"snoozed_until": r.choice((None, "2030-01-01T00:00:00Z"))}), ("read", "PATCH", f"/api/v2/me/marks/thread/{ask}", {"read_through": "2027-01-01T00:00:00Z"}), ("comment", "POST", f"/api/v2/issues/{a.issue['OPEN']}/comments", {"body": "Words", "ask_id": ask}),
                    ("pins", "PUT", f"/api/v1/me/issues/{a.issue['OPEN']}/state", {"dismissed": [f"pinned_items:comment:{r.random()}"]}), ("Inbox counts", "GET", "/api/v2/me/inbox?shape=counts", None))[k]
                at = time.monotonic()
                try: code, raw = a.send(method, path, body, who)
                except Exception as e:
                    if stop.is_set(): return
                    code, raw = 0, repr(e)
                s = time.monotonic() - at
                took.setdefault(what, []).append((s, at))
                if not 200 <= code < 300: refused.append((what, code, raw[:200]))
        longest, held = [0.0], []
        def watch():
            """How long a lock of ACCESS EXCLUSIVE on a table of marks is held, read ten times a second by a session of its own."""
            first = {}
            p = subprocess.Popen(["psql", a.dsn, "-XqAt"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)
            while not stop.is_set():
                p.stdin.write("select coalesce(string_agg(distinct c.relname || '|' || l.granted, ','), '-') from pg_locks l join pg_class c on c.oid = l.relation where l.mode = 'AccessExclusiveLock' and c.relname in ('user_threads', 'user_ask_snooze', 'user_issue_state', 'asks');\n"); p.stdin.flush()
                seen = {x for x in p.stdout.readline().strip().split(",") if x != "-"}; now = time.monotonic()
                for x in seen: first.setdefault(x, now)
                for x in list(first):
                    if x not in seen: held.append((x, now - first.pop(x)))
                time.sleep(.02)
            p.stdin.close()
        crew = [threading.Thread(target=worker, args=(n,)) for n in range(8)] + [threading.Thread(target=watch)]
        for t in crew: t.start()
        time.sleep(5); began = time.monotonic()
        try: b = Rig(new, f"{name}{many}", loosen=False, fresh=False)
        except RuntimeError as e: stop.set(); [t.join() for t in crew]; check(f"{many} rows: the head starts", False, e); continue
        ready = time.monotonic(); time.sleep(3); stop.set(); [t.join() for t in crew]
        print(f"     the head migrated and answered after {ready - began:.1f} s"); locks = {}
        for x, s in held: locks.setdefault(x, []).append(round(s, 2))
        print("     ACCESS EXCLUSIVE, seconds of each hold or wait, longest first:", {x: sorted(s, reverse=True)[:5] for x, s in locks.items()})
        for what, all_ in sorted(took.items()):
            before = sorted(s for s, at in all_ if at < began - .5); during = sorted(s for s, at in all_ if began - .5 <= at <= ready)
            print(f"     {what:13} before: n={len(before)} median={before[len(before) // 2] if before else 0:.3f} max={before[-1] if before else 0:.3f}; while it migrated: n={len(during)} median={during[len(during) // 2] if during else 0:.3f} max={during[-1] if during else 0:.3f}")
        slow = [(w, round(s, 2)) for w, all_ in took.items() for s, at in all_ if s > 3]
        check(f"{many} rows: no request of the older server was refused or took over 3 s", not refused and not slow, (refused[:4], slow[:8]))
        for line in open(b.logpath):
            if "migration" in line and ("2027010206" in line or "attempt" in line): print("     log:", line.strip()[:330])
        check(f"{many} rows: both places are equal", b.sql("select count(*) from user_ask_snooze o full join (select login, thread_id, snoozed_until from user_threads where snoozed_until is not null) n on (n.login, n.thread_id) = (o.login, o.ask_id) where n.snoozed_until is distinct from o.snoozed_until") == "0" and b.sql("select count(*) from user_issue_state where dismissed is distinct from pinned_items") == "0")
        for path in ("/api/v2/me/inbox", "/api/v2/me/marks?kind=ask&limit=100", "/api/v2/me/asks/waiting-count"):
            times = {}
            for r, seat in ((a, "older"), (b, "head")):
                t = []
                for _ in range(7): at = time.monotonic(); r.ok("GET", path, None, BOB); t.append(time.monotonic() - at)
                times[seat] = sorted(t)[3]
            print(f"     GET {path}: median {times['older']:.3f} s on the older, {times['head']:.3f} s on the head")
        b.stop()
    finally: a.close()
print(f"scale: {len(bad)} failed"); sys.exit(1 if bad else 0)
