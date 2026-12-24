package docs

<<<<<<< ours
||||||| base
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

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	owedBeforeThePass      = "Owed before the pass."
	versionedBeforeThePass = "Versioned before the document was edited.\n"
)

var errEverySettlementFails = errors.New("the test fails every settlement of this document")

// TestTheResumptionArmsNoMoreThanItsBoundInOnePass seeds, in the order of their pending rows, 5
// documents outside the Proof schema and 50 whose version write fails, then 120 others, by turns
// on CORE-2, which is closed, and on CORE-1, which is open: the bound is one bound over both
// issues. The passes go as settlementResumeBatch = 50 makes them:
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
	schema := seedOwedDocuments(t, service, "CORE", "CORE-1", "outside-the-schema", 5)
	for _, id := range schema {
		leaveTheSchema(t, service, id)
	}
	hooked := seedOwedDocuments(t, service, "CORE", "CORE-1", "failing", 50)
	open := seedOwedDocuments(t, service, "CORE", "CORE-1", "open", 60)
	closed := seedOwedDocuments(t, service, "CORE", "CORE-2", "closed", 60)
	setIssueClosedHere(t, service, "CORE-2", true)
	var others []string
	for i := range closed {
		others = append(others, closed[i], open[i])
	}
	failing := slices.Concat(schema, hooked)
	order := slices.Concat(failing, others)
	markOwedInOrder(t, database, order)
	kinds := documentKinds(map[string][]string{
		"outside the schema": schema, "failing at the version write": hooked,
		"on the closed CORE-2": closed, "on the open CORE-1": open,
	})
	service.afterSettleVersionWrite = failOnTheHook(hooked)
	service.settle = closedSettlementDelay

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
		waitForSettlementsToEnd(t, service, armed)
	}
	if left := unsettledDocuments(t, database, others); len(left) > 0 {
		t.Fatalf("%d of the 120 other documents (%s) have not settled after 4 passes, the most their count allows", len(left), describeDocuments(left, kinds))
	}
	requireStillFailing(t, database, failing)
}

// TestFailingSettlementsWaitBehindOnWhicheverServiceRunsThePass runs the resumption on two
// services of one database (newProcessPair), one pass on each. It seeds, in the order of their
// pending rows, 5 documents outside the Proof schema and 55 whose version write fails, then 40
// others, all on DOC-1. Pass 1 runs on task A and takes the 50 failing documents marked first.
// Pass 2 runs on task B, which ran none of them: it takes the 10 failing documents no pass has
// tried and the 40 others, since what pass 1 tried is in the rows, not in task A's memory. So the
// 40 have all settled after ⌈40/50⌉ + 1 = 2 passes. Read from B's record of its passes, pass 2 ran
// there, and A's record shows it armed nothing more.
func TestFailingSettlementsWaitBehindOnWhicheverServiceRunsThePass(t *testing.T) {
	t.Parallel()
	if settlementResumeBatch != 50 {
		t.Fatalf("settlementResumeBatch is %d, want 50: this test's counts are chosen for it", settlementResumeBatch)
	}
	pair := newProcessPair(t)
	a, b := pair.taskA, pair.taskB
	a.hooks, b.hooks = newTestHooks(), newTestHooks()
	schema := seedOwedDocuments(t, a, "DOC", "DOC-1", "outside-the-schema", 5)
	for _, id := range schema {
		leaveTheSchema(t, a, id)
	}
	hooked := seedOwedDocuments(t, a, "DOC", "DOC-1", "failing", 55)
	others := seedOwedDocuments(t, a, "DOC", "DOC-1", "owed", 40)
	failing := slices.Concat(schema, hooked)
	order := slices.Concat(failing, others)
	markOwedInOrder(t, pair.database, order)
	kinds := documentKinds(map[string][]string{
		"outside the schema": schema, "failing at the version write": hooked, "other": others,
	})
	fail := failOnTheHook(hooked)
	a.afterSettleVersionWrite, b.afterSettleVersionWrite = fail, fail
	a.settle, b.settle = closedSettlementDelay, closedSettlementDelay

	first := resumptionPass(t, a, order)
	requireArmed(t, "pass 1, on task A", first, failing[:50], kinds)
	waitForSettlementsToEnd(t, a, first)
	closeIdleConnections(pair.database)

	armedOnA := resumptionCounts(t, a, order)
	second := resumptionPass(t, b, order)
	if len(second) == 0 {
		t.Fatal("pass 2 armed no document on task B, by task B's record of its passes")
	}
	if after := resumptionCounts(t, a, order); !maps.Equal(after, armedOnA) {
		t.Fatal("task A's record of its passes moved while pass 2 ran on task B: the pass did not run on task B alone")
	}
	waitForSettlementsToEnd(t, b, second)
	if left := unsettledDocuments(t, pair.database, others); len(left) > 0 {
		t.Fatalf("%d of the 40 other documents have not settled after 2 passes, the most their count allows: pass 2 on task B armed %d documents (%s)",
			len(left), len(second), describeDocuments(second, kinds))
	}
	requireArmed(t, "pass 2, on task B", second, slices.Concat(failing[50:], others), kinds)
	requireStillFailing(t, pair.database, failing)
}

