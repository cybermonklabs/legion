//go:build testhooks

package store

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/pgdsn"
)

const LargeArgumentBytesForTest = largeArgumentBytes

const MeaningVectorsIndexLockKeyForTest = meaningVectorsIndexLockKey

// TestHooksListener returns the test-hook fan-out's own connection, as Dedicated does. It is no row
// of the pool table, so ListenerConnections counts what production holds.
func (p *Pool) TestHooksListener(ctx context.Context) (*pgx.Conn, error) {
	return p.Dedicated(ctx, p.applicationName("dispatch-test-hooks"))
}

// ServerTriggersForTest names the triggers that the key fill knows from a running server alone, by their table, each with the
// table to which it adds rows.
func ServerTriggersForTest() map[string]map[string]string { return serverTriggers }

// RowSecurityClosingSQLForTest renders the key columns that the named tables lack, and the key stamps and the row policies that
// they get once a migration closes them.
func RowSecurityClosingSQLForTest(names ...string) (string, error) {
	classes := maps.Clone(RowSecurityClasses)
	for _, name := range names {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	keyed, err := rowSecuritySQL(classes, names)
	if err != nil {
		return "", err
	}
	var closing strings.Builder
	for _, name := range names {
		closing.WriteString(keyed.Columns[name])
		if len(classes[name].Parents) != 0 {
			stamp, err := classes.stampSQL(name)
			if err != nil {
				return "", err
			}
			closing.WriteString(stamp)
		}
		policies, err := rowSecurityPolicySQL(classes, name)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&closing, "drop policy if exists %s on %s;\n%s", openRolePolicy.Name, pgx.Identifier{"public", name}.Sanitize(), policies)
	}
	return closing.String(), nil
}

func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

func (s *Store) SetClockForTest(c clock.Clock) { s.locking.Clock = c }

func (r retiredIndex) unique() bool { return strings.HasPrefix(r.definition, "CREATE UNIQUE ") }

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		create := "create index"
		if index.unique() {
			create = "create unique index"
		}
		statements[i] = create + " concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }

// ConnForTest is the connection that tx runs on, which a transaction of a Pool refuses to hand out.
// What a test sends there reaches no record of the transaction.
func ConnForTest(tx pgx.Tx) *pgx.Conn { return pgxConnOf(tx) }

// PeopleSeeingProjectsSQLForTest is the set form of accessrule.PersonSeesProjectSQL, whose package holds the two equal.
func PeopleSeeingProjectsSQLForTest(schema, projects string) string {
	return peopleSeeingProjectsSQL(schema, projects)
}

// PgxPoolForTest is the pool behind s, for a test that compares the one a tracer names.
func (s SeparatePool) PgxPoolForTest() *pgxpool.Pool { return s.pool }

// WithoutOwableIndexesEnv, set to 1 in a test process, has each template storetest builds drop
// every index of the store's owable set (Store.OwableIndexes) once it is built, under a name of its
// own, and has each database storetest hands out read once opened, failing its test where one of
// those indexes stands (CheckNoOwableIndexStandsForTest). Such a database is a deployment's while
// the background job still owes those indexes, on which the reads of their tables, and the
// migrations after them, must work as they do with the indexes built.
const WithoutOwableIndexesEnv = "DISPATCH_TEST_WITHOUT_OWABLE_INDEXES"

func (s *Store) standingOwableIndexes(ctx context.Context) (owable int, standing []pgx.Identifier, err error) {
	indexes, err := s.OwableIndexes()
	if err != nil {
		return 0, nil, fmt.Errorf("read the owable indexes: %w", err)
	}
	schemas, names := make([]string, len(indexes)), make([]string, len(indexes))
	for i, index := range indexes {
		schemas[i], names[i] = index.Schema, index.Index
	}
	rows, err := s.Pool.Query(ctx, `select n.nspname::text, c.relname::text
		from unnest($1::text[], $2::text[]) owable (schema, name)
		join pg_namespace n on n.nspname = owable.schema
		join pg_class c on c.relnamespace = n.oid and c.relname = owable.name and c.relkind in ('i', 'I')
		order by 1, 2`, schemas, names)
	if err == nil {
		standing, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
			var schema, name string
			err := row.Scan(&schema, &name)
			return pgx.Identifier{schema, name}, err
		})
	}
	if err != nil {
		return 0, nil, fmt.Errorf("read which owable indexes stand: %w", err)
	}
	return len(indexes), standing, nil
}

