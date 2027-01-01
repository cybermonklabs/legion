#!/usr/bin/env python3
"""INFRA-7301: time the bulk write of issues on four builds of Dispatch, in turns, on one PostgreSQL server.

  LEGION_TEST_PG_DSN=postgres://... seed-compare-4.py <before> <base> <head> <main> [<small>x<turns> <large>x<turns>]

before = main before the new search upkeep, base = the last build whose old triggers still work, head = the build that
ends their work on a switched database, main = a newer main. All write the same corpus with main's seed package, and the
issues and events that they write are compared. head's and main's templates are switched on by their own upkeep worker, and each of their turns must leave the old tables and the old
queue columns as they were. It changes nothing outside the databases seedcmp_* and a temporary directory.
"""
import collections, json, os, re, shutil, statistics, subprocess, sys, tempfile, urllib.parse

MAIN = r'''package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

var activate func(context.Context, *store.Store) error

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERR", err)
		os.Exit(1)
	}
}

func main() {
	ctx := context.Background()
	s, err := store.Open(ctx, os.Args[2])
	must(err)
	start := time.Now()
	switch os.Args[1] {
	case "migrate":
		must(s.Migrate(ctx))
	case "activate":
		must(activate(ctx, s))
	default:
		n, err := strconv.Atoi(os.Args[3])
		must(err)
		_, err = issuelistseed.Seed(ctx, s.Pool, issuelistseed.Scale(n))
		must(err)
	}
	fmt.Printf("%.2f\n", time.Since(start).Seconds())
}
'''
ACTIVATE = r'''package main

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

func init() {
	activate = func(parent context.Context, s *store.Store) error {
		callers, err := s.Pool.Leases()
		if err != nil {
			return err
		}
		leases, err := callers.ForAll("search upkeep")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(parent)
		done := make(chan struct{})
		go func() { defer close(done); upkeep.Run(ctx, upkeep.Config{Leases: leases}) }()
		defer func() { cancel(); <-done }()
		for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			var on bool
			if err := s.Pool.QueryRow(parent, `select exists (select from public.search_upkeep_switched where id) and public.search_upkeep_has_switched()
				and not exists (select from public.search_upkeep_marks)`).Scan(&on); err != nil {
				return err
			}
			if on {
				return nil
			}
		}
		return errors.New("the upkeep worker did not switch the database on within 3 minutes")
	}
}
'''
SEED = "packages/envoy/internal/dispatch/store/storetest/issuelistseed"
PROGRAM = SEED + "/seedcmp"
OLD = ["search_coverage_counts", "search_coverage_deltas", "search_coverage_issues", "embedding_issue_sources"]
names = ["before", "base", "head", "main"]
NEW = ("head", "main")
OURS = re.compile("search_upkeep|search_coverage|embedding|meaning_vectors")
commits = dict(zip(names, sys.argv[1:5]))
plan = [tuple(map(int, p.split("x"))) for p in (sys.argv[5:7] or ["7558x4", "75580x5"])]
dsn = os.environ["LEGION_TEST_PG_DSN"]
url = lambda db: urllib.parse.urlunsplit(urllib.parse.urlsplit(dsn)._replace(path="/" + db))
admin = urllib.parse.urlsplit(dsn).path.lstrip("/")
say = lambda *a: print(*a, flush=True)

def run(args, **kw):
    r = subprocess.run(args, capture_output=True, text=True, **kw)
    if r.returncode:
        sys.exit(f"{' '.join(map(str, args))[:200]} exited {r.returncode}: {r.stderr[-3000:]}")
    return r.stdout.strip()

def sql(db, q):
    return run(["psql", url(db), "-X", "-v", "ON_ERROR_STOP=1", "-Atq", "-c", "set client_min_messages = error", "-c", q])

def fresh(db, template=None):
    sql(admin, f"drop database if exists {db}")
    sql(admin, f"create database {db}" + (f" template {template}" if template else ""))

def switched(db):
    return sql(db, "select (select count(*) from public.search_upkeep_switched where id) || ' ' || public.search_upkeep_has_switched()") == "1 true"

def old_state(db):
    tables = " || ' ' || ".join(f"(select count(*) || ':' || coalesce(md5(string_agg(x::text, '|' order by x::text)), '-') from {t} x)" for t in OLD)
    return sql(db, f"select {tables} || ' ' || (select count(*) || ':' || coalesce(md5(string_agg(concat_ws('|', kind, id, next_attempt_at, attempt_count, confirmed_failures, dead, dead_model), ';' order by kind, id)), '-') from embeddings)")

def verdict(times):
    bad = []
    for size, _ in plan:
        slowest, head = max(times[size, "before"]), statistics.median(times[size, "head"])
        if head > slowest: bad.append(f"{size}: head's median {head:.2f} s is above before's slowest turn {slowest:.2f} s")
    large = plan[-1][0]
    if statistics.median(times[large, "head"]) >= statistics.median(times[large, "base"]): bad.append(f"{large}: head's median is not below base's")
    return bad

