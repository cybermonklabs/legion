#!/usr/bin/env python3
"""Scratch runs S1 to S5 of INFRA-7302: build the synthetic fixture, time each cell, print one line a cell.

  driver.py build SCALE     database s_SCALE: fixture.sql, its owners and search_items, its windows
                            in JOBS sessions at once, keys and indexes, the count pass's indexes,
                            then (except an -alone scale) INFRA's two bit graphs
  driver.py settings        the server's settings and the pod's CPUs and memory (S lines)
  driver.py warm SCALE [PART]
                            pg_prewarm every relation of s_SCALE, then the warm cells of PART,
                            RUNS_WARM runs each: main, every cell but S1 at 20% (S1, S2, S3, and S5
                            where the scale holds full vectors); tail, S1 at 20%; all (the default),
                            both. At an -alone scale (INFRA without the other projects) main is
                            S2's one-project cells and tail is empty
  driver.py cold SCALE      S4 and S5 cold: the cold cells, 3 to RUNS_COLD runs each as the time left
                            holds, every run after a restart that empties shared buffers and the page
                            cache (a Z line each), in rounds of one run of every cell, by COLD_END_EPOCH
  driver.py prewarm-fit FROM TO [FROM_LINES]
                            before TO is built: TO's prewarm forecast from FROM's measured sizes
                            (its F lines in FROM_LINES, by default LINES) against SB_RUN's shared
                            buffers

Exit codes: 4 a statement or the server failed, or FROM_LINES holds no sizes of FROM; 5 a plan does
not read as its stage must (bad-plan.txt); 6 a graph build would not fit memory or disk, found
before it starts; 7 an emptying left more than 5% of the data directory in the page cache (each cold
line counts its runs that followed a full emptying), or the cold budget ended the phase (the cells
that ran are kept); 8 a prewarm does not fit shared buffers, or would not at TO. Environment: PGBIN,
PGDATA, PGHOST (socket directory), PGPORT, PGLOG, LINES (the lines file), RUNS_WARM (30), RUNS_COLD
(10), JOBS and GRAPH_WORKERS (sessions that write windows, and parallel workers a build may take),
WORK_DIR and WORK_LIMIT (the work volume and its size limit in bytes), COLD_END_EPOCH (when the cold
phase must end, in seconds since the epoch), SB_RUN (shared_buffers of the runs, as PostgreSQL
writes it).
Output lines hold counts, settings and times only.
"""
import concurrent.futures
import ctypes
import json
import math
import os
import random
import re
import subprocess
import sys
import time

import statements as S

HERE = os.path.dirname(os.path.abspath(__file__))
PGBIN = os.environ.get("PGBIN", "/usr/lib/postgresql/18/bin")
PGDATA = os.environ.get("PGDATA", "")
PGHOST = os.environ.get("PGHOST", "")
PGPORT = os.environ.get("PGPORT", "5432")
PGLOG = os.environ.get("PGLOG", "postgres.log")
LINES = os.environ.get("LINES", "cells.txt")
BAD_PLAN = os.path.join(os.path.dirname(os.path.abspath(LINES)), "bad-plan.txt")
RUNS_WARM = int(os.environ.get("RUNS_WARM", "30"))
RUNS_COLD = int(os.environ.get("RUNS_COLD", "10"))
JOBS = int(os.environ.get("JOBS", "14"))
GRAPH_WORKERS = int(os.environ.get("GRAPH_WORKERS", "14"))
WORK_DIR = os.environ.get("WORK_DIR", "")
WORK_LIMIT = int(os.environ.get("WORK_LIMIT", "0"))
COLD_END_EPOCH = float(os.environ.get("COLD_END_EPOCH", "inf"))
CACHED_LIMIT = 0.05

# deleted_permille: 2% of each kind's owners in every project are deleted, on top of a scale's live
# counts [INFERENCE: no source gives production's deleted share].
COMMON = dict(project=S.PROJECT, doc_windows_max=78, doc_windows_extra_pct=21, comment_windows_max=4, comment_windows_extra_pct=9,
              other_doc_windows_max=78, other_comment_windows_max=3, other_comment_windows_extra_pct=34, comment_body_bytes=300,
              deleted_permille=20)
# 1x is section 2's largest slice, INFRA (2,097,384 document windows over 52,815 documents,
# 1,072,185 comment windows over 413,492 comments), beside every other project's windows (to section
# 2.1's every-project 4,655,474 and 2,264,005) and owners (to production's 27,557 issues, 341,043
# artifacts of which 118,486 documents, and 922,612 comments). An -alone scale holds INFRA alone.
# text_chars pads each window's text to itemblocks.WindowTextChars; 10x leaves it short, since its
# 69.5M windows of 1,200 characters (about 100 GB) would not fit the work disk.
SCALES = {
    # 2,000 and 3,000 issues: with fewer, the planner reads INFRA's issues by (project_key, number)
    # as readily as by (project_key, status), and the plan check holds the status read to the latter.
    "smoke": dict(issues=2000, issues_other=3000, documents=120, documents_other=150, nondocs_other=300,
                  comments=700, comments_other=900, text_chars=1200, with_vectors=True),
    "1x": dict(issues=12300, issues_other=15257, documents=52815, documents_other=65671, nondocs_other=222557,
               comments=413492, comments_other=509120, text_chars=1200, with_vectors=True),
    "10x": dict(issues=123000, issues_other=152570, documents=528150, documents_other=656710, nondocs_other=2225570,
                comments=4134920, comments_other=5091200, text_chars=0, with_vectors=False),
}
for _name in ("smoke", "1x", "10x"):
    SCALES[_name + "-alone"] = dict(SCALES[_name], issues_other=0, documents_other=0, nondocs_other=0, comments_other=0,
                                    with_vectors=False)
KINDS = ("document", "comment")
SHARES = ("1%", "5%", "20%")
FILTERS = ("status", "author", "written")
PASS_SHARES = ("1%", "5%")
CAPS = (1, 1000, 2000, 6500, 11000, 23000, 50000)
D = 3000
# Bytes a row of a bit(1024) graph at (16, 64) in a build's memory: 845 (a24-sized-build-note-md.md:151,
# from M4's peak RssAnon); on disk it takes 434, which under-sizes the build.
GRAPH_BYTES_A_ROW = 845


def log(*a):
    print(time.strftime("%H:%M:%S"), *a, file=sys.stderr, flush=True)


def emit(line):
    print(line, flush=True)
    with open(LINES, "a") as f:
        f.write(line + "\n")


def stop(code, why):
    log(why)
    emit(f"Y|stop|exit {code}|{why}")
    sys.exit(code)


def redact(text):
    text = re.sub(r"'[01]{64,}'", "'<bits>'", text)
    text = re.sub(r"'\[[-0-9.e, ]{64,}\]'", "'<vector>'", text)
    return re.sub(r"'\{\"[^']{64,}\}'", "'<keys>'", text)