// DropOwableIndexesForTest drops each index of the store's owable set that stands on its database
// (standingOwableIndexes) and no other index, and answers how many it dropped of how many the set
// holds. Where one of them replaces a retired index, it first builds the retired one again: a
// deployment's stands until its replacement is built, and a unique one keeps its rule until then.
func (s *Store) DropOwableIndexesForTest(ctx context.Context) (dropped, owable int, err error) {
	owable, standing, err := s.standingOwableIndexes(ctx)
	if err != nil {
		return 0, 0, err
	}
	if len(standing) > 0 {
		rebuilds := RetiredIndexRebuildsForTest()
		for i, index := range retiredIndexes {
			if !slices.ContainsFunc(standing, func(owable pgx.Identifier) bool {
				return owable[0] == index.schema && owable[1] == index.replacement
			}) {
				continue
			}
			if _, err := s.Pool.Exec(ctx, rebuilds[i]); err != nil {
				return 0, owable, fmt.Errorf("build the retired index %s again before its replacement goes: %w", index.name, err)
			}
		}
		names := make([]string, len(standing))
		for i, index := range standing {
			names[i] = index.Sanitize()
		}
		if _, err := s.Pool.Exec(ctx, "drop index if exists "+strings.Join(names, ", ")); err != nil {
			return 0, owable, fmt.Errorf("drop the owable indexes: %w", err)
		}
	}
	return len(standing), owable, nil
}

// CheckNoOwableIndexStandsForTest answers an error naming, as schema.name, each index of the store's
// owable set that stands on its database (standingOwableIndexes), and nil where none does: the check
// of a test process under WithoutOwableIndexesEnv=1, which drops each such index from every template
// it builds (DropOwableIndexesForTest).
func (s *Store) CheckNoOwableIndexStandsForTest(ctx context.Context) error {
	_, standing, err := s.standingOwableIndexes(ctx)
	if err != nil || len(standing) == 0 {
		return err
	}
	names := make([]string, len(standing))
	for i, index := range standing {
		names[i] = strings.Join(index, ".")
	}
	return fmt.Errorf("the owable indexes %s stand on the database, though %s=1 drops each from every template", strings.Join(names, ", "), WithoutOwableIndexesEnv)
}

// SetTurnLimitsForTest sets the limits of the writers that wait for their turn on p, before its first write.
func (p *Pool) SetTurnLimitsForTest(limits TurnLimits) {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	p.turns.limits = limits
}

// OwnerTryStatement is the statement by which a write in its turn (Pool.BeginInTurn) tries the locks
// of owners. It answers one row for each lock that it took.
const OwnerTryStatement = ownersTryLock

// WritersInMemoryForTest is how many writers of p wait for their turn with no connection.
func (p *Pool) WritersInMemoryForTest() int {
	_, inMemory := p.WritersWaitingForTest()
	return inMemory
}

// WritersWaitingForTest is, at one moment, how many writers of p wait for their turn in Postgres's
// line and how many wait with no connection.
func (p *Pool) WritersWaitingForTest() (inLine, inMemory int) {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	seen := map[*turn]bool{}
	for _, turns := range p.turns.byLock {
		for _, writer := range turns {
			if seen[writer] {
				continue
			}
			seen[writer] = true
			switch writer.state {
			case turnWaiting:
				if writer.step || len(writer.waits) == len(writer.order) {
					inMemory++
				}
			case turnInLine:
				inLine++
			case turnTrying, turnLoading, turnWorking:
			}
		}
	}
	return inLine, inMemory
}

// WritersWaitingForOwnerForTest is how many writers of p that need owner's lock wait for their turn
// with no connection.
func (p *Pool) WritersWaitingForOwnerForTest(owner Owner) int {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	waiting := 0
	for _, writer := range p.turns.byLock[turnLock{owner: owner}] {
		if writer.state == turnWaiting {
			waiting++
		}
	}
	return waiting
}

