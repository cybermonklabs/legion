package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// d7Candidate is the bounded-marks candidate's schema: the marks, their triggers, the per-head
// cache of ci_repair_needs and the membership checks (d7bench_candidate.sql).
//
//go:embed d7bench_candidate.sql
var d7Candidate string

// D7 benchmark (INFRA-3663, plan D7; POLL's authorization of the isolated benchmark): over the
// seeded record, after the view's own EXPLAIN, it installs the bounded-marks candidate and measures
// it. One pass, in one REPEATABLE READ transaction: the K oldest visible marks, their heads'
// needs recomputed from the view's own text at that snapshot, exactly those K marks deleted, then
// the step's own due query over the cache, leaving out any other head that holds a visible mark.
// It reports the trigger cost per write, the marks per production interval against K, the heads
// refreshed, the backlog and its drain, the time from a pass's start to its first due row, the
// cache's due query time, and whether the cache's needs and due set equal the view's at one
// snapshot, with every need planted and a control that breaks the marks.

type d7Config struct {
	Database     string        `json:"-"`
	Out          string        `json:"-"`
	RepairSource string        `json:"repair_source"`
	ViewSource   string        `json:"view_source"`
	K            int           `json:"k"`
	Interval     time.Duration `json:"interval"`
	Pre          time.Duration `json:"pre_1x"`
	Surge        time.Duration `json:"surge_10x"`
	Post         time.Duration `json:"post_1x"`
	AB           time.Duration `json:"trigger_ab_window"`
	Rate1x       float64       `json:"rate_1x_per_s"`
	ActiveHeads  int           `json:"active_heads"`
	BusyShare    float64       `json:"busy_head_share"`
	Prefix       int           `json:"busy_head_prefix_marks"`
	Writers      int           `json:"writers"`
	Batch        int           `json:"statements_per_transaction"`
	Mode         string        `json:"mode"`
	GitHubAddr   string        `json:"github_addr,omitempty"`
	ReadyFile    string        `json:"-"`
	DispatchLog  string        `json:"-"`
	DPre         time.Duration `json:"dispatch_1x"`
	DSurge       time.Duration `json:"dispatch_10x"`
	DTail        time.Duration `json:"dispatch_tail"`
	PlantEvery   time.Duration `json:"plant_every"`
	fixtureAt    time.Time
}

