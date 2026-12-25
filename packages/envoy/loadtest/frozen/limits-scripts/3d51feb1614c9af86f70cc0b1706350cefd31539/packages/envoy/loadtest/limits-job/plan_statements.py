#!/usr/bin/env python3
"""plan_statements.py: the plan's scan list from the statement texts a server sent.

  plan_statements.py extract OUT.jsonl LOG...
      every statement text in the Postgres logs LOG (stderr format, logged with
      log_min_duration_statement = 0: "LOG:  duration: <n> ms  execute <name>: <text>" or
      "... statement: <text>", continuation lines indented) that plannable() keeps, one JSON
      object a line: {"sha256", "query"}, each distinct text once.
  plan_statements.py plan STATEMENTS.jsonl [OUTDIR] PSQL-ARGS...
      STATEMENTS: one JSON object a line with the statement's "text" (the statement-capture
      mode's form) or "query" (extract's), and optionally its "sha256"; else its id is the
      SHA-256 of the text. OUTDIR defaults to STATEMENTS' directory.
      EXPLAIN (GENERIC_PLAN, VERBOSE, FORMAT JSON) of each text plannable() keeps, on the database the psql
      arguments name, inside BEGIN READ ONLY ... ROLLBACK (EXPLAIN without ANALYZE runs nothing).
      Writes OUTDIR/plan-relations.tsv (sha256, relation, table, kind), OUTDIR/plan-failures.tsv
      (sha256, error), OUTDIR/plan-left-out.tsv (sha256, the text as JSON) and OUTDIR/scan-list.txt:
      every table and index the plans scan, schema-qualified, and for each such table that has one
      its TOAST table and TOAST index, named toast:<schema.table> and toast-index:<schema.table>
      (their pg_toast names differ between copies). Exits 1 when any text fails to plan: its
      relations are unknown.
"""
import hashlib
import json
import os
import re
import subprocess
import sys

UTILITY = ("begin", "commit", "rollback", "end", "start transaction", "set ", "reset ", "show ",
           "savepoint", "release ", "discard", "listen", "unlisten", "notify", "deallocate",
           "select set_config(", "select pg_advisory", "select pg_try_advisory", "alter system")
COMMENT = re.compile(r"--[^\n]*|/\*.*?\*/", re.S)
PREFIX = re.compile(r"^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? \S+ .*?(LOG|ERROR|WARNING|DETAIL|STATEMENT|HINT|NOTICE|CONTEXT):  (.*)$")
TEXT = re.compile(r"^(?:duration: [\d.]+ ms  )?(?:execute [^:]+|statement): (.*)$", re.S)


def plannable(text):
    """Whether a statement text is one to plan: not a session, transaction or server-setting command
    (UTILITY), which scans nothing, and not wholly SQL comments, an empty query, which EXPLAIN
    cannot wrap. pgx's ping (pgconn.Ping) sends such a text, "-- ping"."""
    return bool(COMMENT.sub("", text).strip()) and not " ".join(text.split()).lower().startswith(UTILITY)


def statement_texts(lines):
    """The statement texts of Postgres log lines, in order, those plannable() keeps."""
    texts, current = [], None

    def close():
        if current is not None:
            text = current.strip()
            if plannable(text):
                texts.append(text)

    for raw in lines:
        line = raw.rstrip("\n")
        m = PREFIX.match(line)
        if m:
            close()
            current = None
            if m.group(1) == "LOG":
                t = TEXT.match(m.group(2))
                if t:
                    current = t.group(1)
        elif current is not None and (line.startswith("\t") or line.startswith(" ")):
            current += "\n" + line
    close()
    return texts


def extract(out, logs):
    seen = {}
    for path in logs:
        with open(path, errors="replace") as f:
            for text in statement_texts(f):
                seen.setdefault(hashlib.sha256(text.encode()).hexdigest(), text)
    with open(out, "w") as f:
        for sha, text in seen.items():
            f.write(json.dumps({"sha256": sha, "query": text}) + "\n")
    print(f"STATEMENTS {len(seen)} distinct texts written to {out}")


def relation_of(node):
    """The schema-qualified relation a plan node scans. Postgres names the schema only under
    VERBOSE, and a catalog table read with no schema is no table of public."""
    if "Schema" not in node:
        raise ValueError(f"plan node {node['Node Type']} on {node['Relation Name']} names no schema (EXPLAIN without VERBOSE)")
    return f"{node['Schema']}.{node['Relation Name']}"


def plan_relations(node, indexes, found, table=None):
    """Adds (relation, table, kind) of every scan of the JSON plan node to found."""
    here = None
    if "Relation Name" in node:
        here = relation_of(node)
        found.add((here, here, "table"))
    if "Index Name" in node:
        name, owner = indexes.get(node["Index Name"], (None, None))
        owner = here or owner or table
        if name is None:
            name = f"{owner.split('.')[0]}.{node['Index Name']}" if owner else node["Index Name"]
        found.add((name, owner, "index"))
    for idx in node.get("Conflict Arbiter Indexes", []):
        name, owner = indexes.get(idx, (f"{(here or 'public').split('.')[0]}.{idx}", here))
        found.add((name, owner, "index"))
    for child in node.get("Plans", []):
        plan_relations(child, indexes, found, here or table)
    return found