// StepsWaitingForOwnerForTest is how many steps of the server (InBackground) that need owner's lock
// wait on p and let the writes go first, and how many wait at their place in the order.
func (p *Pool) StepsWaitingForOwnerForTest(owner Owner) (givingWay, placed int) {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	for _, turn := range p.turns.byLock[turnLock{owner: owner}] {
		switch {
		case !turn.step || turn.state == turnWorking:
		case turn.number == stepWithoutNumber:
			givingWay++
		default:
			placed++
		}
	}
	return givingWay, placed
}

// RequestViewerStateForTest is what the database held for one request operation: the role it ran
// as and the viewer its settings carried. SQL is the caller's statement, or a transaction's begin.
type RequestViewerStateForTest struct {
	SQL    string
	Role   string
	Viewer Viewer
}

type requestViewerObserverKey struct{}

// WithRequestViewerObserverForTest returns ctx under which each request statement and transaction
// reports the database state it runs with to observe. A batched statement is sent with the read of
// that state, so observe records and cannot stop it.
func WithRequestViewerObserverForTest(ctx context.Context, observe func(context.Context, RequestViewerStateForTest)) context.Context {
	return context.WithValue(ctx, requestViewerObserverKey{}, observe)
}

const requestViewerStateSQL = `select current_user::text, coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[]), coalesce(dispatch_viewer_person(), ''), ` +
	`coalesce(dispatch_viewer_session(), ''), coalesce(dispatch_viewer_project(), ''), dispatch_viewer_open()`

func observerStatements() []string { return []string{requestViewerStateSQL} }

func requestViewerObserverOf(ctx context.Context) func(context.Context, RequestViewerStateForTest) {
	observe, _ := ctx.Value(requestViewerObserverKey{}).(func(context.Context, RequestViewerStateForTest))
	return observe
}

func scanRequestViewerState(row pgx.Row, sql string) (RequestViewerStateForTest, error) {
	state := RequestViewerStateForTest{SQL: sql}
	if err := row.Scan(&state.Role, &state.Viewer.Sees, &state.Viewer.Person, &state.Viewer.Session, &state.Viewer.HeldTo, &state.Viewer.Open); err != nil {
		return RequestViewerStateForTest{}, fmt.Errorf("store: read the request viewer state: %w", err)
	}
	return state, nil
}

func observeRequestViewer(ctx context.Context, tx pgx.Tx, sql string) (pgx.Tx, error) {
	observe := requestViewerObserverOf(ctx)
	if observe == nil {
		return tx, nil
	}
	state, err := scanRequestViewerState(tx.QueryRow(ctx, requestViewerStateSQL), sql)
	if err != nil {
		RollbackDetached(ctx, tx)
		return nil, err
	}
	observe(ctx, state)
	return tx, nil
}

func observeViewedBatch(ctx context.Context, sql string) ([]*pgx.QueuedQuery, func(pgx.BatchResults) (pgx.BatchResults, error)) {
	observe := requestViewerObserverOf(ctx)
	if observe == nil {
		return nil, func(results pgx.BatchResults) (pgx.BatchResults, error) { return results, nil }
	}
	read := func(results pgx.BatchResults) error {
		state, err := scanRequestViewerState(results.QueryRow(), sql)
		if err != nil {
			return err
		}
		observe(ctx, state)
		return nil
	}
	return []*pgx.QueuedQuery{{SQL: requestViewerStateSQL, Fn: read}}, func(results pgx.BatchResults) (pgx.BatchResults, error) {
		if err := read(results); err != nil {
			_ = results.Close()
			return nil, err
		}
		return results, nil
	}
}

// EventKeyFunctionsForTest names the functions that give a request the ids of the events its policy admits.
func EventKeyFunctionsForTest() []string {
	names := make([]string, len(eventKeyReads))
	for index, read := range eventKeyReads {
		names[index] = read.function
	}
	return names
}

// SendRequestStatementForTest runs sql with args on q from a production file of package store,
// so the request index check sees it as a statement that the server sent.
func SendRequestStatementForTest(ctx context.Context, q Queryer, sql string, args ...any) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

// SessionUseStatementsForTest returns what RecordSessionUse sends of a session that it knows: the limits of its
// transaction, the look for the session and the record. The session is the first argument of the last two.
func SessionUseStatementsForTest() (limit, known, record string) {
	return limitSessionUse, sessionKnown, recordSessionUse
}

