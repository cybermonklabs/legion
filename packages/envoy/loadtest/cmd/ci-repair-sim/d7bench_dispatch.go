package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// d7RepairUserAgent is the User-Agent of real Dispatch's CI repair client (cmd/dispatch's
// ciRepairUserAgent), every request of which the stand-in logs.
const d7RepairUserAgent = "envoy-dispatch-ci-repair"

// d7DispatchPass is one pass of real Dispatch's repair step, as its scratch candidate path writes
// it to ci_repair_bench_passes: when it started, and how many needs it found due.
type d7DispatchPass struct {
	Started     time.Time `json:"started"`
	RefreshedAt time.Time `json:"refreshed_at"`
	DueAt       time.Time `json:"due_read_at"`
	Due         int       `json:"due"`
	Stats       string    `json:"refresh"`
}

// d7Send is one pass's first GitHub send: the first request of the repair's client after the pass
// started and before the next did (a token mint counts), and its first read of a CI object.
type d7Send struct {
	Started     time.Time `json:"pass_started"`
	Due         int       `json:"due"`
	Sent        bool      `json:"sent"`
	FirstSendMs float64   `json:"pass_start_to_first_send_ms"`
	FirstReadMs float64   `json:"pass_start_to_first_object_read_ms"`
	FirstKind   string    `json:"first_send_kind,omitempty"`
}

// d7FirstSends matches each pass with due needs, in start order, to its repair client's first
// request at or after its start and before the next pass's start; a token mint is a send, a read
// of a CI object is a read.
func d7FirstSends(passes []d7DispatchPass, requests []RequestLine) []d7Send {
	ordered := slices.Clone(passes)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Started.Before(ordered[j].Started) })
	var sends []d7Send
	for i, p := range ordered {
		if p.Due == 0 {
			continue
		}
		var end time.Time
		if i+1 < len(ordered) {
			end = ordered[i+1].Started
		}
		s := d7Send{Started: p.Started, Due: p.Due}
		for _, r := range requests {
			if r.UserAgent != d7RepairUserAgent || r.At.Before(p.Started) || !end.IsZero() && !r.At.Before(end) {
				continue
			}
			ms := float64(r.At.Sub(p.Started).Microseconds()) / 1000
			if !s.Sent || ms < s.FirstSendMs {
				s.Sent, s.FirstSendMs, s.FirstKind = true, ms, r.Kind
			}
			if d7ReadKind(r.Kind) && (s.FirstReadMs == 0 || ms < s.FirstReadMs) {
				s.FirstReadMs = ms
			}
		}
		sends = append(sends, s)
	}
	return sends
}

// d7ReadKind is whether a stand-in request kind reads a CI object.
func d7ReadKind(kind string) bool {
	switch kind {
	case ReadCheckRun, ReadSuite, ReadSuiteRuns, ReadRun, ReadAttempt, ReadStatus:
		return true
	}
	return false
}

// d7SendVerdict is the reading over sends: PASS where every pass with due needs sent, FAIL where
// one did not, UNKNOWN where no pass had a due need.
func d7SendVerdict(sends []d7Send) d7Verdict {
	const reading = "pass start to first GitHub send through real Dispatch"
	if len(sends) == 0 {
		return d7Verdict{reading, "UNKNOWN", "no pass of real Dispatch found a due need"}
	}
	var worst, worstRead float64
	for _, s := range sends {
		if !s.Sent {
			return d7Verdict{reading, "FAIL", fmt.Sprintf("the pass started %s found %d due and its repair client sent nothing before the next pass",
				s.Started.Format(time.RFC3339Nano), s.Due)}
		}
		worst, worstRead = max(worst, s.FirstSendMs), max(worstRead, s.FirstReadMs)
	}
	return d7Verdict{reading, "PASS", fmt.Sprintf("%d passes with due needs each sent: at most %.0f ms to the first send and %.0f ms to the first object read",
		len(sends), worst, worstRead)}
}

