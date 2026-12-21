"""Build the production-shaped starting state S0 of `embeddings`.

Production on 2026-12-16 (reads at 16:45Z and 17:36Z): 6.42M live rows, embeddings_cosine
75.4 GB (about 9.2M one-page elements, so about 2.8M dead elements for 6.4M live vectors), heap 22.8 GB,
vacuum_index_cleanup = off since 2026-12-13 (11.78M dead line pointers already at 12-13 14:03Z).
Starting state per live row L: dead elements 0.4375 L (72% old vectors of re-embedded rows, 28% deleted
rows); one vector-keeping version per live row folded into its element (2 heap TIDs per live element);
dead line pointers about 2.4 L.  Steps:
  load L + 0.1225 L rows -> btrees -> one vector-keeping pass (dead tuples, btree entries)
  -> VACUUM (INDEX_CLEANUP OFF) -> build the HNSW graphs, schema.sql's four or each one the migrated table
     holds (fast setup settings)
  -> re-embed 0.315 L rows (new elements; old elements die) -> delete the 0.1225 L rows
  -> one vector-keeping pass (each live element gains a dead TID) -> VACUUM (INDEX_CLEANUP OFF), ANALYZE.
The setup's own build memory is SETUP_MWM (default 64GB): a small copy on a small server sets it lower.
usage: setup.py DSN LIVE PARTS OUT_JSON
"""
import json
import os
import subprocess
import sys
import threading
import time

import corpus

HERE = os.path.dirname(os.path.abspath(__file__))
# CORPUS_PARAMS overrides the fitted parameters, as a calibration's trial does.
PARAMS = os.environ.get("CORPUS_PARAMS") or json.dumps(corpus.FITTED)
# The rows loaded only to be deleted, and the live rows re-embedded, as shares of the live rows.
DELETE_SHARE = 0.1225
REEMBED_FRACTION = 0.315


