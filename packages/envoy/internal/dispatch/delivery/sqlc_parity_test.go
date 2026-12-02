package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydb"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// pilotList is the order of “The list” in INFRA-7375's measurement.md version 1.
var pilotList = []string{
	"ListPopulationSessionIDs",
	"ResolveSessionTitles",
	"ReadBranchCommit",
	"ChangesHead",
	"ChangesSince",
	"CursorLost",
	"OldestChangeSeq",
	"DrainOneBatch",
	"CurrentDeploys",
	"RecordDeploy",
	"RecordProductionDeploysBootstrap",
	"RecordProductionDeploysCandidates",
	"RecordProductionDeploysUpsert",
	"CurrentDeploy",
	"LiveCheckIssues",
	"DeleteSessionGroup",
	"ListSessionGroups",
	"GetSessionGroup",
	"RefuseHeldSessions",
	"RefuseTakenName",
	"WriteSessionGroup",
	"ReadDeployHistory",
	"ListDeployRunsCreatedInWindows",
	"ListPullRequestsInWindows",
	"ListRunsStartedOnDays",
	"CommitHolds",
	"ListStalePullRequestHeadsUnchecked",
	"ListStalePullRequestHeadsRejudge",
	"HeadIssueBefore",
	"CountUnfetchablePullRequests",
	"GetSettings",
	"IssueAncestors",
	"ListPartialPullRequests",
	"ListPullRequestsInWindow",
	"ListRunIDsSkippingJobs",
	"ListRunJobs",
	"ListRunJobsForRuns",
	"ListUnfetchableRunIDs",
	"ListUnreadAttributionPullRequests",
	"PutSettings",
	"ReconcileProgressThrough",
	"RunJobsUnfetchable",
	"RunTracked",
	"UpsertRunJobs",
	"ListDeployRunJobsOnMain",
	"ListDeployRunsOnMain",
	"ListEveryRunJobForRuns",
	"ListPullRequestsMergedBefore",
	"ListRepoPullRequestsInWindow",
	"ListRunJobsFailedForRuns",
	"ListRunsStartedIn",
	"ReadBackfillProgress",
	"RecordWindowObservation",
	"ReadWindowRepository",
	"ReadWindowMergeGroups",
	"ReadWindowPullRequestsHeads",
	"ReadWindowPullRequestsReviews",
	"ReadQueue",
	"Refresh",
	"HeadRow",
	"MarkUnread",
	"ReadRetained",
	"Repository",
	"WindowClock",
	"WritePull",
}

// These statements stay in the pilot list but sqlc cannot serve them unchanged.
var pilotExcluded = map[string]string{
	"CursorLost":                        `queries/changes.sql:12:47: column reference "seq" is ambiguous`,
	"LiveCheckIssues":                   `queries/deploys.sql:40:1: column reference "issue_key" not found: if you want to skip this validation, set 'strict_order_by' to false; with strict_order_by: false, queries/deploys.sql:26:17: column "issue_key" does not exist`,
	"ListDeployRunsCreatedInWindows":    `queries/measure_rows.sql:6:8: function unnest(unknown, unknown) does not exist`,
	"ListPullRequestsInWindows":         `queries/measure_rows.sql:19:8: function unnest(unknown, unknown) does not exist`,
	"ListRunsStartedOnDays":             `queries/measure_rows.sql:30:8: function unnest(unknown, unknown) does not exist`,
	"IssueAncestors":                    `queries/store.sql:9:61: column reference "key" is ambiguous`,
	"UpsertRunJobs":                     `queries/store.sql:99:27: function unnest(unknown, unknown, unknown, unknown, unknown, unknown) does not exist`,
	"ListDeployRunJobsOnMain":           `queries/store.sql:114:9: column reference "repo" is ambiguous`,
	"ReadQueue":                         `queries/window_queue.sql:1:1: relation "merge_window_queue_requests" does not exist`,
	"Refresh":                           `queries/window_reconcile.sql:2:60: column reference "repo" is ambiguous`,
	"ReadRetained":                      `queries/window_reconcile.sql:19:47: column reference "repo" is ambiguous`,
	"ResolveSessionTitles":              `sqlc generated $1 as sessionID string; the caller passes []string for ANY`,
	"RefuseHeldSessions":                `sqlc generated $1 as SessionID string; the caller passes []string for ANY`,
	"RecordProductionDeploysCandidates": `sqlc generated $2 as Name string; the caller passes []string for ANY`,
	"ListRunIDsSkippingJobs":            `sqlc generated $2 as RunID int64; the caller passes []int64 for ANY`,
	"ListUnfetchableRunIDs":             `sqlc generated $2 as RunID int64; the caller passes []int64 for ANY`,
	"ListRunJobsForRuns":                `sqlc generated $2 as RunID int64 and $3 as Name string; the caller passes []int64 and []string for ANY`,
	"ListEveryRunJobForRuns":            `sqlc generated $2 as RunID int64; the caller passes []int64 for ANY`,
	"ListRunJobsFailedForRuns":          `sqlc generated $2 as RunID int64 and $3 as Name string; the caller passes []int64 for ANY and []string for ALL`,
}

