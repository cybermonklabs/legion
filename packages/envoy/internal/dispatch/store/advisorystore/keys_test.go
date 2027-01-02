//go:build testhooks

package advisorystore

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testpool"
)

// OpenMigrated answers the URL of a database of the test's own that holds every migration.
// store_migrations_test.go, an external test file, sets it: a test of this package cannot import
// store once store takes its locks through this package.
var OpenMigrated func(t *testing.T) string

func testPool(t *testing.T, migrated bool) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL is not set")
	}
	var database string
	if migrated {
		database = OpenMigrated(t)
	} else {
		database = testdb.DatabaseOn(t, base, "", "dispatch_advisory")
	}
	config, err := testpool.ParseConfig(database)
	if err != nil {
		t.Fatal("invalid advisory test database configuration")
	}
	TracePool(config)
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type lockSnapshot struct {
	Kind               string
	Class, Object, Sub uint32
	Mode               string
}

type fixtureKey struct{ row, mode, scope string }
type fixture struct {
	input      map[string]string
	lock       lockSnapshot
	capturedAt string
}

func readFixture(t *testing.T) map[fixtureKey]fixture {
	t.Helper()
	file, err := os.Open("testdata/keys_at_base.txt")
	must(t, err)
	defer func() { _ = file.Close() }()
	fixtureRows := make(map[fixtureKey]fixture)
	scanner := bufio.NewScanner(file)
	var capturedAt string
	for scanner.Scan() {
		line := scanner.Text()
		if provenance, ok := strings.CutPrefix(line, "# captured at "); ok {
			capturedAt, _, _ = strings.Cut(provenance, " ")
			if capturedAt == "" {
				t.Fatalf("missing capture commit: %q", line)
			}
			continue
		}
		f := strings.Split(line, "|")
		if len(f) != 9 {
			t.Fatalf("invalid fixture row: %q", scanner.Text())
		}
		key := fixtureKey{f[0], f[1], f[2]}
		if _, ok := fixtureRows[key]; ok {
			t.Fatalf("duplicate fixture case %+v", key)
		}
		input := make(map[string]string)
		if f[3] != "" {
			for _, pair := range strings.Split(f[3], ";") {
				name, val, ok := strings.Cut(pair, "=")
				if !ok {
					t.Fatalf("bad input %q in %+v", pair, key)
				}
				input[name] = val
			}
		}
		parse := func(s string) uint32 {
			n, err := strconv.ParseUint(s, 10, 32)
			must(t, err)
			return uint32(n)
		}
		fixtureRows[key] = fixture{input, lockSnapshot{f[4], parse(f[5]), parse(f[6]), parse(f[7]), f[8]}, capturedAt}
	}
	must(t, scanner.Err())
	return fixtureRows
}

func ownerLock(row *Row, mode Mode, key string) Take {
	t := take(row, mode, Transaction, key, OwnerLockNamespace, []string{key})
	if mode == Tried {
		t.keys, t.answersGrants = []string{}, true
	}
	return t
}

func ownerWrite(row *Row, key string) Take {
	return Take{row: row, key: key, statement: Statement{Exclusive, Transaction, ownerWriteLock}, args: []any{OwnerLockNamespace, key}}
}

