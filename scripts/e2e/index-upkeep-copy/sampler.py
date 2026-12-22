"""Every 5 s: WAL position, pg_wal size, disk and /dev/shm use, cgroup memory and CPU, temp bytes,
embeddings' table counters, progress of index builds and vacuums, and each backend's CPU.
usage: sampler.py DSN PGDATA OUT_JSONL   (stops when OUT_JSONL + '.stop' exists)
"""
import json
import os
import sys
import time

import psycopg2

TICK = os.sysconf("SC_CLK_TCK")


def cpu_s(pid):
    try:
        f = open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()
        return (int(f[11]) + int(f[12])) / TICK
    except (OSError, IndexError):
        return None


def cg():
    out = {}
    try:
        out["mem_current"] = int(open("/sys/fs/cgroup/memory.current").read())
        for line in open("/sys/fs/cgroup/memory.stat"):
            k, v = line.split()
            if k in ("anon", "file", "shmem", "file_dirty"):
                out["mem_" + k] = int(v)
        for line in open("/sys/fs/cgroup/cpu.stat"):
            if line.startswith("usage_usec"):
                out["cpu_usage_s"] = int(line.split()[1]) / 1e6
    except OSError:
        pass
    return out


def du(path):
    tot = 0
    for f in os.scandir(path):
        try:
            tot += f.stat().st_size
        except OSError:
            pass
    return tot


def main():
    dsn, pgdata, outp = sys.argv[1:4]
    out = open(outp, "a", buffering=1)
    conn = None
    while not os.path.exists(outp + ".stop"):
        t = time.time()
        rec = {"t": round(t, 3)}
        try:
            if conn is None or conn.closed:
                conn = psycopg2.connect(dsn, application_name="sampler", connect_timeout=5)
                conn.autocommit = True
            cur = conn.cursor()
            cur.execute("set statement_timeout = '4s'")
            cur.execute("select pg_current_wal_lsn()::text, (select temp_bytes from pg_stat_database where datname = current_database()),"
                        " (select wal_bytes from pg_stat_wal)")
            rec["lsn"], rec["temp_bytes"], rec["wal_bytes"] = cur.fetchone()
            cur.execute("select n_tup_ins, n_tup_upd, n_tup_hot_upd, n_tup_del, n_live_tup, n_dead_tup, autovacuum_count "
                        "from pg_stat_user_tables where relname = 'embeddings'")
            r = cur.fetchone()
            if r:
                rec["tbl"] = list(r)
            cur.execute("select pid, phase, blocks_done, blocks_total, tuples_done, tuples_total, index_relid::regclass::text "
                        "from pg_stat_progress_create_index")
            rec["ci"] = [list(x) for x in cur.fetchall()]
            cur.execute("select pid, phase, heap_blks_scanned, heap_blks_vacuumed, heap_blks_total, index_vacuum_count, "
                        "num_dead_item_ids, indexes_total, indexes_processed from pg_stat_progress_vacuum")
            rec["vac"] = [list(x) for x in cur.fetchall()]
            cur.execute("select pid, backend_type, application_name, leader_pid, state, wait_event_type, wait_event, "
                        "left(query, 80) from pg_stat_activity where pid <> pg_backend_pid()")
            acts = cur.fetchall()
            rec["act"] = [list(a) + [cpu_s(a[0])] for a in acts]
        except Exception as e:  # noqa: BLE001 - the sample records the failure
            rec["err"] = str(e)[:200]
            try:
                conn.close()
            except Exception:  # noqa: BLE001
                pass
            conn = None
        try:
            rec["pg_wal"] = du(os.path.join(pgdata, "pg_wal"))
            s = os.statvfs(pgdata)
            rec["fs_used"] = (s.f_blocks - s.f_bfree) * s.f_frsize
            s = os.statvfs("/dev/shm")
            rec["shm_used"] = (s.f_blocks - s.f_bfree) * s.f_frsize
        except OSError:
            pass
        rec.update(cg())
        out.write(json.dumps(rec, default=str) + "\n")
        time.sleep(max(0.5, 5 - (time.time() - t)))


if __name__ == "__main__":
    main()
