package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// filterForm is one filter of the filtered first-page look: its name in the group's name and
// its query, "" for the list with no filter.
type filterForm struct {
	Name  string `json:"name"`
	Query string `json:"query"`
}

// filterGroup is one group of the look: its target, the pages of issues at its start, when it
// ran, and what its pages answered.
type filterGroup struct {
	Name          string             `json:"name"`
	Target        string             `json:"target"`
	Start         relationVisibility `json:"issues_pages_at_start"`
	StartedAt     time.Time          `json:"started_at"`
	EndedAt       time.Time          `json:"ended_at"`
	Sent          int                `json:"sent"`
	Statuses      map[string]int     `json:"statuses"`
	Total         int                `json:"total"`
	Continuations int                `json:"continuations"`
	Lines         int                `json:"lines"`
	P50Ms         int64              `json:"p50_ms"`
	P95Ms         int64              `json:"p95_ms"`
	P99Ms         int64              `json:"p99_ms"`
	DBP50Ms       int64              `json:"db_p50_ms"`
	DBP95Ms       int64              `json:"db_p95_ms"`
	DBP99Ms       int64              `json:"db_p99_ms"`
	// Before and After are the server's statistics around the group: pg_stat_checkpointer,
	// pg_stat_wal, the client backends' sums of pg_stat_io, and the key statements' sums of
	// pg_stat_statements.
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
	// Pages holds each first page's status, client time and its key statements' pg_stat_statements
	// delta (calls, blocks hit, read, dirtied and written, WAL), read right after the page.
	Pages []filterPage `json:"pages"`
}

// filterPage is one first page of a group as filterServerStats reads it around the page, with the
// container's CPU counters across the page and the waits sampled while it ran.
type filterPage struct {
	Status   string          `json:"status"`
	ClientMs float64         `json:"client_ms"`
	At       time.Time       `json:"at"`
	KeyStmt  json.RawMessage `json:"key_statement_delta"`
	CPU      *filterCPU      `json:"cpu,omitempty"`
	Waits    *filterWaits    `json:"waits,omitempty"`
}

// filterStatsStatement reads the server's statistics as one JSON object. key is the sum over the
// key statements of a first page with continuation=true (each writes issue_continuation_keys
// from its materialized listed term), read from pg_stat_statements, which records a statement's
// counters when it ends.
const filterStatsStatement = `select json_build_object(
	'at', clock_timestamp(),
	'checkpointer', (select row_to_json(c) from pg_stat_checkpointer c),
	'wal', (select row_to_json(w) from pg_stat_wal w),
	'io_client', (select json_build_object('reads', sum(reads), 'writes', sum(writes), 'writebacks', sum(writebacks),
		'extends', sum(extends), 'evictions', sum(evictions), 'fsyncs', sum(fsyncs))
		from pg_stat_io where backend_type = 'client backend'),
	'walio', (select json_build_object('writes', coalesce(sum(writes), 0), 'write_ms', coalesce(sum(write_time), 0),
		'fsyncs', coalesce(sum(fsyncs), 0), 'fsync_ms', coalesce(sum(fsync_time), 0))
		from pg_stat_io where object = 'wal'),
	'key', (select json_build_object('calls', coalesce(sum(calls), 0), 'shared_blks_hit', coalesce(sum(shared_blks_hit), 0),
		'shared_blks_read', coalesce(sum(shared_blks_read), 0), 'shared_blks_dirtied', coalesce(sum(shared_blks_dirtied), 0),
		'shared_blks_written', coalesce(sum(shared_blks_written), 0), 'wal_records', coalesce(sum(wal_records), 0),
		'wal_fpi', coalesce(sum(wal_fpi), 0), 'wal_bytes', coalesce(sum(wal_bytes), 0), 'exec_ms', coalesce(sum(total_exec_time), 0))
		from pg_stat_statements where query like '%insert into issue_continuation_keys%'))::text`

// filterKeyDelta is the key statements' pg_stat_statements delta between two readings.
func filterKeyDelta(before, after json.RawMessage) (json.RawMessage, error) {
	var b, a struct {
		Key   map[string]float64 `json:"key"`
		WalIO map[string]float64 `json:"walio"`
	}
	if err := json.Unmarshal(before, &b); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(after, &a); err != nil {
		return nil, err
	}
	delta := map[string]float64{}
	for k, v := range a.Key {
		delta[k] = v - b.Key[k]
	}
	for k, v := range a.WalIO {
		delta["walio_"+k] = v - b.WalIO[k]
	}
	return json.Marshal(delta)
}

