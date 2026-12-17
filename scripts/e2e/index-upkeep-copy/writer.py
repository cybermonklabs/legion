"""Production's write mix on `embeddings`, at a set rate, with committed counts by class.

Mixes (rows per hour, production 2026-12-12 17:50-18:39Z: 46k updates, 10.5k inserts, 2.4k deletes;
>=150k re-embeds/day; Query Insights 2026-12-15T17Z..16T17Z: claims 18.8k rows/h = commits 18.8k
rows/h, 99.94% of claimed rows committed):
  today     new rows: insert (vector NULL) -> claim -> X retries -> settle (vector set)
            re-embeds: enqueue (text changes, vector kept) -> claim -> X retries -> settle (new vector)
            deletes.  X = 1 with p 0.13, else 0 ([INFERENCE]: RETRY_SHARE below stands for the ~2.2k/h
            of updates beyond enqueue + claim + commit (extendClaim, retryRows); no read split them).
  post6816  no claim and no retry rewrite: re-embed = enqueue + settle; new row = insert + settle.
Classes counted per committed statement: insert, delete, upd_vec_change (settle), upd_vec_keep
(enqueue, claim, retry).  Statement SQL follows cybermonklabs/legion main's embedqueue/*.go.

usage: writer.py DSN OUTDIR MIX SCALE [--maxbatch N] [--workers N] [--seed S] [--sample-pct P]
Stops when OUTDIR/stop exists.  Writes OUTDIR/writer.jsonl (10 s windows) and OUTDIR/stmts.tsv.
"""
import argparse
import hashlib
import heapq
import json
import os
import queue
import random
import threading
import time

import numpy as np

import corpus

RATES = {"today": {"insert": 10500, "reembed": 6200, "delete": 2400},
         "post6816": {"insert": 10500, "reembed": 6200, "delete": 2400}}
# [INFERENCE] The share of pending rows that take one retry rewrite under today's mix: chosen so the
# updates beyond enqueue, claim and commit come to production's ~2.2k/h; no read measured it.
RETRY_SHARE = 0.13

# The enqueue (embeddings_enqueue_window, 20261109120000): insert ... on conflict do update, which
# inserts a new row (vector NULL) or rewrites a changed text in place (vector kept).
UPSERT = """insert into embeddings as e (kind, id, text_snapshot, content_hash, covers, project_key)
            select k, i, t, h, string_to_array(c, ','), p
            from unnest(%s::text[], %s::text[], %s::text[], %s::text[], %s::text[], %s::text[]) v(k, i, t, h, p, c)
            on conflict (kind, id) do update
              set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
                  covers = excluded.covers, project_key = excluded.project_key, attempt_count = 0,
                  confirmed_failures = 0, next_attempt_at = now(), dead = false, dead_model = null,
                  pending_since = now()
              where e.content_hash is distinct from excluded.content_hash"""

SQL = {
    "insert": UPSERT,
    "enqueue": UPSERT,
    "claim": """update embeddings e set next_attempt_at = now() + interval '5 minutes'
                from unnest(%s::text[], %s::text[]) v(kind, id)
                where e.kind = v.kind and e.id = v.id""",
    "retry": """update embeddings e set attempt_count = e.attempt_count + 1, next_attempt_at = now() + interval '30 seconds',
                dead = false, dead_model = null
                from unnest(%s::text[], %s::text[]) v(kind, id)
                where e.kind = v.kind and e.id = v.id""",
    "settle": """update embeddings e
                 set embedding = case when e.embedding is null then v.emb::vector
                                      else l2_normalize(e.embedding + v.emb::vector) end,
                     embedded_hash = e.content_hash, model = %s, embedded_at = now(), attempt_count = 0,
                     confirmed_failures = 0, next_attempt_at = now()
                 from unnest(%s::text[], %s::text[], %s::text[]) v(kind, id, emb)
                 where e.kind = v.kind and e.id = v.id""",
    "delete": """delete from embeddings e using unnest(%s::text[], %s::text[]) v(kind, id)
                 where e.kind = v.kind and e.id = v.id""",
}
CLASS = {"insert": "insert", "delete": "delete", "settle": "upd_vec_change",
         "enqueue": "upd_vec_keep", "claim": "upd_vec_keep", "retry": "upd_vec_keep"}


def offered_per_hour(mix, scale):
    """The rows each class offers in an hour once the pipeline is full: every arrival's statements,
    by the life follow() gives a pending row."""
    r = {k: v * scale for k, v in RATES[mix].items()}
    pending = r["insert"] + r["reembed"]
    out = {"insert": r["insert"], "delete": r["delete"], "upd_vec_change": pending}
    if mix == "today":
        out["upd_vec_keep"] = r["reembed"] + pending + RETRY_SHARE * pending
    else:
        out["upd_vec_keep"] = r["reembed"]
    return out


