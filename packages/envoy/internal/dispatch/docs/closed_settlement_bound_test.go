package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// One resumption pass arms at most settlementResumeBatch documents, closed and open issues'
// together, and a document a pass armed waits behind every document no pass has armed yet
// (resumeOwedSettlements): its row's tried_at says so in the database, so the order holds
// whichever process runs the next pass. Each test seeds documents whose every settlement fails,
// marked before all the others, in two ways: a settlement whose version write the test fails
// (afterSettleVersionWrite), which retries and then fails its room, and a document outside the
// Proof schema (the fixture of TestSettleSkipsVersionWhenTreeLeavesTheSchema), whose settlement
// ends on ErrDocSchema with no retry and no failure counted. Neither commits, so both keep their
// rows. The other documents must settle within the passes their count needs: their count over the
// bound, rounded up, plus one. The failing counts are chosen for that bound: with N others, more
// than 50 + (50 × ⌈N/50⌉ − N) failing documents would take enough of the passes that the others
// miss it on a correct build. The tests run each pass at age 0, and run every settlement it armed
// and wait until each has ended before the next, so each pass meets every row free.
//
// Each document is on an issue of its own (seedOwedDocuments). A settlement holds its issue's
// owner lock from its read to its commit (lockArtifactOwner), so the documents of one issue
// settle one after another; on issues of their own a pass's settlements, and each failing one's
// retries, run beside each other. Which documents a pass arms reads only the pending-settlement
// rows, not their issues. And the services' settle delay is an hour, so no settlement runs on its
// timer: the test runs each settlement a pass armed, and each retry of a failed one, itself
// (settleThePassNow), so they start as the test runs them and the tests wait out no timer.

const (
	// owedBeforeThePass is the paragraph each seeded document's live text holds, which its store
	// holds too (SeedText).
	owedBeforeThePass = "Owed before the pass."
	// versionedBeforeThePass is each seeded document's version 1. It is not the live text, so each
	// settlement writes a version, and the one the test fails fails at that write.
	versionedBeforeThePass = "Versioned before the document was edited.\n"
)

// errEverySettlementFails is what afterSettleVersionWrite answers for a document whose every
// settlement the test fails.
var errEverySettlementFails = errors.New("the test fails every settlement of this document")

// TestTheResumptionArmsNoMoreThanItsBoundInOnePass seeds, in the order of their pending rows, 5
// documents outside the Proof schema and 50 whose version write fails, then 120 others, by turns
// on a closed issue and on an open one: the bound is one bound over closed and open issues'
// documents. The passes go as settlementResumeBatch = 50 makes them:
//
//  1. the 55 failing documents are all untried, so the pass takes the 50 marked first;
//  2. the 5 failing documents not yet tried and the 45 others marked first;
//  3. the next 50 others;
//  4. the last 25 others, and then the tried documents, oldest tried_at first: the 25 marked first
//     of the 50 pass 1 tried, which share its tried_at.
//
// So the 120 others have all settled after ⌈120/50⌉ + 1 = 4 passes, and no pass arms more than 50.
// The failing documents still owe a settlement at the end.
func TestTheResumptionArmsNoMoreThanItsBoundInOnePass(t *testing.T) {
	t.Parallel()
	if settlementResumeBatch != 50 {
		t.Fatalf("settlementResumeBatch is %d, want 50: the spec gives the reason for 50, and this test's counts are chosen for it", settlementResumeBatch)
	}
	database, service := boundedResumptionService(t)
	schema := seedOwedDocuments(t, service, "CORE", "outside-the-schema", 5)
	for _, id := range schema {
		leaveTheSchema(t, service, id)
	}
	hooked := seedOwedDocuments(t, service, "CORE", "failing", 50)
	open := seedOwedDocuments(t, service, "CORE", "open", 60)
	closed := seedOwedDocuments(t, service, "CORE", "closed", 60)
	closeTheIssuesOf(t, service, closed)
	var others []string
	for i := range closed {
		others = append(others, closed[i], open[i])
	}
	failing := slices.Concat(schema, hooked)
	order := slices.Concat(failing, others)
	markOwedInOrder(t, database, order)
	kinds := documentKinds(map[string][]string{
		"outside the schema": schema, "failing at the version write": hooked,
		"on a closed issue": closed, "on an open issue": open,
	})
	service.afterSettleVersionWrite = failOnTheHook(hooked)

	for i, want := range [][]string{
		failing[:50],
		slices.Concat(failing[50:], others[:45]),
		others[45:95],
		slices.Concat(others[95:], failing[:25]),
	} {
		pass := fmt.Sprintf("pass %d", i+1)
		armed := resumptionPass(t, service, order)
		if len(armed) > settlementResumeBatch {
			t.Fatalf("%s armed %d documents (%s), above the bound of %d", pass, len(armed), describeDocuments(armed, kinds), settlementResumeBatch)
		}
		requireArmed(t, pass, armed, want, kinds)
		settleThePassNow(t, service, armed)
	}
	if left := unsettledDocuments(t, database, others); len(left) > 0 {
		t.Fatalf("%d of the 120 other documents (%s) have not settled after 4 passes, the most their count allows", len(left), describeDocuments(left, kinds))
	}
	requireStillFailing(t, database, failing)
}

