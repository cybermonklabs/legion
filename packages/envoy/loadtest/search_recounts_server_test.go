package main

import (
	"context"
	"io"
	"log/slog"
	"regexp"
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

// TestTheRecountsAreReadAsTheServerRunsThem: on a Postgres that keeps pg_stat_statements, the server's
// first count of the search upkeep leaves no statement that the lists of its two recounts name. Then the
// server's own recounts run: each text of the lists names a statement that Postgres kept of them, and the
// lines that the daily one logs give one recount with its start and its end.
func TestTheRecountsAreReadAsTheServerRunsThem(t *testing.T) {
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
		t.Errorf("before either recount ran, its list names %+v", r)
	}

	exec(`delete from search_coverage_issues`)
	var logged logtest.Buffer
	serving := make(chan struct{})
	close(serving)
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	coverageClock, upkeepClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	running.Go(func() {
		embedqueue.RunCounts(ctx, embedqueue.CountsDeps{Store: database, Serving: serving, Clock: coverageClock, Logger: logger})
	})
	running.Go(func() {
		embedqueue.RunUpkeepRecount(ctx, embedqueue.CountsDeps{Store: database, Serving: serving, Clock: upkeepClock, Logger: logger})
	})
	upkeepClock.AwaitArmed(t, "the daily recount to wait for its first time", 1)
	upkeepClock.Advance(24 * time.Hour)
	logtest.AwaitLogged(t, &logged, "both recounts to end", "coverage counts recounted", "upkeep recounted")

	r := recountStatementsIn(nil, kept())
	for _, recount := range []struct {
		name       string
		texts      []*regexp.Regexp
		statements []rankedStatement
	}{{"the coverage counts", coverageRecountTexts, r.Coverage}, {"the search upkeep", upkeepRecountTexts, r.Upkeep}} {
		for _, text := range recount.texts {
			if !slices.ContainsFunc(recount.statements, func(s rankedStatement) bool { return text.MatchString(s.Query) && s.CallsIncrease > 0 }) {
				t.Errorf("the recount of %s ran no statement that begins as %s; it kept %+v", recount.name, text, recount.statements)
			}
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
