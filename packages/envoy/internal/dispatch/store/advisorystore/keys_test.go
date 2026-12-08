package advisorystore

//ci:reads packages/envoy/internal/dispatch/store/migrations/*.up.sql testPool applies the migrations needed by the lock key and hold tests.
//ci:reads packages/envoy/internal/dispatch/store/advisorystore/testdata/keys_at_base.txt TestEveryRowTakesItsKeyAtTheBase compares pg_locks with this fixture.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func testPool(t *testing.T, migrate bool) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL is not set")
	}
	database := testdb.DatabaseOn(t, base, "", "dispatch_advisory")
	config, err := pgxpool.ParseConfig(database)
	if err != nil {
		t.Fatal("invalid advisory test database configuration")
	}
	TracePool(config)
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	if migrate {
		for _, name := range []string{
			"0093_delivery_session_groups", "0100_delivery_changes", "0104_delivery_session_groups_changes",
			"0135_server_processes", "0136_dashboard_assets", "20261115100924_server_processes_owner_lock_protocol",
			"20261115200014_owner_lock_legacy_gate", "20261121130000_session_owners",
			"20261130115613_dashboard_builds_last_live", "20261202073945_owner_lock_gate_retired",
			// priority_members_lock and priority_members_lock_shared are installed below without
			// their triggers.
		} {
			p, err := os.ReadFile("../migrations/" + name + ".up.sql")
			must(t, err)
			if _, err := pool.Exec(t.Context(), string(p)); err != nil {
				t.Fatalf("apply %s: %v", name, err)
			}
		}
		// The priority_members lock's two functions belong to migrations whose triggers need the
		// whole schema, so only the functions, in each migration's own text, are installed here.
		for _, f := range []struct{ migration, function string }{
			{"20261203101732_priority_members", "priority_members_lock"},
			{"20261206010100_priority_members_fields", "priority_members_lock_shared"},
		} {
			p, err := os.ReadFile("../migrations/" + f.migration + ".up.sql")
			must(t, err)
			function := regexp.MustCompile(`(?s)create or replace function ` + f.function + `\(\).*?end \$\$;`).Find(p)
			if function == nil {
				t.Fatalf("%s defines no %s", f.migration, f.function)
			}
			if _, err := pool.Exec(t.Context(), string(function)); err != nil {
				t.Fatalf("install %s's %s: %v", f.migration, f.function, err)
			}
		}
	}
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
	defer file.Close()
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

const tieSessionFixtureSQL = `
		with locked as (
			` + sessionOwnerSharedFragment + `
		), written as (
			insert into session_owners (session_id, login)
			select $1, $2 from locked
			where not exists (
				select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2)
			returning 1
		)
		select count(*), (select pg_notify('dispatch_session_access_changed', '') from written limit 1) from written
	`