// TestFailingSettlementsWaitBehindOnWhicheverServiceRunsThePass runs the resumption on two
// services of one database (newProcessPair), one pass on each. It seeds, in the order of their
// pending rows, 5 documents outside the Proof schema and 55 whose version write fails, then 40
// others, each on an issue of its own in project DOC. Pass 1 runs on task A and takes the 50
// failing documents marked first. Pass 2 runs on task B, which ran none of them: it takes the 10
// failing documents no pass has tried and the 40 others, since what pass 1 tried is in the rows,
// not in task A's memory. So the 40 have all settled after ⌈40/50⌉ + 1 = 2 passes. Read from B's
// record of its passes, pass 2 ran there, and A's record shows it armed nothing more.
func TestFailingSettlementsWaitBehindOnWhicheverServiceRunsThePass(t *testing.T) {
	t.Parallel()
	if settlementResumeBatch != 50 {
		t.Fatalf("settlementResumeBatch is %d, want 50: this test's counts are chosen for it", settlementResumeBatch)
	}
	pair := newProcessPair(t)
	drainsToTheGiveUp(t, pair.taskA)
	drainsToTheGiveUp(t, pair.taskB)
	a, b := pair.taskA, pair.taskB
	// Each pass a service runs is counted on its own hooks (countSettlementResumption).
	a.hooks, b.hooks = newTestHooks(), newTestHooks()
	schema := seedOwedDocuments(t, a, "DOC", "outside-the-schema", 5)
	for _, id := range schema {
		leaveTheSchema(t, a, id)
	}
	hooked := seedOwedDocuments(t, a, "DOC", "failing", 55)
	others := seedOwedDocuments(t, a, "DOC", "owed", 40)
	failing := slices.Concat(schema, hooked)
	order := slices.Concat(failing, others)
	markOwedInOrder(t, pair.database, order)
	kinds := documentKinds(map[string][]string{
		"outside the schema": schema, "failing at the version write": hooked, "other": others,
	})
	fail := failOnTheHook(hooked)
	a.afterSettleVersionWrite, b.afterSettleVersionWrite = fail, fail

	first := resumptionPass(t, a, order)
	requireArmed(t, "pass 1, on task A", first, failing[:50], kinds)
	settleThePassNow(t, a, first)
	closeIdleConnections(pair.database)

	armedOnA := resumptionCounts(t, a, order)
	second := resumptionPass(t, b, order)
	if len(second) == 0 {
		t.Fatal("pass 2 armed no document on task B, by task B's record of its passes")
	}
	if after := resumptionCounts(t, a, order); !maps.Equal(after, armedOnA) {
		t.Fatal("task A's record of its passes moved while pass 2 ran on task B: the pass did not run on task B alone")
	}
	settleThePassNow(t, b, second)
	if left := unsettledDocuments(t, pair.database, others); len(left) > 0 {
		t.Fatalf("%d of the 40 other documents have not settled after 2 passes, the most their count allows: pass 2 on task B armed %d documents (%s)",
			len(left), len(second), describeDocuments(second, kinds))
	}
	requireArmed(t, "pass 2, on task B", second, slices.Concat(failing[50:], others), kinds)
	requireStillFailing(t, pair.database, failing)
}