type openHooks struct {
	budget          *int
	idle            *time.Duration
	applicationName *string
	largeTableBytes *int64
	extraMigrations fs.FS
	retired         []string
	scaled          *PoolLimits
	store           storeHooks
}

// WithPoolBudget holds each pool to its size in ScaledPoolSizes of budget.
func WithPoolBudget(budget int) OpenOption {
	return func(options *openOptions) { options.hooks.budget = &budget }
}

// WithMaxConnIdleTime closes a connection of the store's pools that sits idle for idle, and looks
// for one every fifth of it, though no more often than every second.
func WithMaxConnIdleTime(idle time.Duration) OpenOption {
	return func(options *openOptions) { options.hooks.idle = &idle }
}

// WithApplicationName selects the root connection identity after DSN, environment and service
// expansion, which each separate pool puts before its own name (separateConfig). An empty value
// clears that identity, and each separate pool then goes by its own name alone.
func WithApplicationName(application string) OpenOption {
	return func(options *openOptions) { options.hooks.applicationName = &application }
}

func (h *openHooks) check(failed error) error {
	if failed != nil {
		return failed
	}
	if h.budget != nil {
		scaled, err := ScaledPoolSizes(*h.budget)
		if err != nil {
			return err
		}
		h.scaled = &scaled
	}
	if h.idle != nil && *h.idle <= 0 {
		return fmt.Errorf("max connection idle time %v (expected a positive Go duration)", *h.idle)
	}
	var err error
	h.store, err = h.loadStoreHooks()
	return err
}

func (h *openHooks) sizes(sizes effectivePoolSizes) effectivePoolSizes {
	if h.scaled == nil {
		return sizes
	}
	return sizes.within(*h.scaled)
}

func (h *openHooks) configure(config *pgxpool.Config) {
	if h.idle != nil {
		config.MaxConnIdleTime = *h.idle
		config.HealthCheckPeriod = max(*h.idle/5, time.Second)
	}
	if h.applicationName != nil {
		pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "application_name", *h.applicationName)
	}
}

var productionPoolSizes = PoolLimits{
	Shared: workerSharedPoolSize, Rooms: RoomsPoolSize, DocumentChecks: DocumentChecksPoolSize, RoomAppends: roomAppendsPoolSize, Leases: LeasePoolSize,
	Outbox: outboxPoolSize, Relay: relayPoolSize, Compaction: compactionPoolSize, TextTrees: textTreePoolSize,
	Horizon:           horizonPoolSize,
	GitHubGraphQLBulk: githubGraphQLLanePoolSize, GitHubGraphQLTargeted: githubGraphQLLanePoolSize,
}

var minimumPoolSizes = PoolLimits{Shared: sharedPartFloor + systemPartFloor, Rooms: 1, DocumentChecks: 1, RoomAppends: 1, Leases: 4, Outbox: 1, Relay: 1, Compaction: 1, TextTrees: 1, Horizon: 1, GitHubGraphQLBulk: 1, GitHubGraphQLTargeted: 1}

const unscaledConnections = healthPoolSize + healthRetirementAllowance + registryPoolSize + eventWakesPoolSize + ListenerConnections + testHooksListenerConnections + HNSWFreezeConnections + IndexBuildConnections