func fixtureTake(t *testing.T, conn *pgx.Conn, row *Row, statement Statement, in map[string]string) Take {
	t.Helper()
	mode, scope := statement.Mode, statement.Scope
	switch row {
	case &OwnerIssue, &OwnerArtifact, &OwnerProject:
		kind := strings.TrimPrefix(row.Name, "owner-lock/")
		key := kind + ":" + in[kind]
		if statement.sql == ownerWriteLock {
			return OwnerWrite(key)
		}
		return OwnerLocks(mode, []string{key})
	case &SessionOwner:
		if mode == Shared {
			take := TieSession(in["session"], in["login"])
			_, args := take.SQL()
			return take.Embed(tieSessionFixtureSQL, args...)
		}
		return LockSessionOwners([]string{in["login"]})
	case &MachineLoginApprovals:
		return LockMachineLoginApprovals(in["email"], mode)
	case &AccessGroupName:
		return LockAccessGroupName(in["name"])
	case &SlackChannels:
		return LockSlackChannels()
	case &GroupOwner:
		return LockGroupOwner(in["owner"])
	case &AgentArtifacts:
		return LockAgentArtifacts(in["session"])
	case &ProjectIssueDependencies:
		return LockProjectIssueDependencies(in["project"])
	case &DeploymentIssueDependencies:
		return LockDeploymentIssueDependencies()
	case &IssueRank:
		if statement.Mode == Tried {
			return TryLockIssueRanks([]string{in["project"]})
		}
		return LockIssueRank(in["project"])
	case &SpecTerms:
		return LockSpecTerms(in["root"])
	case &LensKind:
		return LockLensKind(in["kind"])
	case &PersonMarks:
		return LockPersonMarks(in["login"], mode)
	case &TestHook:
		return LockTestHook(conn)
	case &DashboardAssets:
		return LockDashboardAssets(mode)
	case &DeployProgram:
		return LockDeployProgram(in["repo"], in["program"])
	case &DeliverySessionGroups:
		return LockDeliverySessionGroups()
	case &ConditionalEditQueue:
		return LockConditionalEditQueue(in["artifact"])
	case &ProjectCopies:
		return LockProjectCopies(in["project"])
	case &DecisionStep:
		return LockDecisionStep(mode)
	case &DecisionRestore:
		return LockDecisionRestore(mode)
	case &ProjectArtifacts:
		return LockProjectArtifacts(in["project"])
	case &DocumentRoom:
		return LockDocumentRoom(in["room"], mode, scope)
	case &DutyLease:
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
		return TryBuildAnnounce()
	case &RepoRename:
		return LockRepoRename()
	case &Migration:
		return LockMigration()
	case &DeliveryChangeLog:
		return LockDeliveryChangeLog()
	case &LegionObservations:
		return LockLegionObservations()
	case &SearchItems:
		return LockSearchItems()
	case &PullRequestLinkRead:
		number, err := strconv.Atoi(in["number"])
		must(t, err)
		if statement.sql == pullRequestLinkReadsSQL {
			return LockPullRequestLinkReads(in["repo"], []int64{int64(number)})
		}
		return LockPullRequestLinkRead(in["repo"], number)
	case &MergeWindowPostBudget:
		return LockMergeWindowPostBudget(in["installation"])
	case &PriorityMembers:
		return LockPriorityMembers()
	}
	t.Fatalf("no fixture take for %s", row.Name)
	return Take{}
}

func modeName(m Mode) string {
	return map[Mode]string{Exclusive: "exclusive", Shared: "shared", Tried: "tried"}[m]
}
func scopeName(s Scope) string {
	return map[Scope]string{Transaction: "transaction", Session: "session"}[s]
}

func TestEveryRowTakesItsKeyAtTheBase(t *testing.T) {
	t.Parallel()
	pool := testPool(t, true)
	fixtures := readFixture(t)
	for _, row := range Rows {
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
			// The Go take must match the existing SQL take, not replace its check.
			statements = append(slices.Clone(statements), Statement{Mode: Exclusive, Scope: Transaction})
		}
		for _, statement := range statements {
			key := fixtureKey{row.Name, modeName(statement.Mode), scopeName(statement.Scope)}
			want, exists := fixtures[key]
			if !exists {
				t.Errorf("no key fixture for %+v", key)
				continue
			}
			seen[key] = true
			if want.capturedAt != row.KeyCapturedAt {
				t.Errorf("%+v: fixture capture commit %q, row capture commit %q (empty means the original base)", key, want.capturedAt, row.KeyCapturedAt)
			}
			name := key.row + "/" + key.mode + "/" + key.scope
			if statement.sql == ownerWriteLock {
				name += "/write"
			} else if row == &DeliveryChangeLog && statement.sql == "" {
				name += "/trigger-function"
			} else if statement.sql == pullRequestLinkReadsSQL {
				name += "/park"
			} else if statement.sql == issueRanksSQL {
				name += "/projects"
			}
			t.Run(name, func(t *testing.T) { checkBaseTake(t, pool, row, statement, want) })
		}
		for key := range seen {
			delete(fixtures, key)
		}
	}
	for key := range fixtures {
		t.Errorf("key fixture has no registry take: %+v", key)
	}
}

