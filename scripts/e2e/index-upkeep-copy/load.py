"""Parallel binary COPY of the corpus into `embeddings`, and staging of re-embedded vectors.

`python3 load.py rows LIVE DELETE PARTS DSN PARAMS`  loads every owner (live and to-delete) in PARTS
processes; to-delete owners carry project_key 'ZZDEL' so the setup can delete them by index.
`python3 load.py reembed LIVE DELETE FRACTION PARTS DSN PARAMS`  writes a new vector for FRACTION of
the live rows (deterministic choice) into table reembed_stage(kind, id, embedding).
owner_rows, owner_ids and reembed_picks are also what summary.py reads the corpus's expected
statistics from, so a copy is checked against the same draws that built it.
"""
import hashlib
import io
import multiprocessing as mp
import struct
import sys
import time

import numpy as np

import corpus

COLS = "(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, project_key, covers)"
HDR = b"PGCOPY\n\xff\r\n\x00" + struct.pack(">ii", 0, 0)
TRL = struct.pack(">h", -1)


def f_text(b):
    return struct.pack(">i", len(b)) + b


def f_null():
    return struct.pack(">i", -1)


def f_ts(us):
    return struct.pack(">iq", 8, us)


def f_textarr(items):
    body = struct.pack(">iiiii", 1, 0, 25, len(items), 1) + b"".join(f_text(x) for x in items)
    return struct.pack(">i", len(body)) + body


def f_vec(v):
    b = corpus.vec_binary_field(v)
    return struct.pack(">i", len(b)) + b


class Stream(io.RawIOBase):
    def __init__(self, gen):
        self.gen = gen
        self.buf = b""

    def readable(self):
        return True

    def read(self, n=-1):
        while (n < 0 or len(self.buf) < n):
            try:
                self.buf += next(self.gen)
            except StopIteration:
                break
        if n < 0:
            out, self.buf = self.buf, b""
        else:
            out, self.buf = self.buf[:n], self.buf[n:]
        return out

    def readinto(self, b):
        d = self.read(len(b))
        b[:len(d)] = d
        return len(d)


def owner_ids(model, kind, o, nb):
    """The owner's random stream (salt 7), advanced past its uuid, and its rows' ids."""
    r = model.owner_rng(kind, o, 7)
    ou = corpus.uuid_from(r)
    return r, corpus.ids_for(kind, ou, nb, issue_no=f"{corpus.PROJECTS[o % len(corpus.PROJECTS)]}-{o}")


def owner_rows(model, kind, o, nb, to_delete, vectors=True):
    """Yields (id, text, vector or None, project_key, covers or None, age in seconds of embedded_at)
    for each block of one owner. The draws keep the order the copy was built with, so a row is the
    same whichever caller reads it; vectors=False skips the vectors, which use a stream of their own."""
    X = model.owner_vectors(kind, o, nb)[0] if vectors else None
    r, ids = owner_ids(model, kind, o, nb)
    proj = "ZZDEL" if to_delete else corpus.PROJECTS[min(int(r.zipf(1.6)) - 1, len(corpus.PROJECTS) - 1)]
    for i in range(nb):
        txt = model.text(kind, r)
        covers = None if kind == "issue" else [f"b-{r.bytes(4).hex()}" for _ in range(1 + int(r.integers(0, 4)))]
        age_s = int(r.integers(0, 86400 * 30))
        yield ids[i], txt, None if X is None else X[i], proj, covers, age_s


def reembed_picks(model, kind, o, nb, frac):
    """The owner's re-embed stream (salt 99) and which of its blocks the setup re-embeds."""
    rr = model.owner_rng(kind, o, 99)
    return rr, rr.random(nb) < frac


def rows_gen(model, owners, part, parts, counter, tally):
    yield HDR
    now_us = int(time.time() * 1e6) - corpus.PG_EPOCH_US
    batch = []
    for kind, o, nb, to_delete in owners.iter_owners(part, parts):
        for rid, txt, vec, proj, covers, age_s in owner_rows(model, kind, o, nb, to_delete):
            h = hashlib.sha256(txt).hexdigest().encode()
            rec = [struct.pack(">h", 10), f_text(kind.encode()), f_text(rid.encode()), f_text(txt),
                   f_text(h), f_text(h), f_text(corpus.MODEL.encode()), f_vec(vec),
                   f_ts(now_us - age_s * 1_000_000),
                   f_text(proj.encode()), f_null() if covers is None else f_textarr([c.encode() for c in covers])]
            batch.append(b"".join(rec))
        if len(batch) >= 2000:
            tally[0] += len(batch)
            counter.value += len(batch)
            yield b"".join(batch)
            batch = []
    if batch:
        tally[0] += len(batch)
        counter.value += len(batch)
        yield b"".join(batch)
    yield TRL


