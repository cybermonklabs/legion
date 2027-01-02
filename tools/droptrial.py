import os
import pathlib
import re
import subprocess
import sys
import time

D = pathlib.Path(sys.argv[1])
M = D / "w2/packages/envoy/internal/dispatch/store/migrations"
dsn = os.environ["LEGION_TEST_PG_DSN"]
base = (D / "sql/base.sql").read_text()
T = "(?:merge_window|check_run)_(?:verdicts|post_attempts)"
ddl = [s for s in re.findall(r"^(?:CREATE TABLE|ALTER TABLE|CREATE (?:UNIQUE )?INDEX)[^;]*?;", base, re.M | re.S)
       if re.match(r"(?:CREATE TABLE|ALTER TABLE(?: ONLY)?) public\." + T + r"\b|CREATE (?:UNIQUE )?INDEX \S+ ON public\." + T + r"\b", s)
       and "ROW LEVEL" not in s and "OWNER" not in s]
mirror = (M / "20270101063133_check_run_journal_mirror.up.sql").read_text()
first = (M / "20270102030000_drop_merge_window_verdicts.up.sql").read_text()
second = (M / "20270102030001_drop_merge_window_post_attempts.up.sql").read_text()
t0 = time.time()


def say(*a):
    print(f"[{time.time() - t0:5.1f}]", *a, flush=True)


def psql(url, sql, single=False):
    return subprocess.run(["psql", url, "-XqAt", "-v", "ON_ERROR_STOP=1"] + (["-1"] if single else []), input=sql, capture_output=True, text=True)


def must(r):
    if r.returncode:
        sys.exit(r.stderr)
    return r.stdout.strip()


def url(db):
    return re.sub(r"(://[^/]*/)[^?]*", lambda m: m[1] + db, dsn)


db = "cj_drop_trial"
copy = "cj_drop_copy"
ROWS = """
insert into merge_window_verdicts values ('o/q','a',11,'success','Ready','x','2027-01-01T00:00:00Z',true),('o/q','b',12,'failure','Held','y','2027-01-01T00:01:00Z',false);
insert into check_run_verdicts (repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at,app_id) values
 ('o/q','c','merge-window',13,'success','New build','', '2027-01-01T00:02:00Z',7),('o/q','a','Merge order',21,'success','First','','2027-01-01T00:00:00Z',7);
insert into merge_window_post_attempts(installation,attempted_at) values ('installation:1',now()),('installation:1',now());
insert into check_run_post_attempts(installation,attempted_at,check_name) values ('installation:1',now(),'merge-window'),('installation:1',now(),'Merge order');
"""
KEPT = """select md5(string_agg(r, '|' order by r)) from (select to_jsonb(v)::text r from check_run_verdicts v
 union all select (to_jsonb(a)||jsonb_build_object('installation',replace(a.installation,'mirrored:','')))::text from check_run_post_attempts a) j"""
NAMES = "select string_agg(id||' '||check_name||' '||installation,', ' order by id) from check_run_post_attempts"


def fresh():
    must(psql(dsn, f"drop database if exists {copy} with (force);"))
    must(psql(dsn, f"create database {copy} template {db};"))
    return url(copy)


def outcome(r):
    lines = [l for l in r.stderr.splitlines() if "WARNING" in l or "ERROR" in l]
    return f"rc {r.returncode} {lines}"


must(psql(dsn, f"drop database if exists {db} with (force);"))
must(psql(dsn, f"create database {db};"))
must(psql(url(db), "\n".join(ddl)))
must(psql(url(db), mirror, True))
must(psql(url(db), ROWS))
say("set up;", len(ddl), "statements; attempts:", must(psql(url(db), NAMES)))

u = fresh()
before = must(psql(u, KEPT))
say("file 1:", outcome(psql(u, first, True)))
r = psql(u, "insert into check_run_post_attempts(installation,attempted_at,check_name) values('installation:1',now(),'merge-window'); update check_run_verdicts set title='Between' where head_sha='a' and check_name='merge-window';")
say("writes between the files:", outcome(r), "| old attempts:", must(psql(u, "select count(*) from merge_window_post_attempts")))
say("file 2:", outcome(psql(u, second, True)))

u = fresh()
psql(u, first, True)
psql(u, second, True)
say("each value kept:", must(psql(u, KEPT)) == before, "| attempts:", must(psql(u, NAMES)))
say("left that asks for it:", repr(must(psql(u, """select string_agg(n,', ') from (select proname::text n from pg_proc where prosrc ~ 'merge_window_|check_run_journal_lock|mirrored:'
 union all select tgname from pg_trigger where not tgisinternal union all select relname from pg_class where relname like 'merge_window_%') x"""))))
say("next attempt:", must(psql(u, "insert into check_run_post_attempts(installation,attempted_at,check_name) values('installation:1',now(),'merge-window') returning id;")))

for name, table, write, sql in (
    ("a verdict only in the old table", "merge_window_verdicts", "insert into merge_window_verdicts values ('o/q','alone',31,'success','','',now(),true)", first),
    ("a verdict that differs", "merge_window_verdicts", "update merge_window_verdicts set title='Later' where head_sha='b'", first),
    ("an attempt only in the old table", "merge_window_post_attempts", "insert into merge_window_post_attempts(id,installation,attempted_at) overriding system value values(900,'installation:1',now())", second),
    ("an attempt that differs", "merge_window_post_attempts", "update merge_window_post_attempts set received_run_id=99 where id=(select min(id) from merge_window_post_attempts)", second),
):
    u = fresh()
    if sql is second:
        must(psql(u, first, True))
    must(psql(u, f"alter table {table} disable trigger user; {write}; alter table {table} enable trigger user;"))
    say(name + ":", outcome(psql(u, sql, True)), "| table stands:", must(psql(u, f"select to_regclass('{table}') is not null")))

u = fresh()
holder = subprocess.Popen(["psql", u, "-XqAt"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
holder.stdin.write("begin; insert into check_run_verdicts (repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at) values ('o/q','held','merge-window',50,'success','','',now()); set local idle_in_transaction_session_timeout=0;\n\\echo held\n")
holder.stdin.flush()
holder.stdout.readline()
at = time.time()
r = psql(u, "\\timing on\n" + first, True)
say("file 1 beside an open write:", outcome(r), "| lock refused after", re.findall(r"Time: ([0-9.]+) ms", r.stdout)[-1:], "ms, whole command", round(time.time() - at, 2), "s")
holder.stdin.write("commit;\n\\echo done\n")
holder.stdin.flush()
holder.stdout.readline()
holder.stdin.close()
holder.wait()
say("file 1 again, once it ended:", outcome(psql(u, first, True)))
for name in (copy, db):
    must(psql(dsn, f"drop database if exists {name} with (force);"))
say("dropped")