def psql(db, sql, app="s-costs", check=True):
    p = subprocess.run([PGBIN + "/psql", "-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", "-h", PGHOST, "-p", PGPORT, "-d", db],
                       input=sql, capture_output=True, text=True, env=dict(os.environ, PGAPPNAME=app))
    if p.returncode != 0 and check:
        log("statement failed:", redact(sql)[:4000], redact(p.stderr))
        sys.exit(4)
    return p


def one(db, sql):
    return psql(db, sql).stdout.strip()


def timed(db, sql):
    """Seconds of one statement, by the client's clock round it."""
    t0 = time.time()
    psql(db, sql)
    return time.time() - t0


def pct(values, p):
    s = sorted(values)
    return s[max(0, math.ceil(len(s) * p) - 1)]


def graph_name(kind):
    return f"meaning_vectors_p_{S.PROJECT.lower()}_{S.KIND[kind]['window']}_hnsw"


def alone(scale):
    return scale.endswith("-alone")


def db_of(scale):
    return "s_" + scale.replace("-", "_")


# ---- build ----

def build(scale):
    db = db_of(scale)
    params = dict(COMMON, scale=scale, **SCALES[scale])
    params["with_vectors"] = "true" if params["with_vectors"] else "false"
    for k in ("documents", "documents_other", "comments", "comments_other"):
        params[k] = round(params[k] * 1000 / (1000 - params["deleted_permille"]))
    t0 = time.time()

    def step(name, detail=""):
        nonlocal t0
        emit(f"B|{scale}|{name}|{time.time() - t0:.1f}|{detail}")
        t0 = time.time()

    psql("postgres", f"drop database if exists {db};")
    psql("postgres", f"create database {db};")
    args = [PGBIN + "/psql", "-X", "-q", "-At", "-h", PGHOST, "-p", PGPORT, "-d", db, "-f", os.path.join(HERE, "fixture.sql")]
    for k, v in params.items():
        args += ["-v", f"{k}={v}"]
    p = subprocess.run(args, capture_output=True, text=True)
    if p.returncode != 0:
        log("fixture.sql failed:", p.stderr)
        sys.exit(4)
    step("schema")
    owners = psql(db, "set client_min_messages = notice; select fixture_owners();")
    for name, secs in re.findall(r"s-costs step\|([^|\n]+)\|([\d.]+)", owners.stderr):
        emit(f"B|{scale}|{name}|{float(secs):.1f}|")
    step("owners in all")
    with concurrent.futures.ThreadPoolExecutor(JOBS) as pool:
        made = sum(int(r.stdout.strip()) for r in pool.map(
            lambda k: psql(db, f"select fixture_windows({k}, {JOBS});", app=f"s-costs-windows-{k}"), range(JOBS)))
    step("windows", f"{made} windows in {JOBS} sessions")
    psql(db, f"set maintenance_work_mem = '2GB'; set max_parallel_maintenance_workers = {GRAPH_WORKERS}; select fixture_finish();")
    step("keys, indexes and filter values")
    for name, definition in S.PASS_INDEXES:
        rows = one(db, f"select count(*) from {definition.split()[0]};")
        secs = timed(db, f"set maintenance_work_mem = '2GB'; set max_parallel_maintenance_workers = {GRAPH_WORKERS};"
                         f" create index {name} on {definition};")
        size = one(db, f"select pg_relation_size('{name}');")
        emit(f"B|{scale}|pass index {name}|{secs:.2f}|rows {rows}, {size} bytes, {int(size) / max(1, int(rows)):.1f} bytes a row")
    t0 = time.time()
    psql(db, "vacuum (freeze, analyze);")
    step("vacuum freeze analyze")

    if not alone(scale):
        rows = {k: int(one(db, f"select count(*) from meaning_vectors where project_key = '{S.PROJECT}' and {S.KIND[k]['bits']} is not null"))
                for k in KINDS}
        for kind in KINDS:
            secs, size, workers, outgrew, mwm = build_graph(db, scale, kind, rows[kind], GRAPH_WORKERS)
            emit(f"B|{scale}|graph {kind}|{secs:.1f}|rows {rows[kind]}, m 16, ef_construction 64, maintenance_work_mem {mwm}MB,"
                 f" workers {workers}, {size} bytes, {size / max(1, rows[kind]):.0f} bytes a row,"
                 f" {secs / max(1, rows[kind]) * 1000:.3f} ms a row, outgrew memory {outgrew}")
    t0 = time.time()
    psql(db, "analyze; checkpoint;")
    step("analyze and checkpoint")
    counts(db, scale)


def memory_limit():
    """The container's memory: cgroup v2's memory.max where it is a number, else MemTotal."""
    try:
        limit = open("/sys/fs/cgroup/memory.max").read().strip()
        if limit.isdigit():
            return int(limit), "cgroup memory.max"
    except OSError:
        pass
    for line in open("/proc/meminfo"):
        if line.startswith("MemTotal:"):
            return int(line.split()[1]) * 1024, "MemTotal"


def disk_left():
    """Bytes the data directory may still grow by: the filesystem's free space, and below
    --work-disk's limit (WORK_LIMIT bytes) what the files under WORK_DIR leave of it, since the
    volume's sizeLimit counts those files while statvfs reports the node's filesystem. Answers the
    bytes and how they were read."""
    fs = os.statvfs(PGDATA)
    free = fs.f_bavail * fs.f_frsize
    if not (WORK_DIR and WORK_LIMIT):
        return free, f"filesystem free {free // 2 ** 20}MB"
    used = 0
    for root, _, names in os.walk(WORK_DIR):
        for name in names:
            try:
                used += os.lstat(os.path.join(root, name)).st_blocks * 512
            except OSError:
                pass
    left = min(free, WORK_LIMIT - used)
    return left, (f"filesystem free {free // 2 ** 20}MB, {used // 2 ** 20}MB used under {WORK_DIR} of its"
                  f" {WORK_LIMIT // 2 ** 20}MB limit")


def build_graph(db, scale, kind, rows, workers):
    """The graph's build, after a prediction of its memory and disk: maintenance_work_mem holds the
    graph at GRAPH_BYTES_A_ROW, beside shared buffers and 4 GiB for the rest, and a parallel build's
    graph also lives in a shared-memory file of the data directory (dynamic_shared_memory_type =
    mmap) beside the index it writes. Exit 6 before the build where either would not fit."""
    name = graph_name(kind)
    mwm = max(64, math.ceil(rows * GRAPH_BYTES_A_ROW * 1.25 / 2 ** 20))
    shared = int(one(db, "select setting::bigint * 8192 from pg_settings where name = 'shared_buffers';"))
    limit, source = memory_limit()
    free, basis = disk_left()
    need_memory = mwm * 2 ** 20 + shared + 4 * 2 ** 30
    need_disk = mwm * 2 ** 20 + rows * 440 + 2 * 2 ** 30
    fits = need_memory <= limit and need_disk <= free
    emit(f"B|{scale}|graph {kind} prediction|0|rows {rows}, maintenance_work_mem {mwm}MB; memory {need_memory // 2 ** 20}MB"
         f" of {limit // 2 ** 20}MB ({source}); disk {need_disk // 2 ** 20}MB of {free // 2 ** 20}MB left ({basis});"
         f" {'fits' if fits else 'does not fit'}")
    if not fits:
        stop(6, f"the {kind} graph's build would not fit: memory {need_memory} of {limit} bytes, disk {need_disk} of {free} bytes")
    for w in ([workers, 0] if workers > 0 else [0]):
        p = psql(db, f"""set client_min_messages = notice;
set maintenance_work_mem = '{mwm}MB';
set max_parallel_maintenance_workers = {w};
\\timing on
create index {name} on meaning_vectors_p_{S.PROJECT.lower()} using hnsw ({S.KIND[kind]['bits']} public.bit_hamming_ops) with (m = 16, ef_construction = 64);
\\timing off
select pg_relation_size('{name}');""", app="s-costs-graph-" + kind, check=False)
        if p.returncode == 0:
            secs = float(re.search(r"^Time: ([\d.]+) ms", p.stdout, re.M).group(1)) / 1000
            outgrew = "yes" if "no longer fits into maintenance_work_mem" in p.stderr else "no"
            return secs, int(p.stdout.strip().splitlines()[-1]), w, outgrew, mwm
        log(f"the {kind} graph build with {w} workers failed:", p.stderr.strip())
        psql(db, f"drop index if exists {name};")
    sys.exit(4)


