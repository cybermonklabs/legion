#!/usr/bin/env python3
"""Assert the real D7 refresh commits a known seeded prefix before the pass deadline."""

import argparse
import json
from pathlib import Path
import subprocess
import time


K = 200_000
BUSY_HEAD = "5f4a9bcaeee344b1ee8bfe0f9a50c28ed579671f"  # d2vh7's 510-run writer head.
WANTS = ((4, 11060248600, "simorg/repo-03", "f93a9543ff98da234bf41130c66e25511b0b72f9"),
         (9, 11060794600, "simorg/repo-04", "72829984f098774b8ac0e9b644e86bc8fb9eae01"))
WANT_VALUES = ",".join(f"({need},{oid},'{repo}','{sha}')" for need, oid, repo, sha in WANTS)


def sql(args, name, statement, timeout=90, **variables):
    argv = ["psql", "-XqAt", "--dbname", args.database, "--set", "ON_ERROR_STOP=1", "--set", f"at={args.at}"]
    for key, value in variables.items():
        argv += ["--set", f"{key}={value}"]
    (args.out / f"{name}.sql").write_text(statement)
    with (args.out / f"{name}.out").open("wb") as out, (args.out / f"{name}.err").open("wb") as err:
        try:
            code = subprocess.run(argv, input=statement.encode(), stdout=out, stderr=err, timeout=timeout, check=False).returncode
        except subprocess.TimeoutExpired:
            code = 124
    return code, (args.out / f"{name}.out").read_text(), (args.out / f"{name}.err").read_text()


def must(args, name, statement, **variables):
    code, out, err = sql(args, name, statement, **variables)
    if code:
        raise AssertionError(f"{name} setup or post-commit assertion query exited {code}: {err}")
    return out


def seed_marks(args):
    # Give only the two archived witnesses precedence. The rest of the prefix is
    # selected from this run's real bootstrap queue and recorded, not guessed.
    must(args, "seed-marks", f"""
create table d7_bound_seed_marks as select id,xact,repo_lower,head_sha from ci_repair_dirty;
delete from d7_bound_seed_marks m using (values {WANT_VALUES}) w(need,object_id,repo,sha)
where (m.repo_lower,m.head_sha)=(w.repo,w.sha);
insert into d7_bound_seed_marks values
    (-2,'4611686018427387905','{WANTS[0][2]}','{WANTS[0][3]}'),
    (-1,'4611686018427387906','{WANTS[1][2]}','{WANTS[1][3]}');
""")
    old = int(must(args, "old-view-witnesses", f"""
select count(*) from ci_repair_needs n join (values {WANT_VALUES}) w(need,object_id,repo,sha)
on (n.need,n.object_id,lower(n.repo),n.head_sha)=(w.need,w.object_id,w.repo,w.sha);
""", timeout=240))
    if old != len(WANTS):
        raise AssertionError(f"old-view positive witnesses: got {old}, want {len(WANTS)}")


def prepare(args, name, limit, distinct):
    if name == "busy-prefix":
        prefix = f"""
insert into ci_repair_dirty (id,xact,repo_lower,head_sha) overriding system value
select -g-2, ((4900000000000000000::numeric + g)::text)::xid8, 'simorg/repo-03', '{BUSY_HEAD}'
from generate_series(1, :limit) g
where exists (select 1 from d7_bound_seed_marks where (repo_lower,head_sha)=('simorg/repo-03','{BUSY_HEAD}'));
"""
    else:
        prefix = ""
    must(args, f"{name}-reset", """
begin;
truncate ci_repair_dirty,ci_repair_frontier,ci_repair_frontier_refreshed;
insert into ci_repair_dirty (id,xact,repo_lower,head_sha) overriding system value
select id,xact,repo_lower,head_sha from d7_bound_seed_marks;
""" + prefix + """
drop table if exists d7_bound_expected;
create table d7_bound_expected as select id,repo_lower,head_sha from ci_repair_dirty order by id limit :limit;
commit;
""", limit=limit)
    info = json.loads(must(args, f"{name}-shape", """
select json_build_object('marks',count(*),'heads',count(distinct (repo_lower,head_sha))) from d7_bound_expected;
"""))
    if info != {"marks": limit, "heads": distinct}:
        raise AssertionError(f"{name} fixture population: got {info}, want {limit} exact IDs and {distinct} heads")
    must(args, f"{name}-manifest", "copy (select * from d7_bound_expected order by id) to stdout with (format csv,header);")
    print(f"d7-refresh-bound: {name} prepared {limit} exact marks on {distinct} heads", flush=True)