def statements_per_hour(mix, scale):
    """The same hour by statement type, which offered_per_hour groups into classes."""
    r = {k: v * scale for k, v in RATES[mix].items()}
    pending = r["insert"] + r["reembed"]
    out = {"insert": r["insert"], "enqueue": r["reembed"], "delete": r["delete"], "settle": pending}
    if mix == "today":
        out["claim"] = pending
        out["retry"] = RETRY_SHARE * pending
    return out


class Gen:
    def __init__(self, seed):
        self.rng = np.random.default_rng(seed)
        self.model = corpus.Model(corpus.Params(**json.loads(os.environ.get("CORPUS_PARAMS") or json.dumps(corpus.FITTED))))
        tot = sum(corpus.KIND_SHARE.values())
        self.kinds = list(corpus.KIND_SHARE)
        self.kp = np.array([corpus.KIND_SHARE[k] / tot for k in self.kinds])

    def text(self, kind):
        t = self.model.text(kind, self.rng)
        return t.decode(), hashlib.sha256(t).hexdigest()

    def new_vector(self):
        v, _ = self.model.owner_vectors("new", int(self.rng.integers(0, 1 << 40)), 1)
        return corpus.vec_literal(v[0])

    def delta(self):
        p = self.model.p
        y = self.rng.standard_normal(p.K).astype(np.float32) * self.model.sd * p.s_block
        d = (y @ self.model.B.T) + self.rng.standard_normal(corpus.DIM).astype(np.float32) * (p.s_iso * 0.25 / np.sqrt(corpus.DIM))
        return corpus.vec_literal(d)


def extra_rewrites(rng, mix):
    if mix != "today":
        return 0
    return 1 if rng.random() < RETRY_SHARE else 0


def sample_keys(dsn, sample_pct, seed):
    """The live keys the writer re-embeds and deletes: a repeatable table sample of embedded rows."""
    import psycopg2
    conn = psycopg2.connect(dsn, application_name="writer-setup")
    conn.autocommit = True
    cur = conn.cursor()
    cur.execute("select kind, id from embeddings tablesample system (%s) repeatable (%s) "
                "where embedding is not null and project_key <> 'ZZDEL'", (sample_pct, seed))
    keys = cur.fetchall()
    conn.close()
    return keys


