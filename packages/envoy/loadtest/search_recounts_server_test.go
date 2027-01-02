package main

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheDailyRecountIsReadAsTheServerRunsIt: on a Postgres that keeps pg_stat_statements, the server's
// first count of the search upkeep leaves no statement that the lists of the recounts name. Then the
// server's own daily recount runs: each text of its list names a statement that Postgres kept of it, and
// the lines that it logs give one recount with its start and its end.
func TestTheDailyRecountIsReadAsTheServerRunsIt(t *testing.T) {
	database := storetest.Open(t)
	ctx, stop := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	t.Cleanup(func() { stop(); running.Wait() })
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create extension if not exists ` + pgStatementsExtension)
	exec(`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	exec(`insert into projects (key, name, next_number, default_assignee) values ('RCT', 'Recount fixture', 2, 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('RCT-1', 'RCT', 1, 'An issue to count', 'triage', '{"kind":"user","id":"alice"}'::jsonb, $1)`, rank.Between("", ""))
	db, err := openPGStats(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	kept := func() []pgStatementReading {
		t.Helper()
		statements, err := db.windowStatements(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return statements
	}

	leases := storetest.RawLeases(t, database.Pool)
	running.Go(func() {
		upkeep.Run(ctx, upkeep.Config{Leases: leases, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	})
	testwait.Eventually(t, "the search upkeep's first count to end", func() bool {
		return requireUpkeepCounted(ctx, database.Pool) == nil
	})
	if r := recountStatementsIn(nil, kept()); len(r.Coverage)+len(r.Upkeep) != 0 {
		t.Errorf("before the recount ran, the lists name %+v", r)
	}

	var logged logtest.Buffer
	serving := make(chan struct{})
	close(serving)
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	upkeepClock := clocktest.New(time.Now())
	running.Go(func() {
		embedqueue.RunUpkeepRecount(ctx, embedqueue.CountsDeps{Store: database, Serving: serving, Clock: upkeepClock, Logger: logger})
	})
	upkeepClock.AwaitArmed(t, "the daily recount to wait for its first time", 1)
	upkeepClock.Advance(24 * time.Hour)
	logtest.AwaitLogged(t, &logged, "the daily recount to end", "upkeep recounted")

	r := recountStatementsIn(nil, kept())
	for _, text := range upkeepRecountTexts {
		if !slices.ContainsFunc(r.Upkeep, func(s rankedStatement) bool { return text.MatchString(s.Query) && s.CallsIncrease > 0 }) {
			t.Errorf("the search upkeep's recount ran no statement that begins as %s; it kept %+v", text, r.Upkeep)
		}
	}

	now := time.Now()
	window := reportWindow{From: now.Add(-time.Hour), To: now.Add(time.Hour)}
	lines := &requestLines{byFamily: map[routeFamily][]int64{}, window: window, pod: "dispatch-a"}
	if err := lines.read(strings.NewReader(logged.String())); err != nil {
		t.Fatal(err)
	}
	if passes := lines.upkeepRecountsIn(window).Passes; lines.recountUnread != "" || len(passes) != 1 || passes[0].Start == nil || passes[0].End == nil || passes[0].Error != "" {
		t.Errorf("the lines of the daily recount read as %+v (%s), want one recount with a start and an end:\n%s", passes, lines.recountUnread, logged.String())
	}
}
