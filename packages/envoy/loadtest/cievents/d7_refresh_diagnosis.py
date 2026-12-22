#!/usr/bin/env python3
"""Profile the pinned D7 refresh on the seeded, idle benchmark database."""

import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import threading


SETUP = """\
set statement_timeout = '300s';
set lock_timeout = '0';
"""
WAIT_SETUP = "select ci_repair_frontier_configure(600000000, 120000000, 120000000, 21600000000, :'at');"
EXPLAIN = "explain (analyze, buffers, timing, settings, format json)"
ESTIMATE = "explain (settings, format json)"
FULL = 200_000
COHORTS = (("heads-1", 1), ("heads-10", 10), ("heads-100", 100), ("heads-1000", 1000), ("full", FULL), ("busy-prefix", FULL))
BUSY = """\
insert into ci_repair_dirty (id, xact, repo_lower, head_sha) overriding system value
select -g, ((4611686018427387904::numeric + g)::text)::xid8, h.repo_lower, h.head_sha
from (select repo_lower, head_sha from ci_repair_dirty order by id limit 1) h
cross join generate_series(1, 200000) g;
"""
NESTED = """\
load 'auto_explain';
set client_min_messages = log;
set auto_explain.log_level = log;
set auto_explain.log_format = json;
set auto_explain.log_min_duration = 0;
set auto_explain.log_nested_statements = on;
set auto_explain.log_analyze = on;
set auto_explain.log_buffers = on;
set auto_explain.log_timing = on;
"""
MONITOR = """\
select json_build_object('at',clock_timestamp(),'pid',pid,'state',state,
    'wait_type',wait_event_type,'wait_event',wait_event,'blockers',pg_blocking_pids(pid),
    'backend_type',backend_type,'leader_pid',leader_pid,'query_start',query_start)
from pg_stat_activity where application_name = 'd7-refresh-full' or leader_pid in
    (select pid from pg_stat_activity where application_name = 'd7-refresh-full');
"""


def psql(database, application, **variables):
    args = ["psql", "-XqAt", "--set", "ON_ERROR_STOP=1", "--dbname", database]
    for name, value in variables.items():
        args.extend(("--set", f"{name}={value}"))
    return args, dict(os.environ, PGAPPNAME=application)


def sql_run(args, out, stem, sql, limit=330, **variables):
    command, env = psql(args.database, f"d7-refresh-{stem}", at=args.at, **variables)
    (out / f"{stem}.sql").write_text(sql)
    with (out / f"{stem}.out").open("wb") as data, (out / f"{stem}.log").open("wb") as log:
        try:
            run = subprocess.run(command, env=env, input=sql.encode(), stdout=data, stderr=log, timeout=limit, check=False)
        except subprocess.TimeoutExpired:
            return "client-timeout"
    return f"exit-{run.returncode}"


def watch_full(args, out, done):
    command, env = psql(args.database, "d7-refresh-monitor")
    with (out / "full-waits.jsonl").open("ab") as data, (out / "full-waits.log").open("ab") as log:
        while not done.is_set():
            try:
                subprocess.run(command, env=env, input=MONITOR.encode(), stdout=data, stderr=log, timeout=5, check=False)
            except subprocess.TimeoutExpired:
                log.write(b"monitor query exceeded 5 seconds\n")
                log.flush()
            done.wait(2)


def exact_statements(migration):
    """Remove only the PL/pgSQL INTO target and bind its four local values."""
    sql = migration.read_text()
    body = sql.split("create function ci_repair_frontier_refresh(", 1)[1].split("\n$$;", 1)[0]
    patterns = {
        "consume": r"(?ms)^    (with picked as materialized .*? from keyed k);$",
        "delete-cache": r"(?ms)^    (delete from ci_repair_frontier n using .*?);$",
        "project-insert": r"(?ms)^    (insert into ci_repair_frontier\n.*?);$",
        "record-refreshed": r"(?ms)^    (insert into ci_repair_frontier_refreshed .*?);$",
    }
    statements = {}
    for name, pattern in patterns.items():
        matches = list(re.finditer(pattern, body))
        if len(matches) != 1:
            raise ValueError(f"expected exactly one pinned {name} statement; found {len(matches)}")
        statement = matches[0][1]
        if name == "consume":
            if statement.count("into repos, heads, marks") != 1:
                raise ValueError("consume no longer has the pinned INTO target")
            statement = statement.replace("into repos, heads, marks", "").replace("p_limit", "$1")
        else:
            if statement.count("(repos, heads)") != 1:
                raise ValueError(f"{name} no longer has one pair of head arrays")
            statement = statement.replace("(repos, heads)", "($1, $2)").replace("p_now", "$3")
        line = sql[: sql.index(matches[0][0][4:])].count("\n") + 1
        statements[name] = (line, statement)
    return statements