func fixtureTake(t *testing.T, conn *pgx.Conn, row *Row, statement Statement, in map[string]string) Take {
	t.Helper()
	mode, scope := statement.Mode, statement.Scope
	switch row {
	case &OwnerIssue, &OwnerArtifact, &OwnerProject:
		kind := strings.TrimPrefix(row.Name, "owner-lock/")
		key := kind + ":" + in[kind]
		switch statement.sql {
		case ownerWriteLock:
			return ownerWrite(row, key)
		case ownersTryShared:
			take := ownerLock(row, Tried, key)
			take.statement = statement
			return take
		}
		return ownerLock(row, mode, key)
	case &SessionOwner:
		if mode == Shared {
			return LockSessionOwnerShared(in["login"])
		}
		return take(&SessionOwner, Exclusive, Transaction, in["login"], []string{in["login"]})
	case &SessionTie:
		return LockSessionTie(in["session"])
	case &MachineLoginApprovals:
		return LockMachineLoginApprovals(in["email"], mode)
	case &AccessGroupName:
		return TakeOf(&AccessGroupName, Exclusive, Transaction, in["name"])
	case &SlackChannels:
		return TakeOf(&SlackChannels, Exclusive, Transaction)
	case &GroupOwner:
		return TakeOf(&GroupOwner, Exclusive, Transaction, in["owner"])
	case &AgentArtifacts:
		return TakeOf(&AgentArtifacts, mode, Transaction, in["session"])
	case &ProjectIssueDependencies:
		return TakeOf(&ProjectIssueDependencies, Exclusive, Transaction, in["project"])
	case &DeploymentIssueDependencies:
		return LockDeploymentIssueDependencies(mode)
	case &DependencyTree:
		return LockDependencyTree(in["root"], mode)
	case &MilestoneWaits:
		return LockMilestoneWaits()
	case &IssueCreateExternal:
		return LockExternalIssueCreation(in["reference"])
	case &RecipientsCatchUp:
		return TryRecipientsCatchUp()
	case &IssueRank:
		if mode == Tried {
			return TryIssueRanks([]string{in["project"]})
		}
		return LockIssueRank(in["project"])
	case &SpecTerms:
		return TakeOf(&SpecTerms, Exclusive, Transaction, in["root"])
	case &LensKind:
		return LockLensKind(in["id"])
	case &PersonMarks:
		return take(&PersonMarks, mode, Transaction, in["login"], PersonMarksNamespace, in["login"])
	case &TestHook:
		return take(&TestHook, Tried, Session, "", TestHookNamespace, int32(conn.PgConn().PID()))
	case &StoretestTemplateBuild:
		return TakeOf(&StoretestTemplateBuild, Exclusive, Session, in["class"])
	case &StoretestTemplateHold:
		return TakeOf(&StoretestTemplateHold, mode, Session, in["class"], in["template"])
	case &StoretestRun:
		return TakeOf(&StoretestRun, Tried, Session, in["key"])
	case &DashboardAssets:
		return LockDashboardAssets(mode)
	case &DeployProgram:
		return LockDeployProgram(in["repo"], in["program"], mode)
	case &DeployProgramSet:
		return LockDeployProgramSet(in["repo"], mode)
	case &DeliverySessionGroups:
		return TakeOf(&DeliverySessionGroups, Exclusive, Transaction)
	case &ProjectCopies:
		if mode == Tried {
			return TryProjectCopies(in["project"])
		}
		return LockProjectCopies(in["project"])
	case &ProjectArtifacts:
		return TakeOf(&ProjectArtifacts, mode, Transaction, in["project"])
	case &DocumentRoom:
		return LockDocumentRoom(in["room"], mode, scope)
	case &DocumentWords:
		return TryDocumentWords(in["document"])
	case &DutyLease:
		if statement.Scope == Transaction {
			return TryDutyLeaseForTransaction(in["lease"])
		}
		return LockDutyLease(in["lease"])
	case &SearchCoverageCounts:
		return LockSearchCoverageCounts().Embed(`set local statement_timeout = '5s'; ` + searchCoverageCountsSQL)
	case &FilesBackfill:
		return LockFilesBackfill()
	case &PriorityRank:
		return LockPriorityRank()
	case &ProcessRegistry:
		return LockProcessRegistry()
	case &BuildAnnounce:
		if scope == Session {
			return TryBuildAnnounceSession()
		}
		return TryBuildAnnounce()
	case &Migration:
		if scope == Transaction {
			return TryMigrationShared()
		}
		return LockMigration()
	case &WorkflowTaskAttemptKeysFill:
		return take(&WorkflowTaskAttemptKeysFill, Tried, Session, "", WorkflowTaskAttemptKeysFillKey)
	case &DeliveryChangeLog:
		return TakeOf(&DeliveryChangeLog, Exclusive, Transaction)
	case &LegionObservations:
		return LockLegionObservations()
	case &SearchItems:
		return TakeOf(&SearchItems, Exclusive, Transaction)
	case &SearchIndexBuild:
		return take(&SearchIndexBuild, Tried, Session, "", SearchIndexLockKey)
	case &IndexRetirement:
		return take(&IndexRetirement, Tried, Session, "", IndexRetirementKey)
	case &OwedIndexBuild:
		return take(&OwedIndexBuild, Tried, Session, "", OwedIndexLockKey)
	case &PullRequestLinkRead:
		number, err := strconv.Atoi(in["number"])
		must(t, err)
		switch statement.sql {
		case pullRequestLinkReadSharedTry:
			return TryPullRequestLinkReadShared(in["repo"], number)
		case pullRequestLinkReadTry:
			return Take{row: row, statement: statement, key: linkReadIdentity(in["repo"], int64(number)), args: []any{in["repo"], number}}
		case pullRequestLinkReadsSQL:
			return LockPullRequestLinkReads(in["repo"], []int64{int64(number)})
		case pullRequestLinkReadPairsSQL:
			return LockPullRequestLinkReadPairs([]string{in["repo"]}, []int{number})
		}
		return LockPullRequestLinkRead(in["repo"], number)
	case &RepositoryDefaultBranch:
		switch mode {
		case Tried:
			return Take{row: row, statement: statement, key: strings.ToLower(in["repo"]), args: []any{in["repo"]}}
		case Shared:
			return LockRepositoryHeadWrites([]string{in["repo"]})
		}
		return LockRepositoryDefaultBranch(in["repo"])
	case &MergeWindowPostBudget:
		return LockMergeWindowPostBudget(in["installation"])
	case &GitHubGraphQLSlot:
		installation, err := strconv.ParseInt(in["installation"], 10, 64)
		must(t, err)
		return take(&GitHubGraphQLSlot, Exclusive, Session, in["installation"]+":"+in["bulk"], installation, in["bulk"] == "true")
	case &GoingAgent:
		return LockGoingAgent(in["instance"])
	case &GoingRuns:
		if mode == Tried {
			return TryGoingRuns(in["login"])
		}
		return LockGoingRuns(in["login"])
	case &GoingPlanWrites:
		return TakeOf(&GoingPlanWrites, mode, Transaction, in["run"])
	case &ExternalLink:
		return TakeOf(&ExternalLink, Exclusive, Transaction, in["link"])
	case &ProvenSessions:
		return TakeOf(&ProvenSessions, mode, Transaction, in["project"])
	case &EventIDsRaise:
		return TryEventIDsRaise()
	case &PriorityMembers:
		return TakeOf(&PriorityMembers, Exclusive, Transaction)
	case &MeaningVectorIndexBuild:
		return LockMeaningVectorIndexBuild()
	case &MeaningGraphBuilds:
		return LockMeaningGraphBuilds()
	case &MeaningVectorPartition:
		return take(&MeaningVectorPartition, Tried, Transaction, "", MeaningVectorsPartitionKey)
	case &TextTreePartition:
		return take(&TextTreePartition, mode, scope, "", TextTreePartitionLockKey)
	case &GitHubSnippetCache:
		return TakeOf(&GitHubSnippetCache, Exclusive, Transaction)
	case &MergeBotStagingStart:
		return LockMergeBotStagingStart(in["repo"])
	case &SessionMoves:
		return TakeOf(&SessionMoves, Exclusive, Transaction, in["session"])
	case &CILaneControls:
		return LockCILaneControls()
	case &CILoss:
		switch statement.sql {
		case ciLossesSQL:
			return LockCILosses([]string{in["receipt"], in["receipt"]})
		case ciLossesTry:
			return TryCILosses([]string{in["receipt"]})
		}
		return LockCILoss(in["receipt"])
	case &GitHubSendAllowances:
		return LockGitHubSendAllowances([]string{in["share"], in["share"]})
	case &MergeWindowBase:
		return LockMergeWindowBase(in["repo"])
	case &MergeWindowReadinessCheck:
		return LockMergeWindowReadinessCheck(in["repo"], in["sha"])
	case &PushWaits:
		return LockPushWaits()
	case &HNSWFreezeWork:
		return LockHNSWFreezeWork(mode)
	case &ClickHouseMigration:
		return take(&ClickHouseMigration, Tried, Session, "", ClickHouseMigrationKey)
	case &MigrationRun:
		return take(&MigrationRun, Shared, Session, "", MigrationRunKey)
	case &BacklinkCountsExpansion:
		return TryBacklinkCountsExpansion()
	case &BacklinkCountsAsk:
		if statement.sql == backlinkCountsAskToFillTry {
			take := TryBacklinkCountsAsksToFill()
			try, _ := take.Fragment()
			return take.Embed(`select a from unnest($1::text[]) a where `+try, []string{in["ask"]})
		}
		take := TryBacklinkCountsMarkedAsks()
		try, _ := take.Fragment()
		return take.Embed(`select m.target_id from (values ($1::text)) m (target_id) where `+try, in["ask"])
	case &KeyFillBatchTurn:
		return TryKeyFillBatchTurn()
	case &SessionFirstUse:
		if mode == Tried {
			take := TrySessionFirstUses()
			try, _ := take.Fragment()
			return take.Embed(`select named.session from (select distinct unnest($1::text[]) as session offset 0) named where `+try, []string{in["session"]})
		}
		return LockSessionFirstUse(in["session"])
	case &SearchUpkeepRecount:
		return TrySearchUpkeepRecount()
	case &LegionFenceActivation:
		return LockLegionFenceActivation()
	case &LegionFenceGate:
		if mode == Shared {
			return LockLegionFenceGateIfWrote(in["project"])
		}
		return LockLegionFenceGate(in["project"])
	}
	t.Fatalf("no fixture take for %s", row.Name)
	return Take{}
}