// d7DispatchReport is what the dispatch phase writes to d7bench-dispatch.json.
type d7DispatchReport struct {
	Started  time.Time         `json:"started"`
	Ready    time.Time         `json:"dispatch_ready"`
	Ended    time.Time         `json:"ended"`
	Passes   []d7DispatchPass  `json:"dispatch_passes"`
	Sends    []d7Send          `json:"sends"`
	Plants   []d7DispatchPlant `json:"plants"`
	ByKind   map[string]int    `json:"repair_requests_by_kind"`
	Windows  []d7Window        `json:"windows"`
	Verdicts []d7Verdict       `json:"verdicts"`
	Errors   []string          `json:"errors,omitempty"`
}

// d7DispatchPlant is one need planted while real Dispatch runs: a run set in progress at a fresh
// open pull-request head whose job completed (needs 1, 6 and 9), when, and when Dispatch read it.
type d7DispatchPlant struct {
	At     time.Time `json:"at"`
	Head   string    `json:"head"`
	Run    int64     `json:"check_run_id"`
	Phase  string    `json:"phase"`
	ReadAt time.Time `json:"read_at,omitempty"`
	ReadMs float64   `json:"plant_to_read_ms,omitempty"`
	Error  string    `json:"error,omitempty"`
}

// d7GitHub is the dispatch phase's GitHub: it answers the App's endpoints for any repository and
// every object read 404, and logs each request with its time and User-Agent.
type d7GitHub struct {
	mu        sync.Mutex
	lines     []RequestLine
	tokens    int
	record    *json.Encoder
	recordErr error
}

func (g *d7GitHub) requests() []RequestLine {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.lines)
}

func (g *d7GitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	at := time.Now().UTC()
	line := RequestLine{At: at, Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, UserAgent: r.UserAgent(), Kind: "unplanned"}
	var sha, name string
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	installation := map[string]any{"id": InstallationID, "app_id": AppID, "app_slug": "ci-repair-sim",
		"account": map[string]any{"login": "simorg", "id": 9001}, "target_type": "Organization",
		"permissions": map[string]any{"actions": "read", "checks": "read", "statuses": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}}
	status, body := http.StatusNotFound, any(notFound)
	switch {
	case len(parts) == 1 && parts[0] == "app":
		line.Kind, status, body = "app", http.StatusOK, map[string]any{"id": AppID, "slug": "ci-repair-sim", "name": "ci-repair-sim"}
	case len(parts) == 2 && parts[0] == "app" && parts[1] == "installations":
		line.Kind, status, body = "installation", http.StatusOK, []any{installation}
	case len(parts) == 3 && parts[0] == "app" && parts[1] == "installations":
		line.Kind, status, body = "installation", http.StatusOK, installation
	case len(parts) == 4 && parts[0] == "app" && parts[1] == "installations" && parts[3] == "access_tokens":
		g.mu.Lock()
		g.tokens++
		n := g.tokens
		g.mu.Unlock()
		line.Kind, status, body = "token", http.StatusCreated, map[string]any{"token": "d7-token-" + strconv.Itoa(n),
			"expires_at": stamp(time.Now().Add(time.Hour)), "permissions": installation["permissions"], "repository_selection": "all"}
	case len(parts) == 3 && parts[0] == "app" && parts[1] == "hook" && parts[2] == "deliveries":
		line.Kind, status, body = "app", http.StatusOK, []any{}
	case len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		line.Kind, status, body = "installation", http.StatusOK, installation
	case len(parts) == 1 && parts[0] == "rate_limit":
		line.Kind, status, body = "rate_limit", http.StatusOK, map[string]any{"resources": map[string]any{
			"core":    map[string]any{"limit": 15000, "remaining": 14000, "used": 1000, "reset": time.Now().Add(time.Hour).Unix()},
			"graphql": map[string]any{"limit": 12500, "remaining": 12500, "used": 0, "reset": time.Now().Add(time.Hour).Unix()},
		}}
	case len(parts) == 2 && parts[0] == "installation" && parts[1] == "repositories":
		line.Kind, status, body = "installation", http.StatusOK, map[string]any{"total_count": 0, "repositories": []any{}}
	case len(parts) == 1 && parts[0] == "graphql" && r.Method == http.MethodPost:
		line.Kind, status, body = ReadStatus, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{"status": nil}}}}
		var query struct {
			Variables struct {
				Owner, Name, OID, Context string
			}
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&query); err == nil {
			v := query.Variables
			if v.Owner != "" && v.Name != "" && v.OID != "" && v.Context != "" {
				line.Repo, sha, name = v.Owner+"/"+v.Name, v.OID, v.Context
			}
		}
	case len(parts) >= 5 && parts[0] == "repos":
		line.Repo = parts[1] + "/" + parts[2]
		rest := parts[3:]
		id, _ := strconv.ParseInt(rest[len(rest)-1], 10, 64)
		switch {
		case len(rest) == 2 && rest[0] == "check-runs":
			line.Kind, line.ID = ReadCheckRun, id
		case len(rest) == 2 && rest[0] == "check-suites":
			line.Kind, line.ID = ReadSuite, id
		case len(rest) == 3 && rest[0] == "check-suites" && rest[2] == "check-runs":
			line.Kind = ReadSuiteRuns
			line.ID, _ = strconv.ParseInt(rest[1], 10, 64)
		case len(rest) == 3 && rest[0] == "actions" && rest[1] == "runs":
			line.Kind, line.ID = ReadRun, id
		case len(rest) == 3 && rest[0] == "actions" && rest[1] == "jobs":
			line.Kind, line.ID = "workflow_job", id
		case len(rest) == 5 && rest[0] == "actions" && rest[1] == "runs" && rest[3] == "attempts":
			line.Kind = ReadAttempt
			line.ID, _ = strconv.ParseInt(rest[2], 10, 64)
			line.Attempt = int(id)
		}
	}
	line.Status = status
	g.mu.Lock()
	if g.record == nil {
		g.lines = append(g.lines, line)
	} else if g.recordErr == nil {
		g.recordErr = g.record.Encode(d7FrontierRequest{RequestLine: line, SHA: sha, Name: name})
	}
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-RateLimit-Limit", "15000")
	w.Header().Set("X-RateLimit-Remaining", "14000")
	w.Header().Set("X-RateLimit-Used", "1000")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	w.Header().Set("X-RateLimit-Resource", "core")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// dispatchPhase serves the recording GitHub, waits for real Dispatch to restart against it, then