type d7Plant struct {
	Name  string `json:"name"`
	Needs []int  `json:"needs"`
	Head  string `json:"head,omitempty"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type d7Pass struct {
	Phase         string         `json:"phase"`
	At            time.Time      `json:"at"`
	MarksSince    int64          `json:"mark_attempts_since_last_pass"`
	Stored        int64          `json:"marks_stored_since_last_pass"`
	Injected      int64          `json:"prefix_marks_injected_since_last_pass"`
	BacklogBefore int64          `json:"backlog_before"`
	BacklogAfter  int64          `json:"backlog_after"`
	IDs           int64          `json:"marks_consumed"`
	Heads         int64          `json:"heads_refreshed"`
	CacheRows     int64          `json:"cache_rows_written"`
	RefreshMs     float64        `json:"refresh_ms"`
	DeleteMs      float64        `json:"delete_marks_ms"`
	DueMs         float64        `json:"due_query_ms"`
	FirstRowMs    float64        `json:"pass_start_to_first_due_row_ms"`
	AgingMs       float64        `json:"aging_ms"`
	WholeMs       float64        `json:"whole_pass_ms"`
	DueRows       int            `json:"due_rows"`
	ByNeed        map[string]int `json:"due_by_need"`
	WatchedDue    []string       `json:"watched_due,omitempty"`
	Error         string         `json:"error,omitempty"`
}

type d7Equiv struct {
	Name           string          `json:"name"`
	At             time.Time       `json:"at"`
	ViewRows       int64           `json:"view_rows"`
	CacheRows      int64           `json:"cache_rows"`
	ViewOnly       int64           `json:"view_only"`
	CacheOnly      int64           `json:"cache_only"`
	ViewByNeed     json.RawMessage `json:"view_by_need"`
	CacheByNeed    json.RawMessage `json:"cache_by_need"`
	ViewSample     json.RawMessage `json:"view_only_sample,omitempty"`
	CacheSample    json.RawMessage `json:"cache_only_sample,omitempty"`
	CompareMs      float64         `json:"compare_ms"`
	DueCompared    bool            `json:"due_compared"`
	ViewDue        int             `json:"view_due_rows"`
	CacheDue       int             `json:"cache_due_rows"`
	DueViewOnly    int             `json:"due_view_only"`
	DueCacheOnly   int             `json:"due_cache_only"`
	ViewDueByNeed  map[string]int  `json:"view_due_by_need,omitempty"`
	CacheDueByNeed map[string]int  `json:"cache_due_by_need,omitempty"`
	ViewDueMs      float64         `json:"view_due_ms"`
	CacheDueMs     float64         `json:"cache_due_ms"`
	Error          string          `json:"error,omitempty"`
}

type d7Window struct {
	Name         string  `json:"name"`
	Marks        bool    `json:"marks_on"`
	Seconds      float64 `json:"seconds"`
	Transactions int64   `json:"transactions"`
	Statements   int64   `json:"statements"`
	HeadsWritten int     `json:"distinct_heads_written"`
	PerSecond    float64 `json:"statements_per_s"`
	MeanMs       float64 `json:"tx_mean_ms"`
	P50Ms        float64 `json:"tx_p50_ms"`
	P99Ms        float64 `json:"tx_p99_ms"`
	MarksAdded   int64   `json:"marks_added"`
	Errors       int64   `json:"errors"`
	FirstError   string  `json:"first_error,omitempty"`
}

type d7Watch struct {
	Name      string `json:"name"`
	Head      string `json:"head"`
	MarkID    int64  `json:"last_mark_id"`
	Ahead     int64  `json:"marks_at_or_before"`
	Expected  int64  `json:"expected_passes"`
	StartPass int    `json:"passes_before_plant"`
	DuePass   int    `json:"first_due_pass"`
	Passes    int    `json:"passes_to_due"`
	DuePhase  string `json:"first_due_phase,omitempty"`
	Error     string `json:"error,omitempty"`
}

type d7Verdict struct {
	Reading string `json:"reading"`
	Verdict string `json:"verdict"`
	Detail  string `json:"detail"`
}

type d7Report struct {
	Started      time.Time   `json:"started"`
	Ended        time.Time   `json:"ended"`
	Config       d7Config    `json:"config"`
	DueBinds     int         `json:"due_query_binds"`
	Planted      []d7Plant   `json:"planted"`
	InstallMs    float64     `json:"install_ms"`
	FillMs       float64     `json:"fill_marks_ms"`
	FillMarks    int64       `json:"fill_marks"`
	Equivalence  []d7Equiv   `json:"equivalence"`
	Windows      []d7Window  `json:"trigger_windows"`
	Watches      []*d7Watch  `json:"watches"`
	Passes       []d7Pass    `json:"passes"`
	CacheExplain []float64   `json:"cache_due_explain_ms"`
	Functions    []d7Func    `json:"trigger_functions,omitempty"`
	Verdicts     []d7Verdict `json:"verdicts"`
	Errors       []string    `json:"errors,omitempty"`
}

func d7benchCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("d7bench", flag.ContinueOnError)
	var c d7Config
	fs.StringVar(&c.Database, "database", "", "the seeded database URL")
	fs.StringVar(&c.Out, "out", "", "the directory for d7bench.json and the plans")
	fs.StringVar(&c.RepairSource, "repair-source", "", "cievents/repair.go: the step's due query")
	fs.StringVar(&c.ViewSource, "view-source", "", "the migration that creates ci_repair_needs")
	fs.IntVar(&c.K, "k", 200000, "marks a pass consumes at most")
	fs.DurationVar(&c.Interval, "interval", 5*time.Minute, "the pass interval (production's)")
	fs.DurationVar(&c.Pre, "pre", 10*time.Minute, "1x before the surge")
	fs.DurationVar(&c.Surge, "surge", 30*time.Minute, "10x")
	fs.DurationVar(&c.Post, "post", 60*time.Minute, "1x after the surge")
	fs.DurationVar(&c.AB, "ab", 2*time.Minute, "each window of the trigger cost's A/B")
	fs.Float64Var(&c.Rate1x, "rate", 71, "CI messages a second at 1x (Step 3b's 1x apply rate)")
	fs.IntVar(&c.ActiveHeads, "active-heads", 2000, "heads the writers spread over")
	fs.Float64Var(&c.BusyShare, "busy-share", 0.3, "share of writes at the busy head")
	fs.IntVar(&c.Prefix, "prefix", 500000, "marks of the busy head queued before the quiet debt")
	fs.IntVar(&c.Writers, "writers", 4, "writer connections")
	fs.IntVar(&c.Batch, "batch", 100, "statements a writer transaction")
	fs.StringVar(&c.Mode, "mode", "bench", "frontier-control, frontier-dispatch, or legacy bench/dispatch")
	fs.StringVar(&c.GitHubAddr, "github-addr", "127.0.0.1:19041", "dispatch mode: the recording GitHub's address")
	fs.StringVar(&c.ReadyFile, "ready-file", "", "dispatch mode: real Dispatch has restarted once this file exists")
	fs.StringVar(&c.DispatchLog, "dispatch-log", "", "frontier dispatch mode: Dispatch's structured log")
	fs.DurationVar(&c.DPre, "dispatch-pre", 10*time.Minute, "dispatch mode: 1x")
	fs.DurationVar(&c.DSurge, "dispatch-surge", 20*time.Minute, "dispatch mode: 10x")
	fs.DurationVar(&c.DTail, "dispatch-tail", 7*time.Minute, "dispatch mode: after the writers stop, for the last pass")
	fs.DurationVar(&c.PlantEvery, "plant-every", time.Minute, "dispatch mode: a fresh due need this often")
	pinnedFixture := fs.String("fixture-at", "", "pin the synthetic plants and cutoff for frontier-control")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pinnedFixture != "" {
		if c.Mode != "frontier-control" {
			return errors.New("-fixture-at is only for frontier-control")
		}
		at, err := time.Parse(time.RFC3339Nano, *pinnedFixture)
		if err != nil {
			return fmt.Errorf("d7bench -fixture-at: %w", err)
		}
		c.fixtureAt = at.UTC()
	}
	if c.Database == "" || c.Out == "" || c.RepairSource == "" || (c.Mode != "frontier-control" && c.Mode != "frontier-dispatch" && c.ViewSource == "") {
		return errors.New("d7bench needs -database, -out and -repair-source (and -view-source in legacy modes)")
	}
	cfg, err := pgxpool.ParseConfig(c.Database)
	if err != nil {
		return err
	}
	cfg.MaxConns = int32(c.Writers + 6)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		// The trigger functions' own times (pg_stat_user_functions); a server that refuses the
		// setting leaves the A/B windows as the only reading of the marks' cost.
		_, _ = conn.Exec(ctx, `set track_functions = 'pl'`)
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	b := &d7Bench{c: c, pool: pool, r: &d7Report{Started: time.Now().UTC(), Config: c}}
	switch c.Mode {
	case "frontier-control":
		return b.frontierControl(ctx)
	case "frontier-dispatch":
		if c.ReadyFile == "" || c.DispatchLog == "" || c.Interval != 5*time.Minute ||
			c.DPre < c.Interval || c.DSurge < 3*c.Interval || c.Post < 2*c.Interval || c.PlantEvery <= 0 ||
			c.ActiveHeads < c.Writers || c.Writers < 2 || c.Batch < 1 || c.Rate1x <= 0 ||
			c.BusyShare <= 0 || c.BusyShare >= 1 || c.Prefix <= c.K {
			return errors.New("frontier-dispatch needs readiness/log files, concurrent many-head writers, a prefix greater than K, and multiple surge/post intervals")
		}
		return b.frontierDispatch(ctx)
	}
	if c.Mode == "dispatch" {
		if c.ReadyFile == "" {
			return errors.New("d7bench -mode dispatch needs -ready-file")
		}
		if err := b.loadQueries(); err != nil {
			return err
		}
		rep := b.dispatchPhase(ctx)
		return b.writeDispatchReport(rep)
	}
	err = b.run(ctx)
	b.r.Ended = time.Now().UTC()
	if err != nil {
		b.r.Errors = append(b.r.Errors, err.Error())
	}
	b.verdicts()
	if werr := writeJSON(filepath.Join(c.Out, "d7bench.json"), b.r); werr != nil {
		return errors.Join(err, werr)
	}
	for _, v := range b.r.Verdicts {
		fmt.Printf("d7bench: %s: %s: %s\n", v.Verdict, v.Reading, v.Detail)
	}
	return err
}

type d7Bench struct {
	c         d7Config
	pool      *pgxpool.Pool
	r         *d7Report
	body      string // the view's needs, for the heads in ci_repair_pass_heads
	viewDue   string // the step's due query over the view
	cacheDue  string // the same query over the cache
	binds     int
	pool2     d7Rows
	passNo    int
	lastMax   int64
	lastAfter int64
	injected  int64
	reserve   []string // suites whose heads the writers keep off
	watches   []*d7Watch
}

func d7log(format string, a ...any) {
	fmt.Printf("d7bench: "+format+"\n", a...)
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (b *d7Bench) fail(err error) {
	b.r.Errors = append(b.r.Errors, err.Error())
	d7log("ERROR %v", err)
}

func (b *d7Bench) run(ctx context.Context) error {
	if err := b.loadQueries(); err != nil {
		return err
	}
	b.plantAll(ctx)
	if err := b.install(ctx); err != nil {
		return err
	}
	b.drain(ctx, "fill")
	b.r.Equivalence = append(b.r.Equivalence, b.equivalence(ctx, "after-fill", true))
	b.control(ctx)
	if err := b.loadRows(ctx); err != nil {
		return err
	}
	b.abWindows(ctx)
	b.drain(ctx, "after-ab")
	b.prefixAndQuietDebt(ctx)
	b.drain(ctx, "prefix")
	b.phases(ctx)
	b.triggerStats(ctx)
	b.drain(ctx, "final")
	b.r.Equivalence = append(b.r.Equivalence, b.equivalence(ctx, "after-load", true))
	b.explainCache(ctx)
	return nil
}

// loadQueries reads the step's due query and the view's text from the checkout, never a copy:
// the cache's body is the view's own needs with askable and quiet_heads narrowed to the pass's
// heads, and the cache's due query is the step's with ci_repair_needs swapped for the cache.
func (b *d7Bench) loadQueries() error {
	due, err := stepQuery(b.c.RepairSource)
	if err != nil {
		return fmt.Errorf("the step's due query: %w", err)
	}
	b.viewDue = due
	b.binds = 0
	for _, m := range regexp.MustCompile(`\$([0-9]+)`).FindAllStringSubmatch(due, -1) {
		var n int
		fmt.Sscanf(m[1], "%d", &n)
		b.binds = max(b.binds, n)
	}
	b.r.DueBinds = b.binds
	// The benchmark prototype's synthetic modes are retained for old runs only.
	// The frontier benchmark does not install or call this synthetic chooser.
	const oldSource = "from ci_repair_needs n\n\t\t\twhere n.gave_up_at is null or n.gave_up_at > $5"
	if strings.Count(due, oldSource) != 1 {
		return errors.New("legacy d7bench cannot locate the old due query's needs view")
	}
	b.cacheDue = strings.Replace(due, oldSource, `from ci_repair_head_needs n
			where coalesce(n.gave_up_at, 'infinity'::timestamptz) > $5
				and ci_repair_member(n.class, n.repo_lower, n.head_sha)
				and (exists (select 1 from ci_repair_pass_heads p where p.repo = n.repo_lower and p.head_sha = n.head_sha)
					or not exists (select 1 from ci_repair_dirty x where x.repo_lower = n.repo_lower and x.head_sha = n.head_sha))`, 1)
	src, err := os.ReadFile(b.c.ViewSource)
	if err != nil {
		return err
	}
	text := string(src)
	start := strings.Index(text, "create view ci_repair_needs as\n")
	end := strings.Index(text, "where not n.gone and n.origin is not null;")
	if start < 0 || end < start {
		return errors.New("the view source holds no `create view ci_repair_needs as` ending `where not n.gone and n.origin is not null;`")
	}
	body := text[start+len("create view ci_repair_needs as\n") : end+len("where not n.gone and n.origin is not null")]
	a := strings.Index(body, "with askable as not materialized (")
	h := strings.Index(body, "held_runs as not materialized (")
	if a != 0 || h < 0 {
		return errors.New("the view does not open with askable and quiet_heads before held_runs")
	}
	body = `with askable as not materialized (
    select repo, head_sha from ci_repair_pass_heads where ci_repair_askable(repo, head_sha)
),
quiet_heads as not materialized (
    select repo, head_sha from ci_repair_pass_heads where ci_repair_quiet(repo, head_sha)
),
` + body[h:]
	need10 := "join ci_check_suites s on s.check_suite_id = w.check_suite_id and not s.stub\n    where not w.stub and w.status <> 'completed' and s.status = 'completed'"
	if strings.Count(body, need10) != 1 {
		return errors.New("the view's need 10 does not read as the benchmark expects")
	}
	b.body = strings.Replace(body, need10, need10+"\n        and (lower(w.repo), w.head_sha) in (select repo, head_sha from ci_repair_pass_heads)", 1)
	return nil
}

// dueArgs are the step query's arguments at at (stepArgs: route D's seventh where it binds one).
func (b *d7Bench) dueArgs(at time.Time) []any {
	return stepArgs(b.viewDue, at, at)
}

// The plants. Each picks its own head, the newest first: an open pull request's head that is no
// former head (askable and quiet), a default-branch push head within 29 days (quiet, not askable),
// or a workflow_dispatch head no pull request names (neither); then a completed GitHub Actions
// suite of the given attempt at it. Offsets keep the heads apart; the writers take the oldest open
// pull requests' heads and keep off every planted or reserved head.
func d7Suite(attempt int, where string, offset int) string {
	// pick is one completed GitHub Actions suite of the attempt at head h, the newest, with a
	// workflow run: a seeded head holds many suites, and the plant takes one of them.
	pick := fmt.Sprintf(`cross join lateral (select s.check_suite_id from ci_check_suites s
			where lower(s.repo) = h.repo and s.head_sha = h.head_sha and not s.stub and s.status = 'completed'
				and s.app_id = 15368 and s.completed_attempt = %d
				and exists (select 1 from ci_workflow_runs w where w.check_suite_id = s.check_suite_id and not w.stub)
			order by s.check_suite_id desc limit 1) s`, attempt)
	notPR := `not exists (select 1 from pull_request_heads p where lower(p.repo) = h.repo and p.head_sha = h.head_sha)
			and not exists (select 1 from pull_request_former_heads f where lower(f.repo) = h.repo and f.head_sha = h.head_sha)`
	var heads string
	switch where {
	case "pr":
		heads = `select lower(p.repo) as repo, p.head_sha, p.event_at as at from pull_request_heads p
			where p.state = 'open'
				and not exists (select 1 from pull_request_former_heads f where lower(f.repo) = lower(p.repo) and f.head_sha = p.head_sha)`
	case "push":
		heads = `select lower(w.repo) as repo, w.head_sha, max(w.first_stored_at) as at from ci_workflow_runs w
			where w.on_default_branch and w.event = 'push' and not w.stub and w.first_stored_at > now() - interval '29 days'
			group by 1, 2`
	default:
		heads = `select lower(w.repo) as repo, w.head_sha, max(w.first_stored_at) as at from ci_workflow_runs w
			where w.event = 'workflow_dispatch' and not w.stub
			group by 1, 2`
	}
	filter := "true"
	if where != "pr" {
		filter = notPR
	}
	return fmt.Sprintf(`(select s.check_suite_id from (%s) h
		%s
		where %s
		order by h.at desc, h.repo, h.head_sha offset %d limit 1)`, heads, pick, filter, offset)
}

func d7FirstRun(suite string) string {
	return fmt.Sprintf(`(select min(r.check_run_id) from ci_check_runs r where r.check_suite_id = %s and not r.stub)`, suite)
}

type d7PlantSpec struct {
	name  string
	needs []int
	sql   string
}

func d7Plants() []d7PlantSpec {
	run := func(off int, where, set string) string {
		return fmt.Sprintf(`update ci_check_runs set %s where check_run_id = %s returning lower(repo), head_sha`, set, d7FirstRun(d7Suite(1, where, off)))
	}
	open := `status = 'in_progress', conclusion = '', completed_at = null`
	return []d7PlantSpec{
		{"run-open-at-pr-head", []int{1, 6, 9}, run(0, "pr", open)},
		{"suite-open-named-by-runs", []int{2}, fmt.Sprintf(`update ci_check_suites set status = 'in_progress', conclusion = '' where check_suite_id = %s returning lower(repo), head_sha`, d7Suite(1, "pr", 1))},
		{"suite-short-of-runs", []int{3}, fmt.Sprintf(`update ci_check_suites set latest_check_runs_count = latest_check_runs_count + 3 where check_suite_id = %s returning lower(repo), head_sha`, d7Suite(1, "pr", 2))},
		{"run-unresolved", []int{4}, run(3, "pr", `unresolved = true, unresolved_at = now() - interval '1 hour'`)},
		{"run-from-marker", []int{5}, run(4, "pr", `body_omitted = true`)},
		{"suite-from-marker", []int{5}, fmt.Sprintf(`update ci_check_suites set body_omitted = true where check_suite_id = %s returning lower(repo), head_sha`, d7Suite(1, "pr", 5))},
		{"status-from-marker", []int{5}, fmt.Sprintf(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, target_url, description, body_omitted,
				first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			select s.repo, s.repository_id, s.head_sha, 'bench/marker', '', '', true, now() - interval '1 hour', now() - interval '1 hour',
				now() - interval '1 hour', 1, 1, 'd7bench'
			from ci_check_suites s where s.check_suite_id = %s returning lower(repo), head_sha`, d7Suite(1, "pr", 6))},
		{"job-done-run-missing", []int{6}, fmt.Sprintf(`delete from ci_check_runs where check_run_id = %s returning lower(repo), head_sha`, d7FirstRun(d7Suite(1, "pr", 7)))},
		{"attempt-missing", []int{7}, fmt.Sprintf(`delete from ci_workflow_runs where check_suite_id = %s and run_attempt = 1 returning lower(repo), head_sha`, d7Suite(2, "pr", 0))},
		{"suite-with-no-workflow-run", []int{8}, fmt.Sprintf(`delete from ci_workflow_runs where check_suite_id = %s returning lower(repo), head_sha`, d7Suite(1, "pr", 8))},
		{"other-app-run-open-at-pr-head", []int{1, 9}, run(9, "pr", `app_id = 777, app_slug = 'other-ci', `+open)},
		{"attempt-open-at-pr-head", []int{10}, fmt.Sprintf(`update ci_workflow_runs set status = 'in_progress', conclusion = '' where check_suite_id = %s and run_attempt = 1 returning lower(repo), head_sha`, d7Suite(1, "pr", 10))},
		{"attempt-open-at-no-ones-head", []int{10}, fmt.Sprintf(`update ci_workflow_runs set status = 'in_progress', conclusion = '' where check_suite_id = %s and run_attempt = 1 returning lower(repo), head_sha`, d7Suite(1, "none", 0))},
		{"run-open-at-push-head", []int{9}, run(0, "push", `app_id = 777, app_slug = 'other-ci', `+open)},
		{"control-run-open-at-no-ones-head", nil, run(1, "none", `app_id = 777, app_slug = 'other-ci', `+open)},
	}
}