// MinBudget is the fewest connections a test process can be given (WithPoolBudget): every pool at
// its minimum (minimumPoolSizes) and the connections no budget scales (unscaledConnections).
//
// MinBudget counts each pool at its minimum (minimumPoolSizes), the smallest size at which the pool
// still serves every caller with no deadlock, except that Leases has one connection more than that.
//
//   - Shared is 5: 2 for the request pool and 3 for the system pool (divideShared), where all that
//     follows runs.
//     A caller that holds a connection asks for no second one on the same context
//     (poolguard.ErrNestedAcquire), except these.
//     The files backfill holds one for its session lock and waits, until it is served, for another
//     for each statement or transaction of its pass, in a command of its own that builds no graph.
//     An index build's lock watch, and a holder's diagnosis after a timed-out wait, wait for theirs
//     only within a bound, and a watch then keeps it until the statement ends.
//     A step of the search index compaction holds one while its process looks on another whether
//     the step has to end (lookAfterSearchIndexStep).
//     The step waits for no such look: where the pool has none left for it, the step ends by
//     itself, by another process's look or at its statement_timeout, and an index build that waits
//     for the step waits until then or until its own bound.
//     A search's helper waits a few milliseconds, and the inbox read gives its second connection up
//     where its first half ends before it has one.
//     The meaning graph builds of a worker process can hold theirs for hours: one for each build in
//     flight, at most 2 × DISPATCH_MEANING_GRAPH_BUILD_CPUS, and one for each build's lock watch.
//     Together they leave two connections of the pool to all other callers (graphPassReserve): in a
//     pool too small for a watch beside each build the builds run without one, and in a smaller
//     pool fewer of them are in flight.
//     The pass waits for a build's connection only within a bound, and a pass that can start
//     nothing, for want of a connection or because a key it probes is held, ends once nothing of
//     its own is in flight.
//     So at three connections of the system pool the graphs build one at a time, and no caller
//     waits for them to end: each is served once a caller that asks for no second connection gives
//     its own back.
//     The pass's own session, and the sessions and lock watches of the other background index
//     builds, come from a pool of their own in a worker process (IndexBuildConnections),
//     which no budget scales.
//   - Leases is 4: an intake's take-over holds the connection of its consumer lease while its
//     SetToken takes a second, so the two intakes can hold two connections while both wait for a
//     third.
//     Three connections therefore have no deadlock.
//     A leased pass, such as the key fill, keeps one until it ends, and the fourth lets the
//     take-overs finish beside it.
//
// Every other pool's minimum is 1, because no caller waits for a second connection of the pool
// while it holds one: its callers take turns, which can make one late but stops none.
func MinBudget() int { return unscaledConnections + minimumPoolSizes.total() }

// ScaledPoolSizes is the pool sizes of a test process that may open budget connections to Postgres
// in all, the test hooks' listener among them. Every pool starts at its minimum
// (minimumPoolSizes); what the budget leaves beyond the minimums and the connections no budget
// scales (unscaledConnections) is shared among the pools in proportion to what each gives up from
// its production size, rounded down, and the connections the rounding leaves go one each to the
// pools it took most from, so the sizes use the whole budget. A budget that holds production's
// sizes gets exactly them. A budget below MinBudget is refused. Open holds each pool to the lesser
// of this size and the one its roles and pool-size settings give (effectivePoolSizes.within), so a
// budget never opens a pool its roles do not open, and never grows one. A budget can hold a pool
// below the floor its setting accepts (PoolRow.FloorFor), since minimumPoolSizes is what a test
// process needs to make progress, not what a deployment needs to serve: the outbox at 1 below its
// 2, and the lease pool at 4 below the lease callers its roles declare, whose callers take turns
// (LeaseCallers.Complete). Three lease connections already avoid a deadlock: each of the two
// intakes' take-overs holds one and needs a second. The fourth lets them finish while a long leased
// pass, such as the key fill, keeps one. The shared pool's minimum is the pool its setting's floor
// opens in every process, the floors of its two parts together, and the background index builds'
// pool is never scaled (unscaledConnections).
func ScaledPoolSizes(budget int) (PoolLimits, error) {
	least := MinBudget()
	if budget < least {
		return PoolLimits{}, fmt.Errorf("a budget of %d connections is below the %d one Dispatch process opens with every pool at its smallest (store.MinBudget)",
			budget, least)
	}
	givenUp := productionPoolSizes.total() - minimumPoolSizes.total()
	spare := budget - least
	if spare >= givenUp {
		return productionPoolSizes, nil
	}
	sizes := minimumPoolSizes
	scaled, production := sizes.fields(), productionPoolSizes.fields()
	handed := 0
	remainders := make([]int, len(scaled))
	for i, size := range scaled {
		share := spare * int(*production[i]-*size)
		*size += int32(share / givenUp)
		handed += share / givenUp
		remainders[i] = share % givenUp
	}
	order := make([]int, len(scaled))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return remainders[b] - remainders[a] })
	for _, i := range order[:spare-handed] {
		*scaled[i]++
	}
	return sizes, nil
}