func boundedResumptionService(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
	service := New(Deps{
		Store:     database,
		Events:    events.NewBroker(),
		Origins:   testOrigins,
		Settle:    time.Hour,
		TestHooks: true,
	})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return database, service
}

func seedOwedDocuments(t *testing.T, service *Service, projectKey, issueKey, slug string, count int) []string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		with created as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select $1, $2, $3 || '-' || n, $3 || '-' || n || '.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from generate_series(1, $4::int) n
			returning id
		), versions as (
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, $5, '[{"kind":"user","id":"alice"}]' from created
		)
		select id::text from created
	`, issueKey, projectKey, slug, count, versionedBeforeThePass)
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

func resumptionCounts(t *testing.T, service *Service, ids []string) map[string]int {
	t.Helper()
	counts := make(map[string]int, len(ids))
	for _, id := range ids {
		counters := requireRoomCounters(t, service, id)
		counts[id] = len(counters.SettlementResumptions)
	}
	return counts
}

func waitForSettlementsToEnd(t *testing.T, service *Service, rooms []string) {
	t.Helper()
	waitFor(t, roomWait(t), fmt.Sprintf("the %d settlements the pass armed to end", len(rooms)), func() bool {
		return !slices.ContainsFunc(rooms, func(room string) bool { return settlementUnderway(service, room) })
	})
}

=======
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

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	owedBeforeThePass      = "Owed before the pass."
	versionedBeforeThePass = "Versioned before the document was edited.\n"
)

var errEverySettlementFails = errors.New("the test fails every settlement of this document")

// If this test fails because it is brittle, delete it.
func TestTheResumptionArmsNoMoreThanItsBoundInOnePass(t *testing.T) {
	t.Parallel()
	if settlementResumeBatch != 50 {
		t.Fatalf("settlementResumeBatch is %d, want 50: the spec gives the reason for 50, and this test's counts are chosen for it", settlementResumeBatch)
	}
	database, service := boundedResumptionService(t)
	schema := seedOwedDocuments(t, service, "CORE", "CORE-1", "outside-the-schema", 5)
	for _, id := range schema {
		leaveTheSchema(t, service, id)
	}
	hooked := seedOwedDocuments(t, service, "CORE", "CORE-1", "failing", 50)
	open := seedOwedDocuments(t, service, "CORE", "CORE-1", "open", 60)
	closed := seedOwedDocuments(t, service, "CORE", "CORE-2", "closed", 60)
	setIssueClosedHere(t, service, "CORE-2", true)
	var others []string
	for i := range closed {
		others = append(others, closed[i], open[i])
	}
	failing := slices.Concat(schema, hooked)
	order := slices.Concat(failing, others)
	markOwedInOrder(t, database, order)
	kinds := documentKinds(map[string][]string{
		"outside the schema": schema, "failing at the version write": hooked,
		"on the closed CORE-2": closed, "on the open CORE-1": open,
	})
	service.afterSettleVersionWrite = failOnTheHook(hooked)
	service.settle = closedSettlementDelay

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
		waitForSettlementsToEnd(t, service, armed)
	}
	if left := unsettledDocuments(t, database, others); len(left) > 0 {
		t.Fatalf("%d of the 120 other documents (%s) have not settled after 4 passes, the most their count allows", len(left), describeDocuments(left, kinds))
	}
	requireStillFailing(t, database, failing)
}

// If this test fails because it is brittle, delete it.
func TestFailingSettlementsWaitBehindOnWhicheverServiceRunsThePass(t *testing.T) {
	t.Parallel()
	if settlementResumeBatch != 50 {
		t.Fatalf("settlementResumeBatch is %d, want 50: this test's counts are chosen for it", settlementResumeBatch)
	}
	pair := newProcessPair(t)
	a, b := pair.taskA, pair.taskB
	a.hooks, b.hooks = newTestHooks(), newTestHooks()
	schema := seedOwedDocuments(t, a, "DOC", "DOC-1", "outside-the-schema", 5)
	for _, id := range schema {
		leaveTheSchema(t, a, id)
	}
	hooked := seedOwedDocuments(t, a, "DOC", "DOC-1", "failing", 55)
	others := seedOwedDocuments(t, a, "DOC", "DOC-1", "owed", 40)
	failing := slices.Concat(schema, hooked)
	order := slices.Concat(failing, others)
	markOwedInOrder(t, pair.database, order)
	kinds := documentKinds(map[string][]string{
		"outside the schema": schema, "failing at the version write": hooked, "other": others,
	})
	fail := failOnTheHook(hooked)
	a.afterSettleVersionWrite, b.afterSettleVersionWrite = fail, fail
	a.settle, b.settle = closedSettlementDelay, closedSettlementDelay

	first := resumptionPass(t, a, order)
	requireArmed(t, "pass 1, on task A", first, failing[:50], kinds)
	waitForSettlementsToEnd(t, a, first)
	closeIdleConnections(pair.database)

	armedOnA := resumptionCounts(t, a, order)
	second := resumptionPass(t, b, order)
	if len(second) == 0 {
		t.Fatal("pass 2 armed no document on task B, by task B's record of its passes")
	}
	if after := resumptionCounts(t, a, order); !maps.Equal(after, armedOnA) {
		t.Fatal("task A's record of its passes moved while pass 2 ran on task B: the pass did not run on task B alone")
	}
	waitForSettlementsToEnd(t, b, second)
	if left := unsettledDocuments(t, pair.database, others); len(left) > 0 {
		t.Fatalf("%d of the 40 other documents have not settled after 2 passes, the most their count allows: pass 2 on task B armed %d documents (%s)",
			len(left), len(second), describeDocuments(second, kinds))
	}
	requireArmed(t, "pass 2, on task B", second, slices.Concat(failing[50:], others), kinds)
	requireStillFailing(t, pair.database, failing)
}

func boundedResumptionService(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
	service := New(Deps{
		Store:     database,
		Events:    events.NewBroker(),
		Origins:   testOrigins,
		Settle:    time.Hour,
		TestHooks: true,
	})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return database, service
}

func seedOwedDocuments(t *testing.T, service *Service, projectKey, issueKey, slug string, count int) []string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		with created as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select $1, $2, $3 || '-' || n, $3 || '-' || n || '.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from generate_series(1, $4::int) n
			returning id
		), versions as (
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, $5, '[{"kind":"user","id":"alice"}]' from created
		)
		select id::text from created
	`, issueKey, projectKey, slug, count, versionedBeforeThePass)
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

func resumptionCounts(t *testing.T, service *Service, ids []string) map[string]int {
	t.Helper()
	counts := make(map[string]int, len(ids))
	for _, id := range ids {
		counters := requireRoomCounters(t, service, id)
		counts[id] = len(counters.SettlementResumptions)
	}
	return counts
}

func waitForSettlementsToEnd(t *testing.T, service *Service, rooms []string) {
	t.Helper()
	waitFor(t, roomWait(t), fmt.Sprintf("the %d settlements the pass armed to end", len(rooms)), func() bool {
		return !slices.ContainsFunc(rooms, func(room string) bool { return settlementUnderway(service, room) })
	})
}

>>>>>>> theirs
func settlementUnderway(service *Service, room string) bool {
	state := service.lockExistingState(room)
	if state == nil {
		return false
	}
	defer service.unlockState(room, state)
	return state.failed != nil || state.settling > 0 || service.isSettleTimerArmed(state.settle)
}
