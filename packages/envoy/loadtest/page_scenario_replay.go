package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const pageScenarioSummaryFile = "scenario-summary.json"

const pageScenarioUnapproved = "unapproved"

var pageReplayBody = []byte("{}")

type pageReplaySetup struct {
	path         string
	scenario     *pageScenario
	sha256       string
	checkVersion string
	paths        [][]string
}

func readPageReplaySetup(path string, ps *pollsSeed, checkVersion string) (*pageReplaySetup, error) {
	switch {
	case ps == nil:
		return nil, errors.New("-page-scenario replays the page on the ids polls-seed.json's page key holds, and this step reads no polls seed: run it on seed.json's population, whose polls seed is $LOADTEST_ROOT/polls-seed.json or -polls-seed")
	case ps.Page == nil:
		return nil, errors.New("-page-scenario replays the page on the ids polls-seed.json's page key holds, and this polls seed has no page key: reseed with stack.sh seed --force --polls")
	}
	graph, err := parsePageGraph(pageGraphJSON)
	if err != nil {
		return nil, err
	}
	if err := ps.Page.check(graph, pageGraphJSON); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read page scenario: %w", err)
	}
	s, err := parsePageScenario(b, pageScenarioInputs{graph: pageGraphJSON, page: ps.Page})
	if err != nil {
		return nil, fmt.Errorf("page scenario %s: %w", path, err)
	}
	setup := &pageReplaySetup{path: path, scenario: s, sha256: sha256Hex(b), checkVersion: checkVersion}
	for _, c := range s.Clients {
		values := maps.Clone(ps.Page.IDs)
		values[pageActorMe], values[pageActorWriter] = signInLogin(c.Name), ps.Page.Writer
		paths := make([]string, len(s.Requests))
		for i, r := range s.Requests {
			if paths[i], err = renderPagePath(r.Path, values); err != nil {
				return nil, fmt.Errorf("page scenario %s: request %d of %s: %w", path, i, c.ID, err)
			}
		}
		setup.paths = append(setup.paths, paths)
	}
	return setup, nil
}

func renderPagePath(p string, values map[string]string) (string, error) {
	var missing string
	render := func(s string, escape func(string) string) string {
		return pagePlaceholder.ReplaceAllStringFunc(s, func(m string) string {
			v, ok := values[m[1:len(m)-1]]
			if !ok {
				missing = cmp.Or(missing, m)
				return m
			}
			return escape(v)
		})
	}
	path, query, hasQuery := strings.Cut(p, "?")
	out := render(path, url.PathEscape)
	if hasQuery {
		out += "?" + render(query, url.QueryEscape)
	}
	if missing != "" {
		return "", fmt.Errorf("%s names no value the polls seed holds", missing)
	}
	return out, nil
}

func (s *pageReplaySetup) clientNames() []string {
	names := make([]string, len(s.scenario.Clients))
	for i, c := range s.scenario.Clients {
		names[i] = c.Name
	}
	return names
}

type pageReplayOpening struct {
	k  int
	at time.Duration
}

func pageReplayOpenings(s *pageScenario, window time.Duration) []pageReplayOpening {
	var out []pageReplayOpening
	for _, o := range s.Openings {
		if at := time.Duration(o.OffsetS) * time.Second; at < window {
			out = append(out, pageReplayOpening{k: o.K, at: at})
		}
	}
	return out
}

type pageReplay struct {
	setup            *pageReplaySetup
	openings         []pageReplayOpening
	lg               *log.Logger
	winStart, winEnd time.Time
	opened           [][]time.Time
	missed           [][]bool
	outcomes         [][][]pageReplayOutcome
}

type pageReplayOutcome struct {
	dropped bool
	sent    bool
	status  int
}

func newPageReplay(setup *pageReplaySetup, openings []pageReplayOpening, lg *log.Logger) *pageReplay {
	clients, requests := len(setup.scenario.Clients), len(setup.scenario.Requests)
	r := &pageReplay{setup: setup, openings: openings, lg: lg,
		opened: make([][]time.Time, clients), missed: make([][]bool, clients), outcomes: make([][][]pageReplayOutcome, clients)}
	for c := range clients {
		r.opened[c], r.missed[c] = make([]time.Time, len(openings)), make([]bool, len(openings))
		r.outcomes[c] = make([][]pageReplayOutcome, len(openings))
		for o := range openings {
			r.outcomes[c][o] = make([]pageReplayOutcome, requests)
		}
	}
	return r
}