def counts(db, scale):
    for line in one(db, """
select 'windows ' || project_key || ' ' || kind || '|' || count(*) from meaning_vectors group by project_key, kind
union all select 'windows with bits (not repeats) ' || project_key || ' ' || kind || '|' || count(*) from meaning_vectors
 where coalesce(document_bits, comment_bits) is not null group by project_key, kind
union all select 'search_items ' || kind || '|' || count(*) from search_items group by kind
union all select 'issues, every project|' || count(*) from issues
union all select 'artifacts, every project|' || count(*) from artifacts
union all select 'documents, every project|' || count(*) from artifacts where kind = 'doc'
union all select 'comments, every project|' || count(*) from comments
union all select 'comments deleted|' || count(*) from comments where deleted_at is not null
union all select 'documents deleted (artifact_deletions)|' || count(*) from artifact_deletions
union all select 'search_items of a deleted document or comment|' || count(*) from search_items si
 where (si.kind = 'document' and exists (select 1 from artifact_deletions ad where ad.artifact_id::text = si.id))
    or (si.kind = 'comment' and exists (select 1 from comments c where c.id::text = si.id and c.deleted_at is not null))
union all select 'comments on a document (no issue)|' || count(*) from comments where issue_key is null
union all select 'graph_nodes|' || count(*) from graph_nodes
union all select 'embeddings|' || count(*) from embeddings
union all select 'embeddings text bytes a row|' || round(avg(octet_length(text_snapshot))) from embeddings
union all select 'embeddings row size|' || round(avg(pg_column_size(e.*))) from embeddings e
union all select 'embeddings text size in the row|' || round(avg(pg_column_size(e.text_snapshot))) from embeddings e
union all select 'search_items comment row size|' || coalesce(round(avg(pg_column_size(si.*))), 0) from search_items si where si.kind = 'comment'
union all select 'search_items comment text size in the row|' || coalesce(round(avg(pg_column_size(si.text))), 0) from search_items si where si.kind = 'comment'
union all select 'database bytes|' || pg_database_size(current_database())
order by 1;""").splitlines():
        emit(f"F|{scale}|{line}")
    for line in one(db, """
select c.relname || ' bytes|' || pg_relation_size(c.oid) from pg_class c join pg_namespace n on n.oid = c.relnamespace
 where n.nspname = 'public' and c.relkind in ('r', 'i') and pg_relation_size(c.oid) > 0 and c.relname not like 'fixture%'
union all select 'TOAST of ' || c.relname || ' bytes|' || pg_total_relation_size(c.reltoastrelid) from pg_class c
 where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and c.reltoastrelid <> 0 and c.relname not like 'fixture%'
   and pg_total_relation_size(c.reltoastrelid) > 16384
order by 1;""").splitlines():
        emit(f"F|{scale}|{line}")
    for line in one(db, """
select t.kind || ' ' || t.filter || ' ' || t.share || ' passing windows|INFRA ' || t.infra || ', other projects ' || t.others
       || ', every-project target ' || (t.infra + t.others)
  from fixture_other_targets t order by t.kind, t.filter, t.share;""").splitlines():
        emit(f"F|{scale}|{line}")
    for kind in KINDS:
        for line in one(db, f"select filter || ' ' || share || ' values|' || status_filter || ' ' || author_filter || ' '"
                            f" || coalesce(to_char(updated_since at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI'), '-')"
                            f" from fixture_filters where kind = '{kind}' order by filter, share;").splitlines():
            emit(f"F|{scale}|{kind} {line}")


# ---- settings ----

def settings():
    for line in one("postgres", """
select name || '|' || setting || coalesce(unit, '') from pg_settings
 where name in ('shared_buffers', 'work_mem', 'maintenance_work_mem', 'effective_cache_size', 'max_parallel_workers_per_gather',
                'max_parallel_workers', 'jit', 'random_page_cost', 'fsync', 'autovacuum', 'dynamic_shared_memory_type', 'server_version',
                'hnsw.max_scan_tuples', 'hnsw.scan_mem_multiplier', 'hnsw.ef_search', 'hnsw.iterative_scan')
 order by 1;""").splitlines():
        emit("S|" + line)
    emit("S|vector|" + one("postgres", "select default_version from pg_available_extensions where name = 'vector';"))
    emit(f"S|nproc|{os.cpu_count()}")
    emit(f"S|sessions writing windows, build workers|{JOBS}, {GRAPH_WORKERS}")
    try:
        emit("S|cgroup memory.max|" + open("/sys/fs/cgroup/memory.max").read().strip())
    except OSError:
        emit("S|cgroup memory.max|unread")
    for l in open("/proc/meminfo"):
        if l.split(":")[0] in ("MemTotal", "MemAvailable"):
            emit("S|" + l.split(":")[0] + "|" + l.split(":")[1].strip())


# ---- cells ----

class Fixture:
    """What a scale's cells bind: the filter values, the queries and each filter's passing windows."""

    def __init__(self, scale):
        self.scale, self.db = scale, db_of(scale)
        self.with_vectors = SCALES[scale]["with_vectors"]
        self.filters = {}
        for line in one(self.db, "select kind, filter, share, status_filter, author_filter, coalesce(updated_since::text, '')"
                                 " from fixture_filters;").splitlines():
            kind, f, share, status, author, since = line.split("|")
            self.filters[(kind, f, share)] = dict(status=status, author=author, since=since or None)
        self.bits = {qset: one(self.db, f"select string_agg(bits::text, ' ' order by n) from fixture_queries where qset = '{qset}';").split()
                     for qset in ("random", "center")}
        self.vecs = one(self.db, "select string_agg(vec::text, ' ' order by n) from fixture_queries where qset = 'random';").split() \
            if self.with_vectors else []
        self.passing = {}

    def rows(self, kind, f, share, projects=(S.PROJECT,)):
        """The passing windows of the pass over projects (not timed): INFRA's slice by default."""
        key = (kind, f, share, tuple(projects))
        if key not in self.passing:
            self.passing[key] = int(one(self.db, S.pass_count(kind, self.filters[key[:3]], list(projects))).split("|")[1])
        return self.passing[key]