def psql_rows(psql, sql):
    p = subprocess.run(psql + ["-X", "-q", "-tA", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-c", sql],
                       capture_output=True, text=True, check=True)
    return [line.split("\t") for line in p.stdout.splitlines() if line]


def statement_rows(path):
    """(id, text) of each line of a statements file: its "text" (the statement-capture mode's) or
    "query" (extract's), its id the "sha256" given or the SHA-256 of the text."""
    with open(path) as f:
        content = f.read()
    for line in content.splitlines():
        if not line.strip():
            continue
        row = json.loads(line)
        text = row.get("text", row.get("query"))
        yield row.get("sha256") or hashlib.sha256(text.encode()).hexdigest(), text


def explain_json(psql, text):
    """The JSON plan of text's generic plan, or None and the error."""
    sql = ("begin read only;\nset local statement_timeout = '20s';\nexplain (generic_plan, verbose, format json)\n"
           + text.rstrip().rstrip(";") + ";\nrollback;\n")
    p = subprocess.run(psql + ["-X", "-q", "-tA", "-v", "ON_ERROR_STOP=1"], input=sql, capture_output=True, text=True)
    if p.returncode != 0:
        return None, " ".join(p.stderr.split())[:300]
    return json.loads(p.stdout[p.stdout.index("["):p.stdout.rindex("]") + 1])[0]["Plan"], None


def plan(statements, outdir, psql):
    os.makedirs(outdir, exist_ok=True)
    indexes = {r[0]: (r[1], r[2]) for r in psql_rows(psql, """
        select c.relname, n.nspname || '.' || c.relname, tn.nspname || '.' || t.relname
        from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace
        join pg_class t on t.oid = i.indrelid join pg_namespace tn on tn.oid = t.relnamespace
        where n.nspname not in ('pg_toast')""")}
    relations, failures, left_out, planned = [], [], [], 0
    for sha, text in statement_rows(statements):
        if not plannable(text):
            left_out.append((sha, text))
            continue
        node, err = explain_json(psql, text)
        if node is None:
            failures.append((sha, err))
            continue
        planned += 1
        for rel, table, kind in sorted(plan_relations(node, indexes, set()), key=str):
            relations.append((sha, rel, table or "", kind))
    tables = sorted({r[1] for r in relations if r[3] == "table"})
    toast = {}
    if tables:
        for t, has in psql_rows(psql, f"""
            select n.nspname || '.' || c.relname, (c.reltoastrelid <> 0)::text
            from pg_class c join pg_namespace n on n.oid = c.relnamespace
            where n.nspname || '.' || c.relname = any('{{{",".join(tables)}}}'::text[])"""):
            toast[t] = has == "true"
    scan = sorted({r[1] for r in relations})
    scan += [f"{kind}:{t}" for t in tables if toast.get(t) for kind in ("toast", "toast-index")]
    with open(os.path.join(outdir, "plan-relations.tsv"), "w") as f:
        f.writelines("\t".join(r) + "\n" for r in relations)
    with open(os.path.join(outdir, "plan-failures.tsv"), "w") as f:
        f.writelines(f"{sha}\t{err}\n" for sha, err in failures)
    with open(os.path.join(outdir, "plan-left-out.tsv"), "w") as f:
        f.writelines(f"{sha}\t{json.dumps(text)}\n" for sha, text in left_out)
    with open(os.path.join(outdir, "scan-list.txt"), "w") as f:
        f.write(f"# scan-list.txt: every table and index the generic plans of {os.path.basename(statements)} scan, "
                "and each such table's TOAST table and TOAST index (toast:, toast-index:)\n")
        f.writelines(r + "\n" for r in scan)
    print(f"PLAN-SUMMARY statements={planned + len(failures) + len(left_out)} left_out={len(left_out)} failed={len(failures)} "
          f"relations={len(scan)} out={outdir}")
    return not failures


if __name__ == "__main__":
    if len(sys.argv) > 2 and sys.argv[1] == "extract":
        extract(sys.argv[2], sys.argv[3:])
    elif len(sys.argv) > 2 and sys.argv[1] == "plan":
        # plan STATEMENTS [OUTDIR] PSQL-ARGS...: OUTDIR defaults to the statements file's directory.
        rest = sys.argv[3:]
        outdir = os.path.dirname(os.path.abspath(sys.argv[2]))
        if rest and not rest[0].startswith("-"):
            outdir, rest = rest[0], rest[1:]
        sys.exit(0 if plan(sys.argv[2], outdir, ["psql"] + rest) else 1)
    else:
        sys.exit(__doc__)