def nested_setup(args, out):
    control = NESTED + """\
create function pg_temp.d7_nested_positive() returns bigint language plpgsql as $$
begin return (select count(*) from generate_series(1, 17)); end
$$;
select pg_temp.d7_nested_positive();
"""
    status = sql_run(args, out, "auto-explain-control", control, limit=15)
    log = (out / "auto-explain-control.log").read_text(errors="replace")
    stdout = (out / "auto-explain-control.out").read_text()
    usable = (status == "exit-0" and stdout.strip() == "17"
              and "select count(*) from generate_series(1, 17)" in log and '"Actual Rows": 17' in log)
    return usable, status


def cohort_sql(label):
    return "begin isolation level repeatable read;\n" + (BUSY if label == "busy-prefix" else "")


def inventory(args, out, label, limit):
    sql = SETUP + cohort_sql(label) + """\
select json_build_object('marks',count(*),'heads',count(distinct (repo_lower,head_sha)),
    'min_id',min(id),'max_id',max(id)) from
    (select id, repo_lower, head_sha from ci_repair_dirty order by id limit :k) picked;
rollback;
"""
    status = sql_run(args, out, "cohort", sql, limit=55, k=limit)
    if status != "exit-0":
        raise RuntimeError(f"{label} cohort inventory: {status}")
    info = json.loads((out / "cohort.out").read_text())
    if info["marks"] != limit or (label.startswith("heads-") and info["heads"] != limit) or (label == "busy-prefix" and info["heads"] != 1):
        raise RuntimeError(f"{label} is not the requested nonempty mark/head cohort: {info}")
    return info


def outer_profile(args, out, label, limit, nested):
    logging = NESTED.replace("log_min_duration = 0", "log_min_duration = '25ms'") if nested else ""
    sql = SETUP + logging + cohort_sql(label) + WAIT_SETUP + f"""
prepare refresh(integer, timestamptz) as select ci_repair_frontier_refresh($1, $2);
{EXPLAIN} execute refresh(:k, :'at');
rollback;
"""
    done = threading.Event()
    watcher = None
    if label == "full":
        watcher = threading.Thread(target=watch_full, args=(args, out, done))
        watcher.start()
    try:
        return sql_run(args, out, label, sql, k=limit)
    finally:
        done.set()
        if watcher is not None:
            watcher.join()


def capture_stage(out, name, call, estimate_only=False):
    # Each stage leaves completed plans on disk before the next stage starts. A
    # timed-out INSERT does not prevent timing the final provenance write.
    suffix, explain = ("estimate", ESTIMATE) if estimate_only else ("actual", EXPLAIN)
    return (f"savepoint probe;\n\\o '{out / (name + '.' + suffix + '.json')}'\n{explain} {call};\n\\o\n"
            f"\\if :ERROR\n\\echo {name}:{suffix}:error\nrollback to savepoint probe;\n"
            f"\\else\n\\echo {name}:{suffix}:ok\n\\endif\nrelease savepoint probe;\n")


