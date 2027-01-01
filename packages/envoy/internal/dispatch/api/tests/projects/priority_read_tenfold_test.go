//go:build !race && testhooks

package projects_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const tenfold = 10

// TestThePrioritiesReadAtTenTimesTheMembers times both forms of the read on the corpus at ten
// times its issues, members and pairs: as seeded, with the newest events of the largest priority's
// members in one hour, and with those of every member in one hour, the most rows of the newest hour
// that the read can take the newest time from (priorityReadQuery's newest_by_project). Each answer
// is the walk's, byte for byte.
//
// The limits are for a cache that holds the heap of issues, where the read visits the page of every
// open issue in flight. So the test prints shared_buffers beside the size of that heap before each
// state's reads, and fails there where the setting is the smaller.
func TestThePrioritiesReadAtTenTimesTheMembers(t *testing.T) {
	// Not parallel: the wall-clock gate measures unloaded request latency.
	requireHeavyPrioritiesFixture(t, "the corpus of production's counts at ten times its members")
	database := withJITOff(t, storetest.OpenFrom(t, "the priorities corpus at ten times the members", func(url string) error {
		return writePrioritiesReadCorpus(t, url, tenfold, func(database *store.Store, _ int) {
			var issues, members, pairs int
			if err := database.Pool.QueryRow(t.Context(), `
				select (select count(*) from issues), count(distinct m.issue_key), count(*)
				from priority_members m join priority_nodes p on p.id = m.priority_id
				where p.kind = 'priority' and p.state = 'live'`).Scan(&issues, &members, &pairs); err != nil {
				t.Fatalf("read the tenfold corpus census: %v", err)
			}
			t.Logf("tenfold corpus: %d issues, %d members, %d member pairs", issues, members, pairs)
			if issues != tenfold*readCorpusIssues || members != tenfold*readCorpusAdvancing || pairs != tenfold*readCorpusPairs {
				t.Fatalf("tenfold corpus holds (%d issues, %d members, %d pairs), want (%d, %d, %d)",
					issues, members, pairs, tenfold*readCorpusIssues, tenfold*readCorpusAdvancing, tenfold*readCorpusPairs)
			}
		})
	}))
	requireTenfoldReads(t, database, "the seed", 60*time.Millisecond, 30*time.Millisecond)

	for _, burst := range []struct {
		name, members string
		issues        int
		full, summary time.Duration
	}{
		{
			"the largest priority's members in one hour",
			`m.priority_id = (select l.priority_id from priority_members l join priority_nodes p on p.id = l.priority_id
				where p.kind = 'priority' and p.state = 'live' group by l.priority_id order by count(*) desc, l.priority_id limit 1)`,
			tenfold * readCorpusLargestPriority, 60 * time.Millisecond, 30 * time.Millisecond,
		},
		{"every member in one hour", `true`, tenfold * readCorpusAdvancing, 300 * time.Millisecond, 300 * time.Millisecond},
	} {
		moveNewestEventsIntoOneHour(t, database, burst.name, burst.members, burst.issues)
		requireTenfoldReads(t, database, burst.name+", before a vacuum", burst.full, burst.summary)
		apitest.SettleSpeedCorpus(t, database)
		requireTenfoldReads(t, database, burst.name+", after a vacuum", burst.full, burst.summary)
	}
}

func moveNewestEventsIntoOneHour(t *testing.T, database *store.Store, name, members string, want int) {
	t.Helper()
	ctx := t.Context()
	var moved, inTheHour int
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			with target as materialized (
				select distinct m.issue_key from priority_members m where `+members+`
			), hour as materialized (
				select max(newest_event_hour) + interval '1 hour' as start from priority_members
			), moved as (
				update issues i set last_event_at = hour.start + interval '1 microsecond' * (abs(hashtext(i.key)::bigint) % 3600000000)
				from target, hour
				where i.key = target.issue_key and i.last_event_at_seq = i.last_seq
				returning 1
			)
			select count(*) from moved`).Scan(&moved)
	}); err != nil {
		t.Fatalf("%s: move the newest events: %v", name, err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze issues, priority_members"); err != nil {
		t.Fatalf("%s: analyze the moved rows: %v", name, err)
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(distinct issue_key) from priority_members
		where newest_event_hour = (select max(newest_event_hour) from priority_members)`).Scan(&inTheHour); err != nil {
		t.Fatalf("%s: count the members of the newest hour: %v", name, err)
	}
	if moved != want || inTheHour != want {
		t.Fatalf("%s: %d issues moved and %d are in the newest hour of priority_members, want %d", name, moved, inTheHour, want)
	}
}

