//go:build !race && testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var priorityMembersReadIndexes = []string{
	"priority_members_open", "priority_members_closed", "priority_members_newest",
	"priority_members_unpaired", "priority_members_origins",
}

// TestNoIndexOfPriorityMembersCoversAColumnEachEventWrites holds each index of priority_members, in
// its keys, its included columns and its predicate (indexCoveredColumns), to naming none of the
// three columns that each event of a member issue writes on each of its rows
// (issues_priority_members_pair), which are those of appendWrittenIssueColumns that the table has: an
// index that names one leaves no such update heap-only, and each index of the table whose predicate the
// new row meets, that one included, then takes an entry at each event.
//
// Negative controls: an index whose predicate alone names last_seq, and the index of a unique
// constraint that names it, fail the check.
func TestNoIndexOfPriorityMembersCoversAColumnEachEventWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	eventWritten := func(q core.QueryerForTest, index string) []string {
		return slices.DeleteFunc(indexCoveredColumns(t, q, index), func(column string) bool {
			return !slices.Contains(appendWrittenIssueColumns, column)
		})
	}
	rows, err := database.Pool.Query(ctx, `select indexrelid::regclass::text from pg_index where indrelid = 'priority_members'::regclass order by 1`)
	if err != nil {
		t.Fatalf("read the indexes of priority_members: %v", err)
	}
	indexes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the indexes of priority_members: %v", err)
	}
	for _, index := range priorityMembersReadIndexes {
		if !slices.Contains(indexes, index) {
			t.Errorf("priority_members has the indexes %v, want %s among them", indexes, index)
		}
	}
	for _, index := range indexes {
		if columns := eventWritten(database.Pool, index); len(columns) > 0 {
			t.Errorf("%s covers %v, which each event of a member issue writes, so no update of a row at an event is heap-only", index, columns)
		}
	}

	requireControl := func(control string) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, control); err != nil {
			t.Fatalf("%s: %v", control, err)
		}
		if columns := eventWritten(tx, "covers_last_seq"); !slices.Equal(columns, []string{"last_seq"}) {
			t.Errorf("the control `%s` covers %v of the columns, want last_seq", control, columns)
		}
	}
	requireControl(`create index covers_last_seq on priority_members (priority_id) where last_seq > 0`)
	requireControl(`alter table priority_members add constraint covers_last_seq unique (priority_id, issue_key, last_seq)`)
}

// TestAnotherEventInTheHourOfTheNewestIsAHeapOnlyUpdateOfTheMember appends to one member issue at
// times of its own, by its own update of the three columns of issues that an event append writes and
// priority_members copies, and reads from Postgres whether the update of its row of priority_members
// was heap-only: it is for an event in the hour of the one before, which moves no indexed column, and
// it is not for the first event of an hour, which moves newest_event_hour.
func TestAnotherEventInTheHourOfTheNewestIsAHeapOnlyUpdateOfTheMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	apitest.CreateTestPriority(t, handler, map[string]any{"id": "storage", "title": "Storage", "description": "Why."}, "alice")
	issue := apitest.SeedPriorityIssue(t, handler, "CORE", "A member issue", "in_progress", "", []string{"storage"})

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	updates := func() (heapOnly, all int) {
		if err := tx.QueryRow(ctx, `select n_tup_hot_upd, n_tup_upd from pg_stat_xact_user_tables where relid = 'priority_members'::regclass`).Scan(&heapOnly, &all); err != nil {
			t.Fatalf("read the updates of priority_members: %v", err)
		}
		return heapOnly, all
	}
	appendAt := func(name, stamp string) {
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `update issues set last_seq = last_seq + 1, last_event_at = $2, last_event_at_seq = last_seq + 1 where key = $1`, issue, at); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
			t.Fatalf("%s: run the deferred triggers: %v", name, err)
		}
	}
	appendAt("an event of a fixed hour, whatever the hour of the test", "2020-01-01T00:00:00Z")
	for _, event := range []struct {
		name, at string
		heapOnly int
	}{
		{"the first event of an hour", "2027-03-01T10:00:00Z", 0},
		{"an event at the end of that hour", "2027-03-01T10:59:59.999999Z", 1},
		{"another event at the same time", "2027-03-01T10:59:59.999999Z", 1},
		{"the first event of the next hour", "2027-03-01T11:00:00Z", 0},
	} {
		heapOnlyBefore, allBefore := updates()
		appendAt(event.name, event.at)
		heapOnly, all := updates()
		if all-allBefore != 1 {
			t.Fatalf("%s updated priority_members %d times, want once", event.name, all-allBefore)
		}
		if got := heapOnly - heapOnlyBefore; got != event.heapOnly {
			t.Errorf("%s made %d heap-only updates of priority_members, want %d", event.name, got, event.heapOnly)
		}
	}
}