type filterSummary struct {
	Started time.Time     `json:"started"`
	Node    string        `json:"node"`
	Caller  string        `json:"caller"`
	Forms   []filterForm  `json:"forms"`
	Notes   []string      `json:"notes"`
	Groups  []filterGroup `json:"groups"`
}

// filterForms reads the values each filter names from the seeded database and the corpus file:
// the label most issues hold, the resolved priority most issues take (read from the route's own
// totals), the priority most issues advance (the corpus's largest list), and the updated_from that
// keeps nine tenths, half and one tenth of the issues.
func filterForms(ctx context.Context, conn *pgx.Conn, c *continuationClient, corpusPath, set string) ([]filterForm, map[string]filterForm, []string, error) {
	var notes []string
	var label string
	var labelCount int
	if err := conn.QueryRow(ctx, `select l, count(*)::int from issues, unnest(labels) l group by l order by 2 desc, 1 limit 1`).Scan(&label, &labelCount); err != nil {
		return nil, nil, nil, fmt.Errorf("read the label most issues hold: %w", err)
	}
	windows := map[string]string{}
	for _, w := range []struct {
		name string
		at   float64
	}{{"updated", 0.1}, {"updated50", 0.5}, {"updated10", 0.9}} {
		var from time.Time
		var kept int
		if err := conn.QueryRow(ctx, `with t as (select percentile_disc($1::float8) within group (order by updated_at) as f from issues)
			select t.f, (select count(*)::int from issues where updated_at >= t.f) from t`, w.at).Scan(&from, &kept); err != nil {
			return nil, nil, nil, fmt.Errorf("read the updated_at at %v of issues: %w", w.at, err)
		}
		windows[w.name] = "updated_from=" + url.QueryEscape(from.UTC().Format(time.RFC3339Nano))
		notes = append(notes, fmt.Sprintf("%s: updated_from=%s keeps %d issues by SQL", w.name, from.UTC().Format(time.RFC3339Nano), kept))
	}
	// The closed_at windows (dispatch://INFRA-7641/comment/6afe6c5f-8f6e-457d-a05c-663715d29e38):
	// closed_from at the first close, which keeps every closed issue, and at the closes that keep
	// half and a tenth of the list.
	var issues int
	if err := conn.QueryRow(ctx, `select count(*)::int from issues`).Scan(&issues); err != nil {
		return nil, nil, nil, fmt.Errorf("count issues: %w", err)
	}
	for _, w := range []struct {
		name string
		keep int
	}{{"closed", 0}, {"closed50", issues / 2}, {"closed10", issues / 10}} {
		var from time.Time
		var kept int
		statement := `with t as (select min(closed_at) as f from issues)
			select t.f, (select count(*)::int from issues where closed_at >= t.f) from t`
		args := []any{}
		if w.keep > 0 {
			statement = `with t as (select closed_at as f from issues where closed_at is not null order by closed_at desc offset $1 limit 1)
			select t.f, (select count(*)::int from issues where closed_at >= t.f) from t`
			args = append(args, w.keep-1)
		}
		if err := conn.QueryRow(ctx, statement, args...).Scan(&from, &kept); err != nil {
			return nil, nil, nil, fmt.Errorf("read the closed_at of %s: %w", w.name, err)
		}
		windows[w.name] = "closed_from=" + url.QueryEscape(from.UTC().Format(time.RFC3339Nano))
		notes = append(notes, fmt.Sprintf("%s: closed_from=%s keeps %d issues by SQL", w.name, from.UTC().Format(time.RFC3339Nano), kept))
	}
	raw, err := os.ReadFile(corpusPath)
	if err != nil {
		return nil, nil, nil, err
	}
	var corpus struct {
		Priorities []struct {
			ID     string `json:"id"`
			Issues int    `json:"issues"`
		} `json:"priorities"`
		PinnedBy string `json:"pinned_by"`
		Pinned   int    `json:"pinned"`
	}
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus.Priorities) == 0 {
		return nil, nil, nil, fmt.Errorf("%s holds no priorities", corpusPath)
	}
	advances := corpus.Priorities[0]
	priority, most := "0", -1
	for _, v := range []string{"0", "1", "2", "3", "none"} {
		page, err := c.get(ctx, continuationIssues.Path+"?limit=1&priority="+v, "pick-priority")
		if err != nil {
			return nil, nil, nil, err
		}
		if page.Status != http.StatusOK {
			notes = append(notes, fmt.Sprintf("priority=%s answered %s", v, page.answer()))
			continue
		}
		notes = append(notes, fmt.Sprintf("priority=%s holds %d issues", v, page.Total))
		if v != "none" && page.Total > most {
			priority, most = v, page.Total
		}
	}
	notes = append(notes, fmt.Sprintf("label=%s is held by %d issues", label, labelCount), fmt.Sprintf("advances=%s: the corpus counts %d issues", advances.ID, advances.Issues))
	labelQuery := "&label=" + url.QueryEscape(label)
	// Verification v24's filtered groups, and the window alone and with label= at 9/10, 1/2 and
	// 1/10 (dispatch://INFRA-7641/comment/c0d3a4f2-7297-47ff-9c35-58f1c683698e); or, for the set
	// closed-dirty, the closed_at windows alone and with label=.
	forms := []filterForm{
		{"open", "open=true"},
		{"label", strings.TrimPrefix(labelQuery, "&")},
		{"priority", "priority=" + priority},
		{"priority-none", "priority=none"},
		{"priority-every", "priority=0&priority=1&priority=2&priority=3&priority=none"},
		{"priority-levels", "priority=0&priority=1&priority=2&priority=3"},
		{"advances", "advances=" + url.QueryEscape(advances.ID)},
		{"advances-every", "advances=none&advances=any"},
		{"advances-any", "advances=any"},
		{"updated", windows["updated"]},
		{"updated-label", windows["updated"] + labelQuery},
		{"updated50", windows["updated50"]},
		{"updated50-label", windows["updated50"] + labelQuery},
		{"updated10", windows["updated10"]},
		{"updated10-label", windows["updated10"] + labelQuery},
		{"route-no-holder", "route_status=no_holder"},
	}
	closed := []filterForm{
		{"closed", windows["closed"]},
		{"closed-label", windows["closed"] + labelQuery},
		{"closed50", windows["closed50"]},
		{"closed50-label", windows["closed50"] + labelQuery},
		{"closed10", windows["closed10"]},
		{"closed10-label", windows["closed10"] + labelQuery},
	}
	byName := map[string]filterForm{}
	for _, f := range append(slices.Clone(forms), closed...) {
		byName[f.Name] = f
	}
	switch set {
	case "closed-dirty":
		return closed, byName, notes, nil
	case "times":
		var times []filterForm
		for _, name := range []string{"updated", "updated-label", "updated50", "updated50-label", "updated10", "updated10-label"} {
			times = append(times, byName[name])
		}
		return append(times, closed...), byName, notes, nil
	}
	return forms, byName, notes, nil
}

