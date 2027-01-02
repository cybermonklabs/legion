"""The marks move while the key fill of the older build runs, on real servers.
keys.py <production> <merge base> <head> <name>
A migration of another change, 20270101135900, lets the head of no build pass production's while the fill is in its early tables. So the older build is the merge base there.
For each place in the fill: the keys of the tables of marks are taken away, the fill of the older server starts, the head migrates once the
fill reached that place, and both run on. The fill must end every step and stop itself nowhere, each key must be there again, and no mark changes."""
import json, random, sys, threading, time
from datetime import datetime, timedelta, timezone
from rig import *

prod, base, new, name = sys.argv[1:5]; PLACES = sys.argv[5:]; bad = []
def check(label, ok, detail=""):
    print(("ok   " if ok else "FAIL ") + label + ("" if ok else "\n       " + str(detail)[:1800]), flush=True)
    if not ok: bad.append(label)
KEYS = {"user_ask_snooze": "project_key", "user_threads": "subject_project", "user_issue_state": "project_key", "user_document_reads": "project_key", "asks": "project_key", "comments": "project_key"}
SEED = """
insert into asks (id, issue_key, author, question) select gen_random_uuid(), :'issue', '{"kind":"session","id":"s1"}', 'Bulk ' || n from generate_series(1, 4000) n;
insert into user_ask_snooze (login, ask_id, snoozed_until) select l, id, now() + interval '20 days' from asks, unnest(array['bob@example.com','carol@example.com','dave@example.com']) l where question like 'Bulk %';
insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at) select l, id, 'ask', 'OPEN', issue_key, now() - interval '1 day', case when random() < .5 then now() end
  from asks, unnest(array['bob@example.com','carol@example.com']) l where question like 'Bulk %' and random() < .7;
insert into user_issue_state (login, issue_key, dismissed) select 'p' || n || '@example.com', :'issue', '["pinned_items:comment:x"]' from generate_series(1, 2000) n;
analyze;"""
MARKS = """select md5(coalesce(string_agg(login || ask_id || snoozed_until, ',' order by login, ask_id), '')) from user_ask_snooze;
select md5(coalesce(string_agg(login || thread_id || read_through || coalesce(replied_at::text, '-') || version || project_key, ',' order by login, thread_id), '')) from user_threads where read_through is not null;
select md5(string_agg(login || issue_key || dismissed || pinned || last_read_seq, ',' order by login, issue_key)) from user_issue_state;"""
NEW = "select md5(coalesce(string_agg(login || thread_id || snoozed_until, ',' order by login, thread_id), '')) from user_threads where snoozed_until is not null; select md5(string_agg(login || issue_key || pinned_items || pinned || last_read_seq, ',' order by login, issue_key)) from user_issue_state;"
keys = lambda r: r.sql(" union all ".join(f"select '{t} ' || count(*) filter (where {k} is null or {k} = '!') || ' of ' || count(*) from {t}" for t, k in KEYS.items())).split("\n")

def seen(r, who):
    """What a server shows: the count of the questions that wait, and the first two pages of the snoozes."""
    page = r.ok("GET", "/api/v2/me/marks?kind=ask&limit=100", None, who); more = r.ok("GET", "/api/v2/me/marks?kind=ask&limit=100&offset=100", None, who)
    return json.dumps([r.ok("GET", "/api/v2/me/inbox?shape=counts", None, who).get("counts"), page["total"], page["items"], more["items"]], sort_keys=True)
