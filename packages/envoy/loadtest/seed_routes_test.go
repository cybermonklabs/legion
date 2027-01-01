package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// TestNoSessionsFirstWriteMovesTheCountOfRoutesWithNoHolder holds the seed's routes to one count of
// route_status=no_holder before and after the sessions of a step first write. While a project is
// private, Dispatch answers no_holder for a route to a session that it has no record of, and a
// session's first write makes the record. The seed signs each route as the session it names, so the
// record stands before the step. The control is a route that another session signs: its issue is in the
// list until the session it names writes.
func TestNoSessionsFirstWriteMovesTheCountOfRoutesWithNoHolder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const seeded = 3
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		var live []listenerwire.SessionInfo
		for i := range seeded + 1 {
			live = append(live, listenerwire.SessionInfo{SessionID: sessionID(i), State: listenerwire.SessionLive, LastSeen: time.Now().UnixMilli()})
		}
		_ = json.NewEncoder(w).Encode(live)
	}))
	t.Cleanup(listener.Close)
	db := storetest.Open(t)
	a := newAPI(startIssueListDispatch(t, db.Pool.Config().ConnString(), "ENVOY_URL="+listener.URL), issueListAgentToken, 4)
	must := func(what string, res callResult) callResult {
		t.Helper()
		if !res.ok() {
			t.Fatalf("%s: %d %s %v", what, res.status, trunc(res.body), res.err)
		}
		return res
	}
	for _, key := range []string{"LGA", "HIDDEN"} {
		must("create "+key, a.callRetry(ctx, "POST", "/api/v2/projects", who{person: seedPerson}, map[string]any{"key": key, "name": key}))
	}
	if _, err := db.Pool.Exec(ctx, "update projects set visibility = 'private' where key = 'HIDDEN'"); err != nil {
		t.Fatal(err)
	}
	issues := make([]seedIssue, seeded+1)
	for n := range issues {
		is, err := seedIssueWith(ctx, a, "ses-seed-0", "LGA", 0, n, 0)
		if err != nil {
			t.Fatal(err)
		}
		issues[n] = is
	}
	if err := routeIssues(ctx, a, issues[:seeded], 2); err != nil {
		t.Fatal(err)
	}
	control := issues[seeded].Key
	must("route the control", a.callRetry(ctx, "PATCH", "/api/v2/issues/"+control, who{}, map[string]any{"route": "session:" + sessionID(seeded), "actor": sessionActor("ses-seed")}))
	tokens, err := mintTokens(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	withNoHolder := func() string {
		t.Helper()
		var listed []struct {
			Key string `json:"key"`
		}
		res := must("read the list", a.callRetry(ctx, "GET", "/api/v1/issues?route_status=no_holder", who{token: tokens[routePerson(0)]}, nil))
		if err := json.Unmarshal(res.body, &listed); err != nil {
			t.Fatalf("decode the list: %v: %s", err, trunc(res.body))
		}
		keys := []string{}
		for _, is := range listed {
			keys = append(keys, is.Key)
		}
		return fmt.Sprint(keys)
	}
	if got, want := withNoHolder(), fmt.Sprint([]string{control}); got != want {
		t.Errorf("before the sessions write, the issues with no holder are %s, want the control alone, %s", got, want)
	}
	for i, is := range issues {
		must("write as "+sessionID(i), a.callRetry(ctx, "POST", "/api/v2/issues/"+is.Key+"/comments", who{}, map[string]any{"body": "a first write", "actor": sessionActor(sessionID(i))}))
	}
	if got := withNoHolder(); got != "[]" {
		t.Errorf("once each session has written, the issues with no holder are %s, want none", got)
	}
}
