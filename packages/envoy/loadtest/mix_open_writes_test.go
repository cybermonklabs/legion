package main

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheWritesAClosedIssueRefusesAreMixOpenIssueWrites: of the writes of an issue whose key the
// replay draws (each write of an issue it has a body for, but those a target pool draws, which
// hold open issues of their own), the server refuses 409 ISSUE_CLOSED on a closed issue those
// mixOpenIssueWrites lists and no other, each sent as the replay sends it, by a person and by a
// session; each write it lists lands 2xx on an open issue from the writer the closed one refused.
func TestTheWritesAClosedIssueRefusesAreMixOpenIssueWrites(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	copyTestPost(t, handler, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Closed writes"}`, traceProject))
	for _, title := range []string{"Closed", "Open"} {
		copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":%q,"spec":"# Spec\n\nText.\n"}`, traceProject, title))
	}
	closed, open := traceProject+"-1", traceProject+"-2"
	editTestOK(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, "alice", map[string]any{"status": "done"})
	setup := mixTestSetup(t, mixReplayOptions{})
	refused := map[string]bool{}
	checked := 0
	for _, mount := range sortedKeys(mixBodyGens) {
		method, pattern, _ := strings.Cut(mount, " ")
		_, pooled := mixTargetSpecs[mount]
		if resolver, _ := holeResolver(pattern, "key"); pooled || !slices.Contains(routeHoles(pattern), "key") || resolver != resolveIssue {
			continue
		}
		checked++
		route := dispatchapi.MountedRoute{Method: method, Pattern: pattern}
		send := func(key, session string) *httptest.ResponseRecorder {
			path := strings.NewReplacer("{key}", key, "{phase}", seedHandoffPhases[0]).Replace(pattern)
			return sendAsTheReplay(t, t.Context(), handler, traceWrite(t, setup, route, path, session))
		}
		for _, session := range []string{"", writeSession(mount, traceSession, closed, accesslog.KindSharedToken)} {
			answer := send(closed, session)
			if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), "ISSUE_CLOSED") {
				continue
			}
			refused[mount] = true
			if landed := send(open, writeSession(mount, traceSession, open, accesslog.KindSharedToken)); session != "" && landed.Code/100 != 2 {
				t.Errorf("%s from %s, refused on closed %s, answered %d on open %s: %.300s", mount, session, closed, landed.Code, open, landed.Body.String())
			}
			if landed := send(open, ""); session == "" && landed.Code/100 != 2 {
				t.Errorf("%s from a person, refused on closed %s, answered %d on open %s: %.300s", mount, closed, landed.Code, open, landed.Body.String())
			}
		}
	}
	if checked == 0 {
		t.Fatal("UNKNOWN: the replay draws the key of no write of an issue")
	}
	for _, mount := range sortedKeys(refused) {
		if !mixOpenIssueWrites[mount] {
			t.Errorf("a closed issue refuses %s 409 ISSUE_CLOSED, and mixOpenIssueWrites leaves it out", mount)
		}
	}
	for _, mount := range sortedKeys(mixOpenIssueWrites) {
		if !refused[mount] {
			t.Errorf("mixOpenIssueWrites holds %s, which a closed issue does not refuse 409 ISSUE_CLOSED", mount)
		}
	}
}

// TestTheReplaysWritesAClosedIssueRefusesLandOnOpenIssues: on a copy where half the issues the
// day's asks, handoffs and title changes named are closed, each of those writes the replay draws
// on a closed issue goes to an open issue of its project in its place, and lands 2xx.
func TestTheReplaysWritesAClosedIssueRefusesLandOnOpenIssues(t *testing.T) {
	t.Parallel()
	database, handler, keys := copyWithIssues(t, 6)
	closed := map[string]bool{}
	for i, key := range keys {
		if _, err := database.Pool.Exec(t.Context(), `insert into handoffs (issue_key, phase, version, body, author) values ($1, 'planner', 1, '{}', '{}')`, key); err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			editTestOK(t, handler, http.MethodPatch, "/api/v1/issues/"+key, "alice", map[string]any{"status": "done"})
			closed[key] = true
		}
	}
	const (
		asks     = "POST /api/v1/issues/{key}/asks"
		handoffs = "POST /api/v1/issues/{key}/handoffs/{phase}"
		titles   = "PATCH /api/v1/issues/{key}"
	)
	var routes []mixRoute
	for _, mount := range []string{asks, handoffs, titles} {
		method, pattern, _ := strings.Cut(mount, " ")
		route := readRoute(method, pattern, 2*mixRefuseAbove, spreadOf("key", keys))
		route.Kind = kindWrite
		routes = append(routes, route)
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: routes}
	s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: len(keys)}}})
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(9, 21))
	moved := map[string]int{}
	for range 150 {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatalf("the replay drew no issue for %s", req.entry.Name)
		}
		key := strings.Split(req.path, "/")[4]
		if closed[key] {
			t.Fatalf("%s %s names closed %s (drawn for %v)", req.method, req.path, key, req.sources)
		}
		if closed[req.sources[0]] {
			moved[req.entry.Name]++
		}
		if answer := sendAsTheReplay(t, t.Context(), handler, req); answer.Code/100 != 2 {
			t.Fatalf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
		}
	}
	for _, name := range []string{asks, handoffs, titles} {
		if moved[name] == 0 {
			t.Errorf("the replay drew no %s on a closed issue of the day, so the test shows nothing of its move to an open one", name)
		}
	}
}
