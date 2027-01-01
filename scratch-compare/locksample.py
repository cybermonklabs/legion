# usage: python3 -I locksample.py <database> <seconds> <out>: who holds the lock that the most sessions wait for, 20 times a second
import os, subprocess, sys, collections, time
db, seconds, out = sys.argv[1], int(sys.argv[2]), sys.argv[3]
dsn = os.environ["SAMPLE_DSN"]
sql = f"""
with waiting as (
  select w.pid, unnest(pg_blocking_pids(w.pid)) as blocker, w.query from pg_stat_activity w
  where w.datname = '{db}' and w.wait_event_type = 'Lock'
), top as (
  select blocker, count(*) as n from waiting where blocker not in (select pid from waiting) group by blocker order by n desc limit 1
)
select coalesce(t.n, 0), (select count(*) from pg_stat_activity where datname = '{db}' and state = 'active' and wait_event is null and pid <> pg_backend_pid()),
  coalesce(a.state, '-'), coalesce(a.wait_event, 'cpu'),
  coalesce((extract(epoch from clock_timestamp() - a.xact_start) * 1000)::int, 0),
  coalesce(regexp_replace(left(a.query, 110), '\\s+', ' ', 'g'), '-')
from (select 1) o left join top t on true left join pg_stat_activity a on a.pid = t.blocker;
"""
script = "\\pset tuples_only on\n\\pset format unaligned\n\\pset fieldsep '|'\n" + sql + f"\\watch i=0.05 c={seconds*20}\n"
r = subprocess.run(["psql", dsn, "-X", "-q", "-f", "-"], input=script, capture_output=True, text=True)
rows = [l.split("|", 5) for l in r.stdout.splitlines() if l.count("|") >= 5]
with open(out, "w") as f:
    f.write(r.stdout); f.write(r.stderr)
held = [x for x in rows if int(x[0]) > 0]
print("samples", len(rows), "with waiters", len(held))
if held:
    c = collections.Counter((x[2], x[3], x[5][:100]) for x in held)
    for k, n in c.most_common(25): print(f"{n*100/len(held):5.1f}%", *k)
    q = sorted(int(x[0]) for x in held); print("waiters p50", q[len(q)//2], "max", q[-1])
    a = collections.Counter(int(x[1]) for x in held); print("backends on CPU", sorted(a.items()))