def run_pass(args, name, limit, budget_seconds):
    began = time.monotonic()
    popped = 0
    tx = 0
    while popped < limit:
        remaining = budget_seconds - (time.monotonic() - began)
        if remaining <= 0:
            raise AssertionError(f"refresh bound {name}: committed only {popped}/{limit} marks within {budget_seconds}s")
        tx += 1
        code, out, err = sql(args, f"{name}-tx-{tx:04}", """
begin isolation level repeatable read;
select set_config('statement_timeout', :'budget_ms', true);
select ci_repair_frontier_configure(600000000,120000000,120000000,21600000000,:'at');
prepare refresh(integer,timestamptz) as select ci_repair_frontier_refresh($1,$2);
execute refresh(:remaining, :'at');
commit;
""", timeout=remaining + 8, budget_ms=max(1, int(remaining * 1000)), remaining=limit-popped)
        if code:
            if "canceling statement due to statement timeout" in err or code == 124:
                raise AssertionError(f"refresh bound {name}: committed only {popped}/{limit} marks within {budget_seconds}s; {err.rstrip()}")
            raise AssertionError(f"{name} refresh failed outside the timing assertion ({code}): {err}")
        count = int(out.strip().splitlines()[-1])
        if not 0 < count <= limit-popped:
            raise AssertionError(f"{name} committed batch made invalid progress: {count} for remaining {limit-popped}")
        popped += count
    elapsed = time.monotonic() - began
    if elapsed > budget_seconds:
        raise AssertionError(f"refresh bound {name}: {popped} marks committed in {elapsed:.3f}s, bound {budget_seconds}s")
    return {"marks": popped, "transactions": tx, "seconds": elapsed, "bound_seconds": budget_seconds}


def check_commit(args, name, positive):
    extra_busy = f"and not (d.id < -2 and d.repo_lower='simorg/repo-03' and d.head_sha='{BUSY_HEAD}')"
    result = json.loads(must(args, f"{name}-verify", f"""
with e as (select distinct repo_lower,head_sha from d7_bound_expected),
r as (select repo_lower,head_sha from ci_repair_frontier_refreshed)
select json_build_object(
   'selected_marks_left',(select count(*) from d7_bound_expected join ci_repair_dirty using (id)),
   'unselected_marks_lost',(select count(*) from d7_bound_seed_marks m where not exists
       (select 1 from d7_bound_expected e where e.id=m.id) and not exists (select 1 from ci_repair_dirty d where d.id=m.id)),
   'unexpected_pending_ids',(select count(*) from ci_repair_dirty d where not exists
       (select 1 from d7_bound_seed_marks m where d.id=m.id) {extra_busy if name == 'busy-prefix' else ''}),
   'missing_heads',(select count(*) from (select * from e except select * from r) m),
   'extra_heads',(select count(*) from (select * from r except select * from e) m),
   'selectable_witnesses',(select count(*) from ci_repair_frontier n join (values {WANT_VALUES}) w(need,object_id,repo,sha)
       on (n.need,n.object_id,n.repo_lower,n.head_sha)=(w.need,w.object_id,w.repo,w.sha)
       where ci_repair_frontier_eligible(n,:'at',:'at',:'at'::timestamptz - interval '24 hours')));
"""))
    want = dict.fromkeys(result, 0)
    want["selectable_witnesses"] = len(WANTS) if positive else 0
    if result != want:
        raise AssertionError(f"{name} committed exact marks, heads and selectable witnesses: got {result}, want {want}")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--database", required=True)
    parser.add_argument("--at", required=True)
    parser.add_argument("--out", required=True, type=Path)
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=False)
    results = {}
    try:
        seed_marks(args)
        for name, limit, distinct, bound in (("busy-prefix", K, 1, 30), ("distinct-1000", 1000, 1000, 30), ("distinct-full", K, K, 300)):
            prepare(args, name, limit, distinct)
            progress = run_pass(args, name, limit, bound)
            results[name] = {**progress, **check_commit(args, name, name != "busy-prefix")}
            print(f"d7-refresh-bound: PASS {name}: {results[name]}", flush=True)
    except (AssertionError, ValueError) as exc:
        results["failure"] = str(exc)
        raise SystemExit(str(exc)) from None
    finally:
        (args.out / "result.json").write_text(json.dumps(results, indent=2) + "\n")


if __name__ == "__main__":
    main()