// TestThePrioritiesReadCountsPriorityMembersThroughItsPartialIndexes holds the two statements over
// the stored membership and its fields (priorityReadQuery, prioritySummaryQuery) to reading
// priority_members through priorityMembersReadIndexes alone, each read under one live priority.
// Postgres reads a partial index only for a query whose conditions imply its predicate, so a
// condition of the read that stops implying its index's predicate, as a change to
// model.IssueStatusesParked that priority_members_origins does not follow would, turns that part
// into a read of every row of the priority, which the plans of the corpus at ten times its members
// show in time (TestThePrioritiesReadAtTenTimesTheMembers) and which a build Job alone runs.
//
// On the small fixture of TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite, each
// statement is planned with sequential scans off, under the generic plan a prepared statement
// settles on (explaintest.AnalyzedGenericPlan) and under the plan made for its
// values (explaintest.AnalyzedPlanUnder), with no project named and with one. The fixture's
// priority_members is one page, which the planner reads whole with sequential scans on whatever
// indexes exist, so with them off the plan shows which index each part's conditions reach. Every
// read of priority_members must be an index scan of one of priorityMembersReadIndexes whose Index
// Cond names priority_id, and the two statements must read each of them.
//
// Negative control: a statement that reads every row of the live priorities fails the check.
func TestThePrioritiesReadCountsPriorityMembersThroughItsPartialIndexes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	seedSmallPriorityWriteFixture(t, handler, database)
	apitest.SettleSpeedCorpus(t, database)
	ctx := context.Background()
	ids := livePriorityIDs(t, database)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	read := map[string]bool{}
	for textNumber, text := range []struct {
		name, sql string
		control   bool
	}{
		{"priorityReadQuery", api.PriorityReadQueryForTest, false},
		{"prioritySummaryQuery", api.PrioritySummaryQueryForTest, false},
		{"a read of every row of the live priorities", `select count(*) from priority_members m where m.priority_id = any($1::text[]) and ` + api.PriorityProjectFilterOnForTest("m"), true},
	} {
		for scopeNumber, projects := range [][]string{{}, {"CORE"}} {
			arguments := []any{ids, projects}
			parameters, literals := benchtime.PreparedArguments(t, text.name, arguments...)
			for _, plan := range []struct {
				name string
				plan json.RawMessage
			}{
				{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection,
					fmt.Sprintf("members_indexes_%d_%d", textNumber, scopeNumber), text.sql, parameters, literals,
					"set local enable_seqscan = off")},
				{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, text.sql,
					[]string{"set local enable_seqscan = off"}, arguments...)},
			} {
				subject := fmt.Sprintf("%s under %s with the projects %v", text.name, plan.name, projects)
				if text.control {
					explaintest.RequireControlFails(t, subject, "the control",
						"a read of every row of the live priorities from a read of each part's rows through its partial index", plan.plan,
						func(t testing.TB) {
							requirePriorityMembersReadThroughItsIndexes(t, plan.plan, subject, false, map[string]bool{})
						})
					continue
				}
				requirePriorityMembersReadThroughItsIndexes(t, plan.plan, subject, false, read)
			}
		}
	}
	for _, index := range priorityMembersReadIndexes {
		if !read[index] {
			t.Errorf("no plan of priorityReadQuery or prioritySummaryQuery reads %s, so the read does not use the index its migration builds for it", index)
		}
	}
}

func seedReadersPriorityFixture(t *testing.T) *store.Store {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	seedSmallPriorityWriteFixture(t, handler, database)
	parked := apitest.SeedPriorityIssue(t, handler, "CORE", "Parked origin", "backlog", "", []string{"storage"})
	between := apitest.SeedPriorityIssue(t, handler, "CORE", "Parked between", "todo", parked, nil)
	apitest.SeedPriorityIssue(t, handler, "CORE", "Parked again below its origin", "backlog", between, []string{"storage", "runner"})
	return database
}