work = tempfile.mkdtemp(prefix="seedcmp.")
ok = False
try:
    say("server", sql(admin, "select version()")[:60], "|", sql(admin, "select string_agg(name || '=' || setting, ' ' order by name) from pg_settings where name in ('fsync', 'synchronous_commit', 'shared_buffers', 'work_mem', 'jit', 'max_wal_size')"))
    say("cpu", run(["sh", "-c", "grep -m1 'model name' /proc/cpuinfo | cut -d: -f2; nproc"]).replace("\n", ", "))
    for name in names:
        src = f"{work}/{name}"; os.makedirs(src)
        parts = [p for p in ("packages/envoy", "packages/contracts") if run(["git", "ls-tree", "--name-only", commits[name], p])]
        run(["bash", "-o", "pipefail", "-c", 'git archive "$1" "${@:3}" | tar -x -C "$2"', "-", commits[name], src, *parts])
        shutil.rmtree(f"{src}/{SEED}")
        run(["bash", "-o", "pipefail", "-c", 'git archive "$1" "$3" | tar -x -C "$2"', "-", commits["main"], src, SEED])
        os.makedirs(f"{src}/{PROGRAM}")
        open(f"{src}/{PROGRAM}/main.go", "w").write(MAIN)
        if name in NEW: open(f"{src}/{PROGRAM}/activate.go", "w").write(ACTIVATE)
        run(["go", "build", "-o", f"{work}/seed-{name}", "./" + PROGRAM.removeprefix("packages/envoy/")], cwd=f"{src}/packages/envoy", env=os.environ | {"GOWORK": "off"})
        shutil.rmtree(src); fresh(f"seedcmp_t_{name}")
        say(f"build {name} {commits[name]}: migrated in {run([f'{work}/seed-{name}', 'migrate', url(f'seedcmp_t_{name}')])} s")
    for name in NEW:
        db = f"seedcmp_t_{name}"
        if switched(db): sys.exit(f"CONTROL FAILED: {name}'s template counts as switched before the worker ran")
        say(f"control: before the worker runs, {name}'s template has no record of the switch")
        say(f"{name}'s own worker switched the template on in {run([f'{work}/seed-{name}', 'activate', url(db)])} s")
        if not switched(db): sys.exit("FAIL: the worker left no record of the switch")
    times, written, split = collections.defaultdict(list), {}, {}

    def turn(name, size, profile=False):
        fresh("seedcmp_r", f"seedcmp_t_{name}")
        if profile: sql(admin, "alter database seedcmp_r set track_functions = 'all'")
        if name in NEW and not switched("seedcmp_r"): sys.exit(f"FAIL: a turn of {name} ran on a database that is not switched")
        was = old_state("seedcmp_r")
        s = float(run([f"{work}/seed-{name}", "seed", url("seedcmp_r"), str(size)]))
        got = int(sql("seedcmp_r", "select count(*) from issues"))
        if got != size: sys.exit(f"{name} wrote {got} issues, want {size}")
        data = sql("seedcmp_r", "select (select md5(string_agg(concat_ws('|', key, title, status, priority, project_key), ';' order by key)) from issues) || ' ' || (select count(*) from events)")
        if written.setdefault(size, data) != data: sys.exit(f"FAIL: {name} wrote other issues or events than the first build: {data} against {written[size]}")
        same = old_state("seedcmp_r") == was
        if name in NEW:
            marks = int(sql("seedcmp_r", "select count(*) from search_upkeep_marks"))
            if not same or marks < 1: sys.exit(f"FAIL: a turn of {name} changed the old tables ({not same}) or left {marks} marks")
        elif same: sys.exit(f"CONTROL FAILED: a turn of {name} left the old tables unchanged, so the comparison cannot see a change")
        return s

    for size, turns in plan:
        for i in range(turns):
            for name in names if i % 2 == 0 else names[::-1]:
                times[size, name].append(turn(name, size))
                say(f"{size:>7} turn {i + 1} {name:<7} {times[size, name][-1]:8.2f} s")
    for size, _ in plan:
        m = {n: statistics.median(times[size, n]) for n in names}
        for n in names:
            t = times[size, n]; say(f"{size:>7} {n:<7} median {m[n]:8.2f} s, {m[n] / m['before']:.3f} of before; fastest {min(t):.2f}, slowest {max(t):.2f}")
        for n in names:
            took = turn(n, size, True); rows = [x.split("|") for x in sql("seedcmp_r", "select funcname, sum(calls), round(sum(self_time)) from pg_stat_user_functions group by 1 order by 3 desc").splitlines()]
            parts = [[x for x in rows if bool(OURS.search(x[0])) == mine] for mine in (True, False)]
            total = [sum(int(x[2]) for x in p) for p in parts]; split[size, n] = total
            say(f"PROFILE {size} {n}: {took:.2f} s with counting on; own time of database functions: the search upkeep's {total[0]} ms, all others {total[1]} ms")
            for label, p in zip(("search upkeep", "others"), parts): say(f"    {label}: " + ", ".join(f"{x[0]} {x[2]} ms in {x[1]} calls" for x in p[:6]))
        say(f"database size after {size} issues: {sql('seedcmp_r', 'select pg_size_pretty(pg_database_size(current_database()))')}")
    say("old tables and old queue columns: unchanged in every turn of head and main, changed in every turn of before and base")
    slow = {k: [x * 3 for x in v] if k[1] == "head" else v for k, v in times.items()}
    say("control: with head's times three times as long the comparison says:", verdict(slow) or sys.exit("CONTROL FAILED: a slow head passes"))
    bad = verdict(times); ok = True
    say("each build wrote the same issues and the same number of events:", json.dumps(written))
    say("SPLIT", json.dumps({f"{s} {n}": v for (s, n), v in split.items()}))
    say("TIMES", json.dumps({f"{s} {n}": t for (s, n), t in times.items()}))
    say("totals: head is within both limits" if not bad else "totals: " + "; ".join(bad)); say("MEASURED")
finally:
    for db in ["seedcmp_r"] + [f"seedcmp_t_{n}" for n in names]:
        subprocess.run(["psql", url(admin), "-X", "-qc", f"drop database if exists {db}"], capture_output=True)
    shutil.rmtree(work, ignore_errors=True)
sys.exit(0 if ok else 1)
