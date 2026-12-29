package main

import (
	"context"
	"io"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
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
