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
// the label most issues hold, the parent with the most children, the resolved priority most issues
// take (read from the route's own totals), the priority most issues advance (the corpus's largest
// list), and an updated_from that keeps nine tenths of the issues.
func filterForms(ctx context.Context, conn *pgx.Conn, c *continuationClient, corpusPath string) ([]filterForm, []string, error) {
	var notes []string
	var label string
	var labelCount int
	if err := conn.QueryRow(ctx, `select l, count(*)::int from issues, unnest(labels) l group by l order by 2 desc, 1 limit 1`).Scan(&label, &labelCount); err != nil {
		return nil, nil, fmt.Errorf("read the label most issues hold: %w", err)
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
			return nil, nil, fmt.Errorf("read the updated_at at %v of issues: %w", w.at, err)
		}
		windows[w.name] = "updated_from=" + url.QueryEscape(from.UTC().Format(time.RFC3339Nano))
		notes = append(notes, fmt.Sprintf("%s: updated_from=%s keeps %d issues by SQL", w.name, from.UTC().Format(time.RFC3339Nano), kept))
	}
	raw, err := os.ReadFile(corpusPath)
	if err != nil {
		return nil, nil, err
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
		return nil, nil, fmt.Errorf("%s holds no priorities", corpusPath)
	}
	advances := corpus.Priorities[0]
	priority, most := "0", -1
	for _, v := range []string{"0", "1", "2", "3", "none"} {
		page, err := c.get(ctx, continuationIssues.Path+"?limit=1&priority="+v, "pick-priority")
		if err != nil {
			return nil, nil, err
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
	// The window groups alone (INFRA-7641 measurement of the windowed form): each window, alone
	// and with label=.
	forms := []filterForm{
		{"updated", windows["updated"]},
		{"updated-label", windows["updated"] + labelQuery},
		{"updated50", windows["updated50"]},
		{"updated50-label", windows["updated50"] + labelQuery},
		{"updated10", windows["updated10"]},
		{"updated10-label", windows["updated10"] + labelQuery},
		{"priority", "priority=" + priority},
		{"priority-none", "priority=none"},
	}
	return forms, notes, nil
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
// and sort=rank, -requests first pages of GET /api/v2/issues with continuation=true and as many
// without, and -requests first pages of the project's list with continuation=true, one request at
// a time, each group after a wait for a quiet database and a reading of issues' pages; then each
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
	forms, notes, err := filterForms(ctx, conn, client, *corpus)
	if err != nil {
		return err
	}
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
				plan{"issues-" + sort + "-" + form.Name + "-plain", filterTarget(continuationIssues.Path, sort, form, false), client},
				plan{"project-" + sort + "-" + form.Name + "-cont", filterTarget(projectPath, sort, form, true), client})
		}
	}
	for _, form := range forms {
		if form.Name != "priority" && form.Name != "priority-none" {
			continue
		}
		plans = append(plans,
			plan{"limited-status-" + form.Name + "-cont", filterTarget(continuationIssues.Path, "status", form, true), limited},
			plan{"limited-status-" + form.Name + "-plain", filterTarget(continuationIssues.Path, "status", form, false), limited})
	}
	for _, p := range plans {
		if _, err := gate.wait(ctx, p.name); err != nil {
			return err
		}
		pages, err := db.issuesPages(ctx)
		if err != nil {
			return err
		}
		g := filterGroup{Name: p.name, Target: p.target, Start: pages, StartedAt: time.Now().UTC(), Statuses: map[string]int{}}
		for range *requests {
			page, err := p.client.get(ctx, p.target, p.name)
			// A first page past the client's 2 minutes is recorded, and a group stops at its second.
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				g.Sent++
				g.Statuses["timeout"]++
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
		}
		g.EndedAt = time.Now().UTC()
		fmt.Printf("continuation-filters: %s: %d sent, %v, total %d, %d continuations, issues pages %d, all-visible %d\n",
			g.Name, g.Sent, g.Statuses, g.Total, g.Continuations, g.Start.Pages, g.Start.AllVisible)
		summary.Groups = append(summary.Groups, g)
		if err := write(); err != nil {
			return err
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