def log(rec):
    rec["at"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    print("SETUP " + json.dumps(rec), flush=True)
    return rec


def sql(dsn, text, settings=()):
    import psycopg2  # summary.py imports this file for its shares, with no driver installed
    conn = psycopg2.connect(dsn, application_name="setup")
    conn.autocommit = True
    cur = conn.cursor()
    for s in settings:
        cur.execute(s)
    t0 = time.time()
    cur.execute(text)
    dt = time.time() - t0
    r = cur.rowcount
    conn.close()
    return dt, r


def sliced(dsn, template, parts, settings=()):
    """Runs template (with {slice} and {parts}) in parts sessions at once."""
    out = [None] * parts

    def one(i):
        out[i] = sql(dsn, template.format(slice=i, parts=parts), settings)

    t0 = time.time()
    ths = [threading.Thread(target=one, args=(i,)) for i in range(parts)]
    for t in ths:
        t.start()
    for t in ths:
        t.join()
    return time.time() - t0, sum(r for _, r in out)


def migrated_indexes(dsn):
    """Each index of the migrated embeddings, in OID order: (name, method, its definition, and the
    constraint that owns it, or None)."""
    import psycopg2
    conn = psycopg2.connect(dsn, application_name="setup")
    cur = conn.cursor()
    cur.execute("""select i.relname, am.amname, pg_get_indexdef(i.oid), c.conname
        from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am am on am.oid = i.relam
        left join pg_constraint c on c.conindid = i.oid and c.conrelid = x.indrelid
        where x.indrelid = 'embeddings'::regclass order by i.oid""")
    rows = cur.fetchall()
    conn.close()
    return rows


def index_names(dsn):
    """The HNSW and btree index names of embeddings, as the catalog holds them now."""
    import psycopg2
    conn = psycopg2.connect(dsn, application_name="setup")
    cur = conn.cursor()
    cur.execute("""select i.relname, am.amname from pg_index x join pg_class i on i.oid = x.indexrelid
        join pg_am am on am.oid = i.relam where x.indrelid = 'embeddings'::regclass""")
    rows = cur.fetchall()
    conn.close()
    return {"hnsw": sorted(n for n, am in rows if am == "hnsw"), "btree": sorted(n for n, am in rows if am == "btree")}


def main():
    dsn, live, parts, out_json = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4]
    dele = int(live * DELETE_SHARE)
    # SETUP_TABLE=migrated builds the copy in the embeddings table a server's migrations made: every
    # index of those migrations, each dropped before the load and made again from its own definition,
    # and the table's triggers off for the load alone. Otherwise schema.sql makes the table.
    migrated = os.environ.get("SETUP_TABLE") == "migrated"
    res = {"live_rows_target": live, "delete_rows": dele, "table": "migrated" if migrated else "schema.sql", "steps": []}
    step = lambda name, dt, **kw: res["steps"].append(log({"step": name, "seconds": round(dt, 1), **kw}))
    fast = (f"set maintenance_work_mem = '{os.environ.get('SETUP_MWM', '64GB')}'",
            f"set max_parallel_maintenance_workers = {min(parts, 30)}", "set synchronous_commit = off")
    t0 = time.time()
    if migrated:
        indexes = migrated_indexes(dsn)
        res["migrated_indexes"] = [[n, am, d, c] for n, am, d, c in indexes]
        # A constraint's index stays: dropping it could take what depends on it.
        for name, _, _, constraint in indexes:
            if constraint is None:
                sql(dsn, f'drop index "{name}"')
        sql(dsn, "create extension if not exists pageinspect")
        sql(dsn, "alter table embeddings disable trigger user")
        btree = [d for _, am, d, c in indexes if am != "hnsw" and c is None]
        hnsw = [d for _, am, d, c in indexes if am == "hnsw" and c is None]
    else:
        sql(dsn, open(os.path.join(HERE, "schema.sql")).read())
        btree = [open(os.path.join(HERE, "indexes_btree.sql")).read()]
        hnsw = [s for s in open(os.path.join(HERE, "indexes_hnsw.sql")).read().split(";") if "create index" in s]
    r = subprocess.run([sys.executable, os.path.join(HERE, "load.py"), "rows", str(live), str(dele), str(parts), dsn, PARAMS],
                       check=True, capture_output=True, text=True)
    step("load", time.time() - t0, out=r.stdout.strip().splitlines()[-1])
    t0 = time.time()
    for stmt in btree:
        sql(dsn, stmt, fast)
    step("btree_indexes", time.time() - t0)
    dt, n = sliced(dsn, "update embeddings set next_attempt_at = now() where abs(hashtext(id)) % {parts} = {slice}", parts,
                   ("set synchronous_commit = off",))
    step("pass1_vector_keeping", dt, rows=n)
    dt, _ = sql(dsn, "vacuum (index_cleanup off) embeddings")
    step("vacuum_index_cleanup_off_1", dt)
    t0 = time.time()
    for stmt in hnsw:
        dt, _ = sql(dsn, stmt, fast)
        step("hnsw_build_old_graph", dt, stmt=" ".join(stmt.split())[:90])
    light = os.environ.get("SETUP_LIGHT") == "1"  # trigger runs: no re-embeds and no second pass
    if not light:
        sql(dsn, "create unlogged table reembed_stage (kind text, id text, embedding vector(1536))")
        t0 = time.time()
        r = subprocess.run([sys.executable, os.path.join(HERE, "load.py"), "reembed", str(live), str(dele), str(REEMBED_FRACTION),
                            str(parts), dsn, PARAMS],
                           check=True, capture_output=True, text=True)
        step("reembed_stage", time.time() - t0, out=r.stdout.strip().splitlines()[-1])
        dt, n = sliced(dsn, "update embeddings e set embedding = s.embedding, embedded_at = now() from reembed_stage s "
                            "where e.kind = s.kind and e.id = s.id and abs(hashtext(s.id)) % {parts} = {slice}", parts,
                       ("set synchronous_commit = off",))
        step("reembed_update", dt, rows=n)
        sql(dsn, "drop table reembed_stage")
    dt, n = sliced(dsn, "delete from embeddings where project_key = 'ZZDEL' and abs(hashtext(id)) % {parts} = {slice}", parts)
    step("delete_rows", dt, rows=n)
    if not light:
        dt, n = sliced(dsn, "update embeddings set next_attempt_at = now() where abs(hashtext(id)) % {parts} = {slice}", parts,
                       ("set synchronous_commit = off",))
        step("pass2_vector_keeping", dt, rows=n)
    dt, _ = sql(dsn, "vacuum (index_cleanup off) embeddings")
    step("vacuum_index_cleanup_off_2", dt)
    sql(dsn, "alter table embeddings set (vacuum_index_cleanup = off)")
    dt, _ = sql(dsn, "analyze embeddings")
    step("analyze", dt)
    if migrated:
        sql(dsn, "alter table embeddings enable trigger user")
    res["indexes"] = index_names(dsn)
    sql(dsn, "checkpoint")
    json.dump(res, open(out_json, "w"), indent=1)


if __name__ == "__main__":
    main()