func filterTarget(path, sort string, form filterForm, cont bool) string {
	q := []string{"limit=" + strconv.Itoa(continuationLimit), "sort=" + sort}
	if form.Query != "" {
		q = append(q, form.Query)
	}
	if cont {
		q = append(q, "continuation=true")
	}
	return path + "?" + strings.Join(q, "&")
}

// runContinuationFilters is `loadgen continuation-filters`: for each filter form, in sort=status
// and sort=rank, -requests first pages with continuation=true of GET /api/v2/issues and of the
// project's list, one request at a time, each group after a wait for a quiet database and a reading
// of issues' pages, with the server's statistics read around each group and each page; then each
// group's p50, p95 and p99 of elapsed_ms and db_ms from the access log into summary.json.
func runContinuationFilters(args []string) error {
	fs := flag.NewFlagSet("continuation-filters", flag.ExitOnError)
	base := fs.String("url", "", "Dispatch's base URL on this machine's loopback")
	pgFile := fs.String("pg-file", "", "file holding the direct Postgres URL of the database Dispatch serves")
	tokenFile := fs.String("token-file", "", "file holding the caller's bearer")
	caller := fs.String("caller", "", "the caller's login")
	project := fs.String("project", "P01", "the project of the project's list")
	corpus := fs.String("corpus", "", "issue-list-corpus.json")
	logPath := fs.String("log", "", "Dispatch's access log")
	out := fs.String("out", "", "the directory of summary.json")
	requests := fs.Int("requests", 50, "first pages a group")
	quietWait := fs.Duration("quiet-wait", 2*time.Hour, "the most the waits for a quiet database take together")
	node := fs.String("node", "", "the node the run's pod runs on")
	limitedFile := fs.String("limited-token-file", "", "file holding the bearer of a caller who may read only the project's list")
	limitedCaller := fs.String("limited-caller", "", "that caller's login")
	set := fs.String("set", "windows", "windows: Verification v24's groups and the updated_at windows; closed-dirty: the closed_at windows, then the dense windows on a dirtied heap")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *caller == "" || *logPath == "" || *out == "" || *corpus == "" {
		return errors.New("continuation-filters takes -url, -pg-file, -token-file, -caller, -corpus, -log and -out")
	}
	baseURL, err := loopbackBase(*base)
	if err != nil {
		return err
	}
	var pg, token, limitedToken string
	if err := readRequiredCredentials(
		credentialFile{"-pg", "-pg-file", *pgFile, &pg},
		credentialFile{"-token", "-token-file", *tokenFile, &token},
		credentialFile{"-limited-token", "-limited-token-file", *limitedFile, &limitedToken},
	); err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return errors.New("connect to the Postgres -pg-file names: the URL or the server refused it")
	}
	defer func() { _ = conn.Close(context.Background()) }()
	sampler, err := pgx.Connect(ctx, pg)
	if err != nil {
		return errors.New("connect the wait sampler to the Postgres -pg-file names: the URL or the server refused it")
	}
	defer func() { _ = sampler.Close(context.Background()) }()
	db := continuationDB{conn: conn}
	client := newContinuationClient(baseURL, token)
	limited := newContinuationClient(baseURL, limitedToken)
	gate := &quietGate{
		read: db.active, now: time.Now, out: os.Stdout, bound: *quietWait,
		sleep: func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) },
	}
	summary := filterSummary{Started: time.Now().UTC(), Node: *node, Caller: *caller}
	write := func() error {
		b, err := json.MarshalIndent(summary, "", "  ")
		if err != nil {
			return err
		}
		tmp := filepath.Join(*out, "summary.json.tmp")
		if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
			return err
		}
		return os.Rename(tmp, filepath.Join(*out, "summary.json"))
	}
	forms, byName, notes, err := filterForms(ctx, conn, client, *corpus, *set)
	if err != nil {
		return err
	}
	var settings string
	if err := conn.QueryRow(ctx, `select json_object_agg(name, setting || coalesce(unit, '')) from pg_settings
		where name in ('shared_buffers', 'checkpoint_timeout', 'max_wal_size', 'checkpoint_completion_target', 'log_checkpoints',
			'shared_preload_libraries', 'work_mem', 'synchronous_commit', 'lc_collate')`).Scan(&settings); err != nil {
		return fmt.Errorf("read the server's settings: %w", err)
	}
	notes = append(notes, "settings: "+settings, "container CPU limit: "+filterCPULimit())
	summary.Forms, summary.Notes = forms, notes
	for _, n := range notes {
		fmt.Printf("continuation-filters: %s\n", n)
	}
	if err := write(); err != nil {
		return err
	}
	everyone, err := client.get(ctx, continuationIssues.Path+"?limit=1", "limited-count")
	if err != nil {
		return err
	}
	readable, err := limited.get(ctx, continuationIssues.Path+"?limit=1", "limited-count")
	if err != nil {
		return err
	}
	summary.Notes = append(summary.Notes, fmt.Sprintf("the limited caller %s may read %d issues and may not read %d (%s reads %d; answers %s and %s)",
		*limitedCaller, readable.Total, everyone.Total-readable.Total, *caller, everyone.Total, everyone.answer(), readable.answer()))
	fmt.Printf("continuation-filters: %s\n", summary.Notes[len(summary.Notes)-1])
	projectPath := newContinuationProjectList(*project).Path
	type plan struct {
		name, target string
		client       *continuationClient
	}
	var plans []plan
	for _, sort := range []string{"status", "rank"} {
		for _, form := range forms {
			plans = append(plans,
				plan{"issues-" + sort + "-" + form.Name + "-cont", filterTarget(continuationIssues.Path, sort, form, true), client},
				plan{"project-" + sort + "-" + form.Name + "-cont", filterTarget(projectPath, sort, form, true), client})
		}
	}
	for _, form := range forms {
		if *set != "windows" || form.Name != "priority" && form.Name != "priority-none" {
			continue
		}
		plans = append(plans, plan{"limited-status-" + form.Name + "-cont", filterTarget(continuationIssues.Path, "status", form, true), limited})
	}
	cpuMissing := false
	runPlans := func(plans []plan) error {
		for _, p := range plans {
			if _, err := gate.wait(ctx, p.name); err != nil {
				return err
			}
			pages, err := db.issuesPages(ctx)
			if err != nil {
				return err
			}
			g := filterGroup{Name: p.name, Target: p.target, Start: pages, StartedAt: time.Now().UTC(), Statuses: map[string]int{}}
			var stats string
			if err := conn.QueryRow(ctx, filterStatsStatement).Scan(&stats); err != nil {
				return fmt.Errorf("read the server's statistics before %s: %w", p.name, err)
			}
			g.Before = json.RawMessage(stats)
			previous := g.Before
			for range *requests {
				cpuBefore, cpuErr := readFilterCPU()
				stop, waits := make(chan struct{}), make(chan filterWaits, 1)
				go sampleWaits(ctx, sampler, stop, waits)
				started := time.Now()
				page, err := p.client.get(ctx, p.target, p.name)
				clientMs := float64(time.Since(started).Microseconds()) / 1000
				close(stop)
				pageWaits := <-waits
				cpuAfter, cpuAfterErr := readFilterCPU()
				// A container with no cgroup CPU file records no counters, and the run says so once.
				var cpu *filterCPU
				if cpuErr == nil && cpuAfterErr == nil {
					delta := cpuAfter.minus(cpuBefore)
					cpu = &delta
				} else if !cpuMissing {
					cpuMissing = true
					summary.Notes = append(summary.Notes, "no cgroup CPU counters: "+errors.Join(cpuErr, cpuAfterErr).Error())
				}
				// A first page past the client's 2 minutes is recorded, and a group stops at its second.
				var timeout net.Error
				if errors.As(err, &timeout) && timeout.Timeout() {
					g.Sent++
					g.Statuses["timeout"]++
					g.Pages = append(g.Pages, filterPage{Status: "timeout", ClientMs: clientMs, At: started.UTC(), CPU: cpu, Waits: &pageWaits})
					if g.Statuses["timeout"] == 2 {
						break
					}
					continue
				}
				if err != nil {
					return err
				}
				g.Sent++
				g.Statuses[page.answer()]++
				if page.Status == http.StatusOK {
					g.Total = page.Total
					if page.Next != "" {
						g.Continuations++
					}
				}
				if err := conn.QueryRow(ctx, filterStatsStatement).Scan(&stats); err != nil {
					return fmt.Errorf("read the server's statistics after a page of %s: %w", p.name, err)
				}
				delta, err := filterKeyDelta(previous, json.RawMessage(stats))
				if err != nil {
					return err
				}
				previous = json.RawMessage(stats)
				g.Pages = append(g.Pages, filterPage{Status: page.answer(), ClientMs: clientMs, At: started.UTC(), KeyStmt: delta, CPU: cpu, Waits: &pageWaits})
			}
			g.After = previous
			g.EndedAt = time.Now().UTC()
			fmt.Printf("continuation-filters: %s: %d sent, %v, total %d, %d continuations, issues pages %d, all-visible %d\n",
				g.Name, g.Sent, g.Statuses, g.Total, g.Continuations, g.Start.Pages, g.Start.AllVisible)
			summary.Groups = append(summary.Groups, g)
			if err := write(); err != nil {
				return err
			}
		}
		return nil
	}
	if err := runPlans(plans); err != nil {
		return err
	}
	// explain sends one first page of each dense window of the whole list in each sort named with
	// auto_explain logging every statement's plan, its run and its buffers, then puts the settings
	// back.
	explain := func(label string, sorts []string) error {
		for _, s := range filterAutoExplainOn {
			if _, err := conn.Exec(ctx, s); err != nil {
				return fmt.Errorf("auto_explain on: %s: %w", s, err)
			}
		}
		defer func() {
			for _, s := range filterAutoExplainOff {
				_, _ = conn.Exec(context.WithoutCancel(ctx), s)
			}
		}()
		for _, sort := range sorts {
			for _, name := range []string{"updated", "updated50", "closed", "closed50"} {
				form := "explain-" + label + "-issues-" + sort + "-" + name
				if _, err := gate.wait(ctx, form); err != nil {
					return err
				}
				page, err := client.get(ctx, filterTarget(continuationIssues.Path, sort, byName[name], true), form)
				if err != nil {
					return err
				}
				summary.Notes = append(summary.Notes, fmt.Sprintf("%s at %s answered %s", form, time.Now().UTC().Format(time.RFC3339Nano), page.answer()))
			}
		}
		return write()
	}
	if *set == "times" {
		if err := explain("asfound", []string{"status", "rank"}); err != nil {
			return err
		}
	}
	if *set == "closed-dirty" || *set == "times" {
		// The dense windows on a dirtied heap: autovacuum off on issues, a tenth of its heap's pages
		// dirtied by the event append's columns (continuationDirtyStatement) and no vacuum, then
		// the whole list in sort=status, as the cost run's dirty groups do; autovacuum goes back as
		// the migration set it, also where a group failed.
		defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), continuationAutovacuumResetStatement) }()
		if _, err := conn.Exec(ctx, continuationAutovacuumOffStatement); err != nil {
			return err
		}
		tag, err := conn.Exec(ctx, continuationDirtyStatement)
		if err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, continuationAnalyzeIssuesStatement); err != nil {
			return err
		}
		dirty, err := db.issuesPages(ctx)
		if err != nil {
			return err
		}
		summary.Notes = append(summary.Notes, fmt.Sprintf("dirty: %d rows updated; issues pages %d, all-visible %d", tag.RowsAffected(), dirty.Pages, dirty.AllVisible))
		fmt.Printf("continuation-filters: %s\n", summary.Notes[len(summary.Notes)-1])
		var dirtyPlans []plan
		for _, name := range []string{"updated", "updated50", "closed", "closed50"} {
			dirtyPlans = append(dirtyPlans, plan{"dirty-issues-status-" + name + "-cont", filterTarget(continuationIssues.Path, "status", byName[name], true), client})
		}
		if err := runPlans(dirtyPlans); err != nil {
			return err
		}
		if *set == "times" {
			if err := explain("dirty", []string{"status"}); err != nil {
				return err
			}
		}
	}
	lines, err := readContinuationLog(*logPath)
	if err != nil {
		return err
	}
	byForm := map[string][]accessLine{}
	for _, l := range lines {
		if form, ok := strings.CutPrefix(l.UserAgent, continuationAgent); ok {
			byForm[form] = append(byForm[form], l)
		}
	}
	for i := range summary.Groups {
		g := &summary.Groups[i]
		ls := byForm[g.Name]
		elapsed, dbms := make([]int64, len(ls)), make([]int64, len(ls))
		for j, l := range ls {
			elapsed[j], dbms[j] = l.ElapsedMs, l.DBMs
		}
		g.Lines = len(ls)
		p, d := percentilesOf(elapsed), percentilesOf(dbms)
		g.P50Ms, g.P95Ms, g.P99Ms = p.P50, p.P95, p.P99
		g.DBP50Ms, g.DBP95Ms, g.DBP99Ms = d.P50, d.P95, d.P99
	}
	if err := write(); err != nil {
		return err
	}
	fmt.Println("continuation-filters: group\tlines\tstatuses\ttotal\tconts\tp50\tp95\tp99\tdb_p50\tdb_p95\tdb_p99\trelpages\trelallvisible")
	for _, g := range summary.Groups {
		statuses := make([]string, 0, len(g.Statuses))
		for k, v := range g.Statuses {
			statuses = append(statuses, fmt.Sprintf("%s:%d", k, v))
		}
		slices.Sort(statuses)
		fmt.Printf("continuation-filters: %s\t%d\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", g.Name, g.Lines, strings.Join(statuses, ","),
			g.Total, g.Continuations, g.P50Ms, g.P95Ms, g.P99Ms, g.DBP50Ms, g.DBP95Ms, g.DBP99Ms, g.Start.Pages, g.Start.AllVisible)
	}
	return nil
}
