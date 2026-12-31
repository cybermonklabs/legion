package main

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func TestRosterAuthorsNarrowTheCopyPoolsAndSendAsTheItemsOwnSessions(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute("PATCH /api/v1/comments/{id}", "session", landing), targetRoute("POST /api/v1/results/{id}/retract", "session", landing)}, Sessions: mixSessions{Day: mixSessionStat{Peak: 3}}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}
	options := mixReplayOptions{rate: 1, sessions: 1, registered: 2.0 / 3, hour: mixHourDay, rngSeed: 7}
	s, err := planMixSetup(options, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	authors, err := loadRosterAuthors(ctx, conn, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(authors.RegisteredIDs) != 2 || !slices.Contains(authors.RegisteredIDs, "ses-writer") || authors.RequiredAuthorSessions != 3 {
		t.Fatalf("registered authors: %+v", authors)
	}
	s.opt.rosterIDs = slices.Concat(authors.RegisteredIDs, []string{"added-reader"})
	pools, err := loadMixPools(ctx, c.url, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, pool := range pools.targets {
		for _, target := range pool.held {
			if target.session != "" && !slices.Contains(authors.RegisteredIDs, target.session) {
				t.Fatalf("pool kept an unregistered author: %+v", target)
			}
		}
	}
	s, err = planMixSetup(s.opt, doc, "", rec, "", pools)
	if err != nil {
		t.Fatal(err)
	}
	mr := newMixRun(s, newLogger("test", io.Discard))
	d := newMixDrawer(s, s.sessionIDs(), 7159, func() int64 { return 1 })
	rng := rand.New(rand.NewPCG(3, 9))
	var sent int
	for range 10 {
		req, held := d.draw(rng)
		if !held {
			continue
		}
		if actor, _ := req.body.(map[string]any)["actor"].(map[string]any); !slices.Contains(authors.RegisteredIDs, fmt.Sprint(actor["id"])) {
			t.Fatalf("%s %s is sent as %v, want one of the registered %v", req.method, req.path, actor, authors.RegisteredIDs)
		}
		mr.sessionTraffic.plan(req)
		if status := c.send(t, mr, req); status/100 != 2 {
			t.Fatalf("%s %s answered %d", req.method, req.path, status)
		}
		sent++
	}
	traffic := mr.sessionTraffic.record()
	if sent == 0 || traffic.Writes.Registered != int64(sent) || traffic.Writes.Added != 0 || traffic.Writes.Unknown != 0 {
		t.Fatalf("sent %d writes: %+v", sent, traffic)
	}
}

func TestAnAskIsEditedAsARegisteredAuthorAlone(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/asks", "", map[string]any{"question": "Which lane runs first?", "urgency": "low",
		"options": []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}, "actor": sessionActor("ses-added")})
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute(editAskMount, "session", landing)}, Sessions: mixSessions{Day: mixSessionStat{Peak: 2}}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, registered: 0.5, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	authors, err := loadRosterAuthors(ctx, conn, s)
	if err != nil || !slices.Equal(authors.RegisteredIDs, []string{"ses-writer"}) || authors.RequiredAuthorSessions != 2 {
		t.Fatalf("the roster registers %+v (%v), want ses-writer, who asked the most open questions of the two sessions", authors, err)
	}
	s.opt.rosterIDs = []string{"ses-writer", "ses-added"}
	pools, err := loadMixPools(ctx, c.url, s)
	if err != nil {
		t.Fatal(err)
	}
	var held int
	for _, pool := range pools.targets {
		for _, target := range pool.held {
			if held++; target.session != "ses-writer" {
				t.Errorf("an ask of %q stays in the pool, so its edit is sent as a session that the listener does not hold", target.session)
			}
		}
	}
	if held == 0 {
		t.Error("the pool holds no ask of the registered session")
	}
}

func TestAPoolKeepsEveryAuthorWhereNoWriteGoesOutAsOne(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	route := targetRoute(editAskMount, "session", landing)
	route.Peers.Credentials = map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1000}}
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{route}, Sessions: mixSessions{Day: mixSessionStat{Peak: 2}}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, registered: 0.5, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	s.opt.rosterIDs = []string{mixBrokerSession, "ses-writer"}
	pools, err := loadMixPools(context.Background(), c.url, s)
	if err != nil {
		t.Fatal(err)
	}
	if s, err = planMixSetup(s.opt, doc, "", rec, "", pools); err != nil {
		t.Fatal(err)
	}
	d := newMixDrawer(s, s.sessionIDs(), 7159, func() int64 { return 1 })
	req, held := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !held || req.namedSender(req.body) != mixBrokerSession {
		t.Fatalf("the edit of an ask under a broker token is held %t and sent as %q, want %q to edit an ask of ses-writer, whom the listener does not hold", held, req.namedSender(req.body), mixBrokerSession)
	}
}