func requireIssuesFitTheCache(t *testing.T, database *store.Store, state string) {
	t.Helper()
	var cache, heap string
	var fits bool
	if err := database.Pool.QueryRow(t.Context(), `
		select current_setting('shared_buffers'), pg_size_pretty(pg_relation_size('issues')),
		       pg_relation_size('issues') <= pg_size_bytes(current_setting('shared_buffers'))`).Scan(&cache, &heap, &fits); err != nil {
		t.Fatalf("read shared_buffers and the size of issues: %v", err)
	}
	fmt.Printf("priorities-tenfold: state=%q shared_buffers=%s issues=%q\n", state, cache, heap)
	if !fits {
		t.Fatalf("shared_buffers is %s and the heap of issues is %s with %s: the limits are for a server whose cache holds that table, so set shared_buffers above it",
			cache, heap, state)
	}
}

func requireTenfoldReads(t *testing.T, database *store.Store, state string, full, summary time.Duration) {
	t.Helper()
	requireIssuesFitTheCache(t, database, state)
	walked := make(map[bool][]byte, len(prioritiesReadForms))
	for _, form := range prioritiesReadForms {
		walked[form.summary] = walkedPrioritiesBytes(t, database, []string{}, form.summary)
	}
	for _, plan := range prioritiesReadPlans {
		t.Run(state+"/"+plan.name, func(t *testing.T) {
			served := newPrioritiesReadServer(t, database, plan)
			for _, form := range prioritiesReadForms {
				t.Run(form.name, func(t *testing.T) {
					target := form.Target(nil)
					answer, request := served.warm(t, target)
					statements := request.own
					stored := storedPrioritiesText(form.summary)
					if !slices.ContainsFunc(statements, func(s prioritiesReadStatement) bool { return s.Sql == stored }) {
						t.Fatalf("%s sends no statement over the stored membership and its fields", form.called)
					}
					if got, want := testserver.ListRead(t, served.handler, target, apitest.ListReadOptions{}).Body.Bytes(), walked[form.summary]; !bytes.Equal(got, want) {
						t.Fatalf("%s answers %d bytes over the stored membership and %d over the walk: %s", form.called, len(got), len(want), apitest.BodyDifference(string(got), string(want)))
					}
					if faults := readCorpusAnswerFaultsAt(apitest.DecodeBody[displaymodel.Priorities](t, answer), form.summary, tenfold); len(faults) > 0 {
						t.Fatalf("%s differs from the tenfold corpus's answer: %s", form.called, strings.Join(faults, "; "))
					}
					reads := make([]time.Duration, prioritiesReadReads)
					for i := range reads {
						reads[i] = served.Read(t, target)
					}
					served.requirePlansRun(t, statements, prioritiesReadWarmReads+len(reads))
					slices.Sort(reads)
					p50, p90 := nearestRank(reads, 0.5), nearestRank(reads, prioritiesReadQuantile)
					limit := full
					if form.summary {
						limit = summary
					}
					var buffers float64
					for _, statement := range statements {
						reading := served.explain(t, statement)
						buffers += reading.buffers()
						t.Logf("%s: %.0f shared buffers (hit %.0f, read %.0f)\n%s", statement.name, reading.buffers(), reading.hit, reading.read, indentPlan(reading.text))
					}
					fmt.Printf("priorities-tenfold: state=%q form=%s plan=%s p50=%.1fms p90=%.1fms limit=%s buffers=%.0f\n",
						state, form.name, plan.name, readMilliseconds(p50), readMilliseconds(p90), limit, buffers)
					if p90 > limit {
						t.Errorf("%s under %s with %s: p90 %s exceeds %s", form.called, plan.called, state, p90, limit)
					}
				})
			}
		})
	}
}
