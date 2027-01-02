package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

const closesCopyIssues = 20

type closesCopy struct{ targetCopy }

func writeClosesCopy(t *testing.T) closesCopy {
	t.Helper()
	c := closesCopy{writeTargetCopy(t)}
	rule, err := issues.NewParentStatusRule(context.Background(), c.database.Pool, []string{"ED"})
	if err != nil {
		t.Fatal(err)
	}
	c.handler = newAgentTestServerWith(t, c.database, func(in *dispatchapi.DepsInput) { in.ParentStatusRule = rule })
	c.server = httptest.NewServer(c.handler)
	t.Cleanup(c.server.Close)
	return c
}

func (c closesCopy) issue(t *testing.T, title string, documents int, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": "ED", "title": title, "spec": "# Spec\n\nThe service reads the queue.\n", "force": true}
	maps.Copy(body, fields)
	project, number, ok := createdIssue(editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", body))
	if !ok {
		t.Fatalf("the create of %q names no issue", title)
	}
	key := fmt.Sprintf("%s-%d", project, number)
	for n := 1; n < documents; n++ {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", "", map[string]any{"name": fmt.Sprintf("note-%d.md", n), "content": "# Note\n\nOne lane.\n", "actor": sessionActor("ses-writer")})
	}
	return key
}

func (c closesCopy) question(t *testing.T, key string) {
	t.Helper()
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", "", map[string]any{"question": "Which lane drains " + key + "?", "urgency": "low",
		"options": []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}, "actor": sessionActor("ses-writer")})
}

func (c closesCopy) closedBefore(t *testing.T, key string, days int) {
	t.Helper()
	editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/"+key, "alice", map[string]any{"status": mixDoneStatus})
	c.exec(t, `update issues set closed_at = $2 where key = $1`, key, time.Now().UTC().Truncate(mixDay).Add(-time.Duration(days)*mixDay+time.Hour))
}

// 1,200 changes of an issue an hour, half of them closes, are 0.25 closes in 1.5 seconds: with five
// deviations more the run holds 3 issues.
func (c closesCopy) step(t *testing.T, mounts ...string) *step {
	t.Helper()
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	doc := mixDocument{Schema: mixAgentsSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: day, To: day.Add(mixDay), Complete: true},
		Agents: &mixAgents{Target: 1, Connected: 1, Multiple: 1, Registered: 1, Hour: day.Add(12 * time.Hour), Page: mixAgentsPage{Rules: "4"},
			Closes: &mixCloses{Share: 0.5, Source: mixClosesGiven}}}
	doc.Sessions.Day.Peak = 1
	keys := make([]string, closesCopyIssues)
	for i := range keys {
		keys[i] = fmt.Sprintf("ED-%d", i+1)
	}
	for _, mount := range append([]string{mixBoardMoveRoute}, mounts...) {
		r := targetRoute(mount, accesslog.KindSession, landing)
		r.RequestsPerDay, r.InHour, r.CallerKinds = 24*1200, &mixClientCounts{Agents: 1200}, map[string]float64{accesslog.KindSession: 1200}
		r.RequestsPerHour[12] = 1200
		r.Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: 1200}}
		if strings.Contains(r.Route, "{key}") {
			r.Keys = []mixKeySpread{spreadOf("key", keys)}
		}
		doc.Routes = append(doc.Routes, r)
	}
	rec := writesCopyRecord(1, closesCopyIssues)
	rec.Clone.RecoveryPoint = time.Now().UTC()
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourPeak, rngSeed: 7}, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatalf("the run's first plan refuses: %v", err)
	}
	s.credentials = mixCredentials{accesslog.KindSharedToken: nil}
	st := newMixStep(runConfig{mixReplay: s, duration: 1500 * time.Millisecond}, newLogger("test", io.Discard), 7159)
	st.cfg.ep.pg = c.url
	return st
}