func (r *pageReplay) run(ctx context.Context, a *api, inflight *atomic.Int64, winStart, winEnd time.Time) <-chan struct{} {
	r.winStart, r.winEnd = winStart, winEnd
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithDeadline(ctx, winEnd)
		defer cancel()
		var openings sync.WaitGroup
		for o := range r.openings {
			var clients sync.WaitGroup
			for c := range r.setup.scenario.Clients {
				clients.Go(func() { r.open(ctx, a, inflight, c, o) })
			}
			openings.Go(func() {
				clients.Wait()
				var t pageScenarioOpeningSummary
				for c := range r.setup.scenario.Clients {
					t.add(r.openingSummary(c, o))
				}
				r.lg.Printf("page scenario: opening k=%d, due %s into the window, done for its %d clients: %s",
					r.openings[o].k, r.openings[o].at, len(r.setup.scenario.Clients), t.text())
			})
		}
		openings.Wait()
	}()
	return done
}

func (r *pageReplay) open(ctx context.Context, a *api, inflight *atomic.Int64, c, o int) {
	reached := sleepUntil(ctx, r.winStart.Add(r.openings[o].at))
	opened := time.Now()
	r.opened[c][o], r.missed[c][o] = opened, !reached
	if !reached {
		return
	}
	reqs := r.setup.scenario.Requests
	ended := make([]time.Time, len(reqs))
	endedCh := make([]chan struct{}, len(reqs))
	for i := range endedCh {
		endedCh[i] = make(chan struct{})
	}
	var wg sync.WaitGroup
	for i, req := range reqs {
		wg.Go(func() {
			defer close(endedCh[i])
			from := opened
			if req.After >= 0 {
				<-endedCh[req.After]
				from = ended[req.After]
			}
			due := from.Add(time.Duration(req.DelayMs * float64(time.Millisecond)))
			ended[i] = r.send(ctx, a, inflight, c, i, due, &r.outcomes[c][o][i])
		})
	}
	wg.Wait()
}

func (r *pageReplay) send(ctx context.Context, a *api, inflight *atomic.Int64, c, i int, due time.Time, out *pageReplayOutcome) time.Time {
	if !sleepUntil(ctx, due) {
		return time.Now()
	}
	if inflight.Load() >= maxRequestsInFlight {
		out.dropped = true
		return time.Now()
	}
	inflight.Add(1)
	defer inflight.Add(-1)
	req, client := r.setup.scenario.Requests[i], r.setup.scenario.Clients[c]
	var contentType string
	var body []byte
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		contentType, body = "application/json", pageReplayBody
	}
	res := a.callRaw(ctx, req.Method, r.setup.paths[c][i], who{person: client.Name, userAgent: client.UserAgent}, contentType, body)
	end := time.Now()
	out.sent = !errors.Is(res.err, errNotSignedIn)
	if res.err == nil && end.Before(r.winEnd) {
		out.status = res.status
	}
	return end
}

type pageScenarioSummary struct {
	ScenarioSHA256 string                              `json:"scenario_sha256"`
	CheckVersion   string                              `json:"check_version"`
	WindowStart    time.Time                           `json:"window_start"`
	Clients        []pageScenarioClientSummary         `json:"clients"`
	Routes         map[string]pageScenarioRouteSummary `json:"routes"`
	SetAside       *pageScenarioSetAside               `json:"set_aside"`
}

type pageScenarioClientSummary struct {
	ID        string                       `json:"id"`
	UserAgent string                       `json:"user_agent"`
	Login     string                       `json:"login"`
	Openings  []pageScenarioOpeningSummary `json:"openings"`
	Scheduled int                          `json:"scheduled"`
	Sent      int                          `json:"sent"`
	Dropped   int                          `json:"dropped"`
	Answered  int                          `json:"answered"`
}

type pageScenarioOpeningSummary struct {
	K                int     `json:"k"`
	ScheduledOffsetS float64 `json:"scheduled_offset_s"`
	ActualOffsetS    float64 `json:"actual_offset_s"`
	Scheduled        int     `json:"scheduled"`
	Sent             int     `json:"sent"`
	Dropped          int     `json:"dropped"`
	Answered         int     `json:"answered"`
	Failed           int     `json:"failed"`
	NotModified      int     `json:"not_modified"`
}

type pageScenarioRouteSummary struct {
	Scheduled int `json:"scheduled"`
	Sent      int `json:"sent"`
	Answered  int `json:"answered"`
}

type pageScenarioSetAside struct {
	Why string `json:"why"`
}

