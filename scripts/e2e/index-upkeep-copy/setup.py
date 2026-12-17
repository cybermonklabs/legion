"""Build the production-shaped starting state S0 of `embeddings`.

Production on 2026-12-16 (reads at 16:45Z and 17:36Z): 6.42M live rows, embeddings_cosine
75.4 GB (about 9.2M one-page elements, so about 2.8M dead elements for 6.4M live vectors), heap 22.8 GB,
vacuum_index_cleanup = off since 2026-12-13 (11.78M dead line pointers already at 12-13 14:03Z).
Starting state per live row L: dead elements 0.4375 L (72% old vectors of re-embedded rows, 28% deleted
rows); one vector-keeping version per live row folded into its element (2 heap TIDs per live element);
dead line pointers about 2.4 L.  Steps:
  load L + 0.1225 L rows -> btrees -> one vector-keeping pass (dead tuples, btree entries)
  -> VACUUM (INDEX_CLEANUP OFF) -> build the four HNSW graphs (fast setup settings)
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


def main():
    dsn, live, parts, out_json = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4]
    dele = int(live * DELETE_SHARE)
    res = {"live_rows_target": live, "delete_rows": dele, "steps": []}
    step = lambda name, dt, **kw: res["steps"].append(log({"step": name, "seconds": round(dt, 1), **kw}))
    fast = (f"set maintenance_work_mem = '{os.environ.get('SETUP_MWM', '64GB')}'",
            f"set max_parallel_maintenance_workers = {min(parts, 30)}", "set synchronous_commit = off")
    t0 = time.time()
    sql(dsn, open(os.path.join(HERE, "schema.sql")).read())
    r = subprocess.run([sys.executable, os.path.join(HERE, "load.py"), "rows", str(live), str(dele), str(parts), dsn, PARAMS],
                       check=True, capture_output=True, text=True)
    step("load", time.time() - t0, out=r.stdout.strip().splitlines()[-1])
    t0 = time.time()
    sql(dsn, open(os.path.join(HERE, "indexes_btree.sql")).read(), fast)
    step("btree_indexes", time.time() - t0)
    dt, n = sliced(dsn, "update embeddings set next_attempt_at = now() where abs(hashtext(id)) % {parts} = {slice}", parts,
                   ("set synchronous_commit = off",))
    step("pass1_vector_keeping", dt, rows=n)
    dt, _ = sql(dsn, "vacuum (index_cleanup off) embeddings")
    step("vacuum_index_cleanup_off_1", dt)
    t0 = time.time()
    for stmt in open(os.path.join(HERE, "indexes_hnsw.sql")).read().split(";"):
        if "create index" in stmt:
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
    sql(dsn, "checkpoint")
    json.dump(res, open(out_json, "w"), indent=1)


if __name__ == "__main__":
    main()
