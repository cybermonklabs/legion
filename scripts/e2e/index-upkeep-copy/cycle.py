"""Run one plan of the copy measurement: rebuilds, cleanups, controls and state readings on the copy.

usage: cycle.py DSN OUTDIR RUNID PLAN_JSON
Each step appends one record to OUTDIR/results.jsonl with its run id (RUNID/step-N-name), wall times,
WAL bytes (LSN difference), peak pg_wal, peak extra disk, peak memory, CPU by backend class, temp
bytes and the writer's committed rows by class over the step.  The sampler writes OUTDIR/samples.jsonl.
"""
import json
import os
import random
import re
import shutil
import subprocess
import sys
import threading
import time

import numpy as np
import psycopg2

import hnswparse

HERE = os.path.dirname(os.path.abspath(__file__))
# The server the plan controls: run.sh starts it from these, and a step stops, snapshots or restores it.
PGDATA = os.environ.get("COPY_PGDATA", "/scratch/pgdata")
SNAP = os.environ.get("COPY_SNAP", "/scratch/snap")
PGLOG = os.environ.get("COPY_PGLOG", "/scratch/pg.log")
BIN = os.environ.get("COPY_PGBIN", "/usr/lib/postgresql/18/bin")
HNSW = ["embeddings_cosine_issue", "embeddings_cosine_ask_part", "embeddings_cosine_message_block", "embeddings_cosine"]
HNSW_PRED = {"embeddings_cosine": "embedding is not null",
             "embeddings_cosine_issue": "kind = 'issue' and embedding is not null",
             "embeddings_cosine_ask_part": "kind = 'ask_part' and embedding is not null",
             "embeddings_cosine_message_block": "kind = 'message_block' and embedding is not null"}
BTREE_PRED = {
    "embeddings_pkey": "true",
    "embeddings_pending": "embedded_hash is distinct from content_hash and not dead",
    "embeddings_window_owner": "kind in ('document_block','comment_block','message_block','ask_part')",
    "embeddings_kind_project": "kind in ('issue','document_block','comment_block','message_block','ask_part')",
    "embeddings_window_unembedded_since": "kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash)",
    "embeddings_window_embedded_since": "kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash",
    "embeddings_vector_model": "kind in ('issue','document_block','comment_block','message_block','ask_part') and embedding is not null",
    "embeddings_dead_model": "kind in ('issue','document_block','comment_block','message_block','ask_part') and dead",
}


def now():
    return time.time()


def iso(t):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t))