def inner_profile(args, out, label, limit, statements, estimate_only=False):
    setup = SETUP + cohort_sql(label) + WAIT_SETUP + """\

select array_agg(k.repo_lower order by k.repo_lower,k.head_sha) as repos,
       array_agg(k.head_sha order by k.repo_lower,k.head_sha) as heads
from (select distinct repo_lower,head_sha from
    (select * from ci_repair_dirty order by id limit :k) picked) k
\\gset
"""
    script = [setup]
    for name, (_, sql) in statements.items():
        prepared = name.replace("-", "_")
        types = {
            "consume": "integer",
            "project-insert": "text[], text[], timestamptz",
        }.get(name, "text[], text[]")
        script.append(f"prepare {prepared}({types}) as\n{sql};\n")
    script.append("\\set ON_ERROR_STOP off\n")
    for name in statements:
        prepared = name.replace("-", "_")
        values = {"consume": ":k", "project-insert": ":'repos', :'heads', :'at'"}.get(name, ":'repos', :'heads'")
        script.append(capture_stage(out, name, f"execute {prepared}({values})", estimate_only))
    script.append("rollback;\n")
    stem = "inner-estimates" if estimate_only else "inner"
    return sql_run(args, out, stem, "".join(script), limit=80 if estimate_only else 725, k=limit)


def inspect_fact_arms(args, out, limit):
    # If the full product statement is canceled before PostgreSQL emits a plan,
    # isolate each exact head-scoped scan. These are not the full INSERT plan.
    body = args.migration.read_text().split("with keys as materialized (", 1)[1]
    pattern = r"(?ms)^([a-z]+ as materialized \(\n.*?\n\)),"
    arms = {m[1].split()[0]: m[1] for m in re.finditer(pattern, body)}
    tables = ("runs", "suites", "attempts", "jobs", "statuses")
    if not all(name in arms for name in tables):
        raise ValueError("could not extract all five exact head-scoped fact scans")
    script = [SETUP, "set statement_timeout = '60s';\nbegin isolation level repeatable read;\n",
              "select array_agg(repo_lower order by repo_lower,head_sha) as repos,\n"
              "array_agg(head_sha order by repo_lower,head_sha) as heads from\n"
              "(select distinct repo_lower,head_sha from\n"
              "(select * from ci_repair_dirty order by id limit :k) picked) keys\n\\gset\n"]
    key_cte = "keys as materialized (" + body.split("\n),", 1)[0] + "\n)"
    key_cte = key_cte.replace("unnest(p_repos, p_heads)", "unnest($1, $2)")
    for name in tables:
        script.append(f"prepare arm_{name}(text[],text[]) as with {key_cte}, {arms[name]} select count(*) from {name};\n")
    script.append("\\set ON_ERROR_STOP off\n")
    for name in tables:
        script.append(capture_stage(out, f"arm-{name}", f"execute arm_{name}(:'repos', :'heads')"))
    script.append("rollback;\n")
    status = sql_run(args, out, "isolated-fact-arms", "".join(script), limit=330, k=limit)
    return {"status": status, "plans": {name: read_plan(out / f"arm-{name}.actual.json") for name in tables}}


def read_plan(path):
    if not path.is_file() or not path.stat().st_size:
        return {"missing": "no completed plan emitted"}
    try:
        plan, = json.loads(path.read_text())
    except (ValueError, UnicodeError):
        return {"missing": "no complete JSON plan emitted"}

    def nodes(node):
        yield node
        for child in node.get("Plans", ()):
            yield from nodes(child)

    fields = ("Node Type", "Relation Name", "Index Name", "Plan Rows", "Actual Rows", "Actual Loops",
              "Actual Total Time", "Shared Hit Blocks", "Shared Read Blocks", "Temp Read Blocks",
              "Temp Written Blocks", "Total Cost", "Index Cond", "Filter")
    ranked = sorted(nodes(plan["Plan"]), key=lambda n: (n.get("Actual Total Time", 0) * n.get("Actual Loops", 0),
                                                         n.get("Total Cost", 0)), reverse=True)
    # Full plans retain large constants, if present; the summary must stay compact.
    compact = [{key: (val[:200] if isinstance(val, str) else val) for key, val in n.items() if key in fields}
               for n in ranked[:10]]
    return {"planning_ms": plan.get("Planning Time"), "execution_ms": plan.get("Execution Time"), "nodes": compact}