def queries(fx, filter_name, runs):
    """The query bits of each run, the first twice: the untimed plan check runs the first run's query."""
    qset = "center" if filter_name == "correlated" else "random"
    return [fx.bits[qset][i % len(fx.bits[qset])] for i in [0] + list(range(runs))]


def scopes(kind):
    # L: 1,700 for a one-project search's documents, 1,000 for every project's, 3,000 for comments
    # (spec v32, "The document and comment arms"; prefilter-numbers.md section 4).
    return [("one", 1700), ("every", 1000)] if kind == "document" else [("one,every", 3000)]


def pass_projects(scope):
    return [S.PROJECT] if scope == "one" else list(S.PROJECTS)


def warm_cells(fx, part):
    """The warm cells of part: main, every cell but S1 at 20%, which only steadies the F lines' fit
    and costs most, so it runs last (tail); all, both."""
    def exact(shares):
        pairs = [(f, sh) for f in FILTERS for sh in shares] + ([("correlated", "correlated")] if "1%" in shares else [])
        return [dict(stage="X", kind=k, scope=s, L=L, filter=f, share=sh) for k in KINDS for s, L in scopes(k) for f, sh in pairs]

    passes = lambda scopes_: [dict(stage="N", kind=k, scope=s, filter=f, share=sh)
                              for k in KINDS for s in scopes_
                              for f, sh in [(f, sh) for f in FILTERS for sh in PASS_SHARES] + [("correlated", "correlated")]]
    if alone(fx.scale):
        return passes(("one",)) if part != "tail" else []
    main = exact(("1%", "5%")) + passes(("one", "every"))
    main += [dict(stage="W", kind=k, scope=s, L=L, filter="correlated" if sh == "correlated" else "author", share=sh, cap=cap)
             for k in KINDS for s, L in scopes(k) for sh in SHARES + ("correlated",) for cap in CAPS]
    if fx.with_vectors:
        main += [dict(stage="R", kind=k, scope="every" if k == "document" else "one,every", filter="none", share="none")
                 for k in KINDS]
    # By filter first, so a deadline that cuts the tail leaves each kind and scope whole filters.
    tail = [dict(stage="X", kind=k, scope=s, L=L, filter=f, share="20%") for f in FILTERS for k in KINDS for s, L in scopes(k)]
    return {"main": main, "tail": tail, "all": main + tail}[part]


def cold_cells(fx):
    first = {k: scopes(k)[0] for k in KINDS}
    cells = [dict(stage="X", kind=k, scope=first[k][0], L=first[k][1], filter=f, share="1%") for k in KINDS for f in FILTERS]
    cells += [dict(stage="N", kind=k, scope="every", filter=f, share="1%") for k in KINDS for f in ("status", "author")]
    cells += [dict(stage="W", kind=k, scope=first[k][0], L=first[k][1], filter="correlated" if sh == "correlated" else "author",
                   share=sh, cap=cap) for k in KINDS for sh in ("1%", "correlated") for cap in (1000, 2000)]
    if fx.with_vectors:
        cells += [dict(stage="R", kind=k, scope="every" if k == "document" else "one,every", filter="none", share="none")
                  for k in KINDS]
    return cells


# The pass reads no row of a project outside the search only through project-led indexes; on small
# tables the planner prefers to scan them whole, so S1 and S2 run with sequential scans off, and
# the Q lines name the index each read took.
INDEX_READS = "set enable_seqscan = off;"


def per_run(cell):
    """Statements a run of the cell times: a one-project S2 run times the item read, the pass and the
    code read from the pass's rows (the I line); an every-project one the item read and the pass."""
    return (3 if cell["scope"] == "one" else 2) if cell["stage"] == "N" else 1


def statements_of(fx, cell, runs):
    """The cell's session settings and its statements: first the plan check, of the first run's
    query, then each run's (per_run statements for S2)."""
    kind = cell["kind"]
    if cell["stage"] == "X":
        f = fx.filters[(kind, cell["filter"], cell["share"])]
        return INDEX_READS, [S.exact(kind, f, cell["L"], b) for b in queries(fx, cell["filter"], runs)]
    if cell["stage"] == "N":
        f, within = fx.filters[(kind, cell["filter"], cell["share"])], pass_projects(cell["scope"])
        items, count = S.pass_items(kind, f, within), S.pass_count(kind, f, within)
        if per_run(cell) == 2:
            return INDEX_READS, [count] + [items, count] * runs
        limit = scopes(kind)[0][1]
        stmts = [count]
        for b in queries(fx, cell["filter"], runs)[1:]:
            stmts += [items, count, S.code_read(kind, b, limit)]
        return INDEX_READS + "\n" + S.keep_pass_rows(kind, f, within), stmts
    if cell["stage"] == "W":
        f = fx.filters[(kind, cell["filter"], cell["share"])]
        return S.walk_settings(cell["L"], cell["cap"], multiplier(cell["cap"])), [S.walk(kind, f, cell["L"], b) for b in queries(fx, cell["filter"], runs)]
    walk = S.walk_settings(1000, 20000, 1)
    stmts = []
    for i in range(runs):
        ids, owners = one(fx.db, walk + "\n" + S.candidates(kind, fx.bits["random"][i % 30], D)).split("|")
        stmts.append(S.rerank(kind, ids.split(), owners.split(), fx.vecs[i % 30]))
    return "", stmts[:1] + stmts


def multiplier(cap):
    # pgvector also ends an iterative scan at work_mem x scan_mem_multiplier; this keeps that bound
    # above the setting's tuples, so the setting ends the walk's visits.
    return max(1, math.ceil(cap / 1000))


def stats_sql(graph):
    return (f"select pg_stat_force_next_flush();\n"
            f"select '@@S|' || (select coalesce(sum(idx_tup_read), 0) from pg_stat_user_indexes where indexrelname = '{graph}')"
            f" || '|' || (select sum(heap_blks_read + coalesce(idx_blks_read, 0) + coalesce(toast_blks_read, 0) + coalesce(tidx_blks_read, 0)) from pg_statio_user_tables)"
            f" || '|' || (select sum(heap_blks_hit + coalesce(idx_blks_hit, 0) + coalesce(toast_blks_hit, 0) + coalesce(tidx_blks_hit, 0)) from pg_statio_user_tables);\n")


def plan_nodes(node, out):
    out.append(node)
    for child in node.get("Plans", []):
        plan_nodes(child, out)
    return out


PASS_TABLES = ("search_items", "issues")
# The column each pass index's condition must name beside project_key: the issues read binds the
# status, the per-issue lookup the issue's key.
PASS_INDEX_COLUMN = {"issues_project_status": "status", "search_items_pass_issue": "issue_key",
                     "search_items_pass_author": "author", "search_items_pass_written": "written_at"}