func (r *pageReplay) openingSummary(c, o int) pageScenarioOpeningSummary {
	opening := r.openings[o]
	op := pageScenarioOpeningSummary{K: opening.k, ScheduledOffsetS: opening.at.Seconds(),
		ActualOffsetS: math.Round(r.opened[c][o].Sub(r.winStart).Seconds()*1000) / 1000}
	for _, oc := range r.outcomes[c][o] {
		op.Scheduled++
		switch {
		case oc.dropped:
			op.Dropped++
		case !oc.sent:
			op.Failed++
		default:
			op.Sent++
			if oc.status != 0 {
				op.Answered++
			}
			if oc.status/100 != 2 {
				op.Failed++
			}
			if oc.status == http.StatusNotModified {
				op.NotModified++
			}
		}
	}
	return op
}

func (t *pageScenarioOpeningSummary) add(o pageScenarioOpeningSummary) {
	t.Scheduled, t.Sent, t.Dropped, t.Answered = t.Scheduled+o.Scheduled, t.Sent+o.Sent, t.Dropped+o.Dropped, t.Answered+o.Answered
	t.Failed, t.NotModified = t.Failed+o.Failed, t.NotModified+o.NotModified
}

func (t pageScenarioOpeningSummary) text() string {
	return fmt.Sprintf("%d requests scheduled, %d sent, %d dropped at the in-flight cap, %d answered, %d failed (%d of them 304)",
		t.Scheduled, t.Sent, t.Dropped, t.Answered, t.Failed, t.NotModified)
}

func (r *pageReplay) summary() pageScenarioSummary {
	s := r.setup.scenario
	out := pageScenarioSummary{ScenarioSHA256: r.setup.sha256, CheckVersion: r.setup.checkVersion, WindowStart: r.winStart,
		Clients: make([]pageScenarioClientSummary, 0, len(s.Clients)), Routes: map[string]pageScenarioRouteSummary{}}
	for c, client := range s.Clients {
		cs := pageScenarioClientSummary{ID: client.ID, UserAgent: client.UserAgent, Login: signInLogin(client.Name),
			Openings: make([]pageScenarioOpeningSummary, 0, len(r.openings))}
		for o := range r.openings {
			for i, oc := range r.outcomes[c][o] {
				path, _, _ := strings.Cut(s.Requests[i].Path, "?")
				key := s.Requests[i].Method + " " + path
				rs := out.Routes[key]
				rs.Scheduled++
				if oc.sent {
					rs.Sent++
				}
				if oc.status != 0 {
					rs.Answered++
				}
				out.Routes[key] = rs
			}
			op := r.openingSummary(c, o)
			cs.Openings = append(cs.Openings, op)
			cs.Scheduled += op.Scheduled
			cs.Sent += op.Sent
			cs.Dropped += op.Dropped
			cs.Answered += op.Answered
		}
		out.Clients = append(out.Clients, cs)
	}
	var missed int
	var first string
	for o, opening := range r.openings {
		for c, client := range s.Clients {
			late := r.opened[c][o].Sub(r.winStart.Add(opening.at))
			if !r.missed[c][o] && late <= lateTolerance {
				continue
			}
			missed++
			if first != "" {
				continue
			}
			first = fmt.Sprintf("%s's opening k=%d, due %s into the window, which it opened %.3f s late, more than the %s an arrival may be late (pacing.go lateTolerance)",
				client.ID, opening.k, opening.at, late.Seconds(), lateTolerance)
			if r.missed[c][o] {
				first = fmt.Sprintf("%s's opening k=%d, due %s into the window, which the window's end came before", client.ID, opening.k, opening.at)
			}
		}
	}
	if missed > 0 {
		out.SetAside = &pageScenarioSetAside{Why: fmt.Sprintf("the page scenario did not keep its schedule: %d of its %d client openings missed their time, the first %s; its load is not the scenario's",
			missed, len(s.Clients)*len(r.openings), first)}
	}
	return out
}

func (r *pageReplay) write(dir string) pageScenarioSummary {
	s := r.summary()
	writeJSONFile(filepath.Join(dir, pageScenarioSummaryFile), s, 0o644, r.lg)
	var t pageScenarioOpeningSummary
	for _, c := range s.Clients {
		for _, o := range c.Openings {
			t.add(o)
		}
	}
	r.lg.Printf("page scenario: %d clients at %d openings: %s (%s)", len(s.Clients), len(r.openings), t.text(), filepath.Join(dir, pageScenarioSummaryFile))
	if s.SetAside != nil {
		r.lg.Printf("page scenario SET ASIDE, neither a pass nor a failure: %s (%s set_aside)", s.SetAside.Why, pageScenarioSummaryFile)
	}
	return s
}