def save_snapshot(args, out):
    path = out / "seeded-database.dump.partial"
    cmd = ["pg_dump", "--format=custom", "--compress=1", "--no-owner", "--no-acl",
           "--file", str(path), "--dbname", args.database]
    with (out / "pg-dump.log").open("wb") as log:
        try:
            status = subprocess.run(cmd, stdout=log, stderr=log, timeout=900, check=False).returncode
        except subprocess.TimeoutExpired:
            status = 124
    if status == 0:
        path.rename(out / "seeded-database.dump")
    else:
        path.unlink(missing_ok=True)
    return status


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--database", required=True)
    parser.add_argument("--migration", required=True, type=Path)
    parser.add_argument("--at", required=True)
    parser.add_argument("--out", required=True, type=Path)
    args = parser.parse_args()
    out = args.out.resolve()
    if any(c in str(out) for c in "'\n\\"):
        parser.error("output path cannot be quoted in a psql metacommand")
    out.mkdir(parents=True, exist_ok=False)
    shutil.copyfile(args.migration, out / "pinned-migration.sql")
    statements = exact_statements(args.migration)
    for name, (line, sql) in statements.items():
        (out / f"{name}.sql").write_text(f"-- {args.migration.name}:{line}\n{sql};\n")
    baseline = SETUP + """\
select version(), current_setting('transaction_isolation'), current_setting('plan_cache_mode');
select name,setting,unit,source from pg_settings where name in (
    'shared_buffers','work_mem','effective_cache_size','random_page_cost','seq_page_cost','effective_io_concurrency',
    'jit','jit_above_cost','max_parallel_workers_per_gather','statement_timeout','lock_timeout','TimeZone','track_io_timing');
select relname,reltuples::bigint,relpages from pg_class where relname in
    ('ci_check_runs','ci_check_suites','ci_workflow_jobs','ci_workflow_runs','ci_repair_dirty','ci_repair_frontier');
copy (select id,xact,repo_lower,head_sha from ci_repair_dirty order by id) to stdout with (format csv,header);
"""
    if sql_run(args, out, "baseline-and-marks", baseline, limit=90) != "exit-0":
        raise SystemExit("could not record PostgreSQL settings and fixed mark cohorts")
    nested, control = nested_setup(args, out)
    summary = {"clock": args.at, "nested_positive_control": nested, "nested_control_status": control, "cohorts": []}
    error = None
    try:
        for label, limit in COHORTS:
            case = out / label
            case.mkdir()
            info = inventory(args, case, label, limit)
            row = {"label": label, **info}
            summary["cohorts"].append(row)
            print(f"d7-refresh: {label}: {info}", flush=True)
            # Save estimators before the wall-clock probe, including when no
            # execution node is emitted because PostgreSQL canceled the statement.
            row["estimated"] = inner_profile(args, case, label, limit, statements, estimate_only=True)
            row["outer"] = outer_profile(args, case, label, limit, nested)
            row["inner"] = inner_profile(args, case, label, limit, statements)
            row["plans"] = {name: {
                "estimated": read_plan(case / f"{name}.estimate.json"),
                "actual": read_plan(case / f"{name}.actual.json"),
            } for name in statements}
            row["outer_plan"] = read_plan(case / f"{label}.out")
            if label == "full" and "missing" in row["plans"]["project-insert"]["actual"]:
                row["isolated_fact_arms"] = inspect_fact_arms(args, case, limit)
            print(f"d7-refresh: {label}: outer {row['outer']}, inner {row['inner']}; see summary.json", flush=True)
            (out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
    except (RuntimeError, OSError, ValueError) as exc:
        error = str(exc)
        summary["error"] = error
    finally:
        # All writes in the probes roll back, so this captures the same cold
        # frontier, mark ordering and facts used by the failed probe.
        summary["snapshot_exit"] = save_snapshot(args, out)
        (out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
        print(f"d7-refresh: snapshot exit {summary['snapshot_exit']}", flush=True)
    if error or summary["snapshot_exit"] or len(summary["cohorts"]) != len(COHORTS):
        raise SystemExit(error or "incomplete refresh diagnostic archive; see summary.json")


if __name__ == "__main__":
    main()