for at, (when, reached) in enumerate((("the fill has not reached the questions", "select count(*) > 0 from key_fills where started_at is not null"),
        ("the fill is in the questions", "select started_at is not null and next_block > 0 and done_at is null from key_fills where table_name = 'asks'"),
        ("the fill is in the old table of snoozes", "select started_at is not null and next_block > 0 and done_at is null from key_fills where table_name = 'user_ask_snooze'"),
        ("the fill is in user_threads", "select started_at is not null and next_block > 0 and done_at is null from key_fills where table_name = 'user_threads'"))):
    if PLACES and str(at) not in PLACES: continue
    old = base if at < 2 else prod; print("===", when, "| older build:", os.path.basename(old)); a = Rig(old, f"{name}{at}", loosen=False)
    try:
        a.people(); a.sql(SEED, issue=a.issue["OPEN"]); shown = {w: seen(a, w) for w in (BOB, CAROL)}; a.stop()
        marks = a.sql(MARKS)
        a.sql("begin; set local session_replication_role = replica; " + "".join(f"update {t} set {k} = null;" for t, k in KEYS.items()) + "commit;"
              "update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0, filled = 0, unsourced = null" + (" where table_name <> 'answer_agreements'" if at < 2 else "") + ";"
              "update key_fill_control set paused = false, stopped_because = null, duty = 0.02, wal_bytes_per_second = 1::bigint << 40, watched_until = null, first_started_at = null;")
        print("     keys gone:", keys(a)); a.start(); began = time.monotonic()
        while a.sql(reached) != "t":
            if time.monotonic() - began > 240: print("     the fill did not reach that place; steps:", a.sql("select string_agg(table_name || ' ' || next_block || ' ' || coalesce(done_at::text, 'open'), ', ') from key_fills where started_at is not null"), "|", a.sql("select paused || coalesce(stopped_because, '') || coalesce(' waits for ' || waits_for, '') from key_fill_control")); break
            if "user_ask_snooze" in reached or "user_threads" in reached: a.sql("update key_fill_control set duty = case when exists (select from key_fills where table_name = 'user_ask_snooze' and started_at is not null and done_at is null or table_name = 'user_threads' and started_at is not null and done_at is null) then 0.02 else 1 end")
            time.sleep(.03)
        steps = "select string_agg(table_name || ' block ' || next_block || case when done_at is null then ' open' else ' done' end, ', ') from key_fills where started_at is not null and table_name in ('asks', 'user_ask_snooze', 'user_threads', 'user_issue_state', 'comments')"
        print("     when the head starts:", a.sql(steps)); began = time.monotonic()
        try: b = Rig(new, f"{name}{at}", loosen=False, fresh=False)
        except RuntimeError as e:
            check(f"{when}: the head starts", False, str(e)); continue
        b.issue, b.doc = a.issue, a.doc
        print(f"     the head answered after {time.monotonic() - began:.1f} s:", a.sql(steps))
        a.sql("update key_fill_control set duty = 1"); ends = time.monotonic() + 420; quiet = 0
        while time.monotonic() < ends:
            left = a.sql("select count(*) from key_fills where done_at is null"); stopped = a.sql("select coalesce(stopped_because, '') from key_fill_control")
            if left == "0" or stopped: break
            time.sleep(1)
        check(f"{when}: every step of the fill ended, and it stopped itself nowhere", left == "0" and not stopped, f"{left} open: " + a.sql("select string_agg(table_name || ' ' || next_block, ', ') from key_fills where done_at is null") + " | " + stopped)
        got = keys(a); check(f"{when}: each row has its key again, but for the old table of snoozes, which left the fill", all(" 0 of " in k for k in got if not k.startswith("user_ask_snooze")), got); print("     keys now:", got)
        check(f"{when}: no mark changed", a.sql(MARKS) == marks, (a.sql(MARKS), marks))
        two = a.sql(NEW).split("\n"); check(f"{when}: the new places hold the same marks", two[0] == marks.split("\n")[0] and two[1] == marks.split("\n")[2], (two, marks))
        for r, seat in ((a, "older"), (b, "head")):
            now = {w: seen(r, w) for w in shown}; check(f"{when}: the {seat} server shows what the older one showed before", now == shown, [(now[w][:300], shown[w][:300]) for w in shown if now[w] != shown[w]])
            ask = r.sql("select id from asks where question = 'Bulk 7'"); code, raw = r.send("PATCH", f"/api/v2/me/marks/ask/{ask}", {"snoozed_until": "2030-01-01T00:00:00Z"}, ALICE); check(f"{when}: the {seat} server still takes a snooze", code == 200, raw)
            logged = r.errors(); check(f"{when}: the {seat} server logged no error", not logged, logged[:3])
        if at == 0:      # a restore opens every step again, those of the tables that have left the fill too: the head alone ends them all
            a.stop(); b.sql("update key_fills set done_at = null, started_at = null, next_block = 0, stale = 0; update key_fill_control set duty = 1"); began = time.monotonic()
            while (left := b.sql("select coalesce(string_agg(table_name, ', '), '') from key_fills where done_at is null")) and time.monotonic() - began < 660: time.sleep(2)
            check(f"{when}: with the older server gone, the head ends every step that a restore opened again", not left, left); print(f"     after {time.monotonic() - began:.0f} s"); a.start()
        b.stop()
    finally: a.close()
print(f"keys: {len(bad)} failed"); sys.exit(1 if bad else 0)