func modeName(m Mode) string {
	return map[Mode]string{Exclusive: "exclusive", Shared: "shared", Tried: "tried", Tried | Shared: "tried shared"}[m]
}
func scopeName(s Scope) string {
	return map[Scope]string{Transaction: "transaction", Session: "session"}[s]
}

// TestEveryRowTakesItsKeyAtTheBase holds each row's key to the one the build before the registry
// took, so a build with the registry and a build without it share every lock. Each row, in each
// mode and scope it is taken in - each statement of its take, each mode of a row that a
// migration's SQL reaches (ReachedBy), the change log's SQL take beside its Go take, and each SQL
// mode's function (SQLModes) - takes the one advisory key that testdata/keys_at_base.txt records
// for it, read from pg_locks at the commit the file names for it (KeyCapturedAt, empty for the
// registry's original base, or the statement's own StatementCaptures entry). A key the file records
// that no take reaches fails too.
func TestEveryRowTakesItsKeyAtTheBase(t *testing.T) {
	t.Parallel()
	pool := testPool(t, true)
	fixtures := readFixture(t)
	for _, row := range Rows {
		if row == &PullRequestHeadIdentity {
			t.Run(row.Name, func(t *testing.T) { checkPullRequestHeadIdentity(t, pool) })
			continue
		}
		seen := make(map[fixtureKey]bool)
		statements := row.Statements
		if row.ReachedBy != "" {
			for _, mode := range []Mode{Exclusive, Shared, Tried} {
				if row.Modes&mode != 0 {
					statements = append(statements, Statement{Mode: mode, Scope: Transaction})
				}
			}
		}
		if row == &DeliveryChangeLog {
			statements = append(slices.Clone(statements), Statement{Mode: Exclusive, Scope: Transaction})
		}
		type baseCase struct {
			statement            Statement
			function, capturedAt string
		}
		cases := make([]baseCase, 0, len(statements)+len(row.SQLModes))
		for _, statement := range statements {
			capturedAt := row.KeyCapturedAt
			for _, c := range row.StatementCaptures {
				if c.Mode == captureMode(statement) && c.Scope == statement.Scope {
					capturedAt = c.KeyCapturedAt
				}
			}
			cases = append(cases, baseCase{statement, "", capturedAt})
		}
		for _, m := range row.SQLModes {
			cases = append(cases, baseCase{Statement{Mode: m.Mode, Scope: Transaction}, m.Function, m.KeyCapturedAt})
		}
		for _, c := range cases {
			key := fixtureKey{row.Name, modeName(captureMode(c.statement)), scopeName(c.statement.Scope)}
			want, exists := fixtures[key]
			if !exists {
				t.Errorf("no key fixture for %+v", key)
				continue
			}
			seen[key] = true
			if want.capturedAt != c.capturedAt {
				t.Errorf("%+v: fixture capture commit %q, the mode's capture commit in the registry %q (empty means the original base)", key, want.capturedAt, c.capturedAt)
			}
			name := key.row + "/" + key.mode + "/" + key.scope
			if c.function != "" {
				name += "/sql-function"
			} else if c.statement.sql == ownerWriteLock {
				name += "/write"
			} else if row == &DeliveryChangeLog && c.statement.sql == "" {
				name += "/trigger-function"
			}
			t.Run(name, func(t *testing.T) { checkBaseTake(t, pool, row, c.statement, c.function, want) })
		}
		for key := range seen {
			delete(fixtures, key)
		}
	}
	for key := range fixtures {
		t.Errorf("key fixture has no registry take: %+v", key)
	}
}