def check_plan(cell, plan_json, graph, read=None):
    """The read a statement must make, warm (from EXPLAIN ANALYZE) and cold (from EXPLAIN). read is
    exact (S1) or pass (S2): windows by the owner index of the owner's partition; items (S2's item
    read alone): none; for all three, search_items and issues read by exactly the pass indexes of
    the cell's filter (statements.PASS_INDEXES_OF), each condition naming project_key and the
    index's own column (PASS_INDEX_COLUMN), and neither table scanned; code (the code read from the
    pass's rows): the partition's primary key and no read of search_items or issues; walk (S3): the
    slice's graph; rerank (S5): the partition's primary key. By default the cell's stage says. No
    read scans a project's partition. Answers the verdict, the item read's path and the graph
    scan's rows."""
    read = read or {"X": "exact", "N": "pass", "W": "walk", "R": "rerank"}[cell["stage"]]
    nodes = plan_nodes(json.loads(plan_json)[0]["Plan"], [])
    partition = f"meaning_vectors_p_{S.PROJECT.lower()}"
    executed = lambda n: n.get("Actual Loops", 1) > 0
    seq = lambda tables: any(n["Node Type"] == "Seq Scan" and tables(n.get("Relation Name", "")) and executed(n) for n in nodes)
    reads = [n for n in nodes if n.get("Index Name", "").startswith(PASS_TABLES)]
    ok = not seq(lambda r: r.startswith("meaning_vectors_p_"))
    if read in ("exact", "pass", "items"):
        ok = ok and (read == "items" or any(n.get("Index Name", "").startswith("meaning_vectors_p_")
                                            and n["Index Name"].endswith("_kind_owner_id_idx") for n in nodes))
        ok = ok and not seq(lambda r: r in PASS_TABLES)
        ok = ok and {n["Index Name"] for n in reads} == S.PASS_INDEXES_OF[cell["filter"]]
        ok = ok and all("project_key" in n.get("Index Cond", "") and PASS_INDEX_COLUMN[n["Index Name"]] in n.get("Index Cond", "")
                        for n in reads)
    elif read == "code":
        ok = ok and not reads and not seq(lambda r: r in PASS_TABLES) and any(n.get("Index Name") == partition + "_pkey" for n in nodes)
    else:
        want = graph if read == "walk" else partition + "_pkey"
        ok = ok and any(n.get("Index Name") == want for n in nodes)
    path = "; ".join(f"{n['Node Type']} {n.get('Relation Name', '')}" + (f" by {n['Index Name']}" if "Index Name" in n else "")
                     for n in nodes if n.get("Relation Name") in PASS_TABLES or n.get("Index Name", "").startswith(PASS_TABLES))
    visits = sum(n.get("Actual Rows", 0) * n.get("Actual Loops", 1) for n in nodes if n.get("Index Name") == graph)
    return ok, path, visits


def explain(db, settings, stmt):
    """EXPLAIN ANALYZE of one statement in a session of its own, untimed."""
    return psql(db, "\\set ON_ERROR_STOP on\n" + settings + "\nexplain (analyze, buffers, timing off, costs off, format json) "
                + stmt + "\n", app="s-costs-check").stdout


def run_session(db, settings, stmts, graph, plan_first):
    """One session: the settings; the plan check of the first statement (warm, EXPLAIN ANALYZE of
    it, untimed, then each later statement timed; cold, EXPLAIN of it, then it timed). Each timed
    statement is followed by its statistics: the graph's index tuples read (its visits) and the
    blocks read from outside shared buffers and hit in them."""
    script = "\\set ON_ERROR_STOP on\n" + settings + "\n\\echo @@CHECK\n"
    if plan_first:
        script += "explain (analyze, buffers, timing off, costs off, format json) " + stmts[0] + "\n"
        timed_ = stmts[1:]
    else:
        script += "explain (costs off, format json) " + stmts[0] + "\n"
        timed_ = stmts[:1]
    script += "\\echo @@BASE\n" + stats_sql(graph)
    for i, s in enumerate(timed_):
        script += f"\\echo @@RUN {i}\n\\timing on\n{s}\n\\timing off\n" + stats_sql(graph)
    p = psql(db, script, app="s-costs-cell")
    out = p.stdout
    plan = out.split("@@CHECK\n", 1)[1].split("@@BASE", 1)[0]
    base = [int(x) for x in re.search(r"^@@S\|(\d+)\|(\d+)\|(\d+)$", out.split("@@BASE", 1)[1], re.M).groups()]
    runs = []
    for chunk in out.split("@@RUN ")[1:]:
        ms = float(re.search(r"^Time: ([\d.]+) ms", chunk, re.M).group(1))
        result = chunk.split("\n", 1)[1].split("Time:", 1)[0].strip().splitlines()[0]
        now = [int(x) for x in re.search(r"^@@S\|(\d+)\|(\d+)\|(\d+)$", chunk, re.M).groups()]
        runs.append(dict(ms=ms, result=result, visits=now[0] - base[0], read=now[1] - base[1], hit=now[2] - base[2]))
        base = now
    if len(runs) != len(timed_):
        log("a session ended with", len(runs), "of", len(timed_), "runs:", p.stderr)
        sys.exit(4)
    return plan, runs


def line_of(stage, cell, temp, scale, setting, unit, runs, units, per):
    ms = [r["ms"] for r in runs]
    fmt = lambda xs, p: f"{pct(xs, p):.3f}" if xs else "n/a"
    return "|".join([stage, temp, cell["filter"], cell["share"], cell["kind"], cell["scope"], scale, setting, str(len(runs)),
                     str(pct(units, 0.5)), str(pct(units, 0.95)), f"{pct(ms, 0.5):.2f}", f"{pct(ms, 0.95):.2f}",
                     fmt(per, 0.5), fmt(per, 0.95), unit,
                     f"{sum(r['read'] for r in runs) / len(runs):.0f}", f"{sum(r['hit'] for r in runs) / len(runs):.0f}"])


HEADER = ("H|stage (X S1 exact, O S2 item read, N S2 pass, I code read from the pass's rows, W S3 walk, R S5 rerank)"
          "|warm or cold|filter|share|kind|scope|scale"
          "|setting|runs|units p50|units p95|ms p50|ms p95|us a unit p50|us a unit p95|unit"
          "|blocks read outside shared buffers, mean a run|blocks hit in shared buffers, mean a run")