func TestTheGeneratedDeliveryReadsAnswerAsTheHandWrittenOnes(t *testing.T) {
	var seed paritySeed
	cases := seed.cases()
	if !t.Run("inventory", func(t *testing.T) {
		methods := make(map[string]struct{})
		queries := reflect.TypeFor[*deliverydb.Queries]()
		for i := range queries.NumMethod() {
			if name := queries.Method(i).Name; name != "WithTx" {
				methods[name] = struct{}{}
			}
		}
		listed := make(map[string]struct{}, len(pilotList))
		for _, name := range pilotList {
			if _, duplicate := listed[name]; duplicate {
				t.Errorf("pilotList repeats %s", name)
			}
			listed[name] = struct{}{}
		}
		for name := range pilotExcluded {
			if _, ok := listed[name]; !ok {
				t.Errorf("excluded query %s is not in pilotList", name)
			}
			delete(listed, name)
		}
		parityCheckNames(t, "parity subtests", cases, "generated methods", methods)
		parityCheckNames(t, "generated methods", methods, "included pilot queries", listed)
	}) {
		return
	}
	texts := parityQueryTexts(t)
	for _, name := range pilotList {
		test, included := cases[name]
		if !included {
			continue
		}
		t.Run(name, func(t *testing.T) {
			text, ok := texts[name]
			if !ok {
				t.Fatalf("%s: no statement in queries/*.sql", name)
			}
			migrate := func(url string) error { return seed.migrate(t, url) }
			a := storetest.OpenFrom(t, parityTemplate, migrate)
			trace := &parityTrace{}
			test.run(t, storetest.Traced(t, a.Pool, trace, nil))
			statement, ok := trace.first(text)
			if !ok {
				t.Fatalf("%s: no recorded production statement matches query file text: %s", name, text)
			}
			b := storetest.OpenFrom(t, parityTemplate, migrate)
			test.compare(t, b.Pool, statement)
			t.Logf("compared %s", name)
		})
	}
}

func parityCheckNames[A, B any](t *testing.T, aName string, a map[string]A, bName string, b map[string]B) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(a)) {
		if _, ok := b[name]; !ok {
			t.Errorf("%s has %s, but %s does not", aName, name, bName)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b)) {
		if _, ok := a[name]; !ok {
			t.Errorf("%s has %s, but %s does not", bName, name, aName)
		}
	}
}

func paritySQL(text string) string { return strings.Join(strings.Fields(text), " ") }

func parityQueryTexts(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("queries/*.sql")
	parityMust(t, "list query files", err)
	texts := make(map[string]string)
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		parityMust(t, "read "+path, err)
		var name string
		var body strings.Builder
		finish := func() {
			if name == "" {
				return
			}
			text, ok := strings.CutSuffix(strings.TrimSpace(body.String()), ";")
			if !ok {
				t.Fatalf("%s: %s has no closing semicolon", path, name)
			}
			if _, duplicate := texts[name]; duplicate {
				t.Fatalf("%s: %s has another query file statement", path, name)
			}
			texts[name] = paritySQL(text)
			body.Reset()
		}
		for line := range strings.Lines(string(raw)) {
			if header, ok := strings.CutPrefix(strings.TrimSpace(line), "-- name: "); ok {
				finish()
				fields := strings.Fields(header)
				if len(fields) != 2 {
					t.Fatalf("%s: invalid sqlc query declaration: %s", path, line)
				}
				name = fields[0]
			} else if name != "" {
				body.WriteString(line)
			}
		}
		finish()
	}
	return texts
}

type parityStatement struct {
	sql  string
	args []any
}

type parityTrace struct {
	mu         sync.Mutex
	statements []parityStatement
}

var (
	_ pgx.QueryTracer = (*parityTrace)(nil)
	_ pgx.BatchTracer = (*parityTrace)(nil)
)

func (r *parityTrace) record(sql string, args []any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, parityStatement{sql, slices.Clone(args)})
}

func (r *parityTrace) first(text string) (parityStatement, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, statement := range r.statements {
		if paritySQL(statement.sql) == text {
			return statement, true
		}
	}
	return parityStatement{}, false
}