class Writer:
    def __init__(self, a, keys=None):
        self.a = a
        self.out = a.outdir
        os.makedirs(self.out, exist_ok=True)
        self.rng = random.Random(a.seed)
        self.gen = Gen(a.seed)
        self.q = queue.Queue()
        self.heap = []
        self.lock = threading.Lock()
        self.win = self.new_window()
        self.tot = {}
        self.stmts = open(os.path.join(self.out, "stmts.tsv"), "a", buffering=1)
        self.newn = 0
        if keys is None:
            keys = sample_keys(a.dsn, a.sample_pct, a.seed)
        keys = list(keys)
        self.rng.shuffle(keys)
        nd = len(keys) * 2 // 7
        self.del_pool = keys[:nd]
        self.re_pool = keys[nd:]
        print(json.dumps({"writer_keys": len(keys), "delete_pool": nd, "reembed_pool": len(self.re_pool),
                          "offered_per_hour": offered_per_hour(a.mix, a.scale)}), flush=True)

    def new_window(self):
        return {"t0": time.time(), "rows": {}, "stmts": {}, "lat": {}, "lag_max": 0.0, "errors": 0}

    def schedule(self, due, typ, key, rest=0):
        heapq.heappush(self.heap, (due, self.rng.random(), typ, key, rest))

    def arrivals(self, now, last):
        dt = now - last
        rates = RATES[self.a.mix]
        for what, per_h in rates.items():
            lam = per_h * self.a.scale / 3600.0 * dt
            n = np.random.poisson(lam)
            for _ in range(n):
                due = last + self.rng.random() * dt
                if what == "insert":
                    kind = self.gen.kinds[int(np.searchsorted(np.cumsum(self.gen.kp), self.rng.random()))]
                    self.newn += 1
                    kid = (kind, f"new/{self.a.seed}/{self.newn}#0" if kind != "issue" else f"NEW-{self.a.seed}-{self.newn}")
                    self.schedule(due, "insert", kid, extra_rewrites(self.gen.rng, self.a.mix))
                elif what == "reembed" and self.re_pool:
                    self.schedule(due, "enqueue", self.re_pool.pop(), extra_rewrites(self.gen.rng, self.a.mix))
                elif what == "delete" and self.del_pool:
                    self.schedule(due, "delete", self.del_pool.pop(), 0)

    def follow(self, typ, key, rest, now):
        """The next step of a pending row's life after typ committed."""
        if typ in ("insert", "enqueue"):
            if self.a.mix == "today":
                self.schedule(now + self.rng.uniform(1, 5), "claim", key, rest)
            else:
                self.schedule(now + self.rng.uniform(5, 20), "settle", key, 0)
        elif typ in ("claim", "retry"):
            if rest > 0:
                self.schedule(now + self.rng.uniform(20, 40), "retry", key, rest - 1)
            else:
                self.schedule(now + self.rng.uniform(5, 20), "settle", key, 0)

    def params(self, typ, keys):
        ks = [k for k, _ in keys]
        ids = [i for _, i in keys]
        if typ in ("insert", "enqueue"):
            ts, hs, ps, cs = [], [], [], []
            for k in ks:
                t, h = self.gen.text(k)
                ts.append(t); hs.append(h)
                ps.append(corpus.PROJECTS[self.rng.randrange(len(corpus.PROJECTS))])
                cs.append(",".join(f"b-{self.rng.getrandbits(32):08x}" for _ in range(1 + self.rng.randrange(4))))
            return (ks, ids, ts, hs, ps, cs)
        if typ == "settle":
            embs = [self.gen.new_vector() if i.startswith(("new/", "NEW-")) else self.gen.delta() for i in ids]
            return (corpus.MODEL, ks, ids, embs)
        return (ks, ids)

    def worker(self, wid):
        import psycopg2
        conn = psycopg2.connect(self.a.dsn, application_name=f"writer-{wid}")
        conn.autocommit = True
        cur = conn.cursor()
        while True:
            item = self.q.get()
            if item is None:
                return
            typ, batch, lag = item
            keys = [k for k, _ in batch]
            t0 = time.time()
            try:
                p = self.params(typ, keys)
                t0 = time.time()
                cur.execute(SQL[typ], p)
                n = cur.rowcount
                lat = time.time() - t0
                ok = True
            except Exception as e:  # noqa: BLE001 - counted and logged, the run goes on
                lat, n, ok = time.time() - t0, 0, False
                print(json.dumps({"error": typ, "msg": str(e)[:300]}), flush=True)
            now = time.time()
            with self.lock:
                w = self.win
                if ok:
                    c = CLASS[typ]
                    w["rows"][c] = w["rows"].get(c, 0) + n
                    w["stmts"][typ] = w["stmts"].get(typ, 0) + 1
                    w["lat"].setdefault(typ, []).append(lat)
                    self.tot[c] = self.tot.get(c, 0) + n
                    for k, rest in batch:
                        self.follow(typ, k, rest, now)
                else:
                    w["errors"] += 1
                    for k, rest in batch:  # a failed write is tried again 2 s later
                        self.schedule(now + 2, typ, k, rest)
                w["lag_max"] = max(w["lag_max"], lag)
            self.stmts.write(f"{t0:.3f}\t{typ}\t{len(batch)}\t{n}\t{lat * 1000:.2f}\t{int(ok)}\n")

    def flush_window(self, f):
        with self.lock:
            w, self.win = self.win, self.new_window()
        rec = {"t0": round(w["t0"], 3), "t1": round(time.time(), 3), "rows": w["rows"], "stmts": w["stmts"],
               "lat_ms": {k: {"n": len(v), "p50": round(float(np.percentile(v, 50)) * 1000, 2),
                              "p99": round(float(np.percentile(v, 99)) * 1000, 2),
                              "max": round(max(v) * 1000, 2)} for k, v in w["lat"].items()},
               "lag_max_s": round(w["lag_max"], 2), "errors": w["errors"], "pending_events": len(self.heap),
               "pools": {"reembed": len(self.re_pool), "delete": len(self.del_pool)}, "tot": dict(self.tot)}
        f.write(json.dumps(rec) + "\n")
        f.flush()

    def run(self):
        threads = [threading.Thread(target=self.worker, args=(i,), daemon=True) for i in range(self.a.workers)]
        for t in threads:
            t.start()
        f = open(os.path.join(self.out, "writer.jsonl"), "a")
        last = time.time()
        lastwin = last
        stop = os.path.join(self.out, "stop")
        while not os.path.exists(stop):
            now = time.time()
            with self.lock:
                self.arrivals(now, last)
                last = now
                due = {}
                while self.heap and self.heap[0][0] <= now:
                    d, _, typ, key, rest = heapq.heappop(self.heap)
                    due.setdefault(typ, []).append((key, rest, now - d))
            for typ, items in due.items():
                for i in range(0, len(items), self.a.maxbatch):
                    chunk = items[i:i + self.a.maxbatch]
                    self.q.put((typ, [(k, r) for k, r, _ in chunk], max(l for _, _, l in chunk)))
            if now - lastwin >= 10:
                self.flush_window(f)
                lastwin = now
            time.sleep(0.2)
        for _ in threads:
            self.q.put(None)
        for t in threads:
            t.join(timeout=120)
        self.flush_window(f)
        print(json.dumps({"writer_done": True, "tot": self.tot}), flush=True)


def parser():
    ap = argparse.ArgumentParser()
    ap.add_argument("dsn")
    ap.add_argument("outdir")
    ap.add_argument("mix", choices=list(RATES))
    ap.add_argument("scale", type=float)
    ap.add_argument("--maxbatch", type=int, default=96)
    ap.add_argument("--workers", type=int, default=8)
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--sample-pct", type=float, default=10.0)
    return ap


if __name__ == "__main__":
    Writer(parser().parse_args()).run()