def emit_cell(fx, cell, temp, runs, emptied=None):
    """The cell's line, or for S2 its lines: the item read (O: us a live row read, R's unit: the
    search_items rows that are live and, for status, the issue rows), the pass (N: its time, and
    the us a window kept of what it adds to its item read, run by run), and in a one-project cell
    I (the code read from the pass's rows; us a row). A cold line's setting ends with
    emptied=a/b: a of its b runs followed an emptying that left the page cache at most 5% full
    (emptied holds each run's outcome)."""
    kind, scale = cell["kind"], fx.scale
    mark = lambda oks: "" if oks is None else f" emptied={sum(oks)}/{len(oks)}"
    if cell["stage"] == "X":
        n = fx.rows(kind, cell["filter"], cell["share"])
        emit(line_of("X", cell, temp, scale, f"L={cell['L']}{mark(emptied)}", "row", runs, [n] * len(runs),
                     [r["ms"] * 1000 / n for r in runs if n]))
    elif cell["stage"] == "N":
        step = per_run(cell)
        items, passes, codes = (runs[i::step] for i in range(3))
        part = lambda i: None if emptied is None else emptied[i::step]
        issues, read, live, kept = zip(*([int(x) for x in r["result"].split("|")] for r in items))
        units = [i + l for i, l in zip(issues, live)]
        projects = [int(r["result"].split("|")[0]) for r in passes]
        windows = [int(r["result"].split("|")[1]) for r in passes]
        within = len(pass_projects(cell["scope"]))
        emit(line_of("O", cell, temp, scale, f"projects={within} issue rows={pct(issues, 0.5)} search_items rows read={pct(read, 0.5)}"
                     f" live={pct(live, 0.5)} kept={pct(kept, 0.5)}{mark(part(0))}", "live row read", items, units,
                     [r["ms"] * 1000 / n for r, n in zip(items, units) if n]))
        emit(line_of("N", cell, temp, scale, f"projects={within} with windows={pct(projects, 0.5)} live rows read={pct(units, 0.5)}{mark(part(1))}",
                     "window kept", passes, windows, [(p["ms"] - o["ms"]) * 1000 / w for o, p, w in zip(items, passes, windows) if w]))
        if step == 3:
            emit(line_of("I", cell, temp, scale, f"L={scopes(kind)[0][1]}{mark(part(2))}", "row", codes, windows,
                         [c["ms"] * 1000 / w for c, w in zip(codes, windows) if w]))
    elif cell["stage"] == "W":
        kept = [int(r["result"].split("|")[0]) for r in runs]
        emit(line_of("W", cell, temp, scale, f"L={cell['L']} cap={cell['cap']} scan_mem_multiplier={multiplier(cell['cap'])}"
                     f" kept={pct(kept, 0.5)}{mark(emptied)}", "visit",
                     runs, [r["visits"] for r in runs], [r["ms"] * 1000 / r["visits"] for r in runs if r["visits"]]))
    else:
        emit(line_of("R", cell, temp, scale, f"D={D} keep=1000{mark(emptied)}", "candidate", runs, [D] * len(runs),
                     [r["ms"] * 1000 / D for r in runs]))


def fail_plan(cell, plan):
    with open(BAD_PLAN, "a") as f:
        f.write(json.dumps(cell) + "\n" + redact(plan) + "\n")
    stop(5, f"the plan of {cell} does not read as its stage must; bad-plan.txt has it")


def prewarm(db, scale):
    relations = one(db, """
select string_agg(c.oid::regclass::text, ' ') from pg_class c join pg_namespace n on n.oid = c.relnamespace
 where (n.nspname = 'public' and c.relkind in ('r', 'i') and c.relname not like 'fixture%')
    or c.oid in (select reltoastrelid from pg_class where relnamespace = 'public'::regnamespace and relname not like 'fixture%')
    or c.oid in (select i.indexrelid from pg_index i join pg_class t on t.oid = i.indrelid
                  where t.oid in (select reltoastrelid from pg_class where relnamespace = 'public'::regnamespace and relname not like 'fixture%'));""").split()
    t0 = time.time()
    blocks = sum(int(one(db, f"select pg_prewarm('{r}');")) for r in relations)
    sb = int(one(db, "select setting from pg_settings where name = 'shared_buffers';"))
    emit(f"P|{scale}|prewarm|{len(relations)} relations|{blocks} blocks|shared_buffers {sb} blocks|"
         f"{'fits' if blocks <= sb else 'does not fit'}|{time.time() - t0:.1f} s")
    if blocks > sb:
        stop(8, f"the prewarm of {db} read {blocks} blocks into {sb} blocks of shared buffers, so its cells would not run warm")


def warm(scale, part):
    fx = Fixture(scale)
    prewarm(fx.db, scale)
    emit(HEADER)
    for cell in warm_cells(fx, part):
        settings, stmts = statements_of(fx, cell, RUNS_WARM)
        graph = graph_name(cell["kind"])
        if cell["stage"] == "N":
            # Each statement of a run is checked on its own too; stmts[1:] are the first run's. The
            # item read needs no pass_kept, so its check skips the fill.
            checks = ["items", "pass", "code"][:per_run(cell)]
            for read, stmt in zip(checks, stmts[1:]):
                if read == "pass":
                    continue
                plan = explain(fx.db, INDEX_READS if read == "items" else settings, stmt)
                ok, path, _ = check_plan(cell, plan, graph, read)
                if not ok:
                    fail_plan(cell, plan)
                emit(f"Q|{dict(items='O', code='I')[read]}|{cell['filter']}|{cell['share']}|{cell['kind']}|{cell['scope']}|{scale}"
                     f"|{path or 'no read of search_items or issues'}")
        plan, runs = run_session(fx.db, settings, stmts, graph, plan_first=True)
        ok, path, plan_visits = check_plan(cell, plan, graph)
        if not ok:
            fail_plan(cell, plan)
        if cell["stage"] in ("X", "N"):
            emit(f"Q|{cell['stage']}|{cell['filter']}|{cell['share']}|{cell['kind']}|{cell['scope']}|{scale}|{path}")
        if cell["stage"] == "W":
            emit(f"V|{cell['kind']}|{cell['scope']}|{scale}|cap={cell['cap']}|{cell['share']}|graph rows in the check's plan {plan_visits:.0f}"
                 f"|graph tuples read by the same query's timed run {runs[0]['visits']}|kept {runs[0]['result'].split('|')[0]}")
        emit_cell(fx, cell, "warm", runs)


# ---- cold ----

libc = ctypes.CDLL(None, use_errno=True)
libc.mmap.restype = ctypes.c_void_p
libc.mmap.argtypes = (ctypes.c_void_p, ctypes.c_size_t, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_long)
libc.mincore.argtypes = (ctypes.c_void_p, ctypes.c_size_t, ctypes.POINTER(ctypes.c_ubyte))
libc.munmap.argtypes = (ctypes.c_void_p, ctypes.c_size_t)
PAGE = os.sysconf("SC_PAGE_SIZE")


def data_files():
    for root, _, names in os.walk(PGDATA):
        for name in names:
            path = os.path.join(root, name)
            if os.path.isfile(path) and not os.path.islink(path):
                yield path


def resident(path):
    """Bytes of path in the page cache, by mincore(2); None where the kernel does not answer."""
    size = os.path.getsize(path)
    if size == 0:
        return 0
    fd = os.open(path, os.O_RDONLY)
    try:
        addr = libc.mmap(None, size, 1, 1, fd, 0)  # PROT_READ, MAP_SHARED
        if addr is None or addr == ctypes.c_void_p(-1).value:
            return None
        pages = (size + PAGE - 1) // PAGE
        vec = (ctypes.c_ubyte * pages)()
        rc = libc.mincore(ctypes.c_void_p(addr), size, vec)
        libc.munmap(ctypes.c_void_p(addr), size)
        return None if rc != 0 else min(size, sum(b & 1 for b in bytes(vec)) * PAGE)
    finally:
        os.close(fd)