func (r *parityTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(data.SQL, data.Args)
	return ctx
}
func (*parityTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (*parityTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}
func (r *parityTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.record(data.SQL, data.Args)
}
func (*parityTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type parityRunProduction func(*testing.T, *store.Pool)

type deliveryParityCase struct {
	run     parityRunProduction
	compare func(*testing.T, *store.Pool, parityStatement)
}

type parityCall[R any] func(*testing.T, *deliverydb.Queries, []any) (R, error)

func parityNoArgs[R any](method func(*deliverydb.Queries, context.Context) (R, error)) parityCall[R] {
	return func(t *testing.T, q *deliverydb.Queries, _ []any) (R, error) { return method(q, t.Context()) }
}

func parityArgs[A, R any](method func(*deliverydb.Queries, context.Context, A) (R, error), bind func(*testing.T, []any) A) parityCall[R] {
	return func(t *testing.T, q *deliverydb.Queries, args []any) (R, error) {
		return method(q, t.Context(), bind(t, args))
	}
}

func parityFirst[A any](_ *testing.T, args []any) A { return args[0].(A) }

func parityLimit(t *testing.T, n int) int32 {
	t.Helper()
	t.Log("converted limit: int to int32")
	return int32(n)
}

func parityTimePointer(t *testing.T, param string, at time.Time) *time.Time {
	t.Helper()
	t.Logf("converted %s: time.Time to *time.Time", param)
	return &at
}

func parityUUID(t *testing.T, param string, in any) pgtype.UUID {
	t.Helper()
	t.Logf("converted %s: %T to pgtype.UUID", param, in)
	var id pgtype.UUID
	switch value := in.(type) {
	case string:
		parityMust(t, "decode UUID for "+param, id.Scan(value))
	case *string:
		if value != nil {
			parityMust(t, "decode UUID for "+param, id.Scan(*value))
		}
	default:
		t.Fatalf("%s: recorded %T, want string or *string", param, in)
	}
	return id
}

func parityGroupID(t *testing.T, args []any) pgtype.UUID { return parityUUID(t, "id", args[0]) }

func parityMust(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func parityBegin(t *testing.T, pool *store.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	parityMust(t, "begin transaction", err)
	return tx
}

func parityRollback(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Rollback(t.Context()); err != nil {
		t.Errorf("roll back transaction: %v", err)
	}
}

func parityInTx(run func(*testing.T, pgx.Tx)) parityRunProduction {
	return func(t *testing.T, pool *store.Pool) {
		tx := parityBegin(t, pool)
		defer parityRollback(t, tx)
		run(t, tx)
	}
}

func parityTransaction[R any](t *testing.T, pool *store.Pool, what string, read func(pgx.Tx) (R, error)) R {
	t.Helper()
	tx := parityBegin(t, pool)
	defer parityRollback(t, tx)
	value, err := read(tx)
	parityMust(t, what, err)
	return value
}

func parityReplay[R any](t *testing.T, pool *store.Pool, s parityStatement, scan pgx.RowToFunc[R]) []R {
	t.Helper()
	return parityTransaction(t, pool, "replay recorded production SQL", func(tx pgx.Tx) ([]R, error) {
		rows, err := tx.Query(t.Context(), s.sql, s.args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, scan)
	})
}

func parityEqual(t *testing.T, want, got any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Errorf("recorded SQL and generated query answer different rows\nrecorded:  %s\ngenerated: %s", parityValue(want), parityValue(got))
	}
}

func parityValue(value any) string {
	if text, err := json.Marshal(value); err == nil {
		return string(text)
	}
	return fmt.Sprintf("%#v", value)
}

func parityMany[R any](run parityRunProduction, scan pgx.RowToFunc[R], call parityCall[[]R]) deliveryParityCase {
	return deliveryParityCase{run: run, compare: func(t *testing.T, pool *store.Pool, s parityStatement) {
		want := parityReplay(t, pool, s, scan)
		got := parityTransaction(t, pool, "run generated query", func(tx pgx.Tx) ([]R, error) {
			return call(t, deliverydb.New(tx), s.args)
		})
		if len(want) == 0 || len(got) == 0 {
			t.Errorf("want rows on both sides; recorded: %s; generated: %s", parityValue(want), parityValue(got))
			return
		}
		parityEqual(t, want, got)
	}}
}

func parityOne[R any](run parityRunProduction, scan pgx.RowToFunc[R], call parityCall[R]) deliveryParityCase {
	return parityOneCompared(run, scan, call, func(t *testing.T, want, got R) { parityEqual(t, want, got) })
}

func parityOneCompared[R any](run parityRunProduction, scan pgx.RowToFunc[R], call parityCall[R], compare func(*testing.T, R, R)) deliveryParityCase {
	return deliveryParityCase{run: run, compare: func(t *testing.T, pool *store.Pool, s parityStatement) {
		want := parityReplay(t, pool, s, scan)
		got := parityTransaction(t, pool, "run generated query", func(tx pgx.Tx) (R, error) {
			return call(t, deliverydb.New(tx), s.args)
		})
		if len(want) != 1 {
			t.Fatalf("want one row; recorded: %s; generated: %s", parityValue(want), parityValue(got))
		}
		compare(t, want[0], got)
	}}
}

func parityOmit[R any](zero func(*R), columns ...string) func(*testing.T, R, R) {
	return func(t *testing.T, want, got R) {
		for _, column := range columns {
			t.Logf("omitted %s", column)
		}
		zero(&want)
		zero(&got)
		parityEqual(t, want, got)
	}
}

func (s *paritySeed) cases() map[string]deliveryParityCase {
	productionDeploys := func(t *testing.T, pool *store.Pool) {
		_, err := RecordProductionDeploys(t.Context(), pool, s.settings, events.NewBroker())
		parityMust(t, "record production deploys", err)
	}
	staleHeads := func(t *testing.T, pool *store.Pool) {
		_, err := ListStalePullRequestHeads(t.Context(), pool, 10)
		parityMust(t, "list stale pull request heads", err)
	}
	readWindow := func(t *testing.T, pool *store.Pool) {
		_, err := ReadWindow(t.Context(), pool, parityRepo)
		parityMust(t, "read window", err)
	}
	windowPulls := func(t *testing.T, pool *store.Pool) {
		_, err := readWindowPullRequests(t.Context(), pool, parityRepo)
		parityMust(t, "read window pull requests", err)
	}
	repo := windowRepo{full: parityRepo, owner: "acme", name: "widgets"}

	return map[string]deliveryParityCase{
		"ListPopulationSessionIDs": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := ListPopulationSessionIDs(t.Context(), pool)
			parityMust(t, "list population session IDs", err)
		}, pgx.RowTo[any], parityNoArgs((*deliverydb.Queries).ListPopulationSessionIDs)),
		"ReadBranchCommit": parityOne(func(t *testing.T, pool *store.Pool) {
			_, _, err := readBranchCommit(t.Context(), pool, "Acme/Widgets", "main", parityMerge)
			parityMust(t, "read branch commit", err)
		}, pgx.RowToStructByPos[deliverydb.ReadBranchCommitRow],
			parityArgs((*deliverydb.Queries).ReadBranchCommit, func(_ *testing.T, a []any) deliverydb.ReadBranchCommitParams {
				return deliverydb.ReadBranchCommitParams{Lower: a[0].(string), Branch: a[1].(string), Sha: a[2].(string)}
			})),
		"ChangesHead": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := ChangesHead(t.Context(), pool)
			parityMust(t, "read changes head", err)
		}, pgx.RowToStructByPos[deliverydb.ChangesHeadRow], parityNoArgs((*deliverydb.Queries).ChangesHead)),
		"ChangesSince": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := ChangesSince(t.Context(), pool, 0, 10)
			parityMust(t, "read changes since sequence", err)
		}, pgx.RowToStructByPos[deliverydb.ChangesSinceRow],
			parityArgs((*deliverydb.Queries).ChangesSince, func(t *testing.T, a []any) deliverydb.ChangesSinceParams {
				return deliverydb.ChangesSinceParams{Seq: a[0].(int64), Limit: parityLimit(t, a[1].(int))}
			})),
		"OldestChangeSeq": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := OldestChangeSeq(t.Context(), pool)
			parityMust(t, "read oldest change sequence", err)
		}, pgx.RowTo[any], parityNoArgs((*deliverydb.Queries).OldestChangeSeq)),
		"DrainOneBatch": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := drainOneBatch(t.Context(), pool)
			parityMust(t, "drain one batch", err)
		}, pgx.RowTo[int64], parityArgs((*deliverydb.Queries).DrainOneBatch, parityFirst[int])),
		"CurrentDeploys": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := CurrentDeploys(t.Context(), pool, parityRepo)
			parityMust(t, "read current deploys", err)
		}, pgx.RowToStructByPos[deliverydb.CurrentDeploysRow], parityArgs((*deliverydb.Queries).CurrentDeploys, parityFirst[string])),
		"RecordDeploy": parityOneCompared(func(t *testing.T, pool *store.Pool) {
			_, _, err := RecordDeploy(t.Context(), pool, events.NewBroker(), parityRouteDeploy(parityMerge, parityEnd()))
			parityMust(t, "record deploy", err)
		}, pgx.RowToStructByPos[deliverydb.RecordDeployRow],
			parityArgs((*deliverydb.Queries).RecordDeploy, func(_ *testing.T, a []any) deliverydb.RecordDeployParams {
				return deliverydb.RecordDeployParams{
					Repo: a[0].(string), Program: a[1].(string), CommitSha: a[2].(string),
					DeployedAt: a[3].(time.Time), Url: a[4].(string), RecordedBy: a[5].([]byte),
				}
			}),
			parityOmit(func(row *deliverydb.RecordDeployRow) { row.ID, row.RecordedAt = 0, time.Time{} }, "deploys.id", "deploys.recorded_at")),
		"RecordProductionDeploysBootstrap": parityOne(productionDeploys, pgx.RowTo[bool],
			parityArgs((*deliverydb.Queries).RecordProductionDeploysBootstrap, parityFirst[string])),
		"RecordProductionDeploysUpsert": parityOneCompared(productionDeploys, pgx.RowToStructByPos[deliverydb.RecordProductionDeploysUpsertRow],
			parityArgs((*deliverydb.Queries).RecordProductionDeploysUpsert, func(t *testing.T, a []any) deliverydb.RecordProductionDeploysUpsertParams {
				return deliverydb.RecordProductionDeploysUpsertParams{
					Repo: a[0].(string), CommitSha: a[1].(string), DeployedAt: a[2].(time.Time),
					RunID: a[3].(*int64), RunAttempt: a[4].(*int), Url: a[5].(string), RecordedBy: a[6].([]byte),
					RunCompletedAt: parityTimePointer(t, "run_completed_at", a[7].(time.Time)),
				}
			}),
			parityOmit(func(row *deliverydb.RecordProductionDeploysUpsertRow) { row.ID, row.RecordedAt = 0, time.Time{} }, "deploys.id", "deploys.recorded_at")),
		"CurrentDeploy": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := currentDeploy(t.Context(), pool, parityRepo, parityProgram)
			parityMust(t, "read current deploy", err)
		}, pgx.RowToStructByPos[deliverydb.CurrentDeployRow],
			parityArgs((*deliverydb.Queries).CurrentDeploy, func(_ *testing.T, a []any) deliverydb.CurrentDeployParams {
				return deliverydb.CurrentDeployParams{Repo: a[0].(string), Program: a[1].(string)}
			})),
		"DeleteSessionGroup": parityOne(parityInTx(func(t *testing.T, tx pgx.Tx) {
			parityMust(t, "delete session group", DeleteSessionGroup(t.Context(), tx, s.group.ID))
		}), pgx.RowTo[string], parityArgs((*deliverydb.Queries).DeleteSessionGroup, parityGroupID)),
		"ListSessionGroups": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := ListSessionGroups(t.Context(), pool)
			parityMust(t, "list session groups", err)
		}, pgx.RowToStructByPos[deliverydb.ListSessionGroupsRow], parityNoArgs((*deliverydb.Queries).ListSessionGroups)),
		"GetSessionGroup": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := getSessionGroup(t.Context(), pool, s.group.ID)
			parityMust(t, "get session group", err)
		}, pgx.RowToStructByPos[deliverydb.GetSessionGroupRow], parityArgs((*deliverydb.Queries).GetSessionGroup, parityGroupID)),
		"RefuseTakenName": parityOne(parityInTx(func(t *testing.T, tx pgx.Tx) {
			err := refuseTakenName(t.Context(), tx, nil, strings.ToUpper(s.group.Name))
			var taken *SessionGroupNameTakenError
			if !errors.As(err, &taken) {
				t.Fatalf("refuse a taken session group name: got %v, want SessionGroupNameTakenError", err)
			}
		}), pgx.RowTo[string],
			parityArgs((*deliverydb.Queries).RefuseTakenName, func(t *testing.T, a []any) deliverydb.RefuseTakenNameParams {
				return deliverydb.RefuseTakenNameParams{Lower: a[0].(string), Column2: parityUUID(t, "group_id", a[1])}
			})),
		"WriteSessionGroup": parityOne(parityInTx(func(t *testing.T, tx pgx.Tx) {
			// The queued read is under test. An empty write callback leaves the seeded row intact.
			_, err := writeSessionGroup(t.Context(), tx, s.group.ID, func(*pgx.Batch) {})
			parityMust(t, "read the session group in the write batch", err)
		}), pgx.RowToStructByPos[deliverydb.WriteSessionGroupRow], parityArgs((*deliverydb.Queries).WriteSessionGroup, parityGroupID)),
		"ReadDeployHistory": parityMany(func(t *testing.T, pool *store.Pool) {
			_, _, err := ReadDeployHistory(t.Context(), pool, []string{parityRepo}, s.settings.ProductionJobNames, 2, 1)
			parityMust(t, "read deploy history", err)
		}, pgx.RowToStructByPos[deliverydb.ReadDeployHistoryRow], parityArgs((*deliverydb.Queries).ReadDeployHistory, parityFirst[string])),
		"CommitHolds": parityOne(func(t *testing.T, pool *store.Pool) {
			if got := (&Branches{}).CommitHolds(t.Context(), pool, nil, "Acme/Widgets", parityCommit, parityMerge, parityStart, true); got != Holds {
				t.Fatalf("read whether the commit holds the merge: got %v, want holds", got)
			}
		}, pgx.RowTo[bool],
			parityArgs((*deliverydb.Queries).CommitHolds, func(_ *testing.T, a []any) deliverydb.CommitHoldsParams {
				return deliverydb.CommitHoldsParams{Lower: a[0].(string), CommitSha: a[1].(string), MergeSha: a[2].(string)}
			})),
		"ListStalePullRequestHeadsUnchecked": parityMany(staleHeads, pgx.RowToStructByPos[deliverydb.ListStalePullRequestHeadsUncheckedRow],
			parityArgs((*deliverydb.Queries).ListStalePullRequestHeadsUnchecked, func(t *testing.T, a []any) int32 {
				return parityLimit(t, a[0].(int))
			})),
		"ListStalePullRequestHeadsRejudge": parityMany(staleHeads, pgx.RowToStructByPos[deliverydb.ListStalePullRequestHeadsRejudgeRow],
			parityArgs((*deliverydb.Queries).ListStalePullRequestHeadsRejudge, func(t *testing.T, a []any) deliverydb.ListStalePullRequestHeadsRejudgeParams {
				return deliverydb.ListStalePullRequestHeadsRejudgeParams{AttributionRule: a[0].(int), Limit: parityLimit(t, a[1].(int))}
			})),
		"HeadIssueBefore": parityOne(parityInTx(func(t *testing.T, tx pgx.Tx) {
			_, err := headIssueBefore(t.Context(), tx, parityRepo, parityWindowNumber)
			parityMust(t, "read the issue credited by a head", err)
		}), pgx.RowTo[*string],
			parityArgs((*deliverydb.Queries).HeadIssueBefore, func(_ *testing.T, a []any) deliverydb.HeadIssueBeforeParams {
				return deliverydb.HeadIssueBeforeParams{Repo: a[0].(string), Number: a[1].(int)}
			})),
		"CountUnfetchablePullRequests": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := CountUnfetchablePullRequests(t.Context(), pool)
			parityMust(t, "count unfetchable pull requests", err)
		}, pgx.RowTo[int64], parityNoArgs((*deliverydb.Queries).CountUnfetchablePullRequests)),
		"GetSettings": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := GetSettings(t.Context(), pool)
			parityMust(t, "get delivery settings", err)
		}, pgx.RowToStructByPos[deliverydb.GetSettingsRow], parityNoArgs((*deliverydb.Queries).GetSettings)),
		"ListPartialPullRequests": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := ListPartialPullRequests(t.Context(), pool)
			parityMust(t, "list partial pull requests", err)
		}, pgx.RowToStructByPos[deliverydb.ListPartialPullRequestsRow], parityNoArgs((*deliverydb.Queries).ListPartialPullRequests)),
		"ListPullRequestsInWindow": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := ListPullRequestsInWindow(t.Context(), pool, parityStart, parityEnd())
			parityMust(t, "list pull requests in window", err)
		}, pgx.RowToStructByPos[deliverydb.ListPullRequestsInWindowRow],
			parityArgs((*deliverydb.Queries).ListPullRequestsInWindow, func(t *testing.T, a []any) deliverydb.ListPullRequestsInWindowParams {
				return deliverydb.ListPullRequestsInWindowParams{
					MergedAt:   parityTimePointer(t, "merged_at (from)", a[0].(time.Time)),
					MergedAt_2: parityTimePointer(t, "merged_at (to)", a[1].(time.Time)), Limit: parityLimit(t, a[2].(int)),
				}
			})),
		"ListRunJobs": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := ListRunJobs(t.Context(), pool, parityRepo, parityFailedRun)
			parityMust(t, "list jobs of a failed run", err)
		}, pgx.RowToStructByPos[deliverydb.DeliveryRunJob],
			parityArgs((*deliverydb.Queries).ListRunJobs, func(_ *testing.T, a []any) deliverydb.ListRunJobsParams {
				return deliverydb.ListRunJobsParams{Repo: a[0].(string), RunID: a[1].(int64)}
			})),
		"ListUnreadAttributionPullRequests": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := ListUnreadAttributionPullRequests(t.Context(), pool, 10)
			parityMust(t, "list pull requests with unread attribution", err)
		}, pgx.RowToStructByPos[deliverydb.ListUnreadAttributionPullRequestsRow],
			parityArgs((*deliverydb.Queries).ListUnreadAttributionPullRequests, func(t *testing.T, a []any) int32 {
				return parityLimit(t, a[0].(int))
			})),
		"PutSettings": parityOneCompared(func(t *testing.T, pool *store.Pool) {
			settings := s.settings
			settings.ProductionApplyStepName = new("Apply")
			_, err := PutSettings(t.Context(), pool, settings, groupTestActor)
			parityMust(t, "put delivery settings", err)
		}, pgx.RowToStructByPos[deliverydb.PutSettingsRow],
			parityArgs((*deliverydb.Queries).PutSettings, func(_ *testing.T, a []any) deliverydb.PutSettingsParams {
				return deliverydb.PutSettingsParams{
					DeployRepo: a[0].(string), DeployWorkflowPath: a[1].(string), ProductionJobNames: a[2].([]string),
					ProductionApplyStepName: a[3].(*string), PrChecksWorkflowPath: a[4].(string),
					PopulationAuthors: a[5].([]string), ExcludedRepos: a[6].([]string), StagingE2eJobName: a[7].(*string),
					StagingApplyJobName: a[8].(*string), PrChecksRollupJobName: a[9].(*string), UpdatedBy: a[10].([]byte),
				}
			}), parityOmit(func(row *deliverydb.PutSettingsRow) { row.UpdatedAt = time.Time{} }, "delivery_settings.updated_at")),
		"ReconcileProgressThrough": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := ReconcileProgressThrough(t.Context(), pool, parityStep, parityScope)
			parityMust(t, "read reconcile progress", err)
		}, pgx.RowTo[time.Time],
			parityArgs((*deliverydb.Queries).ReconcileProgressThrough, func(_ *testing.T, a []any) deliverydb.ReconcileProgressThroughParams {
				return deliverydb.ReconcileProgressThroughParams{Step: a[0].(string), Scope: a[1].(string)}
			})),
		"RunJobsUnfetchable": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := RunJobsUnfetchable(t.Context(), pool, parityRepo, parityMissingJobs)
			parityMust(t, "read unfetchable run jobs mark", err)
		}, pgx.RowTo[*time.Time],
			parityArgs((*deliverydb.Queries).RunJobsUnfetchable, func(_ *testing.T, a []any) deliverydb.RunJobsUnfetchableParams {
				return deliverydb.RunJobsUnfetchableParams{Repo: a[0].(string), RunID: a[1].(int64)}
			})),
		"RunTracked": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := RunTracked(t.Context(), pool, parityRepo, parityRun)
			parityMust(t, "read whether the run is tracked", err)
		}, pgx.RowTo[bool],
			parityArgs((*deliverydb.Queries).RunTracked, func(_ *testing.T, a []any) deliverydb.RunTrackedParams {
				return deliverydb.RunTrackedParams{Repo: a[0].(string), RunID: a[1].(int64)}
			})),
		"ListDeployRunsOnMain": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := listDeployRunsOnMain(t.Context(), pool, parityRepo)
			parityMust(t, "list deploy runs on main", err)
		}, pgx.RowToStructByPos[deliverydb.ListDeployRunsOnMainRow], parityArgs((*deliverydb.Queries).ListDeployRunsOnMain, parityFirst[string])),
		"ListPullRequestsMergedBefore": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := listPullRequestsMergedBefore(t.Context(), pool, parityStart)
			parityMust(t, "list pull requests merged before window", err)
		}, pgx.RowToStructByPos[deliverydb.ListPullRequestsMergedBeforeRow],
			parityArgs((*deliverydb.Queries).ListPullRequestsMergedBefore, func(t *testing.T, a []any) *time.Time {
				return parityTimePointer(t, "merged_at", a[0].(time.Time))
			})),
		"ListRepoPullRequestsInWindow": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := listRepoPullRequestsInWindow(t.Context(), pool, parityRepo, parityStart, parityEnd())
			parityMust(t, "list repository pull requests in window", err)
		}, pgx.RowToStructByPos[deliverydb.ListRepoPullRequestsInWindowRow],
			parityArgs((*deliverydb.Queries).ListRepoPullRequestsInWindow, func(t *testing.T, a []any) deliverydb.ListRepoPullRequestsInWindowParams {
				return deliverydb.ListRepoPullRequestsInWindowParams{
					Repo: a[0].(string), MergedAt: parityTimePointer(t, "merged_at (from)", a[1].(time.Time)),
					MergedAt_2: parityTimePointer(t, "merged_at (to)", a[2].(time.Time)), Limit: parityLimit(t, a[3].(int)),
				}
			})),
		"ListRunsStartedIn": parityMany(func(t *testing.T, pool *store.Pool) {
			_, err := listRunsStartedIn(t.Context(), pool, parityRepo, DeliveryRunKindDeploy, "main", "push", parityStart, parityEnd())
			parityMust(t, "list runs started in window", err)
		}, pgx.RowToStructByPos[deliverydb.ListRunsStartedInRow],
			parityArgs((*deliverydb.Queries).ListRunsStartedIn, func(t *testing.T, a []any) deliverydb.ListRunsStartedInParams {
				return deliverydb.ListRunsStartedInParams{
					Repo: a[0].(string), Kind: a[1].(string), StartedAt: a[2].(time.Time), StartedAt_2: a[3].(time.Time),
					Column5: a[4], Column6: a[5], Limit: parityLimit(t, a[6].(int)),
				}
			})),
		"ReadBackfillProgress": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := readBackfillProgress(t.Context(), pool, parityStep, parityScope)
			parityMust(t, "read backfill progress", err)
		}, pgx.RowToStructByPos[deliverydb.ReadBackfillProgressRow],
			parityArgs((*deliverydb.Queries).ReadBackfillProgress, func(_ *testing.T, a []any) deliverydb.ReadBackfillProgressParams {
				return deliverydb.ReadBackfillProgressParams{Step: a[0].(string), Scope: a[1].(string)}
			})),
		"RecordWindowObservation": parityOne(func(t *testing.T, pool *store.Pool) {
			_, err := recordWindowObservation(t.Context(), pool, parityRepo, parityWindowNumber, parityWindowHead, paritySettlement())
			parityMust(t, "record another observation of a stored window head", err)
		}, pgx.RowToStructByPos[deliverydb.RecordWindowObservationRow],
			parityArgs((*deliverydb.Queries).RecordWindowObservation, func(_ *testing.T, a []any) deliverydb.RecordWindowObservationParams {
				return deliverydb.RecordWindowObservationParams{Repo: a[0].(string), Number: a[1].(int), HeadSha: a[2].(string)}
			})),
		"ReadWindowRepository": parityOne(readWindow, pgx.RowToStructByPos[deliverydb.MergeWindowRepository],
			parityArgs((*deliverydb.Queries).ReadWindowRepository, parityFirst[string])),
		"ReadWindowMergeGroups": parityMany(readWindow, pgx.RowTo[string], parityArgs((*deliverydb.Queries).ReadWindowMergeGroups, parityFirst[string])),
		"ReadWindowPullRequestsHeads": parityMany(windowPulls, pgx.RowToStructByPos[deliverydb.ReadWindowPullRequestsHeadsRow],
			parityArgs((*deliverydb.Queries).ReadWindowPullRequestsHeads, parityFirst[string])),
		"ReadWindowPullRequestsReviews": parityMany(windowPulls, pgx.RowToStructByPos[deliverydb.ReadWindowPullRequestsReviewsRow],
			parityArgs((*deliverydb.Queries).ReadWindowPullRequestsReviews, parityFirst[string])),
		"HeadRow": parityOne(func(t *testing.T, pool *store.Pool) {
			r := &WindowReconcile{pool: pool}
			parityMust(t, "reconcile the existing open head", r.headRow(t.Context(), repo, parityWindowNumber, &windowPassCost{}))
		}, pgx.RowTo[bool],
			parityArgs((*deliverydb.Queries).HeadRow, func(_ *testing.T, a []any) deliverydb.HeadRowParams {
				return deliverydb.HeadRowParams{Lower: a[0].(string), Number: a[1].(int)}
			})),
		"MarkUnread": parityOne(func(t *testing.T, pool *store.Pool) {
			r := &WindowReconcile{pool: pool}
			parityMust(t, "mark the window pull request unread", r.markUnread(t.Context(), repo, parityWindowNumber, parityEnd()))
		}, pgx.RowTo[bool],
			parityArgs((*deliverydb.Queries).MarkUnread, func(_ *testing.T, a []any) deliverydb.MarkUnreadParams {
				return deliverydb.MarkUnreadParams{Repo: a[0].(string), Number: a[1].(int), UpdatedAt: a[2].(time.Time)}
			})),
		"Repository": parityOne(func(t *testing.T, pool *store.Pool) {
			parityMust(t, "reconcile window repository", parityWindowRepository(t, pool))
		}, pgx.RowTo[string], parityArgs((*deliverydb.Queries).Repository, parityFirst[string])),
		"WindowClock": parityOneCompared(func(t *testing.T, pool *store.Pool) {
			r := &WindowReconcile{pool: pool}
			_, err := r.windowClock(t.Context())
			parityMust(t, "read window clock", err)
		}, pgx.RowTo[any], parityNoArgs((*deliverydb.Queries).WindowClock), func(t *testing.T, want, got any) {
			_, wantTime := want.(time.Time)
			_, gotTime := got.(time.Time)
			if !wantTime || !gotTime {
				t.Errorf("want a non-null time on both sides; recorded: %v (%T); generated: %v (%T)", want, want, got, got)
			}
			t.Log("omitted windowClock.clock_timestamp()")
		}),
		"WritePull": parityOne(func(t *testing.T, pool *store.Pool) {
			r := &WindowReconcile{pool: pool}
			pull := windowGitHubPull{Number: parityWindowNumber, Head: parityWindowHead, BaseRef: "main"}
			_, err := r.writePull(t.Context(), repo, pull, true, parityEnd())
			parityMust(t, "write window pull request", err)
		}, pgx.RowTo[bool],
			parityArgs((*deliverydb.Queries).WritePull, func(_ *testing.T, a []any) deliverydb.WritePullParams {
				return deliverydb.WritePullParams{Repo: a[0].(string), Number: a[1].(int), UpdatedAt: a[2].(time.Time)}
			})),
	}
}