def load_part(args):
    """Copies one part's rows and answers how many it copied: its own count, since the shared
    counter is progress only (run)."""
    live, dele, part, parts, dsn, params, counter = args
    model = corpus.Model(corpus.Params(**params))
    owners = corpus.Owners(live, dele)
    import psycopg2  # only a load needs the driver; summary.py and the tests read the draws alone
    conn = psycopg2.connect(dsn)
    conn.autocommit = True
    cur = conn.cursor()
    cur.execute("set synchronous_commit = off")
    tally = [0]
    cur.copy_expert(f"copy embeddings {COLS} from stdin with (format binary)",
                    io.BufferedReader(Stream(rows_gen(model, owners, part, parts, counter, tally)), 1 << 20))
    conn.close()
    return tally[0]


def reembed_gen(model, owners, part, parts, frac, counter, tally):
    yield HDR
    batch = []
    for kind, o, nb, to_delete in owners.iter_owners(part, parts):
        if to_delete:
            continue
        _, ids = owner_ids(model, kind, o, nb)
        rr, pick = reembed_picks(model, kind, o, nb, frac)
        if not pick.any():
            continue
        X, _ = model.owner_vectors(kind, o, nb)
        for i in np.nonzero(pick)[0]:
            v = model.reembed(X[i], rr)
            batch.append(struct.pack(">h", 3) + f_text(kind.encode()) + f_text(ids[i].encode()) + f_vec(v))
        if len(batch) >= 2000:
            tally[0] += len(batch)
            counter.value += len(batch)
            yield b"".join(batch)
            batch = []
    if batch:
        tally[0] += len(batch)
        counter.value += len(batch)
        yield b"".join(batch)
    yield TRL


def reembed_part(args):
    """Stages one part's re-embedded vectors and answers how many it staged."""
    live, dele, frac, part, parts, dsn, params, counter = args
    model = corpus.Model(corpus.Params(**params))
    owners = corpus.Owners(live, dele)
    import psycopg2
    conn = psycopg2.connect(dsn)
    conn.autocommit = True
    cur = conn.cursor()
    cur.execute("set synchronous_commit = off")
    tally = [0]
    cur.copy_expert("copy reembed_stage (kind, id, embedding) from stdin with (format binary)",
                    io.BufferedReader(Stream(reembed_gen(model, owners, part, parts, frac, counter, tally)), 1 << 20))
    conn.close()
    return tally[0]


def run(fn, argsl, counter, label):
    """Runs fn over argsl in one process each and answers the sum of the counts they return, and
    the seconds taken. counter is progress only: parts increment it with `counter.value += n`, a
    read-modify-write across processes that loses updates, so it may read low (a production-scale
    load's counter read 7,287,301 of the 7,309,372 rows it copied)."""
    t0 = time.time()
    with mp.Pool(len(argsl)) as pool:
        res = pool.map_async(fn, argsl)
        while not res.ready():
            res.wait(30)
            print(f"{label}: about {counter.value} rows, {time.time() - t0:.0f}s", flush=True)
        counts = res.get()
    return sum(counts), time.time() - t0


if __name__ == "__main__":
    import json
    mode = sys.argv[1]
    mgr = mp.Manager()
    counter = mgr.Value("q", 0)
    if mode == "rows":
        live, dele, parts, dsn, params = int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4]), sys.argv[5], json.loads(sys.argv[6])
        n, s = run(load_part, [(live, dele, p, parts, dsn, params, counter) for p in range(parts)], counter, "load")
    else:
        live, dele, frac, parts, dsn, params = int(sys.argv[2]), int(sys.argv[3]), float(sys.argv[4]), int(sys.argv[5]), sys.argv[6], json.loads(sys.argv[7])
        n, s = run(reembed_part, [(live, dele, frac, p, parts, dsn, params, counter) for p in range(parts)], counter, "reembed")
    print(json.dumps({"mode": mode, "rows": n, "seconds": round(s, 1)}))