func TestTheReadersPrioritiesReadAnswersAsTheStoredReadWhereNothingIsHidden(t *testing.T) {
	t.Parallel()
	database := seedReadersPriorityFixture(t)
	counts := func(summary string) string {
		return `select c.unplaced, c.parked from (` + summary + `) c (unplaced, parked, unplaced_projects, parked_projects)`
	}
	for _, projects := range [][]string{{}, {"CORE"}} {
		for _, form := range []struct{ name, readerRead, storedRead, readerCounts, storedCounts string }{
			{name: "the read", readerRead: api.PriorityReadReaderQueryForTest, storedRead: api.PriorityReadQueryForTest},
			{name: "the summary", readerCounts: counts(api.PrioritySummaryReaderQueryForTest), storedCounts: counts(api.PrioritySummaryQueryForTest)},
		} {
			got := prioritiesBytesBy(t, database, projects, form.readerRead, form.readerCounts)
			want := prioritiesBytesBy(t, database, projects, form.storedRead, form.storedCounts)
			if !bytes.Equal(got, want) {
				t.Errorf("the reader's text of %s with the projects %v answers\n%s\nwant what the stored text answers\n%s", form.name, projects, got, want)
			}
		}
	}
}

// TestTheReadersPrioritiesReadGoesThroughThePartialIndexes holds the texts that a reader of fewer projects gets to the
// check of TestThePrioritiesReadCountsPriorityMembersThroughItsPartialIndexes, under row security. Those texts also look
// up whether an issue above a parked one states the priority: by both columns of the primary key, or by the issue alone,
// which reads the few priorities of that one issue.
func TestTheReadersPrioritiesReadGoesThroughThePartialIndexes(t *testing.T) {
	t.Parallel()
	database := seedReadersPriorityFixture(t)
	apitest.SeedExec(t, database, "make SIDE private", `update projects set owner = 'alice', visibility = 'private' where key = 'SIDE'`)
	apitest.SettleSpeedCorpus(t, database)
	storetest.TurnRowSecurityOn(t, database)
	ids := livePriorityIDs(t, database)
	ctx := t.Context()
	asReader := []string{
		"set local enable_seqscan = off",
		"select set_config('dispatch.viewer_sees', 'CORE', true), set_config('dispatch.viewer_open', 'true', true)",
		"set local role " + store.RequestRole,
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	read := map[string]bool{}
	for textNumber, text := range []struct{ name, sql string }{
		{"priorityReadReaderQuery", api.PriorityReadReaderQueryForTest},
		{"prioritySummaryReaderQuery", api.PrioritySummaryReaderQueryForTest},
	} {
		for scopeNumber, projects := range [][]string{{}, {"CORE"}} {
			arguments := []any{ids, projects}
			parameters, literals := benchtime.PreparedArguments(t, text.name, arguments...)
			for name, plan := range map[string]json.RawMessage{
				"the generic plan": explaintest.AnalyzedGenericPlan(t, ctx, connection,
					fmt.Sprintf("readers_indexes_%d_%d", textNumber, scopeNumber), text.sql, parameters, literals, asReader...),
				"the plan for its values": explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, text.sql, asReader, arguments...),
			} {
				requirePriorityMembersReadThroughItsIndexes(t, plan, fmt.Sprintf("%s under %s with the projects %v", text.name, name, projects), true, read)
			}
		}
	}
	for _, index := range priorityMembersReadIndexes {
		if !read[index] {
			t.Errorf("no plan of the reader's texts reads %s, so they do not use the index its migration builds for the read", index)
		}
	}
}

func livePriorityIDs(t *testing.T, database *store.Store) []string {
	t.Helper()
	nodes, err := prioritystore.List(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the live priorities: %v", err)
	}
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

func requirePriorityMembersReadThroughItsIndexes(t testing.TB, plan json.RawMessage, subject string, looksUpAncestors bool, read map[string]bool) {
	t.Helper()
	reads := 0
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation != "priority_members" {
			continue
		}
		node := scan.Node
		reads++
		if node.Type == "Bitmap Heap Scan" {
			continue
		}
		byIssue := strings.Contains(node.IndexCond, "issue_key")
		if looksUpAncestors && byIssue && (node.Index == "priority_members_issue" || node.Index == "priority_members_pkey" && strings.Contains(node.IndexCond, "priority_id")) {
			continue
		}
		if !slices.Contains(priorityMembersReadIndexes, node.Index) {
			t.Errorf("%s reads priority_members by %s, want only a scan of one of %v:\n%s", subject, node, priorityMembersReadIndexes, plan)
			continue
		}
		if !strings.Contains(node.IndexCond, "priority_id") {
			t.Errorf("%s reads %s on `%s`, which names no priority_id, so it reads the rows of every priority, want the rows of the live ones:\n%s",
				subject, node, node.IndexCond, plan)
		}
		read[node.Index] = true
	}
	if reads == 0 {
		t.Errorf("%s reads priority_members in no node, so its plan shows nothing of how it reads the table:\n%s", subject, plan)
	}
}
