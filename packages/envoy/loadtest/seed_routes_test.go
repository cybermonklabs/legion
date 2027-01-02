package main

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/testnatsstream"
)

func startSessionsOnNATS(t *testing.T, sessions ...string) (dispatchEnv []string) {
	t.Helper()
	const machine = "loadtest"
	_, url := testnats.Start(t)
	if _, err := testnatsstream.Provision([]string{url}, testnatsstream.Settings{}); err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	conn := testnats.Connect(t, url)
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: native.PresenceBucket})
	for _, id := range sessions {
		record := native.Presence{SessionID: id, MachineID: machine, Host: machine, Dir: "/work/" + id, Title: id, Capabilities: []string{}}
		if _, err := presence.Write(testwait.Context(t), conn, id, record); err != nil {
			t.Fatalf("write the presence of %s: %v", id, err)
		}
	}
	noHolder := envoytest.New(t).RoleRequests(nil)
	if _, err := conn.Subscribe(native.RoleServicePrefix+native.RoleHoldersVerb+".>", func(request *nats.Msg) {
		answer, err := noHolder.Holders(testwait.Context(t), "", request.Data)
		if err == nil {
			err = request.RespondMsg(&nats.Msg{Data: answer.Body, Header: answer.Headers})
		}
		if err != nil {
			t.Errorf("answer who holds the roles: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	rolesOfSessions, err := native.DispatchEndpointSubject(native.DispatchEndpointSessionsRoles, machine)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Subscribe(rolesOfSessions, func(request *nats.Msg) {
		asked, err := listenerwire.DecodeSessionsRolesRequest(request.Data)
		if err != nil {
			t.Errorf("read the question which roles the sessions hold: %v", err)
			return
		}
		answer, err := json.Marshal(listenerwire.SessionsRolesAnswer{
			RequestID: asked.RequestID, Outcome: listenerwire.DispatchOutcomeRoles,
			Registered: []listenerwire.SessionRoles{}, Unregistered: []listenerwire.UnregisteredSession{},
		})
		if err == nil {
			err = request.Respond(answer)
		}
		if err != nil {
			t.Errorf("answer which roles the sessions hold: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return []string{"DISPATCH_NATS_DISABLED=", "NATS_URLS=" + url, "ENVOY_MACHINE_ID=" + machine}
}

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
	live := make([]string, seeded+1)
	for i := range live {
		live[i] = sessionID(i)
	}
	db := storetest.Open(t)
	a := newAPI(startIssueListDispatch(t, db.Pool.Config().ConnString(), startSessionsOnNATS(t, live...)...), issueListAgentToken, 4)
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