class Run:
    def __init__(self, dsn, out, runid, plan):
        self.dsn, self.out, self.runid, self.plan = dsn, out, runid, plan
        self.res = open(os.path.join(out, "results.jsonl"), "a", buffering=1)
        self.samples = os.path.join(out, "samples.jsonl")
        self.writer = None
        self.writer_dir = None
        self.writer_n = 0
        self.sampler = None
        self.notes = []

    # --- server control ---------------------------------------------------------------------------
    def pg(self, *args):
        subprocess.run(["gosu", "postgres", f"{BIN}/pg_ctl", "-D", PGDATA, "-w", "-t", "3600", *args,
                        "-l", PGLOG], check=True)

    def stop_pg(self):
        self.pg("-m", "fast", "stop")
        subprocess.run(["sync"], check=True)

    def start_pg(self):
        self.pg("start")

    def conn(self, app="cycle"):
        c = psycopg2.connect(self.dsn, application_name=app)
        c.autocommit = True
        return c

    def q(self, sql, args=None, app="cycle"):
        c = self.conn(app)
        cur = c.cursor()
        cur.execute(sql, args)
        r = cur.fetchall() if cur.description else None
        c.close()
        return r

    # --- sampler and writer -------------------------------------------------------------------------
    def start_sampler(self):
        self.sampler = subprocess.Popen([sys.executable, os.path.join(HERE, "sampler.py"), self.dsn, PGDATA, self.samples])

    def stop_sampler(self):
        open(self.samples + ".stop", "w").close()
        self.sampler.wait(timeout=60)
        os.remove(self.samples + ".stop")

    def writer_start(self, mix, scale, sample_pct):
        self.writer_n += 1
        self.writer_dir = os.path.join(self.out, f"writer-{self.writer_n:02d}-{mix}")
        os.makedirs(self.writer_dir, exist_ok=True)
        self.writer = subprocess.Popen([sys.executable, os.path.join(HERE, "writer.py"), self.dsn, self.writer_dir, mix,
                                        str(scale), "--seed", str(1000 + self.writer_n), "--sample-pct", str(sample_pct)],
                                       stdout=open(os.path.join(self.writer_dir, "writer.out"), "w"), stderr=subprocess.STDOUT)
        return self.writer_dir

    def writer_stop(self):
        if self.writer:
            open(os.path.join(self.writer_dir, "stop"), "w").close()
            self.writer.wait(timeout=600)
            self.writer = None

    def writer_window(self, t0, t1):
        """Committed rows by class over [t0, t1] from every writer's 10 s windows, per hour."""
        rows, span, lat_max, lag = {}, 0.0, 0.0, 0.0
        for d in sorted(os.listdir(self.out)):
            p = os.path.join(self.out, d, "writer.jsonl")
            if not d.startswith("writer-") or not os.path.exists(p):
                continue
            for line in open(p):
                w = json.loads(line)
                a, b = max(w["t0"], t0), min(w["t1"], t1)
                if b <= a:
                    continue
                f = (b - a) / max(w["t1"] - w["t0"], 1e-9)
                for k, v in w["rows"].items():
                    rows[k] = rows.get(k, 0) + v * f
                span += b - a
                lat_max = max([lat_max] + [x["max"] for x in w["lat_ms"].values()])
                lag = max(lag, w["lag_max_s"])
        if span == 0:
            return None
        return {"per_h": {k: round(v * 3600 / (t1 - t0)) for k, v in rows.items()}, "covered_s": round(span),
                "stmt_latency_max_ms": round(lat_max, 1), "lag_max_s": lag}

    def summarize(self, t0, t1):
        S = []
        for line in open(self.samples):
            try:
                s = json.loads(line)
            except ValueError:
                continue
            if t0 - 6 <= s["t"] <= t1 + 6:
                S.append(s)
        if not S:
            return {}
        first = S[0]
        out = {"pg_wal_peak": max(s.get("pg_wal", 0) for s in S),
               "disk_extra_peak": max(s.get("fs_used", 0) for s in S) - first.get("fs_used", 0),
               "disk_delta": S[-1].get("fs_used", 0) - first.get("fs_used", 0),
               "mem_peak": max(s.get("mem_current", 0) for s in S),
               "mem_anon_peak": max(s.get("mem_anon", 0) for s in S),
               "mem_shmem_peak": max(s.get("mem_shmem", 0) for s in S),
               "shm_peak": max(s.get("shm_used", 0) for s in S),
               "temp_bytes": (S[-1].get("temp_bytes") or 0) - (first.get("temp_bytes") or 0)}
        if "cpu_usage_s" in first and "cpu_usage_s" in S[-1]:
            out["cpu_cores_mean_container"] = round((S[-1]["cpu_usage_s"] - first["cpu_usage_s"]) / max(S[-1]["t"] - first["t"], 1), 3)
        per = {}
        for s in S:
            for a in s.get("act", []):
                pid, btype, app, leader, cpu = a[0], a[1], a[2] or "", a[3], a[8]
                if cpu is None:
                    continue
                if btype == "parallel worker":
                    cls = "parallel_worker"
                elif app.startswith("writer"):
                    cls = "writer"
                elif btype == "autovacuum worker":
                    cls = "autovacuum"
                elif app.startswith("cycle-op"):
                    cls = "operation_leader"
                else:
                    cls = "other:" + (btype or "?")
                e = per.setdefault(pid, [cls, cpu, cpu, s["t"], s["t"]])
                e[2], e[4] = cpu, s["t"]
        cls_cpu = {}
        for cls, c0, c1, ta, tb in per.values():
            cls_cpu[cls] = cls_cpu.get(cls, 0) + (c1 - c0)
        dur = max(t1 - t0, 1)
        out["cpu_core_s"] = {k: round(v, 1) for k, v in cls_cpu.items()}
        out["cpu_cores_mean"] = {k: round(v / dur, 3) for k, v in cls_cpu.items()}
        # cores of the maintenance operation (its leader and parallel workers), per sample interval;
        # peak of the 30 s rolling mean
        last, rates, tprev = {}, [], None
        for s in S:
            tot = 0.0
            for a in s.get("act", []):
                pid, btype, app, cpu = a[0], a[1], a[2] or "", a[8]
                if cpu is None or not (btype == "parallel worker" or app.startswith("cycle-op")):
                    continue
                if pid in last and tprev is not None and s["t"] > tprev:
                    tot += (cpu - last[pid]) / (s["t"] - tprev)
                last[pid] = cpu
            if tprev is not None:
                rates.append(tot)
            tprev = s["t"]
        if rates:
            roll = np.convolve(rates, np.ones(6) / 6, mode="valid") if len(rates) >= 6 else np.array([np.mean(rates)])
            out["operation_cores_peak_30s"] = round(float(roll.max()), 2)
        out["samples"] = len(S)
        return out

    # --- steps ----------------------------------------------------------------------------------------
    def record(self, i, step, t0, t1, extra):
        rec = {"run": f"{self.runid}/step-{i:02d}-{step['do']}{('-' + step['label']) if step.get('label') else ''}",
               "step": step, "start": iso(t0), "end": iso(t1), "seconds": round(t1 - t0, 1)}
        rec.update(extra)
        try:
            rec["metrics"] = self.summarize(t0, t1)
            rec["writes"] = self.writer_window(t0, t1)
        except Exception as e:  # noqa: BLE001 - a summary failure keeps the step's own result
            rec["summary_error"] = str(e)
        self.res.write(json.dumps(rec, default=str) + "\n")
        print("RESULT " + json.dumps(rec, default=str)[:3000], flush=True)

    def lsn(self):
        return self.q("select pg_current_wal_lsn()::text")[0][0]

    def wal_between(self, a, b):
        return int(self.q("select pg_wal_lsn_diff(%s, %s)", (b, a))[0][0])

    def sizes(self):
        r = self.q("select c.relname, pg_relation_size(c.oid) from pg_class c where c.oid in "
                   "(select indexrelid from pg_index where indrelid = 'embeddings'::regclass) or c.oid = 'embeddings'::regclass "
                   "or c.oid = (select reltoastrelid from pg_class where oid = 'embeddings'::regclass)")
        return dict(r)

    def invalid_indexes(self):
        return self.q("select indexrelid::regclass::text, indisvalid, indisready from pg_index "
                      "where indrelid = 'embeddings'::regclass and not indisvalid")

    def op(self, sql, settings=(), timeout_s=None, label="op"):
        """Runs one maintenance statement in its own session; returns (seconds, notices, error)."""
        c = psycopg2.connect(self.dsn, application_name=f"cycle-op-{label}")
        c.autocommit = True
        notices = []

        class N(list):
            def append(self, x):
                notices.append((time.time(), x.strip()))

        c.notices = N()
        cur = c.cursor()
        for s in settings:
            cur.execute(s)
        if timeout_s:
            cur.execute(f"set statement_timeout = '{int(timeout_s)}s'")
        t0 = now()
        err = None
        try:
            cur.execute(sql)
        except psycopg2.Error as e:
            err = f"{e.pgcode}: {(e.pgerror or '').strip()[:500]}"
        dt = now() - t0
        c.close()
        return dt, [n for _, n in notices], err

    def s_reindex(self, step):
        settings = [f"set maintenance_work_mem = '{step.get('mwm', '64MB')}'",
                    f"set max_parallel_maintenance_workers = {step.get('workers', 2)}",
                    "set lock_timeout = 0", "set statement_timeout = 0"]
        out = []
        for idx in step.get("indexes", HNSW):
            before = self.sizes().get(idx)
            l0 = self.lsn()
            t0 = now()
            dt, notices, err = self.op(f"reindex index concurrently {idx}", settings, label="reindex")
            t1 = now()
            l1 = self.lsn()
            out.append({"index": idx, "start": iso(t0), "end": iso(t1), "seconds": round(dt, 1), "error": err,
                        "size_before": before, "size_after": self.sizes().get(idx), "wal_bytes": self.wal_between(l0, l1),
                        "notices": notices[-20:], "metrics": self.summarize(t0, t1), "writes": self.writer_window(t0, t1)})
            print("REINDEX " + json.dumps(out[-1], default=str)[:2000], flush=True)
            if err:
                break
        return {"rebuilds": out, "invalid_after": self.invalid_indexes()}

    def s_vacuum(self, step):
        opts = step.get("options", "INDEX_CLEANUP ON, PARALLEL 0, VERBOSE")
        before = self.sizes()
        l0 = self.lsn()
        dt, notices, err = self.op(f"vacuum ({opts}) embeddings", step.get("settings", []), step.get("cap_s"), label="vacuum")
        l1 = self.lsn()
        bench = [n for n in notices if re.search(r"(RemoveHeapTids|RepairGraph|MarkDeleted): |upkeep hnsw repair|hnsw vacuum progress", n)]
        repair = [dict(re.findall(r"(\w+)=(\S+)", n)) for n in notices if n.startswith("INFO:  upkeep hnsw repair")]
        progress = [n for n in notices if "hnsw vacuum progress" in n]
        return {"seconds_statement": round(dt, 1), "error": err, "wal_bytes": self.wal_between(l0, l1),
                "sizes_before": before, "sizes_after": self.sizes(), "hnsw_passes": [n for n in bench if "progress" not in n],
                "hnsw_repair": repair, "last_progress": progress[-4:],
                "verbose": [n for n in notices if "progress" not in n][:200]}

    def s_state(self, step):
        """CHECKPOINT, then read the heap's line pointers, every btree's leaf tuples and every HNSW graph."""
        t0 = now()
        self.q("checkpoint")
        c = self.conn("cycle-state")
        cur = c.cursor()
        cur.execute("begin isolation level repeatable read")
        cur.execute("select ctid::text from embeddings where embedding is not null")
        live = np.array(sorted((int(b) << 16) | int(o) for b, o in (x[0][1:-1].split(",") for x in cur.fetchall())), np.int64)
        cur.execute("select " + ", ".join(f"count(*) filter (where {p})" for p in BTREE_PRED.values()) +
                    ", count(*), count(embedding) from embeddings")
        cnt = cur.fetchone()
        cur.execute("commit")
        heap_expected = dict(zip(BTREE_PRED, cnt[:len(BTREE_PRED)]))
        cur.execute("select relname, pg_relation_filepath(oid) from pg_class where relname = 'embeddings' or relname in %s",
                    (tuple(HNSW),))
        paths = dict(cur.fetchall())
        st = {"live_rows": cnt[-2], "live_vectors": cnt[-1], "sizes": self.sizes()}
        st["heap_lp"] = hnswparse.heap_lp(hnswparse.rel_files(PGDATA, paths["embeddings"]))
        # control: pageinspect on 64 random heap pages must agree with the parser on those pages
        npages = st["heap_lp"]["pages"]
        sample = random.Random(7).sample(range(npages), min(64, npages))
        cur.execute("select b, count(*) filter (where lp_flags = 3), count(*) filter (where lp_flags = 1) from unnest(%s::int[]) b, "
                    "heap_page_items(get_raw_page('embeddings', b)) group by b", (sample,))
        pi = {r[0]: (r[1], r[2]) for r in cur.fetchall()}
        files = hnswparse.rel_files(PGDATA, paths["embeddings"])
        mism = 0
        for b in sample:
            seg, off = divmod(b, 131072)
            with open(files[seg], "rb") as f:
                f.seek(off * 8192)
                a = np.frombuffer(f.read(8192), np.uint8)[None, :]
            _, _, _, fl, _ = hnswparse.items(a)
            if (int((fl == 3).sum()), int((fl == 1).sum())) != pi.get(b, (0, 0)):
                mism += 1
        st["heap_lp_pageinspect_control"] = {"pages": len(sample), "mismatched_pages": mism}
        try:
            cur.execute("select * from pgstattuple('embeddings')")
            st["pgstattuple"] = dict(zip([d[0] for d in cur.description], cur.fetchone()))
        except psycopg2.Error as e:
            st["pgstattuple_error"] = str(e)[:200]
        bt = {}
        for idx in BTREE_PRED:
            nblk = int(self.q("select pg_relation_size(%s) / 8192", (idx,))[0][0])
            li = di = lp = 0
            if nblk > 1:
                cur.execute("select coalesce(sum(live_items) filter (where type = 'l'), 0), coalesce(sum(dead_items) filter (where type = 'l'), 0), "
                            "count(*) filter (where type = 'l') from bt_multi_page_stats(%s, 1, -1)", (idx,))
                li, di, lp = cur.fetchone()
            bt[idx] = {"leaf_items": int(li), "leaf_dead_marked": int(di), "leaf_pages": int(lp),
                       "heap_rows_matching": int(heap_expected[idx])}
            if idx in ("embeddings_pkey", "embeddings_pending") and nblk > 1:
                # heap TIDs held by leaf tuples, posting lists expanded, high keys left out (pageinspect)
                cur.execute("select coalesce(sum(case when i.tids is null then 1 else cardinality(i.tids) end), 0), "
                            "coalesce(sum(case when i.dead then 1 else 0 end), 0) "
                            "from generate_series(1, %s - 1) b cross join lateral bt_page_stats(%s, b) s "
                            "cross join lateral bt_page_items(%s, b) i where s.type = 'l' and (s.btpo_next = 0 or i.itemoffset > 1)",
                            (nblk, idx, idx))
                tids, dead = cur.fetchone()
                bt[idx]["leaf_heap_tids"] = int(tids)
                bt[idx]["leaf_tuples_lp_dead"] = int(dead)
                bt[idx]["excess_heap_tids"] = int(tids) - int(heap_expected[idx])
        st["btree"] = bt
        c.close()
        hn = {}
        for idx in HNSW:
            hn[idx] = hnswparse.hnsw_state(hnswparse.rel_files(PGDATA, paths[idx]), live)
        st["hnsw"] = hn
        st["read_seconds"] = round(now() - t0, 1)
        return st

    def s_apply(self, step):
        """Fast curve workloads: deletes, re-embeds, vector-keeping updates (optionally many per row), inserts."""
        c = self.conn("cycle-apply")
        cur = c.cursor()
        need = step.get("deletes", 0) + step.get("reembeds", 0) + step.get("keep_rows", 0)
        cur.execute("select kind, id from embeddings tablesample system (30) repeatable (%s) where embedding is not null "
                    "and id not like 'new/%%' limit %s", (step.get("seed", 11), need))
        keys = cur.fetchall()
        random.Random(step.get("seed", 11)).shuffle(keys)
        if len(keys) < need:
            raise RuntimeError(f"apply: {len(keys)} keys for {need}")
        d, r, k = step.get("deletes", 0), step.get("reembeds", 0), step.get("keep_rows", 0)
        out = {}
        t0 = now()

        def batches(ks, n=500):
            for i in range(0, len(ks), n):
                ch = ks[i:i + n]
                yield [x for x, _ in ch], [y for _, y in ch]

        for kk, ii in batches(keys[:d]):
            cur.execute("delete from embeddings e using unnest(%s::text[], %s::text[]) v(kind, id) where e.kind = v.kind and e.id = v.id", (kk, ii))
        out["deletes_s"] = round(now() - t0, 1)
        t0 = now()
        for kk, ii in batches(keys[d:d + r], 200):
            cur.execute("update embeddings e set embedding = l2_normalize(e.embedding + (select (array_agg((random() - 0.5) * 0.04))::vector(1536) "
                        "from generate_series(1, 1536))), embedded_at = now() from unnest(%s::text[], %s::text[]) v(kind, id) "
                        "where e.kind = v.kind and e.id = v.id", (kk, ii))
        out["reembeds_s"] = round(now() - t0, 1)
        t0 = now()
        per = step.get("keep_per_row", 1)
        for _ in range(per):
            for kk, ii in batches(keys[d + r:d + r + k]):
                cur.execute("update embeddings e set next_attempt_at = now() from unnest(%s::text[], %s::text[]) v(kind, id) "
                            "where e.kind = v.kind and e.id = v.id", (kk, ii))
        out["keep_s"] = round(now() - t0, 1)
        if step.get("inserts"):
            t0 = now()
            cur.execute("insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key) "
                        "select 'document_block', 'apply/' || %s || '/' || row_number() over () || '#0', 'x', md5(random()::text), 'h', 'm', "
                        "l2_normalize(e.embedding + (select (array_agg((random() - 0.5) * 0.04))::vector(1536) from generate_series(1, 1536))), 'INFRA' "
                        "from (select embedding from embeddings tablesample system (10) where embedding is not null limit %s) e",
                        (step.get("seed", 11), step["inserts"]))
            out["inserts_s"] = round(now() - t0, 1)
        c.close()
        out["applied"] = {"deletes": d, "reembeds": r, "keep_rows": k, "keep_per_row": per, "inserts": step.get("inserts", 0)}
        return out

    def s_cancel_reindex(self, step):
        """Starts REINDEX INDEX CONCURRENTLY and cancels it after_s later: what does it leave, and what clears it."""
        idx = step["index"]
        settings = [f"set maintenance_work_mem = '{step.get('mwm', '64MB')}'",
                    f"set max_parallel_maintenance_workers = {step.get('workers', 2)}"]
        box = {}
        th = threading.Thread(target=lambda: box.update(r=self.op(f"reindex index concurrently {idx}", settings, label="reindex-cancel")))
        th.start()
        time.sleep(step["after_s"])
        phase = self.q("select phase, blocks_done, blocks_total from pg_stat_progress_create_index")
        self.q("select pg_cancel_backend(pid) from pg_stat_activity where application_name = 'cycle-op-reindex-cancel'")
        th.join()
        left = self.invalid_indexes()
        drops = []
        for name, valid, ready in left:
            t0 = now()
            dt, _, err = self.op(f"drop index concurrently {name}", label="drop")
            drops.append({"index": name, "was_ready": ready, "seconds": round(dt, 1), "error": err})
        return {"phase_at_cancel": phase, "reindex_result": box.get("r", [None, None, None])[2],
                "left_invalid": left, "drops": drops, "invalid_after": self.invalid_indexes()}

    def s_geometry(self, step):
        r = self.q("""with s as (select row_number() over () rn, (ctid::text::point)[0] blk, embedding from (select ctid, embedding
              from embeddings tablesample system (%s) repeatable (8790) where embedding is not null limit 2000) x)
            select jsonb_build_object('n', (select count(*) from s), 'mean_norm', (select vector_norm(avg(embedding)) from s),
             'pair_cos_p01_10_50_90_99', (select percentile_cont(array[0.01,0.1,0.5,0.9,0.99]) within group (order by 1 - (a.embedding <=> b.embedding)) from s a join s b on b.rn = a.rn + 1000),
             'nn_cos_p10_50_90', (select percentile_cont(array[0.1,0.5,0.9]) within group (order by nn) from (select a.rn, max(1 - (a.embedding <=> b.embedding)) nn from s a join s b on b.blk <> a.blk where a.rn <= 200 group by a.rn) q))""",
                   (step.get("pct", 0.05),))
        return {"copy": r[0][0], "production_read2_20261216T173631Z": {
            "n": 2000, "mean_norm": 0.5829767076762425, "nn_cos_p10_50_90": [0.49265614519715034, 0.5757979766906751, 0.6883316814909267],
            "pair_cos_p01_10_50_90_99": [0.18341176220293476, 0.2520389491551096, 0.3369721123021753, 0.4254478953746667, 0.5074987519756721]}}

    def s_recall(self, step):
        c = self.conn("cycle-recall")
        cur = c.cursor()
        cur.execute("select embedding::text from embeddings tablesample system (0.5) repeatable (3) where embedding is not null limit %s", (step.get("n", 30),))
        qs = [r[0] for r in cur.fetchall()]
        rec = []
        for qv in qs:
            cur.execute("set enable_indexscan = on; set hnsw.ef_search = 40")
            cur.execute("select id from embeddings where embedding is not null order by embedding <=> %s::vector limit 10", (qv,))
            a = {r[0] for r in cur.fetchall()}
            cur.execute("set enable_indexscan = off; set enable_bitmapscan = off")
            cur.execute("select id from embeddings where embedding is not null order by embedding <=> %s::vector limit 10", (qv,))
            b = {r[0] for r in cur.fetchall()}
            cur.execute("reset enable_indexscan; reset enable_bitmapscan")
            rec.append(len(a & b) / 10)
        c.close()
        return {"recall_at_10_ef40": round(float(np.mean(rec)), 4), "queries": len(rec)}

    def run(self):
        self.start_sampler()
        try:
            for i, step in enumerate(self.plan):
                t0 = now()
                do = step["do"]
                extra = {}
                print(f"STEP {i} {iso(t0)} {json.dumps(step)}", flush=True)
                if do == "writer":
                    extra["dir"] = self.writer_start(step["mix"], step.get("scale", 1.0), step.get("sample_pct", 20))
                elif do == "writer_stop":
                    self.writer_stop()
                elif do == "wait":
                    time.sleep(step["seconds"])
                elif do == "snapshot":
                    self.stop_pg()
                    shutil.rmtree(os.path.join(SNAP, step["name"]), ignore_errors=True)
                    os.makedirs(SNAP, exist_ok=True)
                    subprocess.run(["cp", "-a", "--reflink=auto", PGDATA, os.path.join(SNAP, step["name"])], check=True)
                    self.start_pg()
                elif do == "restore":
                    self.writer_stop()
                    self.stop_pg()
                    shutil.rmtree(PGDATA)
                    subprocess.run(["cp", "-a", "--reflink=auto", os.path.join(SNAP, step["name"]), PGDATA], check=True)
                    self.start_pg()
                elif do == "sql":
                    dt, notices, err = self.op(step["sql"], step.get("settings", []), label=step.get("label", "sql"))
                    extra = {"error": err, "notices": notices[-50:]}
                else:
                    extra = getattr(self, "s_" + do)(step)
                self.record(i, step, t0, now(), extra)
        finally:
            self.writer_stop()
            self.stop_sampler()


if __name__ == "__main__":
    dsn, out, runid, plan = sys.argv[1:5]
    Run(dsn, out, runid, json.load(open(plan))).run()