// plant runs one plant in its own savepoint, so a plant the seed cannot hold is reported, never
// fatal.
func (b *d7Bench) plant(ctx context.Context, p d7PlantSpec) d7Plant {
	out := d7Plant{Name: p.name, Needs: p.needs}
	err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		var repo, sha string
		query := p.sql
		var params []any
		if !b.c.fixtureAt.IsZero() && strings.Contains(query, "now()") {
			query = strings.ReplaceAll(query, "now()", "$1::timestamptz")
			params = append(params, b.c.fixtureAt)
		}
		if err := tx.QueryRow(ctx, query, params...).Scan(&repo, &sha); err != nil {
			return err
		}
		out.Head = repo + "@" + sha
		return nil
	})
	if err != nil {
		out.Error = err.Error()
	} else {
		out.OK = true
	}
	d7log("plant %s (needs %v): ok %t head %s %s", p.name, p.needs, out.OK, out.Head, out.Error)
	return out
}

func (b *d7Bench) plantAll(ctx context.Context) {
	for _, p := range d7Plants() {
		b.r.Planted = append(b.r.Planted, b.plant(ctx, p))
	}
}

// install creates the candidate and its fill marks in one transaction: the triggers' locks wait
// for every writer in flight and hold new ones off until the fill's marks are in, so no write
// falls between them.
func (b *d7Bench) install(ctx context.Context) error {
	started := time.Now()
	err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, d7Candidate); err != nil {
			return fmt.Errorf("the candidate's schema: %w", err)
		}
		b.r.InstallMs = ms(time.Since(started))
		fill := time.Now()
		tag, err := tx.Exec(ctx, `insert into ci_repair_dirty (repo_lower, head_sha)
			select distinct repo, head_sha from (
				select lower(repo) as repo, head_sha from ci_check_runs
				union all select lower(repo), head_sha from ci_check_suites
				union all select lower(repo), head_sha from ci_workflow_runs
				union all select lower(repo), head_sha from ci_workflow_jobs
				union all select lower(repo), head_sha from ci_commit_statuses
				union all select lower(repo), head_sha from pull_request_heads
				union all select lower(repo), head_sha from pull_request_former_heads
			) h`)
		if err != nil {
			return fmt.Errorf("the fill's marks: %w", err)
		}
		b.r.FillMarks = tag.RowsAffected()
		b.r.FillMs = ms(time.Since(fill))
		if _, err := tx.Exec(ctx, d7RefreshFunction(b.body)); err != nil {
			return fmt.Errorf("the refresh function: %w", err)
		}
		if _, err := tx.Exec(ctx, `create table ci_repair_bench_passes (started_at timestamptz not null, refreshed_at timestamptz not null,
			due_at timestamptz not null, due integer not null, refresh text not null)`); err != nil {
			return fmt.Errorf("the pass log: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if _, err := b.pool.Exec(ctx, `analyze ci_repair_dirty`); err != nil {
		return err
	}
	d7log("installed in %.0f ms; fill marks %d in %.0f ms", b.r.InstallMs, b.r.FillMarks, b.r.FillMs)
	return nil
}