func (s PoolLimits) total() int {
	total := 0
	for _, size := range s.fields() {
		total += int(*size)
	}
	return total
}

func (s effectivePoolSizes) within(budget PoolLimits) effectivePoolSizes {
	for i, limit := range budget.fields() {
		kind := limitKinds[i]
		s[kind] = min(s[kind], int(*limit))
	}
	return s
}

// OpenRequestPoolAsOwnerForTest carries viewer settings without changing to RequestRole.
func OpenRequestPoolAsOwnerForTest(ctx context.Context, system *Pool, size int) (*Pool, error) {
	return openRequestPool(ctx, system, keepingRole, int32(size))
}

// AcquireAllIdle takes every idle connection the pool holds, and none where Acquire refuses one.
// Each is lent as Acquire lends one.
func (p *Pool) AcquireAllIdle(ctx context.Context) []*pgxpool.Conn {
	if err := p.guard(ctx); err != nil {
		return nil
	}
	if err := p.mayLend(ctx, "AcquireAllIdle"); err != nil {
		return nil
	}
	idle := p.pool.AcquireAllIdle(ctx)
	for _, conn := range idle {
		lend(conn)
	}
	return idle
}

// PresentSearchIndexes is the twelve indexes a search of the present reads, each at the place of
// its bit in a SearchIndexSet, for a test that takes an index's bit from its place.
func PresentSearchIndexes() []SearchIndex {
	return slices.Clone(searchIndexesOfThePresent)
}

// FillKeys is FillKeysInBackground with no pause and no pace.
func (s *Store) FillKeys(ctx context.Context, log *slog.Logger) error {
	return s.fillKeys(ctx, log, RowSecurityClasses, rowSecurityKeyFills())
}

// MissingSearchIndexes reads, in one statement of the catalog, which of searchIndexesOfThePresent
// are not on search_items valid, ready and live, which is when a search of the present can read
// them: none where every one is built (the zero set), and every one where search_items is not
// there. A search of the present reads the same set (SearchRead) and reads around its indexes. It
// leaves out the indexes of the filtered count pass and of a filter's lists, which test them for
// themselves, so a missing one marks no search indexes_building (FilteredPassIndexesCurrentSQL).
func (s *Store) MissingSearchIndexes(ctx context.Context) (SearchIndexSet, error) {
	ranking, err := s.SearchRanking(ctx, s.Pool)
	if err != nil {
		return 0, err
	}
	return missingSearchIndexes(ctx, s.Pool, ranking)
}

// Reset closes every connection of the shared pool and of each separate pool it has opened, as
// pgxpool's Reset does, and leaves them open: an idle connection closes now, one in use when it
// comes back, and the next Acquire opens a new one. A test copies its database with it
// (storetest.Twin), since CREATE DATABASE refuses a template another session is connected to.
func (p *Pool) Reset() {
	p.mu.Lock()
	pools := append(p.separatePoolsLocked(), p.pool, p.health)
	p.mu.Unlock()
	for _, pool := range pools {
		if pool != nil {
			pool.Reset()
		}
	}
}

// KeyFillStepsToBeginAgain names the steps of the key fill that begin again once a server has run that records no session's
// use: they add an agent's project to its words in somebody else's item.
func KeyFillStepsToBeginAgain() []string {
	return []string{
		"agent_sessions", "agent_sessions_projects", "agent_sessions_keys", "session_titles_writer",
		"comment_deliveries_error_author", "comment_deliveries_error_receipts",
		"message_deliveries_error_author", "message_deliveries_error_receipts",
		"definitions_answer_author",
	}
}

func MigrationText(version int) (string, error) {
	names, err := fs.Glob(migrationFiles, fmt.Sprintf("migrations/%d_*.up.sql", version))
	if err != nil {
		return "", fmt.Errorf("find migration %d: %w", version, err)
	}
	if len(names) != 1 {
		return "", fmt.Errorf("find migration %d: %d embedded forward migrations carry it, want one", version, len(names))
	}
	text, err := migrationFiles.ReadFile(names[0])
	if err != nil {
		return "", fmt.Errorf("read migration %d: %w", version, err)
	}
	return string(text), nil
}