// boundedResumptionService is a document service with its test hooks on and an hour's settle
// delay, on a database holding project CORE, whose issues the seed creates (seedOwedDocuments).
// Its cleanup's Shutdown waits for each resident room's durable appends and settles each that
// still owes one, the failing documents among them, and a durable append the drain cuts short
// fails the shutdown, and with it the test. So the drain ends where the test gives up
// (Deps.ShutdownDrainDeadline, testwait.GiveUpAt), not at production's ShutdownDrainBudget, a
// span on the wall clock that a loaded machine can outlast; and the cleanup waits for Shutdown
// through the shared wait (docstest.Shutdown), so a shutdown that never returns fails the test by
// name rather than holding the test binary to its timeout.
func boundedResumptionService(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
	service := New(Deps{
		Store:                 database,
		Events:                events.NewBroker(),
		Origins:               testOrigins,
		Settle:                time.Hour,
		TestHooks:             true,
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return database, service
}

// seedOwedDocuments creates count documents in project projectKey, named slug-1 to slug-count,
// each on an issue of its own, numbered on from the project's highest, and each with version 1
// reading versionedBeforeThePass; service then seeds each one's live text, owedBeforeThePass,
// into the store (SeedText), which leaves it owing a settlement that writes a version. It
// answers their ids, in the order of their names.
func seedOwedDocuments(t *testing.T, service *Service, projectKey, slug string, count int) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := service.store.Pool.Query(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || (top.number + n), $1, top.number + n, $2 || '-' || n, '{"kind":"user","id":"alice"}', 'U'
		from (select coalesce(max(number), 0) as number from issues where project_key = $1) top,
			generate_series(1, $3::int) n
		returning key
	`, projectKey, slug, count)
	if err != nil {
		t.Fatalf("create the issues of the %s documents: %v", slug, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("create the issues of the %s documents: %v", slug, err)
	}
	rows, err = service.store.Pool.Query(ctx, `
		with created as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select o.key, $2, $3 || '-' || o.n, $3 || '-' || o.n || '.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from unnest($1::text[]) with ordinality as o(key, n)
			returning id, issue_key
		), versions as (
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, $4, '[{"kind":"user","id":"alice"}]' from created
		)
		select c.id::text from created c
		join unnest($1::text[]) with ordinality as o(key, n) on o.key = c.issue_key
		order by o.n
	`, issues, projectKey, slug, versionedBeforeThePass)
	if err != nil {
		t.Fatalf("create the %s documents: %v", slug, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("create the %s documents: %v", slug, err)
	}
	if len(ids) != count {
		t.Fatalf("created %d %s documents, want %d", len(ids), slug, count)
	}
	for _, id := range ids {
		seedServiceText(t, service, id, owedBeforeThePass+"\n")
	}
	return ids
}

// closeTheIssuesOf closes the issue of each document of ids in one statement, as writeIssueClosed
// closes one, and hands service each close's notification as setIssueClosedHere does.
func closeTheIssuesOf(t *testing.T, service *Service, ids []string) {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		update issues set closed_at = now()
		where key in (select issue_key from artifacts where id = any($1::uuid[]))
		returning key
	`, ids)
	if err != nil {
		t.Fatalf("close the issues of the documents: %v", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("close the issues of the documents: %v", err)
	}
	if len(issues) != len(ids) {
		t.Fatalf("closed %d issues of the %d documents, want one each", len(issues), len(ids))
	}
	for _, issue := range issues {
		service.issueOpenChanged(store.WithTransactionTracking(context.Background()), issue)
	}
}

// leaveTheSchema has service's room of artifactID take an element the Proof schema does not hold
// (InjectSchemaInvalidForTest), as TestSettleSkipsVersionWhenTreeLeavesTheSchema does, and waits
// until the store holds it. Every settlement of the document then ends on ErrDocSchema and leaves
// its row.
func leaveTheSchema(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := context.Background()
	if err := service.InjectSchemaInvalidForTest(ctx, artifactID); err != nil {
		t.Fatalf("put the document outside the Proof schema: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if _, err := service.Text(ctx, artifactID); !errors.Is(err, ErrDocSchema) {
		t.Fatalf("read the document put outside the Proof schema = %v, want ErrDocSchema", err)
	}
}

// markOwedInOrder stamps the pending-settlement rows of ids an hour ago and a second apart, in
// the order of ids, so the resumption meets the untried rows in that order. It fails unless each
// of ids owes a settlement, no other document does, and no row has been tried.
func markOwedInOrder(t *testing.T, database *store.Store, ids []string) {
	t.Helper()
	ctx := context.Background()
	marked, err := database.Pool.Exec(ctx, `
		update doc_settlements_pending p set marked_at = now() - interval '1 hour' + make_interval(secs => o.n)
		from unnest($1::uuid[]) with ordinality as o(id, n)
		where p.artifact_id = o.id
	`, ids)
	if err != nil {
		t.Fatalf("mark the seeded documents owed in order: %v", err)
	}
	if marked.RowsAffected() != int64(len(ids)) {
		t.Fatalf("%d of the %d seeded documents owe a settlement, want every one", marked.RowsAffected(), len(ids))
	}
	var owed, tried int
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(tried_at) from doc_settlements_pending
	`).Scan(&owed, &tried); err != nil {
		t.Fatalf("count the owed settlements: %v", err)
	}
	if owed != len(ids) || tried != 0 {
		t.Fatalf("%d documents owe a settlement and %d of them were tried, want the %d seeded ones and none tried", owed, tried, len(ids))
	}
}

// failOnTheHook is an afterSettleVersionWrite that fails the version write of each document of
// ids, so its settlement stops short and is retried until its room fails (retrySettleLocked), and
// lets every other settlement go on.
func failOnTheHook(ids []string) func(room string) error {
	fails := make(map[string]bool, len(ids))
	for _, id := range ids {
		fails[id] = true
	}
	return func(room string) error {
		if fails[room] {
			return errEverySettlementFails
		}
		return nil
	}
}

// resumptionPass runs one resumption pass on service for every row however young
// (resumeOwedSettlements) and answers the documents of ids it armed, in the order of ids, read from
// service's own record of its passes (countSettlementResumption). It fails unless the pass armed
// each of them at most once.
func resumptionPass(t *testing.T, service *Service, ids []string) []string {
	t.Helper()
	before := resumptionCounts(t, service, ids)
	if err := service.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("run a resumption pass: %v", err)
	}
	after := resumptionCounts(t, service, ids)
	var armed []string
	for _, id := range ids {
		switch after[id] - before[id] {
		case 0:
		case 1:
			armed = append(armed, id)
		default:
			t.Fatalf("one resumption pass armed document %s %d times, want at most once", id, after[id]-before[id])
		}
	}
	return armed
}

// resumptionCounts is how many of service's resumption passes armed each document of ids.
func resumptionCounts(t *testing.T, service *Service, ids []string) map[string]int {
	t.Helper()
	counts := make(map[string]int, len(ids))
	for _, id := range ids {
		counters := requireRoomCounters(t, service, id)
		counts[id] = len(counters.SettlementResumptions)
	}
	return counts
}

// settleThePassNow runs the settlement the pass armed for each of rooms now (SettleNow), where its
// timer would run it only once the services' hour of settle delay had passed, and runs each retry
// of a failed one (retrySettleLocked), which the service arms that hour out, now too: it waits
// until each settlement it ran has ended or has failed and armed its retry, runs those retries,
// and returns once no settlement of rooms is armed or running on service and no room of them is
// failed and not yet evicted (settlementUnderway). So each settlement a pass armed has ended, its
// retries and its room's failure with it (failRoomLocked), and the next pass meets no row a
// settlement holds. A retry is told from the settlement the test ran by the failure
// retrySettleLocked counts as it arms it (settleFailures). Its failure prints how many were still
// underway and the retries armed.
func settleThePassNow(t *testing.T, service *Service, rooms []string) {
	t.Helper()
	// failed is the count of failures each room's state holds once the settlement the test ran
	// last has failed and armed its retry.
	failed := make(map[string]int, len(rooms))
	for _, room := range rooms {
		failed[room] = settleFailuresOf(service, room) + 1
		service.SettleNow(room)
	}
	for {
		reading := testwait.Until(t, fmt.Sprintf("the %d settlements the pass armed to end or to arm a retry (the count still underway, and the retries armed)", len(rooms)), func() (passSettlements, bool) {
			var now passSettlements
			for _, room := range rooms {
				switch {
				case retryArmed(service, room, failed[room]):
					now.Retries = append(now.Retries, room)
				case settlementUnderway(service, room):
					now.Underway++
				}
			}
			return now, len(now.Retries) > 0 || now.Underway == 0
		})
		if len(reading.Retries) == 0 {
			return
		}
		for _, room := range reading.Retries {
			failed[room]++
			service.SettleNow(room)
		}
	}
}

// passSettlements is what settleThePassNow reads of a pass's settlements: how many are underway,
// and the rooms whose settlement failed and armed its retry.
type passSettlements struct {
	Underway int
	Retries  []string
}

// settleFailuresOf is the count of room's settlement failures its state on service holds, none
// where the service holds no state for room.
func settleFailuresOf(service *Service, room string) int {
	state := service.lockExistingState(room)
	if state == nil {
		return 0
	}
	defer service.unlockState(room, state)
	return state.settleFailures
}

// retryArmed is whether room's state on service holds failed settlement failures, none of its
// settlements running and its retry armed, with its room not failed: the retry retrySettleLocked
// armed once the settlement the test ran last had failed.
func retryArmed(service *Service, room string, failed int) bool {
	state := service.lockExistingState(room)
	if state == nil {
		return false
	}
	defer service.unlockState(room, state)
	return state.failed == nil && state.settling == 0 && state.settleFailures == failed &&
		service.isSettleTimerArmed(state.settle)
}

// settlementUnderway is whether a settlement of room is armed or running on service, or its room
// has failed and its eviction has not handed the room's record over yet (evictFailed).
func settlementUnderway(service *Service, room string) bool {
	state := service.lockExistingState(room)
	if state == nil {
		return false
	}
	defer service.unlockState(room, state)
	return state.failed != nil || state.settling > 0 || service.isSettleTimerArmed(state.settle)
}

// closeIdleConnections closes each connection database's shared pool holds idle, which pgx keeps
// for half an hour. Each settlement of a pass holds a connection of its process's shared pool
// while it runs, and they run beside each other, so one pass leaves up to settlementResumeBatch
// of them idle. Two processes holding that many pass the 100 connections a default Postgres
// serves, which the test server is (cmd/dispatch/README.md sizes the database for two
// processes), so the process that ran a pass gives them back before the other runs the next.
func closeIdleConnections(database *store.Store) {
	ctx := context.Background()
	for _, conn := range database.Pool.AcquireAllIdle(ctx) {
		_ = conn.Hijack().Close(ctx)
	}
}

// requireArmed fails unless pass armed exactly the documents of want, and names what it armed
// instead by kind.
func requireArmed(t *testing.T, pass string, armed, want []string, kinds map[string]string) {
	t.Helper()
	if len(armed) == 0 {
		t.Fatalf("%s armed no document, want %d (%s)", pass, len(want), describeDocuments(want, kinds))
	}
	var missing, extra []string
	for _, id := range want {
		if !slices.Contains(armed, id) {
			missing = append(missing, id)
		}
	}
	for _, id := range armed {
		if !slices.Contains(want, id) {
			extra = append(extra, id)
		}
	}
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("%s armed %d documents (%s), want %d (%s): it left out %d (%s) and armed %d it should not have (%s)",
			pass, len(armed), describeDocuments(armed, kinds), len(want), describeDocuments(want, kinds),
			len(missing), describeDocuments(missing, kinds), len(extra), describeDocuments(extra, kinds))
	}
}

// unsettledDocuments is the documents of ids that still owe a settlement, or that have no version
// past version 1 holding owedBeforeThePass.
func unsettledDocuments(t *testing.T, database *store.Store, ids []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select o.id::text from unnest($1::uuid[]) with ordinality as o(id, n)
		where exists (select from doc_settlements_pending p where p.artifact_id = o.id)
			or not exists (
				select from artifact_versions v
				where v.artifact_id = o.id and v.number > 1 and strpos(v.markdown, $2) > 0
			)
		order by o.n
	`, ids, owedBeforeThePass)
	if err != nil {
		t.Fatalf("read which documents have not settled: %v", err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read which documents have not settled: %v", err)
	}
	return left
}

// requireStillFailing fails unless each document of failing still owes a settlement and has no
// version past version 1: its every settlement failed, as the test made it.
func requireStillFailing(t *testing.T, database *store.Store, failing []string) {
	t.Helper()
	var owing int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from unnest($1::uuid[]) o(id)
		where exists (select from doc_settlements_pending p where p.artifact_id = o.id)
			and not exists (select from artifact_versions v where v.artifact_id = o.id and v.number > 1)
	`, failing).Scan(&owing); err != nil {
		t.Fatalf("read whether the failing documents still owe a settlement: %v", err)
	}
	if owing != len(failing) {
		t.Fatalf("%d of the %d failing documents still owe a settlement with no new version, want every one: a settlement the test fails committed", owing, len(failing))
	}
}

// documentKinds names each document by the kind it was seeded as.
func documentKinds(groups map[string][]string) map[string]string {
	kinds := make(map[string]string)
	for kind, ids := range groups {
		for _, id := range ids {
			kinds[id] = kind
		}
	}
	return kinds
}

// describeDocuments counts ids by kind, the kinds in alphabetical order: "45 failing at the
// version write, 5 outside the schema". It is "none" for no document.
func describeDocuments(ids []string, kinds map[string]string) string {
	counts := make(map[string]int)
	for _, id := range ids {
		counts[kinds[id]]++
	}
	names := make([]string, 0, len(counts))
	for kind := range counts {
		names = append(names, kind)
	}
	slices.Sort(names)
	parts := make([]string, 0, len(names))
	for _, kind := range names {
		parts = append(parts, fmt.Sprintf("%d %s", counts[kind], kind))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