// pass is one repair pass of the candidate, in one REPEATABLE READ transaction.
func (b *d7Bench) pass(ctx context.Context, phase string) d7Pass {
	b.passNo++
	p := d7Pass{Phase: phase, At: time.Now().UTC(), ByNeed: map[string]int{}}
	started := time.Now()
	err := func() error {
		tx, err := b.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		var seq int64
		if err := tx.QueryRow(ctx, `select count(*), coalesce(pg_sequence_last_value('ci_repair_dirty_id_seq'), 0) from ci_repair_dirty`).
			Scan(&p.BacklogBefore, &seq); err != nil {
			return err
		}
		if b.lastMax > 0 {
			p.MarksSince = seq - b.lastMax
		}
		b.lastMax = seq
		p.Injected = b.injected
		p.Stored = p.BacklogBefore - b.lastAfter - b.injected
		b.injected = 0
		// The pass's refresh is the function real Dispatch's candidate path calls.
		var stats struct {
			IDs, Heads, Rows    int64
			RefreshMs, DeleteMs float64
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `select ci_repair_refresh($1)`, b.c.K).Scan(&raw); err != nil {
			return fmt.Errorf("refresh: %w", err)
		}
		if err := json.Unmarshal(raw, &stats); err != nil {
			return fmt.Errorf("refresh stats %s: %w", raw, err)
		}
		p.IDs, p.Heads, p.CacheRows, p.RefreshMs, p.DeleteMs = stats.IDs, stats.Heads, stats.Rows, stats.RefreshMs, stats.DeleteMs
		due := time.Now()
		rows, err := tx.Query(ctx, b.cacheDue, b.dueArgs(time.Now().UTC())...)
		if err != nil {
			return fmt.Errorf("due: %w", err)
		}
		heads := map[string]bool{}
		first := true
		for rows.Next() {
			if first {
				p.FirstRowMs = ms(time.Since(started))
				first = false
			}
			var r d7DueRow
			if err := r.scan(rows); err != nil {
				rows.Close()
				return err
			}
			p.DueRows++
			p.ByNeed[fmt.Sprint(r.need)]++
			heads[strings.ToLower(r.repo)+"@"+r.sha] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		p.DueMs = ms(time.Since(due))
		if first {
			p.FirstRowMs = ms(time.Since(started))
		}
		for _, w := range b.watches {
			if heads[w.Head] {
				p.WatchedDue = append(p.WatchedDue, w.Name)
				if w.DuePass == 0 {
					w.DuePass = b.passNo
					w.Passes = b.passNo - w.StartPass
					w.DuePhase = phase
				}
			}
		}
		aging := time.Now()
		if _, err := tx.Exec(ctx, `delete from ci_repair_head_needs n
			where n.class in (1, 2) and coalesce(n.gave_up_at, 'infinity'::timestamptz) > now()
				and not ci_repair_member(n.class, n.repo_lower, n.head_sha)`); err != nil {
			return fmt.Errorf("aging: %w", err)
		}
		p.AgingMs = ms(time.Since(aging))
		if err := tx.QueryRow(ctx, `select count(*) from ci_repair_dirty`).Scan(&p.BacklogAfter); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	p.WholeMs = ms(time.Since(started))
	if err != nil {
		p.Error = err.Error()
		b.fail(fmt.Errorf("pass %d (%s): %w", b.passNo, phase, err))
	}
	if p.Error == "" {
		b.lastAfter = p.BacklogAfter
	}
	b.r.Passes = append(b.r.Passes, p)
	d7log("pass %d %s: mark attempts %d, stored %d, backlog %d -> %d, consumed %d, heads %d, refresh %.0f ms, due %.1f ms (%d rows %v), first row %.0f ms, whole %.0f ms, watched %v",
		b.passNo, phase, p.MarksSince, p.Stored, p.BacklogBefore, p.BacklogAfter, p.IDs, p.Heads, p.RefreshMs, p.DueMs, p.DueRows, p.ByNeed, p.FirstRowMs, p.WholeMs, p.WatchedDue)
	return p
}

// drain runs passes back to back until no mark is left, at most 200.
func (b *d7Bench) drain(ctx context.Context, phase string) {
	for i := 0; i < 200 && ctx.Err() == nil; i++ {
		p := b.pass(ctx, phase)
		if p.Error != "" || p.BacklogAfter == 0 {
			return
		}
	}
}

type d7DueRow struct {
	kind, name, repo, sha   string
	id, suite               int64
	attempt, need, requests int32
	origin, due             time.Time
	neverRead, canHold      bool
}

func (r *d7DueRow) scan(rows pgx.Rows) error {
	return rows.Scan(&r.kind, &r.id, &r.name, &r.repo, &r.sha, &r.suite, &r.attempt, &r.need, &r.origin, &r.due, &r.neverRead, &r.canHold, &r.requests)
}

func (r d7DueRow) key() string {
	return fmt.Sprintf("%s|%d|%s|%s|%s|%d|%d|%d|%s|%s|%t|%t|%d", r.kind, r.id, r.name, strings.ToLower(r.repo), r.sha, r.suite,
		r.attempt, r.need, r.origin.UTC().Format(time.RFC3339Nano), r.due.UTC().Format(time.RFC3339Nano), r.neverRead, r.canHold, r.requests)
}

func (b *d7Bench) dueSet(ctx context.Context, tx pgx.Tx, query string, at time.Time) (map[string]int, map[string]int, float64, error) {
	started := time.Now()
	rows, err := tx.Query(ctx, query, b.dueArgs(at)...)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	set, byNeed := map[string]int{}, map[string]int{}
	for rows.Next() {
		var r d7DueRow
		if err := r.scan(rows); err != nil {
			return nil, nil, 0, err
		}
		set[r.key()]++
		byNeed[fmt.Sprint(r.need)]++
	}
	return set, byNeed, ms(time.Since(started)), rows.Err()
}

// equivalence compares, at one snapshot, the view's rows with the cache's rows at member heads,
// and, where due is set, the step's due set over the view with the cache's.
func (b *d7Bench) equivalence(ctx context.Context, name string, due bool) d7Equiv {
	e := d7Equiv{Name: name, At: time.Now().UTC(), DueCompared: due}
	err := func() error {
		tx, err := b.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		if _, err := tx.Exec(ctx, `create temp table if not exists ci_repair_pass_heads (repo text, head_sha text) on commit drop`); err != nil {
			return err
		}
		cols := `kind, object_id, object_name, repo, head_sha, suite_id, attempt, need, origin, head_last_delivery_at, read_at,
			read_status, can_hold, gave_up_at, requests`
		started := time.Now()
		var vb, cb, vs, cs string
		if err := tx.QueryRow(ctx, `with v as (select `+cols+` from ci_repair_needs),
			c as (select `+cols+` from ci_repair_head_needs n where ci_repair_member(n.class, n.repo_lower, n.head_sha)),
			vo as (select * from v except all select * from c),
			co as (select * from c except all select * from v)
			select (select count(*) from v), (select count(*) from c), (select count(*) from vo), (select count(*) from co),
				(select coalesce(json_object_agg(need, k), '{}') from (select need, count(*) k from v group by need) x)::text,
				(select coalesce(json_object_agg(need, k), '{}') from (select need, count(*) k from c group by need) x)::text,
				(select coalesce(json_agg(row_to_json(x)), '[]') from (select * from vo limit 5) x)::text,
				(select coalesce(json_agg(row_to_json(x)), '[]') from (select * from co limit 5) x)::text`).
			Scan(&e.ViewRows, &e.CacheRows, &e.ViewOnly, &e.CacheOnly, &vb, &cb, &vs, &cs); err != nil {
			return fmt.Errorf("compare: %w", err)
		}
		e.CompareMs = ms(time.Since(started))
		e.ViewByNeed, e.CacheByNeed, e.ViewSample, e.CacheSample = json.RawMessage(vb), json.RawMessage(cb), json.RawMessage(vs), json.RawMessage(cs)
		if due {
			at := time.Now().UTC()
			v, vn, vms, err := b.dueSet(ctx, tx, b.viewDue, at)
			if err != nil {
				return fmt.Errorf("view due: %w", err)
			}
			c, cn, cms, err := b.dueSet(ctx, tx, b.cacheDue, at)
			if err != nil {
				return fmt.Errorf("cache due: %w", err)
			}
			e.ViewDueByNeed, e.CacheDueByNeed, e.ViewDueMs, e.CacheDueMs = vn, cn, vms, cms
			for k, n := range v {
				e.ViewDue += n
				if d := n - c[k]; d > 0 {
					e.DueViewOnly += d
				}
			}
			for k, n := range c {
				e.CacheDue += n
				if d := n - v[k]; d > 0 {
					e.DueCacheOnly += d
				}
			}
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		e.Error = err.Error()
		b.fail(fmt.Errorf("equivalence %s: %w", name, err))
	}
	d7log("equivalence %s: view %d rows %s, cache %d rows %s, view only %d, cache only %d (%.0f ms); due compared %t: view %d %v (%.0f ms), cache %d %v (%.1f ms), view only %d, cache only %d",
		name, e.ViewRows, e.ViewByNeed, e.CacheRows, e.CacheByNeed, e.ViewOnly, e.CacheOnly, e.CompareMs, due, e.ViewDue, e.ViewDueByNeed,
		e.ViewDueMs, e.CacheDue, e.CacheDueByNeed, e.CacheDueMs, e.DueViewOnly, e.DueCacheOnly)
	return e
}

// control shows the comparison can fail for the reason a missing mark would make the cache wrong:
// with the workflow jobs' marks off, the planted need-6 job is set in progress, which takes its
// need 6 from the view; the cache keeps it. With the marks on again the same write marks the head,
// a pass refreshes it, and the two agree.
func (b *d7Bench) control(ctx context.Context) {
	var job int64
	var head string
	for _, p := range b.r.Planted {
		if p.Name == "job-done-run-missing" && p.OK {
			head = p.Head
		}
	}
	if head == "" {
		b.fail(errors.New("control: the need-6 plant did not take, so the control has no head"))
		return
	}
	repo, sha, _ := strings.Cut(head, "@")
	if err := b.pool.QueryRow(ctx, `select j.job_id from ci_workflow_jobs j left join ci_check_runs r on r.check_run_id = j.job_id
		where lower(j.repo) = $1 and j.head_sha = $2 and j.status = 'completed' and r.check_run_id is null limit 1`, repo, sha).Scan(&job); err != nil {
		b.fail(fmt.Errorf("control: the need-6 job: %w", err))
		return
	}
	set := func(status string) error {
		_, err := b.pool.Exec(ctx, `update ci_workflow_jobs set status = $2 where job_id = $1`, job, status)
		return err
	}
	toggle := func(on bool) error {
		verb := "disable"
		if on {
			verb = "enable"
		}
		_, err := b.pool.Exec(ctx, fmt.Sprintf(`alter table ci_workflow_jobs %[1]s trigger ci_repair_mark_ins, %[1]s trigger ci_repair_mark_upd, %[1]s trigger ci_repair_mark_del`, verb))
		return err
	}
	if err := toggle(false); err != nil {
		b.fail(fmt.Errorf("control: %w", err))
		return
	}
	if err := set("in_progress"); err != nil {
		b.fail(fmt.Errorf("control: %w", err))
	}
	b.pass(ctx, "control-marks-off")
	b.r.Equivalence = append(b.r.Equivalence, b.equivalence(ctx, "control-marks-off", false))
	if err := toggle(true); err != nil {
		b.fail(fmt.Errorf("control: %w", err))
		return
	}
	if err := set("in_progress"); err != nil {
		b.fail(fmt.Errorf("control: %w", err))
	}
	b.pass(ctx, "control-marks-on")
	b.r.Equivalence = append(b.r.Equivalence, b.equivalence(ctx, "control-marks-on", false))
	if err := set("completed"); err != nil {
		b.fail(fmt.Errorf("control: %w", err))
	}
	b.pass(ctx, "control-restored")
}

// d7Rows are the writers' rows: by table, the ids at each active head, and the busy head.
type d7Rows struct {
	heads []string
	busy  int
	// shards are the heads of each writer but the busy head's: writer 0 writes the busy head alone,
	// as one intake worker holds one repository's messages, so no two writers update one row.
	shards [][]int
	runs   [][]int64
	jobs   [][]int64
	suite  [][]int64
	wruns  [][][2]int64
	repo   []string
	sha    []string
}

// loadRows picks the writers' heads from the newest suites at open pull-request heads, away from
// the plants, and the busy head as the one of them with the most runs.
func (b *d7Bench) loadRows(ctx context.Context) error {
	planted := map[string]bool{}
	for _, p := range b.r.Planted {
		planted[p.Head] = true
	}
	for _, suite := range append([]string{d7Suite(1, "pr", 20), d7Suite(1, "push", 1), d7Suite(1, "push", 2)}, b.reserve...) {
		var repo, sha string
		if err := b.pool.QueryRow(ctx, `select lower(repo), head_sha from ci_check_suites where check_suite_id = `+suite).Scan(&repo, &sha); err == nil {
			planted[repo+"@"+sha] = true
		}
	}
	// The oldest open pull requests' heads that hold runs: the plants take the newest.
	rows, err := b.pool.Query(ctx, `select lower(p.repo), p.head_sha from pull_request_heads p
		where p.state = 'open'
			and exists (select 1 from ci_check_runs r where lower(r.repo) = lower(p.repo) and r.head_sha = p.head_sha and not r.stub)
		order by p.event_at, p.repo, p.number limit $1`, b.c.ActiveHeads*2)
	if err != nil {
		return err
	}
	var w d7Rows
	index := map[string]int{}
	for rows.Next() {
		var repo, sha string
		if err := rows.Scan(&repo, &sha); err != nil {
			rows.Close()
			return err
		}
		h := repo + "@" + sha
		if _, seen := index[h]; seen {
			continue
		}
		if planted[h] || len(w.heads) >= b.c.ActiveHeads {
			continue
		}
		index[h] = len(w.heads)
		w.heads = append(w.heads, h)
		w.repo = append(w.repo, repo)
		w.sha = append(w.sha, sha)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(w.heads) == 0 {
		return errors.New("no active head for the writers")
	}
	n := len(w.heads)
	w.runs, w.jobs, w.suite, w.wruns = make([][]int64, n), make([][]int64, n), make([][]int64, n), make([][][2]int64, n)
	load := func(sql string, add func(i int, a, b int64)) error {
		rows, err := b.pool.Query(ctx, sql, w.repo, w.sha)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var repo, sha string
			var a, c int64
			if err := rows.Scan(&repo, &sha, &a, &c); err != nil {
				return err
			}
			if i, ok := index[repo+"@"+sha]; ok {
				add(i, a, c)
			}
		}
		return rows.Err()
	}
	heads := `with h as (select * from unnest($1::text[], $2::text[]) as h (repo, sha))`
	if err := load(heads+` select lower(r.repo), r.head_sha, r.check_run_id, 0 from h join ci_check_runs r on lower(r.repo) = h.repo and r.head_sha = h.sha where not r.stub`,
		func(i int, a, _ int64) { w.runs[i] = append(w.runs[i], a) }); err != nil {
		return err
	}
	if err := load(heads+` select lower(j.repo), j.head_sha, j.job_id, 0 from h join ci_workflow_jobs j on lower(j.repo) = h.repo and j.head_sha = h.sha`,
		func(i int, a, _ int64) { w.jobs[i] = append(w.jobs[i], a) }); err != nil {
		return err
	}
	if err := load(heads+` select lower(s.repo), s.head_sha, s.check_suite_id, 0 from h join ci_check_suites s on lower(s.repo) = h.repo and s.head_sha = h.sha where not s.stub`,
		func(i int, a, _ int64) { w.suite[i] = append(w.suite[i], a) }); err != nil {
		return err
	}
	if err := load(heads+` select lower(x.repo), x.head_sha, x.run_id, x.run_attempt from h join ci_workflow_runs x on lower(x.repo) = h.repo and x.head_sha = h.sha where not x.stub`,
		func(i int, a, c int64) { w.wruns[i] = append(w.wruns[i], [2]int64{a, c}) }); err != nil {
		return err
	}
	for i := range w.heads {
		if len(w.runs[i]) > len(w.runs[w.busy]) {
			w.busy = i
		}
	}
	others := max(1, b.c.Writers-1)
	w.shards = make([][]int, others)
	for i := range w.heads {
		if i != w.busy {
			w.shards[i%others] = append(w.shards[i%others], i)
		}
	}
	b.pool2 = w
	d7log("writers: %d heads, busy head %s with %d runs", n, w.heads[w.busy], len(w.runs[w.busy]))
	return nil
}

// d7Load is the writers at a rate: CI messages a second, each one statement of the busiest hour's
// mix (Step 3b's verified deliveries: workflow_job 48 %, check_run 44 %, workflow_run 5 %,
// check_suite 2 %, status 1 %), Batch statements a transaction as the intake commits them.
type d7Load struct {
	rate     atomic.Value // float64
	stop     chan struct{}
	wg       sync.WaitGroup
	txs      atomic.Int64
	stmts    atomic.Int64
	errs     atomic.Int64
	firstErr atomic.Value
	mu       sync.Mutex
	lat      []float64
	heads    [][]bool // each writer records only its successfully committed batch targets
}

func (b *d7Bench) startLoad(ctx context.Context, rate float64) *d7Load {
	l := &d7Load{stop: make(chan struct{}), heads: make([][]bool, b.c.Writers)}
	l.rate.Store(rate)
	for w := 0; w < b.c.Writers; w++ {
		l.wg.Add(1)
		go func(writer int, seed uint64) {
			defer l.wg.Done()
			heads := make([]int, b.c.Batch)
			l.heads[writer] = make([]bool, len(b.pool2.heads))
			rng := rand.New(rand.NewPCG(seed, seed*7919+1))
			next := time.Now()
			for {
				select {
				case <-l.stop:
					return
				case <-ctx.Done():
					return
				default:
				}
				perWriter := b.writerRate(writer, l.rate.Load().(float64))
				if perWriter <= 0 {
					return
				}
				next = next.Add(time.Duration(float64(b.c.Batch) / perWriter * float64(time.Second)))
				started := time.Now()
				n, err := b.writeBatch(ctx, rng, writer, heads)
				if err != nil {
					l.errs.Add(1)
					l.firstErr.CompareAndSwap(nil, err.Error())
				} else {
					for _, head := range heads {
						l.heads[writer][head] = true
					}
					l.txs.Add(1)
					l.stmts.Add(int64(n))
					l.mu.Lock()
					l.lat = append(l.lat, ms(time.Since(started)))
					l.mu.Unlock()
				}
				if d := time.Until(next); d > 0 {
					select {
					case <-time.After(d):
					case <-l.stop:
						return
					case <-ctx.Done():
						return
					}
				} else {
					next = time.Now()
				}
			}
		}(w, uint64(w+1))
	}
	return l
}

// writerRate is writer's share of rate: the busy head's share for writer 0, the rest split over the
// others. With one writer it writes every head.
func (b *d7Bench) writerRate(writer int, rate float64) float64 {
	if b.c.Writers == 1 {
		return rate
	}
	if writer == 0 {
		return rate * b.c.BusyShare
	}
	return rate * (1 - b.c.BusyShare) / float64(b.c.Writers-1)
}

func (l *d7Load) setRate(rate float64) { l.rate.Store(rate) }

func (l *d7Load) halt() {
	close(l.stop)
	l.wg.Wait()
}

// window stops the load and reads its transactions.
func (l *d7Load) window(name string, marks bool, seconds float64) d7Window {
	l.halt()
	w := d7Window{Name: name, Marks: marks, Seconds: seconds, Transactions: l.txs.Load(), Statements: l.stmts.Load(), Errors: l.errs.Load()}
	if len(l.heads) > 0 {
		union := l.heads[0]
		for _, seen := range l.heads[1:] {
			for i := range seen {
				union[i] = union[i] || seen[i]
			}
		}
		for _, seen := range union {
			if seen {
				w.HeadsWritten++
			}
		}
	}
	if e, ok := l.firstErr.Load().(string); ok {
		w.FirstError = e
	}
	w.PerSecond = float64(w.Statements) / seconds
	lat := slices.Clone(l.lat)
	sort.Float64s(lat)
	if len(lat) > 0 {
		var sum float64
		for _, v := range lat {
			sum += v
		}
		w.MeanMs = sum / float64(len(lat))
		w.P50Ms = lat[len(lat)/2]
		w.P99Ms = lat[int(math.Min(float64(len(lat)-1), math.Ceil(float64(len(lat))*0.99)-1))]
	}
	return w
}

func (b *d7Bench) writeBatch(ctx context.Context, rng *rand.Rand, writer int, heads []int) (int, error) {
	w := &b.pool2
	batch := &pgx.Batch{}
	for i := range heads {
		var h int
		switch {
		case b.c.Writers == 1:
			h = rng.IntN(len(w.heads))
			if rng.Float64() < b.c.BusyShare {
				h = w.busy
			}
		case writer == 0:
			h = w.busy
		default:
			shard := w.shards[writer-1]
			if len(shard) == 0 {
				h = w.busy
			} else {
				h = shard[rng.IntN(len(shard))]
			}
		}
		heads[i] = h
		pick := rng.Float64()
		switch {
		case pick < 0.48 && len(w.jobs[h]) > 0:
			batch.Queue(`update ci_workflow_jobs set last_delivery_at = now(), last_message_at = now(), stream_seq = stream_seq + 1 where job_id = $1`,
				w.jobs[h][rng.IntN(len(w.jobs[h]))])
		case pick < 0.92 && len(w.runs[h]) > 0:
			id := w.runs[h][rng.IntN(len(w.runs[h]))]
			if rng.Float64() < 0.01 {
				// One check-run message in a hundred moves its run between completed and in progress, so
				// needs come and go at the writers' heads.
				batch.Queue(`update ci_check_runs set status = case when status = 'completed' then 'in_progress' else 'completed' end,
					completed_at = case when status = 'completed' then null else now() end,
					last_delivery_at = now(), last_message_at = now(), stream_seq = stream_seq + 1 where check_run_id = $1`, id)
			} else {
				batch.Queue(`update ci_check_runs set last_delivery_at = now(), last_message_at = now(), stream_seq = stream_seq + 1 where check_run_id = $1`, id)
			}
		case pick < 0.97 && len(w.wruns[h]) > 0:
			r := w.wruns[h][rng.IntN(len(w.wruns[h]))]
			batch.Queue(`update ci_workflow_runs set last_delivery_at = now(), last_message_at = now(), stream_seq = stream_seq + 1 where run_id = $1 and run_attempt = $2`, r[0], r[1])
		case pick < 0.99 && len(w.suite[h]) > 0:
			batch.Queue(`update ci_check_suites set last_delivery_at = now(), last_message_at = now(), stream_seq = stream_seq + 1 where check_suite_id = $1`,
				w.suite[h][rng.IntN(len(w.suite[h]))])
		default:
			batch.Queue(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at, target_url, description,
					body_omitted, first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
				values ($1, 1000, $2, $3, $4, 'success', now(), '', '', false, now(), now(), now(), 1, 1, 'd7bench')
				on conflict (lower(repo), head_sha, context) do update set status_id = excluded.status_id, state = excluded.state,
					created_at = excluded.created_at, last_delivery_at = excluded.last_delivery_at, last_message_at = excluded.last_message_at,
					stream_seq = ci_commit_statuses.stream_seq + 1`,
				w.repo[h], w.sha[h], fmt.Sprintf("bench/%d", rng.IntN(5)), rng.Int64N(1<<40))
		}
	}
	err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, batch).Close()
	})
	return batch.Len(), err
}

func (b *d7Bench) maxMark(ctx context.Context) int64 {
	var id int64
	if err := b.pool.QueryRow(ctx, `select coalesce(pg_sequence_last_value('ci_repair_dirty_id_seq'), 0)`).Scan(&id); err != nil {
		b.fail(err)
	}
	return id
}

// markTriggers turns the candidate's marks on or off on every table.
func (b *d7Bench) markTriggers(ctx context.Context, on bool) error {
	verb := "disable"
	if on {
		verb = "enable"
	}
	for _, t := range []string{"ci_check_runs", "ci_check_suites", "ci_workflow_runs", "ci_workflow_jobs", "ci_commit_statuses",
		"pull_request_heads", "pull_request_former_heads"} {
		if _, err := b.pool.Exec(ctx, fmt.Sprintf(`alter table %[2]s %[1]s trigger ci_repair_mark_ins, %[1]s trigger ci_repair_mark_upd, %[1]s trigger ci_repair_mark_del`, verb, t)); err != nil {
			return err
		}
	}
	return nil
}

// abWindows times the writers at 10x with the marks off, then on: the marks' cost a statement is
// the difference of the mean transaction times over the statements a transaction. The writers'
// heads are marked after the window without marks, so the cache refreshes what it wrote.
func (b *d7Bench) abWindows(ctx context.Context) {
	rate := b.c.Rate1x * 10
	warm := b.startLoad(ctx, rate)
	time.Sleep(b.c.AB / 2)
	warm.halt()
	window := func(name string, on bool) {
		if err := b.markTriggers(ctx, on); err != nil {
			b.fail(fmt.Errorf("a/b: %w", err))
			return
		}
		before := b.maxMark(ctx)
		l := b.startLoad(ctx, rate)
		time.Sleep(b.c.AB)
		w := l.window(name, on, b.c.AB.Seconds())
		w.MarksAdded = b.maxMark(ctx) - before
		b.r.Windows = append(b.r.Windows, w)
		d7log("window %s: %d tx, %.0f statements/s, tx mean %.2f ms p50 %.2f p99 %.2f, mark attempts %d, errors %d %s",
			w.Name, w.Transactions, w.PerSecond, w.MeanMs, w.P50Ms, w.P99Ms, w.MarksAdded, w.Errors, w.FirstError)
	}
	window("10x-marks-off-1", false)
	window("10x-marks-on-1", true)
	window("10x-marks-off-2", false)
	window("10x-marks-on-2", true)
	if err := b.markTriggers(ctx, true); err != nil {
		b.fail(fmt.Errorf("a/b: %w", err))
	}
	// The windows without marks wrote the writers' heads unmarked: mark them now.
	if _, err := b.pool.Exec(ctx, `insert into ci_repair_dirty (repo_lower, head_sha) select * from unnest($1::text[], $2::text[])`,
		b.pool2.repo, b.pool2.sha); err != nil {
		b.fail(fmt.Errorf("a/b: marking the written heads: %w", err))
	}
}

// triggerStats reads the marks' own cost from pg_stat_user_functions where the server tracks
// PL/pgSQL functions (track_functions, set on each connection where the server allows it).
func (b *d7Bench) triggerStats(ctx context.Context) {
	rows, err := b.pool.Query(ctx, `select funcname, calls, total_time, self_time from pg_stat_user_functions
		where funcname like 'ci_repair_mark%' order by funcname`)
	if err != nil {
		b.fail(fmt.Errorf("trigger stats: %w", err))
		return
	}
	defer rows.Close()
	for rows.Next() {
		var f d7Func
		if err := rows.Scan(&f.Name, &f.Calls, &f.TotalMs, &f.SelfMs); err != nil {
			b.fail(err)
			return
		}
		if f.Calls > 0 {
			f.MeanMs = f.TotalMs / float64(f.Calls)
		}
		b.r.Functions = append(b.r.Functions, f)
		d7log("trigger function %s: %d calls, %.3f ms each", f.Name, f.Calls, f.MeanMs)
	}
}

type d7Func struct {
	Name    string  `json:"name"`
	Calls   int64   `json:"calls"`
	TotalMs float64 `json:"total_ms"`
	SelfMs  float64 `json:"self_ms"`
	MeanMs  float64 `json:"mean_ms"`
}

// plantWatch plants a need at a fresh head after every mark queued so far and watches the pass
// whose due set first holds it.
func (b *d7Bench) plantWatch(ctx context.Context, name string, spec d7PlantSpec) {
	p := b.plant(ctx, spec)
	b.r.Planted = append(b.r.Planted, p)
	w := &d7Watch{Name: name, Head: p.Head, StartPass: b.passNo}
	b.watches = append(b.watches, w)
	b.r.Watches = append(b.r.Watches, w)
	if !p.OK {
		w.Error = p.Error
		return
	}
	repo, sha, _ := strings.Cut(p.Head, "@")
	if err := b.pool.QueryRow(ctx, `select coalesce(max(id), 0) from ci_repair_dirty where repo_lower = $1 and head_sha = $2`, repo, sha).Scan(&w.MarkID); err != nil {
		w.Error = err.Error()
		return
	}
	if err := b.pool.QueryRow(ctx, `select count(*) from ci_repair_dirty where id <= $1`, w.MarkID).Scan(&w.Ahead); err != nil {
		w.Error = err.Error()
		return
	}
	w.Expected = int64(math.Ceil(float64(w.Ahead) / float64(b.c.K)))
	d7log("watch %s: head %s, mark %d, %d marks at or before it, expected within %d passes", name, w.Head, w.MarkID, w.Ahead, w.Expected)
}

// prefixAndQuietDebt queues Prefix marks of the busy head, one a transaction as a hot head's
// would be, then plants a need at a quiet head behind them.
func (b *d7Bench) prefixAndQuietDebt(ctx context.Context) {
	b.queuePrefix(ctx, 1)
	b.plantWatch(ctx, "quiet-debt-behind-prefix", d7PlantSpec{"quiet-debt-behind-prefix", []int{9},
		fmt.Sprintf(`update ci_check_runs set app_id = 777, app_slug = 'other-ci', status = 'in_progress', conclusion = '', completed_at = null
			where check_run_id = %s returning lower(repo), head_sha`, d7FirstRun(d7Suite(1, "push", 1)))})
}

// queuePrefix queues Prefix marks of the busy head under transaction ids of their own (block apart
// from any other prefix's).
func (b *d7Bench) queuePrefix(ctx context.Context, block int64) {
	repo, sha, _ := strings.Cut(b.pool2.heads[b.pool2.busy], "@")
	if _, err := b.pool.Exec(ctx, `insert into ci_repair_dirty (xact, repo_lower, head_sha)
		select ((4611686018427387904::numeric + $4::numeric * 100000000 + g)::text)::xid8, $2, $3 from generate_series(1, $1) g`,
		b.c.Prefix, repo, sha, block); err != nil {
		b.fail(fmt.Errorf("the busy head's prefix: %w", err))
		return
	}
	b.injected += int64(b.c.Prefix)
}

// phases runs the writers at 1x, 10x and 1x with a pass every interval, as production's step
// would run, and plants a need at the start of the 1x phase that two passes must find due.
func (b *d7Bench) phases(ctx context.Context) {
	type phase struct {
		name string
		rate float64
		d    time.Duration
	}
	l := b.startLoad(ctx, b.c.Rate1x)
	for i, ph := range []phase{{"pre-1x", b.c.Rate1x, b.c.Pre}, {"surge-10x", b.c.Rate1x * 10, b.c.Surge}, {"post-1x", b.c.Rate1x, b.c.Post}} {
		l.setRate(ph.rate)
		if i == 1 {
			// The surge starts with a one-head prefix larger than K queued, and a quiet debt behind it.
			b.queuePrefix(ctx, 2)
			b.plantWatch(ctx, "quiet-debt-behind-prefix-at-10x", d7PlantSpec{"quiet-debt-behind-prefix-at-10x", []int{9},
				fmt.Sprintf(`update ci_check_runs set app_id = 777, app_slug = 'other-ci', status = 'in_progress', conclusion = '', completed_at = null
					where check_run_id = %s returning lower(repo), head_sha`, d7FirstRun(d7Suite(1, "push", 2)))})
		}
		if i == 0 {
			b.plantWatch(ctx, "new-need-at-1x", d7PlantSpec{"new-need-at-1x", []int{1, 6, 9},
				fmt.Sprintf(`update ci_check_runs set status = 'in_progress', conclusion = '', completed_at = null
					where check_run_id = %s returning lower(repo), head_sha`, d7FirstRun(d7Suite(1, "pr", 20)))})
		}
		end := time.Now().Add(ph.d)
		for time.Now().Before(end) && ctx.Err() == nil {
			next := time.Now().Add(b.c.Interval)
			if next.After(end) {
				next = end
			}
			time.Sleep(time.Until(next))
			b.pass(ctx, ph.name)
		}
	}
	w := l.window("phases", true, (b.c.Pre + b.c.Surge + b.c.Post).Seconds())
	b.r.Windows = append(b.r.Windows, w)
	d7log("phases: %d tx, %d statements, errors %d %s", w.Transactions, w.Statements, w.Errors, w.FirstError)
}

// explainCache EXPLAINs the cache's due query three times over the final state.
func (b *d7Bench) explainCache(ctx context.Context) {
	for i := 1; i <= 3; i++ {
		err := func() error {
			tx, err := b.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				return err
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if _, err := tx.Exec(ctx, `create temp table if not exists ci_repair_pass_heads (repo text, head_sha text) on commit drop`); err != nil {
				return err
			}
			var plan []byte
			if err := tx.QueryRow(ctx, `explain (analyze, buffers, format json) `+b.cacheDue, b.dueArgs(time.Now().UTC())...).Scan(&plan); err != nil {
				return err
			}
			var parsed []struct {
				Time float64 `json:"Execution Time"`
			}
			if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) == 0 {
				return fmt.Errorf("the plan: %w", err)
			}
			b.r.CacheExplain = append(b.r.CacheExplain, parsed[0].Time)
			return os.WriteFile(filepath.Join(b.c.Out, fmt.Sprintf("explain-cache-due-%d.json", i)), plan, 0o644)
		}()
		if err != nil {
			b.fail(fmt.Errorf("explain cache due: %w", err))
			return
		}
	}
	d7log("cache due EXPLAIN: %v ms", b.r.CacheExplain)
}

func (b *d7Bench) verdict(reading, verdict, format string, a ...any) {
	b.r.Verdicts = append(b.r.Verdicts, d7Verdict{reading, verdict, fmt.Sprintf(format, a...)})
}

func passFail(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAIL"
}

// verdicts reads the report against the authorization's criteria. A reading with nothing to read
// is UNKNOWN, never a pass.
func (b *d7Bench) verdicts() {
	r := b.r
	eq := map[string]d7Equiv{}
	for _, e := range r.Equivalence {
		eq[e.Name] = e
	}
	planted := map[int]bool{}
	for _, p := range r.Planted {
		if p.OK {
			for _, n := range p.Needs {
				planted[n] = true
			}
		}
	}
	for _, name := range []string{"after-fill", "after-load"} {
		e, ok := eq[name]
		if !ok || e.Error != "" {
			b.verdict("equivalence "+name, "UNKNOWN", "not read: %s", e.Error)
			continue
		}
		var byNeed map[string]int
		_ = json.Unmarshal(e.ViewByNeed, &byNeed)
		var missing []int
		for n := 1; n <= 10; n++ {
			if byNeed[fmt.Sprint(n)] == 0 {
				missing = append(missing, n)
			}
		}
		same := e.ViewOnly == 0 && e.CacheOnly == 0 && e.DueViewOnly == 0 && e.DueCacheOnly == 0
		switch {
		case !same:
			b.verdict("equivalence "+name, "FAIL", "view only %d, cache only %d; due view only %d, due cache only %d", e.ViewOnly, e.CacheOnly, e.DueViewOnly, e.DueCacheOnly)
		case len(missing) > 0:
			b.verdict("equivalence "+name, "UNKNOWN", "rows agree (%d) but the view holds no row of need %v, so those needs were not compared", e.ViewRows, missing)
		case e.ViewDue == 0:
			b.verdict("equivalence "+name, "UNKNOWN", "rows agree (%d) but nothing was due, so the due sets were not compared", e.ViewRows)
		default:
			b.verdict("equivalence "+name, "PASS", "%d rows and %d due rows agree, every need 1-10 present (view by need %s, due by need %v)", e.ViewRows, e.ViewDue, e.ViewByNeed, e.ViewDueByNeed)
		}
	}
	off, okOff := eq["control-marks-off"]
	on, okOn := eq["control-marks-on"]
	switch {
	case !okOff || !okOn || off.Error != "" || on.Error != "":
		b.verdict("control: a missing mark is caught", "UNKNOWN", "the control did not run")
	default:
		b.verdict("control: a missing mark is caught", passFail(off.ViewOnly+off.CacheOnly > 0 && on.ViewOnly == 0 && on.CacheOnly == 0),
			"marks off: view only %d, cache only %d; marks on: view only %d, cache only %d", off.ViewOnly, off.CacheOnly, on.ViewOnly, on.CacheOnly)
	}
	var steady []d7Pass
	var maxDue, maxFirst, maxRefresh float64
	var surgeMarks []int64
	for _, p := range r.Passes {
		switch p.Phase {
		case "pre-1x", "surge-10x", "post-1x":
			steady = append(steady, p)
			maxDue = math.Max(maxDue, p.DueMs)
			maxFirst = math.Max(maxFirst, p.FirstRowMs)
			maxRefresh = math.Max(maxRefresh, p.RefreshMs)
			if p.Phase == "surge-10x" {
				surgeMarks = append(surgeMarks, p.Stored)
			}
		}
	}
	if len(steady) == 0 {
		b.verdict("due query under 100 ms", "UNKNOWN", "no pass ran under load")
	} else {
		b.verdict("due query under 100 ms", passFail(maxDue < 100), "the cache's due query took at most %.1f ms over %d passes under load; EXPLAIN %v ms", maxDue, len(steady), r.CacheExplain)
		b.verdict("pass start to first due row", "INFO", "at most %.0f ms (refresh at most %.0f ms) over %d passes, against the view's ~150 s", maxFirst, maxRefresh, len(steady))
	}
	if len(surgeMarks) == 0 {
		b.verdict("marks a 10x interval against K", "UNKNOWN", "no pass of the surge")
	} else {
		top := slices.Max(surgeMarks)
		b.verdict("marks a 10x interval against K", passFail(top < int64(b.c.K)), "at most %d marks stored an interval (%s) against K %d", top, b.c.Interval, b.c.K)
	}
	var surgeEnd, drained int = -1, -1
	for i, p := range r.Passes {
		if p.Phase == "surge-10x" {
			surgeEnd = i
		}
	}
	if surgeEnd >= 0 {
		for i := surgeEnd + 1; i < len(r.Passes); i++ {
			if r.Passes[i].Phase == "post-1x" && r.Passes[i].BacklogAfter == 0 {
				drained = i - surgeEnd
				break
			}
		}
		passes := int(time.Hour / b.c.Interval)
		if drained < 0 {
			b.verdict("post-10x drain within one hour", "FAIL", "the backlog did not reach 0 in the post phase")
		} else {
			b.verdict("post-10x drain within one hour", passFail(drained <= passes), "backlog 0 after %d post passes (%s each)", drained, b.c.Interval)
		}
	} else {
		b.verdict("post-10x drain within one hour", "UNKNOWN", "no surge pass")
	}
	for _, w := range r.Watches {
		switch {
		case w.Error != "":
			b.verdict("watch "+w.Name, "UNKNOWN", "%s", w.Error)
		case w.DuePass == 0:
			b.verdict("watch "+w.Name, "FAIL", "its need was never due (expected within %d passes)", w.Expected)
		case w.Name == "new-need-at-1x":
			b.verdict("at 1x a new need is due within two passes", passFail(w.Passes <= 2), "due at the %d. pass after it was written (%s); %d marks at or before its mark, K %d",
				w.Passes, w.DuePhase, w.Ahead, b.c.K)
		default:
			b.verdict("FIFO bound: "+w.Name, passFail(int64(w.Passes) <= max(w.Expected, 1)), "due at the %d. pass after it was written (%s); %d marks at or before its mark, K %d, bound %d passes",
				w.Passes, w.DuePhase, w.Ahead, b.c.K, w.Expected)
		}
	}
	var offMs, onMs []float64
	var offP99, onP99 []float64
	for _, w := range r.Windows {
		if w.Transactions == 0 || w.Name == "phases" {
			continue
		}
		if w.Marks {
			onMs, onP99 = append(onMs, w.MeanMs), append(onP99, w.P99Ms)
		} else {
			offMs, offP99 = append(offMs, w.MeanMs), append(offP99, w.P99Ms)
		}
	}
	mean := func(v []float64) float64 {
		var s float64
		for _, x := range v {
			s += x
		}
		return s / float64(len(v))
	}
	var calls int64
	var total float64
	for _, f := range r.Functions {
		calls += f.Calls
		total += f.TotalMs
	}
	if len(offMs) > 0 && len(onMs) > 0 {
		detail := fmt.Sprintf("A/B: %.3f ms a statement (tx mean %v ms off, %v ms on; p99 %v / %v)",
			(mean(onMs)-mean(offMs))/float64(b.c.Batch), offMs, onMs, offP99, onP99)
		if calls > 0 {
			detail += fmt.Sprintf("; the trigger functions: %d calls, %.4f ms each", calls, total/float64(calls))
		}
		b.verdict("trigger cost a write", "INFO", "%s", detail)
	} else {
		b.verdict("trigger cost a write", "UNKNOWN", "the A/B windows did not both run")
	}
	for _, p := range r.Planted {
		if !p.OK {
			b.verdict("plant "+p.Name, "UNKNOWN", "%s", p.Error)
		}
	}
	if len(r.Errors) > 0 {
		b.verdict("bench errors", "UNKNOWN", "%d errors, first: %s", len(r.Errors), r.Errors[0])
	}
}

// d7RefreshFunction is ci_repair_refresh(k): in the caller's transaction, the K oldest visible
// marks (ci_repair_pass_ids), their heads (ci_repair_pass_heads, which the due query reads), each
// head's cache rows replaced by body's rows, and exactly those marks deleted. It returns its counts
// and times as JSON.
func d7RefreshFunction(body string) string {
	return `create function ci_repair_refresh(k integer) returns json language plpgsql as $d7f$
declare
    marks bigint;
    heads bigint;
    written bigint;
    t0 timestamptz := clock_timestamp();
    t1 timestamptz;
begin
    create temp table ci_repair_pass_ids on commit drop as
        select id, repo_lower, head_sha from ci_repair_dirty order by id limit k;
    create temp table ci_repair_pass_heads on commit drop as
        select distinct repo_lower as repo, head_sha from ci_repair_pass_ids;
    analyze ci_repair_pass_heads;
    select count(*) into marks from ci_repair_pass_ids;
    select count(*) into heads from ci_repair_pass_heads;
    delete from ci_repair_head_needs c using ci_repair_pass_heads p where c.repo_lower = p.repo and c.head_sha = p.head_sha;
    execute $d7b$insert into ci_repair_head_needs
        select lower(v.repo), case when v.need = 10 then 3 when v.need = 9 then 2 else 1 end, v.*
        from (` + body + `) v$d7b$;
    get diagnostics written = row_count;
    t1 := clock_timestamp();
    delete from ci_repair_dirty d using ci_repair_pass_ids p where d.id = p.id;
    return json_build_object('IDs', marks, 'Heads', heads, 'Rows', written,
        'RefreshMs', extract(epoch from t1 - t0) * 1000, 'DeleteMs', extract(epoch from clock_timestamp() - t1) * 1000);
end
$d7f$`
}
