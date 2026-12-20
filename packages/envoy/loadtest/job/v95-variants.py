#!/usr/bin/env python3
"""v95-variants.py TODO OUT: plan v95's measurement of two candidate changes to the /api/v2 page
statement, on the stack's seeded database, for scratch Jobs only (never merged).

TODO is explain_pass's todo.jsonl ({form, i, args, work_mem, sql} a statement). Each statement whose
main select is the page with its window count is run as it is (base) and rewritten:
  a   the value set's drop side: the page keeps the issues not in priority_drop, the stored rows whose
      corrected priority does not match, in place of the issues in priority_keys (priority forms);
  b   the total apart: the page reads its keys to offset plus limit, and its total is an aggregate
      over priority_keys joined to the reader's issues (priority forms), or a count of the issues the
      filters keep (other forms);
  ab  a's page with a count of the readable issues not in priority_drop.
Each runs once unjudged, then three times under EXPLAIN (ANALYZE, BUFFERS) at the read's work_mem,
custom plan, and once for its rows, whose md5 must equal base's. V95_PSQL is the psql command line.
"""
import hashlib
import json
import os
import statistics
import subprocess
import sys

todo, out = sys.argv[1], sys.argv[2]
psql = os.environ["V95_PSQL"].split()
os.makedirs(out, exist_ok=True)

MAIN = "select i.key, count(*) over ()\n\tfrom issues i\n\twhere "
PRIO = "and ((cardinality($7::smallint[]) = 0 and not $8::boolean) or i.key in (select key from priority_keys))"
ARM1 = "and (r.priority = any($7::smallint[]) or ($8::boolean and r.priority is null))\n\t\tunion all"
CASE_OPEN = "\t\t  and case\n"
CASE_CLOSE = "\t\t  end\n\t)"


def split(sql):
    at = sql.rindex(MAIN)
    head, rest = sql[:at], sql[at + len(MAIN):]
    where, sep, tail = rest.partition("\n\torder by ")
    order, sep2, limit = tail.partition("\n\tlimit ")
    if not sep or not sep2:
        raise ValueError("no order by or limit after the page's where")
    return head, where, order, limit


def drop_cte(head):
    start = head.index("priority_keys as (")
    keys = head[start:].rstrip()
    if keys.count(ARM1) != 1 or keys.count(CASE_OPEN) != 1 or not keys.endswith(CASE_CLOSE.rstrip()):
        raise ValueError("priority_keys is not the shape this rewrite knows")
    drop = keys.replace("priority_keys as (", "priority_drop as (", 1)
    drop = drop.replace(ARM1, "and ((r.priority = any($7::smallint[]) or ($8::boolean and r.priority is null)) is not true)\n\t\tunion all", 1)
    drop = drop.replace(CASE_OPEN, "\t\t  and (case\n", 1)
    drop = drop[: -len(CASE_CLOSE.rstrip())] + "\t\t  end) is not true\n\t)"
    return head.rstrip() + ",\n\t" + drop + "\n\t"


def variants(form, sql):
    head, where, order, limit = split(sql)
    page = lambda total, w, h=head: h + "select i.key, " + total + "\n\tfrom issues i\n\twhere " + w + "\n\torder by " + order + "\n\tlimit " + limit
    out = {"base": sql}
    priority = "priority" in form and PRIO in where
    if priority:
        no_prio = where.replace(PRIO, "and true", 1)
        out["b"] = page("(select count(*) from priority_keys k join issues i on i.key = k.key where " + no_prio + ")", where)
        dhead = drop_cte(head)
        dwhere = where.replace("i.key in (select key from priority_keys)", "i.key not in (select key from priority_drop)", 1)
        out["a"] = page("count(*) over ()", dwhere, dhead)
        out["ab"] = page("(select count(*) from issues i where " + no_prio + " and i.key not in (select key from priority_drop))", dwhere, dhead)
        out["sides"] = (dhead + "select (select count(*) from priority_keys), (select count(*) from priority_drop)"
                        + "\n\twhere $20::bigint >= 0 and $21::bigint >= 0 and exists (select from issues i where " + where + ")")
    else:
        out["b"] = page("(select count(*) from issues i where " + where + ")", where)
    return out


def run(sql, args, work_mem, body):
    text = "set plan_cache_mode = force_custom_plan;\nset statement_timeout = '120s';\n"
    if work_mem:
        text += "set work_mem = '%s';\n" % work_mem
    text += "prepare issue_list_form as %s;\n" % sql
    text += body % (("(%s)" % args) if args else "")
    done = subprocess.run(psql, input=text, capture_output=True, text=True)
    if done.returncode != 0:
        raise RuntimeError(done.stderr.strip()[:2000])
    return done.stdout


EXPLAIN = "begin;\nexplain (analyze, buffers, format json) execute issue_list_form%s;\nrollback;\n"
ROWS = "begin;\nexecute issue_list_form%s;\nrollback;\n"

results = open(os.path.join(out, "results.jsonl"), "w")
with open(todo) as f:
    items = [json.loads(line) for line in f if line.strip()]
for item in items:
    if MAIN not in item["sql"]:
        continue
    form, i, args, work_mem = item["form"], item["i"], item["args"], item.get("work_mem") or ""
    try:
        vs = variants(form, item["sql"])
    except ValueError as err:
        results.write(json.dumps({"form": form, "statement": i, "error": str(err)}) + "\n")
        continue
    row = {"form": form, "statement": i, "work_mem": work_mem}
    if "sides" in vs:
        try:
            keep, drop = run(vs.pop("sides"), args, work_mem, ROWS).strip().split("|")
            row["stored_keep"], row["stored_drop"] = int(keep), int(drop)
        except Exception as err:  # noqa: BLE001 - reported, not judged
            row["sides_error"] = str(err)
    base_md5 = None
    for name in ["base", "a", "b", "ab"]:
        if name not in vs:
            continue
        rec = {}
        try:
            run(vs[name], args, work_mem, EXPLAIN)
            times, plans = [], []
            for _ in range(3):
                plan = json.loads(run(vs[name], args, work_mem, EXPLAIN))[0]
                times.append(plan["Execution Time"])
                plans.append(plan)
            mid = sorted(range(3), key=lambda k: times[k])[1]
            with open(os.path.join(out, "%s.%s.%s.json" % (form, i, name)), "w") as p:
                json.dump(plans[mid], p)
            with open(os.path.join(out, "%s.%s.%s.sql" % (form, i, name)), "w") as p:
                p.write(vs[name])
            rows = run(vs[name], args, work_mem, ROWS)
            md5 = hashlib.md5(rows.encode()).hexdigest()
            if name == "base":
                base_md5 = md5
            rec = {"exec_ms": times, "median_ms": statistics.median(times),
                   "planning_ms": plans[mid]["Planning Time"],
                   "shared": plans[mid]["Plan"].get("Shared Hit Blocks", 0) + plans[mid]["Plan"].get("Shared Read Blocks", 0),
                   "rows": rows.count("\n"), "total": rows.split("\n", 1)[0].rpartition("|")[2] if rows else None,
                   "same_answer": md5 == base_md5}
        except Exception as err:  # noqa: BLE001 - reported, not judged
            rec = {"error": str(err)[:500]}
        row[name] = rec
    results.write(json.dumps(row) + "\n")
    results.flush()
results.close()