func captureMode(s Statement) Mode {
	if s.triesShared() {
		return Tried | Shared
	}
	return s.Mode
}

func checkPullRequestHeadIdentity(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	holder, err := pool.Begin(ctx)
	must(t, err)
	defer holder.Rollback(ctx)
	const repositoryID, pullID int64 = 4294967297, 8589934594
	_, err = LockPullRequestHeadIdentities([]int64{repositoryID, repositoryID}, []int64{pullID, pullID + 1}).Exec(ctx, holder)
	must(t, err)
	probe, err := pool.Begin(ctx)
	must(t, err)
	defer probe.Rollback(ctx)
	for _, sample := range []struct {
		repositoryID, pullID int64
		free                 bool
	}{
		{repositoryID, pullID, false},
		{repositoryID, pullID + 1, false},
		{repositoryID, pullID + 2, true},
		{repositoryID + 1, pullID, true},
	} {
		var free bool
		must(t, probe.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended(
			'pull-request-head-identity:' || $1::bigint::text || ':' || $2::bigint::text, 0))`,
			sample.repositoryID, sample.pullID).Scan(&free))
		if free != sample.free {
			t.Errorf("pull identity (%d, %d) free = %v, want %v", sample.repositoryID, sample.pullID, free, sample.free)
		}
	}
}

type fixtureRunner interface {
	Execer
	RowQuerier
	Querier
}

func meaningVectorsOwnerStatement(t *testing.T, pool *pgxpool.Pool, mode Mode) string {
	t.Helper()
	function, take, kind, id := "meaning_vectors_sync", `perform (pg_advisory_xact_lock_shared\(.*\));`, "p_kind", "p_id"
	switch mode {
	case Tried:
		function, take, kind, id = "meaning_vectors_fill_batch", `select (pg_try_advisory_xact_lock\(.*\)) as held`, "o.kind", "o.owner"
	case Exclusive:
		function, take, kind, id = "meaning_vectors_delete_copies", `perform (pg_advisory_xact_lock\(.*\))\n`, "p_kind", "k.key"
	}
	return "select " + strings.NewReplacer(kind, "$1::text", id, "$2::text").Replace(takeInFunction(t, pool, function, take))
}

func documentWordsStatement(t *testing.T, pool *pgxpool.Pool, function string) string {
	t.Helper()
	take := takeInFunction(t, pool, function, `perform (pg_advisory_xact_lock\(.*\));`)
	return "select " + strings.ReplaceAll(take, "old.artifact_id::text", "$1::text")
}

func takeInFunction(t *testing.T, pool *pgxpool.Pool, function, take string) string {
	t.Helper()
	var body string
	must(t, pool.QueryRow(t.Context(), `select prosrc from pg_proc where oid = to_regproc($1)`, "public."+function).Scan(&body))
	found := regexp.MustCompile(take).FindStringSubmatch(body)
	if found == nil {
		t.Fatalf("%s holds no take that matches %s", function, take)
	}
	return found[1]
}

func triggerFunctionTake(t *testing.T, pool *pgxpool.Pool, function, take, input string) string {
	t.Helper()
	var body string
	must(t, pool.QueryRow(t.Context(), `select prosrc from pg_proc where oid = to_regproc($1)`, "public."+function).Scan(&body))
	found := regexp.MustCompile(take).FindStringSubmatch(body)
	if found == nil {
		t.Fatalf("%s takes no advisory key", function)
	}
	if input == "" {
		return "select " + found[1]
	}
	return "select " + strings.ReplaceAll(found[1], input, "$1::text")
}

func checkBaseTake(t *testing.T, pool *pgxpool.Pool, row *Row, statement Statement, function string, want fixture) {
	t.Helper()
	ctx := t.Context()
	pooled, err := pool.Acquire(ctx)
	must(t, err)
	conn := pooled.Hijack()
	defer func() { _ = conn.Close(context.Background()); ReportClosed(conn) }()
	var q fixtureRunner = conn
	if statement.Scope == Transaction {
		tx, err := conn.Begin(ctx)
		must(t, err)
		q = tx
		defer func() { _ = tx.Rollback(context.Background()) }()
	}
	var take Take
	switch {
	case row == &DocumentWords && function != "":
		_, err = q.Exec(ctx, documentWordsStatement(t, pool, function), want.input["document"])
		must(t, err)
	case function == "legion_fence_activation":
		_, err = q.Exec(ctx, `insert into public.server_processes (instance, owner_lock_protocol, schema_version) values (gen_random_uuid(), 1, 25)`)
		must(t, err)
	case function == "events_row_security_stamp":
		statement := triggerFunctionTake(t, pool, function, `perform (pg_advisory_xact_lock_shared\(1397052243, .*\));`, "(t.payload ->> 'session_id')")
		_, err = q.Exec(ctx, statement, want.input["session"])
		must(t, err)
	case function != "":
		_, err = q.Exec(ctx, `select public.`+function+`()`)
		must(t, err)
	case row == &DeliveryChangeLog && statement.sql == "":
		_, err = q.Exec(ctx, `select delivery_change_log('settings', null, null, null, null, null)`)
		must(t, err)
	case row == &PersonNodesSession || row == &PersonNodesPerson:
		_, err = q.Exec(ctx, `select public.person_nodes_lock($1, array[$2])`, row.Name, want.input["value"])
		must(t, err)
	case row == &SourceValue && statement.Mode == Shared:
		_, err = q.Exec(ctx, `select public.lock_unfound_item_sources('{}', '{}', array[$1], '{}')`, want.input["issue"])
		must(t, err)
	case row == &SourceValue:
		_, err = q.Exec(ctx, `create temporary table fixture_issues (key text)`)
		must(t, err)
		_, err = q.Exec(ctx, `create trigger fixture_value_lock before insert on fixture_issues for each row execute function public.issues_value_lock()`)
		must(t, err)
		_, err = q.Exec(ctx, `insert into fixture_issues values ($1)`, want.input["issue"])
		must(t, err)
	case row == &MeaningVectorsOwner:
		_, err = q.Exec(ctx, meaningVectorsOwnerStatement(t, pool, statement.Mode), want.input["kind"], want.input["id"])
		must(t, err)
	case row == &CommandBarItem:
		_, err = q.Exec(ctx, `select public.going_copies_lock('a guard', $1::uuid)`, want.input["item"])
		must(t, err)
	case row == &SearchCoverageIssue:
		sql := triggerFunctionTake(t, pool, "search_coverage_issue_refresh", `perform (pg_catalog\.pg_advisory_xact_lock\(.*\));`, "p_key")
		_, err = q.Exec(ctx, sql, want.input["issue"])
		must(t, err)
	default:
		if row == &LegionFenceGate && statement.Mode == Shared {
			_, err = q.Exec(ctx, `select txid_current()`)
			must(t, err)
		}
		take = fixtureTake(t, conn, row, statement, want.input)
		switch {
		case strings.Contains(statement.sql, "public.owner_lock("):
			rows, err := take.Query(ctx, q)
			must(t, err)
			if !rows.Next() {
				t.Fatalf("owner lock returned no row: %v", rows.Err())
			}
			rows.Close()
			must(t, rows.Err())
		case take.answersGrants:
			rows, err := take.Query(ctx, q)
			must(t, err)
			answered, err := pgx.CollectRows(rows, pgx.RowTo[string])
			must(t, err)
			granted := take.key
			if granted == "" {
				if len(want.input) != 1 {
					t.Fatalf("%s's fixture has inputs %v, want the one input its try answers", row.Name, want.input)
				}
				for _, value := range want.input {
					granted = value
				}
			}
			if !slices.Equal(answered, []string{granted}) {
				t.Fatalf("an uncontended try of %s's key answered %q, want %q", row.Name, answered, granted)
			}
		case take.firstRefused:
			rows, err := take.Query(ctx, q)
			must(t, err)
			if rows.Next() {
				t.Fatalf("an uncontended try of several keys answered a refused key: %v", rows.RawValues())
			}
			rows.Close()
			must(t, rows.Err())
		case statement.Mode == Tried:
			var granted bool
			var err error
			if row == &SearchIndexBuild {
				granted, err = take.TryInExecMode(ctx, conn)
			} else {
				granted, err = take.Try(ctx, q)
			}
			must(t, err)
			if !granted {
				t.Fatal("uncontended try did not grant")
			}
		case row == &SpecTerms:
			must(t, take.Scan(ctx, q, nil))
		default:
			_, err = take.Exec(ctx, q)
			must(t, err)
		}
	}
	if row == &TestHook {
		pid, err := strconv.ParseUint(want.input["pid"], 10, 32)
		must(t, err)
		if uint32(pid) != want.lock.Object {
			t.Fatal("fixture test-hook object is not its captured PID")
		}
		want.lock.Object = conn.PgConn().PID()
	}
	snapshots, err := q.Query(ctx, `select locktype, classid, objid, objsubid, mode from pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory' and granted`)
	must(t, err)
	got, err := pgx.CollectRows(snapshots, pgx.RowToStructByPos[lockSnapshot])
	must(t, err)
	if !slices.Equal(got, []lockSnapshot{want.lock}) {
		t.Errorf("locks: %+v, want %+v", got, want.lock)
	}
	if take.unlocks() {
		freed, err := take.Unlock().Try(ctx, conn)
		must(t, err)
		if !freed {
			t.Errorf("the registry unlock did not release %s", row.Name)
		}
	}
}

func duplicateKeys(rows []*Row, hash func(KeyPart) (int64, error)) ([]string, error) {
	seen := make(map[Key]string)
	var problems []string
	for _, row := range rows {
		key := row.Key
		for _, part := range []*KeyPart{&key.First, &key.Second} {
			if hash == nil || part.Form != HashLiteral && part.Form != ExtendedHashLiteral {
				continue
			}
			value, err := hash(*part)
			if err != nil {
				return nil, fmt.Errorf("%s: hash constant %q: %w", row.Name, part.Text, err)
			}
			*part = literal(value)
		}
		if other, exists := seen[key]; exists {
			problems = append(problems, fmt.Sprintf("%s and %s give one key (%+v)", other, row.Name, key))
		} else {
			seen[key] = row.Name
		}
	}
	return problems, nil
}

// TestNoTwoRowsGiveOneKey refuses two rows with one key form, each hashed name (HashLiteral,
// ExtendedHashLiteral) replaced by its hashtext or hashtextextended as Postgres computes it, so a
// hashed name that equals another row's literal key is refused too (duplicateKeys).
func TestNoTwoRowsGiveOneKey(t *testing.T) {
	t.Parallel()
	pool := testPool(t, false)
	problems, err := duplicateKeys(Rows, func(name KeyPart) (value int64, err error) {
		hash := `select hashtext($1)::bigint`
		if name.Form == ExtendedHashLiteral {
			hash = `select hashtextextended($1, 0)`
		}
		err = pool.QueryRow(t.Context(), hash, name.Text).Scan(&value)
		return
	})
	must(t, err)
	for _, problem := range problems {
		t.Error(problem)
	}
}

func TestTheKeyCheckNamesAPlantedDuplicate(t *testing.T) {
	t.Parallel()
	planted := IssueRank
	planted.Name = "planted-rank"
	problems, err := duplicateKeys(append(slices.Clone(Rows), &planted), nil)
	must(t, err)
	if len(problems) != 1 || !strings.Contains(problems[0], "issue-rank and planted-rank give one key") {
		t.Fatalf("duplicate check returned %v, want one problem naming issue-rank and planted-rank", problems)
	}
}

// LockPullRequestLinkRead takes the link-read lock of pull request number of repo, as its head
// write does before it reads the head's row.
func LockPullRequestLinkRead(repo string, number int) Take {
	return take(&PullRequestLinkRead, Exclusive, Transaction, linkReadIdentity(repo, int64(number)), repo, number)
}

// LockRepositoryDefaultBranch takes the default-branch lock of repo exclusive, as a write of the
// repository's default branch does before it records the branch.
func LockRepositoryDefaultBranch(repo string) Take {
	return take(&RepositoryDefaultBranch, Exclusive, Transaction, strings.ToLower(repo), repo)
}

// LockRepositoryHeadWrites takes the default-branch lock of each of repos shared, in one
// statement that takes each repository's key once, its name in lower case, in the order of the
// keys, as a pull request's head write does for its repository and the walk of stored merged pull
// requests does for the repositories it writes, before their link-read locks.
func LockRepositoryHeadWrites(repos []string) Take {
	t := take(&RepositoryDefaultBranch, Shared, Transaction, "", repos)
	t.keys = make([]string, 0, len(repos))
	for _, repo := range repos {
		t.keys = append(t.keys, strings.ToLower(repo))
	}
	t.keys = distinctKeys(t.keys)
	return t
}

// The graph names each class by its row, so the order places each row of the registry once and
// no other class.
func TestTheOrderPlacesEachRowOnce(t *testing.T) {
	t.Parallel()
	placed := map[string]int{}
	for _, class := range Order {
		placed[class]++
	}
	for _, row := range Rows {
		if placed[row.Name] != 1 {
			t.Errorf("Order places %s %d times, want once", row.Name, placed[row.Name])
		}
		delete(placed, row.Name)
	}
	for class := range placed {
		t.Errorf("Order places %s, which is no row of the registry", class)
	}
}