func (c closesCopy) prepare(t *testing.T, st *step) (*mixCloseHold, *mixDrawer) {
	t.Helper()
	if err := st.prepareCloses(t.Context(), newAPI(c.server.URL, mixAgentToken, 1)); err != nil {
		t.Fatal(err)
	}
	if err := st.prepareMix(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.mix.setup.edits.close)
	var marker int64
	return st.mix.setup.pools.closes, newMixDrawer(st.mix.setup, []string{traceSession}, 7159, func() int64 { marker++; return marker })
}

func heldKeys(h *mixCloseHold) []string {
	return slices.Sorted(slices.Values(h.keys()))
}

// TestTheRunHoldsTheNearestOpenIssuesThatDispatchCloses: the one issue that closed in the last full
// week has 3 documents and no question; one that closed a month ago has 1. Of the open issues a
// child that Legion runs has 3, but Dispatch lets no agent close it: the dry run leaves it out, and
// the three next nearest are held. One of 3 with an open pull request, one of 3 with an open child,
// and one of 2 with open questions are not asked about. The dry runs write nothing.
func TestTheRunHoldsTheNearestOpenIssuesThatDispatchCloses(t *testing.T) {
	t.Parallel()
	c := writeClosesCopy(t)
	c.closedBefore(t, c.issue(t, "Retire the relay", 3, nil), 3)
	c.closedBefore(t, c.issue(t, "Retire the spool", 1, nil), 30)
	root := c.issue(t, "Run the lanes", 3, nil)
	c.exec(t, `update issues set labels = '{legion}' where key = $1`, root)
	child := c.issue(t, "Run one lane", 3, map[string]any{"parent": root})
	pulled := c.issue(t, "Pull the lane", 3, nil)
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, url) values ('acme/api', 1, repeat('a', 40), 'open', $1, 'https://github.com/acme/api/pull/1')`, pulled)
	want := []string{c.issue(t, "Count the queue", 4, nil), c.issue(t, "Weigh the pool", 4, nil), c.issue(t, "Paint the gate", 5, nil)}
	slices.Sort(want)
	const state = `select count(*) || ' ' || coalesce(max(id), 0) || ' ' || (select count(*) from issues where closed_at is null) from events`
	before := c.value(t, state)
	st := c.step(t)
	if err := st.prepareCloses(t.Context(), newAPI(c.server.URL, mixAgentToken, 1)); err != nil {
		t.Fatal(err)
	}
	h := st.cfg.mixReplay.pools.closes
	if got := heldKeys(h); !slices.Equal(got, want) {
		t.Errorf("the run holds %v for its closes, want %v (the child is %s, the one with a pull request %s)", got, want, child, pulled)
	}
	rec := h.record
	if refused := map[string]int{"403 STATUS_WRITE_NOT_PERMITTED": 1}; rec.DryRuns != 4 || !maps.Equal(rec.LeftOut, refused) {
		t.Errorf("%d dry runs left out %v, want 4 and %v", rec.DryRuns, rec.LeftOut, refused)
	}
	if rec.Closed.Documents.N != 1 || rec.Closed.Documents.Max != 3 || rec.Held.Documents.N != 3 || rec.Held.Documents.Max != 5 || rec.Closed.OpenQuestions+rec.Held.OpenQuestions != 0 {
		t.Errorf("the record holds the closed issues %+v and the held ones %+v, want one of 3 documents, and three of at most 5", rec.Closed, rec.Held)
	}
	if after := c.value(t, state); after != before {
		t.Errorf("the dry runs moved the events and the open issues from %q to %q", before, after)
	}
}

// TestNoOtherWriteTakesAnIssueHeldForAClose: over many draws, and after the pools are read again,
// each held issue is drawn by one close, and no comment, claim or edit of a comment names a held
// issue or a comment on it. A write that drew a held issue goes to another one, so none is lost.
func TestNoOtherWriteTakesAnIssueHeldForAClose(t *testing.T) {
	t.Parallel()
	c := writeClosesCopy(t)
	c.closedBefore(t, c.issue(t, "Retire the relay", 3, nil), 3)
	for _, title := range []string{"Count the queue", "Weigh the pool", "Paint the gate"} {
		key := c.issue(t, title, 3, nil)
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", "", map[string]any{"body": "A session's comment.", "actor": sessionActor("ses-writer")})
	}
	const comment, claim, edit = "POST /api/v1/issues/{key}/comments", "POST /api/v1/issues/{key}/claim", "PATCH /api/v1/comments/{id}"
	st := c.step(t, comment, claim, edit)
	h, d := c.prepare(t, st)
	held := map[string]bool{}
	for _, key := range h.keys() {
		held[key] = true
		held[c.value(t, `select id::text from comments where issue_key = $1`, key)] = true
	}
	if len(held) != 6 {
		t.Fatalf("the run holds %v, want three issues with a comment each", h.keys())
	}
	r := rand.New(rand.NewPCG(3, 9))
	drawn, closed := map[string]int{}, map[string]int{}
	for i := range 1200 {
		if i == 600 {
			st.mix.refillTargets(t.Context(), c.url)
		}
		req, ok := d.draw(r)
		if !ok {
			continue
		}
		target := pathID(req.entry.Route, req.path)
		if req.closing != nil {
			closed[target]++
			continue
		}
		drawn[req.entry.Name]++
		if held[target] {
			t.Fatalf("draw %d is %s %s, a write to an issue held for a close", i, req.method, req.path)
		}
	}
	for _, mount := range []string{mixBoardMoveRoute, comment, claim, edit} {
		if drawn[mount] == 0 {
			t.Errorf("the draws are %v, want %s among them", drawn, mount)
		}
	}
	if keys := slices.Sorted(maps.Keys(closed)); !slices.Equal(keys, heldKeys(h)) || slices.Max(slices.Collect(maps.Values(closed))) != 1 {
		t.Errorf("the closes took %v, want each of %v once", closed, heldKeys(h))
	}
	s := st.mix.setup
	for _, key := range h.keys() {
		if to, moved := s.writeKey(setupEntry(t, s, comment), s.holes[comment][0], key, r); !moved || held[to] {
			t.Errorf("a comment that drew the held issue %s goes to %s (moved %t), want an issue that no close takes", key, to, moved)
		}
	}
	for _, target := range []mixTarget{{key: h.issues[0].key}, {id: h.issues[0].key}} {
		if !s.pools.heldForClose(target) || s.pools.heldForClose(mixTarget{id: "ED-1", key: "ED-1"}) {
			t.Errorf("heldForClose answers wrongly for %+v or for ED-1", target)
		}
	}
}

// TestASentCloseCountsOnlyWithItsEvent: each close is a PATCH that answers 200. The one in the
// window that names the status writes issue.closed once; one turned into a title change answers 200
// too, and the record shows no event of it. A close of the warm-up is sent and not recorded.
func TestASentCloseCountsOnlyWithItsEvent(t *testing.T) {
	t.Parallel()
	c := writeClosesCopy(t)
	c.closedBefore(t, c.issue(t, "Retire the relay", 3, nil), 3)
	for _, title := range []string{"Count the queue", "Weigh the pool", "Paint the gate"} {
		c.issue(t, title, 3, nil)
	}
	st := c.step(t)
	_, d := c.prepare(t, st)
	r := rand.New(rand.NewPCG(3, 9))
	var closes []mixRequest
	for range 100 {
		if req, ok := d.draw(r); ok && req.closing != nil {
			closes = append(closes, req)
		}
	}
	if len(closes) != 3 {
		t.Fatalf("100 draws give %d closes, want the three held", len(closes))
	}
	body, _ := closes[0].body.(map[string]any)
	if closes[0].method != http.MethodPatch || body["status"] != mixDoneStatus || body["title"] != nil {
		t.Fatalf("a close is %s %s with %v, want a PATCH to done", closes[0].method, closes[0].path, body)
	}
	retitled := maps.Clone(closes[1].body.(map[string]any))
	delete(retitled, "status")
	retitled["title"] = "Weigh the lane"
	closes[1].body = retitled
	client := newAPI(c.server.URL, mixAgentToken, 1)
	recs := newCollector[reqRec](8)
	for i, req := range closes {
		st.mix.send(t.Context(), client, req, i < 2, &requestLoad{recs: recs})
	}
	const events = `select count(*)::text from events where type = 'issue.closed' and issue_key = $1`
	for i, want := range []string{"1", "0", "1"} {
		if got := c.value(t, events, closes[i].closing.key); got != want {
			t.Errorf("request %d to close %s wrote %s issue.closed, want %s", i, closes[i].closing.key, got, want)
		}
	}
	rec := st.mix.closesRecord(c.url)
	if rec == nil || rec.EventsUnread != "" || len(rec.Sent) != 2 {
		t.Fatalf("the record of the closes is %+v, want the two of the window", rec)
	}
	for _, sent := range rec.Sent {
		want := 1
		if sent.Key == closes[1].closing.key {
			want = 0
		}
		if sent.Status != http.StatusOK || sent.Events != want || sent.closed() != (want == 1) || sent.Documents != 3 || sent.LatencyMs <= 0 {
			t.Errorf("the record holds %+v, want 200, 3 documents and %d events", sent, want)
		}
	}
	if unread := st.mix.closesRecord("postgres://127.0.0.1:1/absent"); unread.EventsUnread == "" {
		t.Error("a record whose events nobody could read says nothing of it")
	}
}

// TestACloseLikeOneWithAnOpenQuestionTakesOnlySuchAnIssue: the closed issue's question was open at
// its close, which withdrew it. The copy has one open issue with an open question, and the run needs
// three, so it stops before the window and names both numbers; with two more it holds the three. An
// answer that is neither a dry run's nor a refusal stops the run too.
func TestACloseLikeOneWithAnOpenQuestionTakesOnlySuchAnIssue(t *testing.T) {
	t.Parallel()
	c := writeClosesCopy(t)
	asked := c.issue(t, "Retire the relay", 1, nil)
	c.question(t, asked)
	c.closedBefore(t, asked, 3)
	client := newAPI(c.server.URL, mixAgentToken, 1)
	err := c.step(t).prepareCloses(t.Context(), client)
	if err == nil || !strings.Contains(err.Error(), "needs 3 issues to close and found 1") || !strings.Contains(err.Error(), "with an open question") {
		t.Fatalf("with one open issue to close the run answers %v, want a refusal that names 3 and 1", err)
	}
	want := []string{"ED-1"}
	for _, title := range []string{"Count the queue", "Weigh the pool"} {
		key := c.issue(t, title, 1, nil)
		c.question(t, key)
		want = append(want, key)
	}
	slices.Sort(want)
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "broken", http.StatusInternalServerError) }))
	t.Cleanup(broken.Close)
	if err := c.step(t).prepareCloses(t.Context(), newAPI(broken.URL, mixAgentToken, 1)); err == nil || !strings.Contains(err.Error(), "answered 500") {
		t.Errorf("with a server that answers 500 the run answers %v, want a refusal that names the 500", err)
	}
	st := c.step(t)
	if err := st.prepareCloses(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	h := st.cfg.mixReplay.pools.closes
	if got := heldKeys(h); !slices.Equal(got, want) || h.record.Closed.OpenQuestions != 1 || h.record.Held.OpenQuestions != 3 {
		t.Errorf("the run holds %v (%d with an open question, like %d closed ones), want %v", got, h.record.Held.OpenQuestions, h.record.Closed.OpenQuestions, want)
	}
}