def pg_ctl(*args):
    p = subprocess.run([PGBIN + "/pg_ctl", "-D", PGDATA, "-l", PGLOG, "-w", "-t", "600", *args], capture_output=True, text=True)
    if p.returncode != 0:
        log("pg_ctl", *args, "failed:", p.stdout, p.stderr)
        sys.exit(4)


EMPTYINGS = 0


def empty_caches(scale, what):
    """Stop the server (its shared buffers go), empty the page cache of the data directory, start it.
    drop_caches where the pod may write it; else each data file synced and dropped with
    posix_fadvise(DONTNEED), which a file's owner may ask. A Z line gives the method and the bytes of
    the data directory still in the page cache after it, by mincore(2). Answers the method and
    whether the page cache emptied (at most 5% left, every file read)."""
    global EMPTYINGS
    EMPTYINGS += 1
    pg_ctl("-m", "fast", "stop")
    os.sync()
    method = None
    try:
        with open("/proc/sys/vm/drop_caches", "w") as f:
            f.write("3\n")
        method = "restart+drop_caches"
    except OSError:
        try:
            if subprocess.run(["sudo", "-n", "sh", "-c", "echo 3 > /proc/sys/vm/drop_caches"], capture_output=True).returncode == 0:
                method = "restart+drop_caches (sudo)"
        except OSError:
            pass
    if method is None:
        for path in data_files():
            fd = os.open(path, os.O_RDONLY)
            try:
                os.fsync(fd)
                os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
            finally:
                os.close(fd)
        method = "restart+fadvise"
    total, cached, unknown = 0, 0, 0
    for path in data_files():
        r = resident(path)
        total += os.path.getsize(path)
        if r is None:
            unknown += 1
        else:
            cached += r
    pg_ctl("start")
    share = cached / max(1, total)
    emit(f"Z|{scale}|{method}|emptying {EMPTYINGS} before {what}|{cached}|{total}|{share * 100:.1f}% cached|files mincore could not read: {unknown}")
    return method, share <= CACHED_LIMIT and not unknown