type fixtureRunner interface {
	Execer
	RowQuerier
	Querier
}

func checkBaseTake(t *testing.T, pool *pgxpool.Pool, row *Row, statement Statement, want fixture) {
	t.Helper()
	ctx := t.Context()
	pooled, err := pool.Acquire(ctx)
	must(t, err)
	// These session takes belong to this test case, including the test-hook lock that is
	// intentionally never unlocked. Close rather than return a connection with a leaked lock.
	conn := pooled.Hijack()
	defer func() { _ = conn.Close(context.Background()); ReportClosed(conn) }()
	var q fixtureRunner = conn
	if statement.Scope == Transaction {
		tx, err := conn.Begin(ctx)
		must(t, err)
		q = tx
		defer tx.Rollback(context.Background())
	}
	var take Take
	switch {
	case row == &OwnerLockGate:
		// Exercise the retained SQL helper, not a new Go take: the try is shared and
		// exists only for an in-flight last-release owner_lock body.
		var legacy bool
		must(t, q.QueryRow(ctx, `select public.owner_lock_fleet(600, 3600)`).Scan(&legacy))
		if legacy {
			t.Fatal("the compatibility fleet helper found an earlier build in an empty fleet")
		}
	case row == &DeliveryChangeLog && statement.sql == "":
		_, err = q.Exec(ctx, `select delivery_change_log('settings', null, null, null, null, null)`)
		must(t, err)
	case row == &PriorityMembers && statement.Mode == Shared:
		// The shared function is SQL-only; the exclusive case drives the real Go take.
		_, err = q.Exec(ctx, statement.sql)
		must(t, err)
	default:
		take = fixtureTake(t, conn, row, statement, want.input)
		switch {
		case take.owners:
			rows, err := take.Query(ctx, q)
			must(t, err)
			if !rows.Next() {
				t.Fatalf("owner lock returned no row: %v", rows.Err())
			}
			rows.Close()
			must(t, rows.Err())
		case row == &IssueRank && statement.Mode == Tried:
			var project string
			var key int64
			var granted bool
			must(t, take.Scan(ctx, q, &project, &key, &granted))
			if !granted || project != want.input["project"] {
				t.Fatal("uncontended rank try did not grant its project")
			}
		case statement.Mode == Tried:
			granted, err := take.Try(ctx, q)
			must(t, err)
			if !granted {
				t.Fatal("uncontended try did not grant")
			}
		case row == &SessionOwner && statement.Mode == Shared:
			var written int
			must(t, take.Scan(ctx, q, &written, nil))
			if written != 1 {
				t.Fatalf("session write returned %d, want 1", written)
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
	if statement.Scope == Session && row.unlockSQL != "" {
		freed, err := take.Unlock().Try(ctx, conn)
		must(t, err)
		if !freed {
			t.Errorf("the registry unlock did not release %s", row.Name)
		}
	}
}

// A nil hash function compares declared forms; the Postgres check also compares the values
// of constant hash expressions against one another and against numeric constants.
func duplicateKeys(rows []*Row, hash func(string) (int64, error)) ([]string, error) {
	seen := make(map[Key]string)
	var problems []string
	for _, row := range rows {
		key := row.Key
		for _, part := range []*KeyPart{&key.First, &key.Second} {
			if hash == nil || part.Form != HashLiteral {
				continue
			}
			value, err := hash(part.Text)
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

func TestNoTwoRowsGiveOneKey(t *testing.T) {
	t.Parallel()
	pool := testPool(t, false)
	problems, err := duplicateKeys(Rows, func(name string) (value int64, err error) {
		err = pool.QueryRow(t.Context(), `select hashtext($1)::bigint`, name).Scan(&value)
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

// Nonblocking tries cannot prove acquisition order with a wait deadline. The actual PostgreSQL
// plan must number the deduplicated numeric keys in ascending order and call the volatile try
// function on each next key only after the one before it was granted.
func TestTheIssueRanksTryTakesEachKeyOnceInKeyOrder(t *testing.T) {
	t.Parallel()
	pool := testPool(t, false)
	ctx := t.Context()
	var high, low string
	must(t, pool.QueryRow(ctx, `
		with names as (select 'R' || g as p, hashtext('issue-rank:R' || g)::bigint as k from generate_series(1, 64) as g)
		select a.p, b.p from names a join names b on a.p collate "C" < b.p collate "C" and a.k > b.k
		order by a.p collate "C", b.p collate "C" limit 1`).Scan(&high, &low))
	sql, args := TryLockIssueRanks([]string{high, low, high}).SQL()
	var plan json.RawMessage
	must(t, pool.QueryRow(ctx, "explain (verbose, format json) "+sql, args...).Scan(&plan))
	// The full JSON is retained in verbose test output as PostgreSQL-version evidence.
	t.Logf("PostgreSQL try-lock plan: %s", plan)
	// Check the structural order below, rather than relying on the returned row order alone.
	requireRankTryPlan(t, plan)
	type grant struct {
		Project string
		Key     int64
		Granted bool
	}
	read := func(tx pgx.Tx, projects []string) []grant {
		rows, err := TryLockIssueRanks(projects).Query(ctx, tx)
		must(t, err)
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[grant])
		must(t, err)
		return got
	}
	for _, blocked := range []string{high, low} {
		t.Run("held-"+blocked, func(t *testing.T) {
			holder, err := pool.Begin(ctx)
			must(t, err)
			defer holder.Rollback(context.Background())
			_, err = LockIssueRank(blocked).Exec(ctx, holder)
			must(t, err)
			tx, err := pool.Begin(ctx)
			must(t, err)
			defer tx.Rollback(context.Background())
			got := read(tx, []string{high, low, high})
			// The try stops at the held key: holding the higher key, it gets the lower one first;
			// holding the lower key, it never tries the higher one.
			want := []grant{{Project: low, Granted: blocked != low}}
			if blocked == high {
				want = append(want, grant{Project: high})
			}
			if len(got) != len(want) || len(got) == 2 && got[0].Key >= got[1].Key {
				t.Fatalf("held %s: tries = %+v, want ascending numeric keys up to the held one", blocked, got)
			}
			for i := range got {
				if got[i].Project != want[i].Project || got[i].Granted != want[i].Granted {
					t.Fatalf("held %s: tries = %+v, want %+v", blocked, got, want)
				}
			}
			var locks int
			must(t, pool.QueryRow(ctx, `select count(*) from pg_locks
				where pid = $1 and database = (select oid from pg_database where datname = current_database())
					and locktype = 'advisory'`, tx.Conn().PgConn().PID()).Scan(&locks))
			if locks != len(got)-1 {
				t.Fatalf("held %s: the try holds %d advisory locks, want the %d it was granted", blocked, locks, len(got)-1)
			}
		})
	}
	var shared []string
	must(t, pool.QueryRow(ctx, `
		select array_agg(p order by p collate "C") from (
			select 'K' || g as p, hashtext('issue-rank:K' || g) as k from generate_series(1, 300000) as g
		) as names group by k having count(*) > 1 limit 1`).Scan(&shared))
	tx, err := pool.Begin(ctx)
	must(t, err)
	defer tx.Rollback(context.Background())
	got := read(tx, shared)
	if len(got) != 1 || got[0].Project != shared[0] || !got[0].Granted {
		t.Fatalf("colliding projects %v: %+v, want one granted representative", shared, got)
	}
}

// requireRankTryPlan holds the try-lock plan to taking each distinct numeric key once, in
// ascending order, up to its first refused key.
func requireRankTryPlan(t *testing.T, raw []byte) {
	t.Helper()
	plan := explaintest.OnePlan(t, raw)
	if problem := explaintest.RankTryPlanProblem(t, plan, IssueRank.Key.First.Text, "pg_try_advisory_xact_lock"); problem != "" {
		t.Fatalf("the try-lock plan does not take each distinct numeric key in ascending order up to the first refused one: %s: %s", problem, raw)
	}
}