// writes at 1x and 10x while planting a fresh due need every PlantEvery, and times each of
// Dispatch's passes from its start to its first GitHub send.
func (b *d7Bench) dispatchPhase(ctx context.Context) *d7DispatchReport {
	rep := &d7DispatchReport{Started: time.Now().UTC(), ByKind: map[string]int{}}
	fail := func(err error) {
		rep.Errors = append(rep.Errors, err.Error())
		d7log("ERROR %v", err)
	}
	gh := &d7GitHub{}
	ln, err := net.Listen("tcp", b.c.GitHubAddr)
	if err != nil {
		fail(err)
		return rep
	}
	server := &http.Server{Handler: gh, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	for {
		if _, err := os.Stat(b.c.ReadyFile); err == nil {
			break
		}
		if time.Since(rep.Started) > 30*time.Minute || ctx.Err() != nil {
			fail(errors.New("Dispatch did not restart within 30 minutes"))
			return rep
		}
		time.Sleep(time.Second)
	}
	rep.Ready = time.Now().UTC()
	d7log("dispatch phase: Dispatch restarted against the recording GitHub")
	plants := int((b.c.DPre+b.c.DSurge)/b.c.PlantEvery) + 2
	for i := 0; i < plants; i++ {
		b.reserve = append(b.reserve, d7Suite(1, "pr", 40+i))
	}
	if err := b.loadRows(ctx); err != nil {
		fail(err)
		return rep
	}
	l := b.startLoad(ctx, b.c.Rate1x)
	end := time.Now().Add(b.c.DPre + b.c.DSurge)
	surge := time.Now().Add(b.c.DPre)
	phase := "dispatch-1x"
	for i := 0; time.Now().Before(end) && ctx.Err() == nil && i < plants; i++ {
		if phase == "dispatch-1x" && !time.Now().Before(surge) {
			phase = "dispatch-10x"
			l.setRate(b.c.Rate1x * 10)
		}
		pl := d7DispatchPlant{At: time.Now().UTC(), Phase: phase}
		var repo, sha string
		if err := b.pool.QueryRow(ctx, fmt.Sprintf(`update ci_check_runs set status = 'in_progress', conclusion = '', completed_at = null
			where check_run_id = %s returning lower(repo), head_sha, check_run_id`, d7FirstRun(b.reserve[i]))).Scan(&repo, &sha, &pl.Run); err != nil {
			pl.Error = err.Error()
		} else {
			pl.Head = repo + "@" + sha
		}
		rep.Plants = append(rep.Plants, pl)
		d7log("dispatch phase: planted run %d at %s (%s) %s", pl.Run, pl.Head, phase, pl.Error)
		time.Sleep(time.Until(pl.At.Add(b.c.PlantEvery)))
	}
	rep.Windows = append(rep.Windows, l.window("dispatch-phase", true, (b.c.DPre+b.c.DSurge).Seconds()))
	time.Sleep(b.c.DTail)
	rows, err := b.pool.Query(ctx, `select started_at, refreshed_at, due_at, due, refresh from ci_repair_bench_passes
		where started_at >= $1 order by started_at`, rep.Ready)
	if err != nil {
		fail(err)
	} else {
		for rows.Next() {
			var p d7DispatchPass
			if err := rows.Scan(&p.Started, &p.RefreshedAt, &p.DueAt, &p.Due, &p.Stats); err != nil {
				fail(err)
				break
			}
			rep.Passes = append(rep.Passes, p)
		}
		rows.Close()
	}
	requests := gh.requests()
	for _, r := range requests {
		if r.UserAgent == d7RepairUserAgent {
			rep.ByKind[r.Kind]++
		}
	}
	rep.Sends = d7FirstSends(rep.Passes, requests)
	for i := range rep.Plants {
		pl := &rep.Plants[i]
		for _, r := range requests {
			if r.UserAgent == d7RepairUserAgent && r.Kind == ReadCheckRun && r.ID == pl.Run && !r.At.Before(pl.At) {
				pl.ReadAt, pl.ReadMs = r.At, float64(r.At.Sub(pl.At).Microseconds())/1000
				break
			}
		}
	}
	rep.Ended = time.Now().UTC()
	rep.Verdicts = append(rep.Verdicts, d7SendVerdict(rep.Sends))
	var unread []string
	var worst float64
	for _, pl := range rep.Plants {
		if pl.Error != "" {
			continue
		}
		if pl.ReadAt.IsZero() {
			// A need planted less than an interval and its grace before the passes stopped may be unread.
			if pl.At.Add(b.c.Interval + 2*time.Minute).Before(end.Add(b.c.DTail)) {
				unread = append(unread, strconv.FormatInt(pl.Run, 10))
			}
			continue
		}
		worst = max(worst, pl.ReadMs)
	}
	switch {
	case len(rep.Plants) == 0:
		rep.Verdicts = append(rep.Verdicts, d7Verdict{"planted needs read by real Dispatch", "UNKNOWN", "nothing was planted"})
	case len(unread) > 0:
		rep.Verdicts = append(rep.Verdicts, d7Verdict{"planted needs read by real Dispatch", "FAIL", "unread: " + strings.Join(unread, ", ")})
	default:
		rep.Verdicts = append(rep.Verdicts, d7Verdict{"planted needs read by real Dispatch", "PASS",
			fmt.Sprintf("%d planted, each read, at most %.0f ms from its write to its read", len(rep.Plants), worst)})
	}
	var refresh, due float64
	for _, p := range rep.Passes {
		refresh = max(refresh, ms(p.RefreshedAt.Sub(p.Started)))
		due = max(due, ms(p.DueAt.Sub(p.RefreshedAt)))
	}
	rep.Verdicts = append(rep.Verdicts, d7Verdict{"real Dispatch's candidate pass", "INFO",
		fmt.Sprintf("%d passes; refresh at most %.0f ms, gave-up and due reads at most %.0f ms; repair requests by kind %v", len(rep.Passes), refresh, due, rep.ByKind)})
	for _, v := range rep.Verdicts {
		d7log("%s: %s: %s", v.Verdict, v.Reading, v.Detail)
	}
	return rep
}

// writeDispatchReport writes rep beside d7bench.json.
func (b *d7Bench) writeDispatchReport(rep *d7DispatchReport) error {
	return writeJSON(filepath.Join(b.c.Out, "d7bench-dispatch.json"), rep)
}