def disk_probe(db, scale):
    """Random 8 KiB reads at queue depth 1 of the largest file of the scale's database, its cache just
    emptied: the latency a cold read of the work disk pays. Answers the p50 ms and the emptying's
    seconds."""
    oid = one("postgres", f"select oid from pg_database where datname = '{db}';")
    directory = os.path.join(PGDATA, "base", oid)
    path = max((os.path.join(directory, f) for f in os.listdir(directory)), key=os.path.getsize)
    size = os.path.getsize(path)
    t0 = time.time()
    method, emptied = empty_caches(scale, "the disk probe")
    empty_secs = time.time() - t0
    fd = os.open(path, os.O_RDONLY)
    os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_RANDOM)
    blocks = random.Random(7).sample(range(size // 8192), min(2000, size // 8192))
    times = []
    for b in blocks:
        t = time.perf_counter()
        os.pread(fd, 8192, b * 8192)
        times.append((time.perf_counter() - t) * 1000)
    os.close(fd)
    emit(f"D|{scale}|random 8 KiB reads at queue depth 1 of the largest data file after {method}"
         f" ({'page cache emptied' if emptied else 'page cache NOT emptied: these are memory reads'})|{len(times)} reads"
         f"|file {size} bytes|p50 {pct(times, 0.5):.3f} ms|p95 {pct(times, 0.95):.3f} ms")
    return pct(times, 0.5), empty_secs


# Blocks read from storage a unit, the forecast's basis (forecast.md, "Steps and time"): a document
# row or window 2, a comment one 3, a walk visit 3, a reranked candidate 3; a walk hands up about
# 3.5 times its hnsw.max_scan_tuples (v33-review-record J.2: 3.4 to 3.8).
COLD_BLOCKS = {"document": 2, "comment": 3}


def cold_run_blocks(fx, cell):
    if cell["stage"] == "X":
        return fx.rows(cell["kind"], cell["filter"], cell["share"]) * COLD_BLOCKS[cell["kind"]]
    if cell["stage"] == "N":
        return fx.rows(cell["kind"], cell["filter"], cell["share"], S.PROJECTS) * COLD_BLOCKS[cell["kind"]]
    return (cell["cap"] * 3.5 if cell["stage"] == "W" else D) * 3


def cold(scale):
    """The cold cells, each run after its own emptying, by COLD_END_EPOCH (a wall-clock time). After
    the disk probe, a D line forecasts a round (one run of every cell) from the probe's emptying
    time, its p50 read latency and cold_run_blocks; each cell then gets the rounds the time left
    holds, between 3 and RUNS_COLD, and the cells run in rounds (run 1 of every cell, then run 2),
    so a cut leaves every cell its earlier runs. Before each run (a pair or three statements for
    S2) the phase stops if that run's expected time would pass the end. A run whose emptying left
    the page cache full still follows a restart, so its blocks read outside shared buffers count as
    a cold run's (the reducer's K lines); its line counts it out of emptied=a/b. Each run that ends
    writes its cell's lines again with every run so far, and the reducer keeps a cell's last lines,
    so a phase that fails or is killed leaves the lines of every run that ended. Exit 7 at the end
    if the end time cut the phase or an emptying left the page cache full.
    S_COSTS_FORCE_COLD_FAILURE_AFTER (tests only): after that many runs, a failing statement ends
    the phase with exit 4, as a real one would."""
    fx = Fixture(scale)
    latency, empty_secs = disk_probe(fx.db, scale)
    cells = cold_cells(fx)
    expect = {id(c): per_run(c) * empty_secs + cold_run_blocks(fx, c) * latency / 1000 for c in cells}
    round_secs = sum(expect.values())
    left = COLD_END_EPOCH - time.time()
    rounds = RUNS_COLD if math.isinf(left) else max(min(3, RUNS_COLD), min(RUNS_COLD, math.floor(left / max(round_secs, 1e-9))))
    emit(f"D|{scale}|cold phase forecast|{sum(per_run(c) for c in cells)} emptyings a round at {empty_secs:.1f} s (the disk probe's)"
         f"|about {sum(cold_run_blocks(fx, c) for c in cells):.0f} blocks a round at {latency:.3f} ms (the D line's p50)"
         f"|about {round_secs:.0f} s a round|{left:.0f} s left before the cold end|{rounds} runs a cell (3 to {RUNS_COLD})")
    emit(HEADER)
    fail_after = int(os.environ.get("S_COSTS_FORCE_COLD_FAILURE_AFTER", "0"))
    finished = 0
    plans = {id(c): statements_of(fx, c, rounds) for c in cells}
    done = {id(c): dict(runs=[], emptied=[], secs=[]) for c in cells}
    cut = None
    for r in range(rounds):
        for cell in cells:
            settings, stmts = plans[id(cell)]
            mine, step = done[id(cell)], per_run(cell)
            ahead = sum(mine["secs"]) / len(mine["secs"]) if mine["secs"] else expect[id(cell)]
            if time.time() + ahead > COLD_END_EPOCH:
                cut = f"{cell['stage']} {cell['kind']} {cell['filter']} {cell['share']} run {r + 1}"
                break
            began = time.time()
            for j in range(step):
                name = ["item read", "pass", "code read"][j] if step > 1 else ""
                _, ok = empty_caches(scale, f"{cell['stage']} {cell['kind']} {cell['filter']} {cell['share']} run {r + 1} {name}".rstrip())
                plan, got = run_session(fx.db, settings, [stmts[1 + r * step + j]], graph_name(cell["kind"]), plan_first=False)
                if not check_plan(cell, plan, graph_name(cell["kind"]), "items" if step > 1 and j == 0 else None)[0]:
                    fail_plan(cell, plan)
                mine["runs"] += got
                mine["emptied"].append(ok)
            mine["secs"].append(time.time() - began)
            emit_cell(fx, cell, "cold", mine["runs"], mine["emptied"])
            finished += 1
            if finished == fail_after:
                psql("postgres", "select 1 / 0;")
        if cut:
            break
    full = sum(done[id(c)]["emptied"].count(False) for c in cells)
    why = []
    if cut:
        why.append(f"the cold end cut the phase before {cut}; every cell keeps its runs before it")
    if full:
        why.append(f"{full} cold runs followed an emptying that left the page cache full, and their lines count them")
    if why:
        stop(7, "; ".join(why))


def setting_bytes(text):
    """A memory setting as PostgreSQL writes it (8kB blocks when bare) in bytes."""
    m = re.fullmatch(r"\s*(\d+)\s*(kB|MB|GB|TB)?\s*", text)
    return int(m.group(1)) * {None: 8192, "kB": 2 ** 10, "MB": 2 ** 20, "GB": 2 ** 30, "TB": 2 ** 40}[m.group(2)]


def page_rows(row_bytes):
    """Heap rows of row_bytes (pg_column_size of the whole row: its header and data) an 8 KB page
    holds: the page header takes 24 bytes, and each row is aligned to 8 and has a 4-byte pointer."""
    return (8192 - 24) // (math.ceil(row_bytes / 8) * 8 + 4)


def prewarm_fit(src, dst, path=LINES):
    """Before dst is built: its prewarm's bytes forecast from src's measured sizes (src's F lines in
    path: LINES, or the lines of the Job that built src), each relation and TOAST table times dst's
    ratio to src, except what dst stores another way. Where dst holds no full vector: no TOAST of
    INFRA's partition, and INFRA's heap at the other partitions' bytes a window. Where dst's texts
    are short: no TOAST of search_items, and the heaps of embeddings and search_items from their
    rows' measured sizes less their texts plus the short texts fixture.sql then writes ('window ' ||
    j, 10 bytes stored; 'comment', 8), at page_rows rows a page. Exit 8 if that would not fit
    SB_RUN's shared buffers; exit 4 if path holds no sizes of src."""
    f = {}
    for line in open(path):
        parts = line.rstrip("\n").split("|")
        if parts[0] == "F" and parts[1] == src and len(parts) == 4 and parts[3].isdigit():
            f[parts[2]] = int(parts[3])
    sizes = {k: v for k, v in f.items() if k.endswith(" bytes") and k != "database bytes"}
    if not sizes:
        stop(4, f"{path} holds no F line of {src}'s sizes, so {dst}'s prewarm cannot be forecast")
    ratio = SCALES[dst]["documents"] / SCALES[src]["documents"]
    at = {k: v * ratio for k, v in sizes.items()}
    notes = []
    infra = S.PROJECT.lower()
    if SCALES[src]["with_vectors"] and not SCALES[dst]["with_vectors"]:
        del at[f"TOAST of meaning_vectors_p_{infra} bytes"]
        windows = lambda mine: sum(v for k, v in f.items() if k.startswith("windows ") and not k.startswith("windows with")
                                   and (k.split()[1] == S.PROJECT) == mine)
        others = sum(v for k, v in sizes.items() if re.fullmatch(r"meaning_vectors_p_[a-z]+ bytes", k) and k != f"meaning_vectors_p_{infra} bytes")
        a_window = others / max(1, windows(False))
        at[f"meaning_vectors_p_{infra} bytes"] = windows(True) * ratio * a_window
        notes.append(f"INFRA's heap at the other partitions' {a_window:.0f} bytes a window, without its full vectors' TOAST")
    if SCALES[src]["text_chars"] and not SCALES[dst]["text_chars"]:
        at.pop("TOAST of search_items bytes", None)
        row, short = f["embeddings row size"], f["embeddings row size"] - f["embeddings text size in the row"] + 10
        measured = f["embeddings"] / max(1, sizes["embeddings bytes"] / 8192)
        at["embeddings bytes"] = math.ceil(f["embeddings"] * ratio / page_rows(short)) * 8192
        notes.append(f"embeddings' heap at {page_rows(short)} short rows of {short} bytes a page (at {src}: rows of {row} bytes,"
                     f" {measured:.1f} a page measured, {page_rows(row)} by the same rule)")
        c_row = f["search_items comment row size"]
        c_short = c_row - f["search_items comment text size in the row"] + 8
        shrink = f["search_items comment"] * (8192 / page_rows(c_row) - 8192 / page_rows(c_short))
        at["search_items bytes"] = (sizes["search_items bytes"] - shrink) * ratio
        notes.append(f"search_items' heap less {shrink:.0f} bytes at {src} for its comment rows of {c_short} bytes, not {c_row},"
                     f" and without its documents' TOAST")
    predicted = sum(at.values())
    shared = setting_bytes(os.environ["SB_RUN"])
    fits = predicted <= shared
    emit(f"P|{dst}|prewarm forecast from {src}|{len(sizes)} relations of {sum(sizes.values())} bytes times {ratio:g}; "
         + ("; ".join(notes) or "nothing stored another way") + f"|{predicted:.0f} bytes|shared_buffers {shared} bytes|{'fits' if fits else 'does not fit'}")
    if not fits:
        stop(8, f"{dst}'s prewarm would need about {predicted:.0f} bytes of {shared} bytes of shared buffers, so its warm cells would not run warm")


if __name__ == "__main__":
    command = sys.argv[1] if len(sys.argv) > 1 else ""
    if command == "build" and len(sys.argv) == 3 and sys.argv[2] in SCALES:
        build(sys.argv[2])
    elif command == "settings" and len(sys.argv) == 2:
        settings()
    elif command == "warm" and len(sys.argv) in (3, 4) and sys.argv[2] in SCALES and sys.argv[3:] in ([], ["all"], ["main"], ["tail"]):
        warm(sys.argv[2], sys.argv[3] if len(sys.argv) == 4 else "all")
    elif command == "cold" and len(sys.argv) == 3 and sys.argv[2] in SCALES:
        cold(sys.argv[2])
    elif command == "prewarm-fit" and len(sys.argv) in (4, 5) and sys.argv[2] in SCALES and sys.argv[3] in SCALES:
        prewarm_fit(*sys.argv[2:])
    else:
        print(__doc__, file=sys.stderr)
        sys.exit(64)
