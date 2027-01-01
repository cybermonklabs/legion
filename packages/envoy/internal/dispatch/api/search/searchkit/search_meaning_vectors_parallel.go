package searchkit

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const meaningArmsLockWait = 50 * time.Millisecond

var (
	meaningArmsLockTimeout = "set local lock_timeout = " + strconv.FormatInt(meaningArmsLockWait.Milliseconds(), 10)
	meaningArmsLockSetting = strconv.FormatInt(meaningArmsLockWait.Milliseconds(), 10)
)

var errNoQueryVector = errors.New("the query embedding answered no vector")

func (e *QueryEmbedding) vectorFor(ctx context.Context) ([]float32, error) {
	if e.done != nil {
		select {
		case <-e.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	switch {
	case e.err != nil:
		return nil, e.err
	case e.vector == nil:
		return nil, errNoQueryVector
	}
	return e.vector, nil
}

const (
	meaningConn0 core.MeaningRole = iota
	meaningFirstHelper
	meaningOtherHelper
)

type meaningItem struct {
	kind     core.MeaningItemKind
	arm      *meaningVectorArmKind
	project  string
	projects []string
	copies   int64
	cold     bool
	cost     float64
	walked   int
	own      []any
	filtered *meaningFilteredSlice
	pass     *meaningFilteredPassState
	whole    meaningSlice
}

type meaningRow struct {
	ID       string  `json:"meaning_id"`
	Owner    string  `json:"meaning_owner"`
	Project  *string `json:"meaning_project"`
	Distance float64 `json:"meaning_distance"`
	project  string
	raw      json.RawMessage
}

type meaningArmRows struct {
	walks         map[string][]meaningRow
	marked        []string
	exact         []meaningRow
	exactProjects []string
	answer        string
}

type meaningConnState struct {
	conn        int
	role        core.MeaningRole
	lowered     bool
	lockTimeout string
}

type meaningItemAnswer struct {
	flag       bool
	rows       string
	held       bool
	dropped    bool
	exhausted  bool
	timeout    time.Duration
	left       time.Duration
	elapsed    time.Duration
	rolledBack bool
}

type meaningQueue struct {
	s            *core.Server
	parameters   SearchParameters
	arms         []*meaningVectorArmKind
	window       searchWindow
	form         searchProjectScope
	cutItems     map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement
	readProjects []string
	fillUnread   bool
	onePro       bool
	deadline     time.Time
	clock        clock.Clock
	identity     string

	cancels []context.CancelFunc
	wait    duty.Work

	helpersHeld atomic.Int64

	mu                      sync.Mutex
	changed                 *sync.Cond
	vector                  []float32
	arguments               []any
	readerSet, readerFailed bool
	reader                  core.MeaningRole
	opening, asked, opened  int
	built, ending, merged   bool
	shared, firstOwn        []*meaningItem
	conn0Own                []*meaningItem
	running, takers, held   int
	firstHeld               bool
	readerReleased          bool
	readerKept              bool
	coldFrom                time.Time
	coldSpent               time.Duration
	coldRunning             int
	mergedAt                time.Time
	slowestWalk             time.Duration
	slowestExact            time.Duration
	fatal                   error
	rows                    map[*meaningVectorArmKind]*meaningArmRows
	causes                  []string
	coldDrops               searchColdDrops
	filteredPasses          []*meaningFilteredPassState
	worstKept               meaningKeptEnd
	filteredPlace           bool
}

func meaningQueueArms(parameters SearchParameters, armsRun bool) []*meaningVectorArmKind {
	if !armsRun {
		return nil
	}
	var arms []*meaningVectorArmKind
	for _, arm := range meaningVectorArmKinds {
		if arm.rankedIn(parameters.Kinds) && (parameters.Versions == nil || !slices.Contains(meaningVectorFormArms, arm)) {
			arms = append(arms, arm)
		}
	}
	return arms
}

func (s *Server) newMeaningQueue(parameters SearchParameters, arms []*meaningVectorArmKind, readProjects []string, deadline time.Time, identity string, cutItems map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement) *meaningQueue {
	q := &meaningQueue{
		s: s.Server, parameters: parameters, arms: arms, cutItems: cutItems,
		window: searchSince, form: parameters.projectScope(),
		readProjects: readProjects,
		onePro:       parameters.Project != "", deadline: deadline, clock: parameters.boundClock(), identity: identity,
		rows: map[*meaningVectorArmKind]*meaningArmRows{},
	}
	if parameters.Until != nil {
		q.window = searchUntil
	}
	q.changed = sync.NewCond(&q.mu)
	return q
}

func (q *meaningQueue) stop() {
	for _, cancel := range q.cancels {
		cancel()
	}
	q.mu.Lock()
	q.fatal = cmp.Or(q.fatal, errMeaningQueueStopped)
	q.changed.Broadcast()
	q.mu.Unlock()
	q.wait.Wait()
	q.mu.Lock()
	held := q.filteredPlace
	q.filteredPlace = false
	q.mu.Unlock()
	if held {
		Of(q.s).MeaningSearchSlots().ReleaseFilteredPlace()
	}
}

var (
	errMeaningQueueStopped = errors.New("the search ended before its meaning queue")
	errMeaningFillUnread   = errors.New("no read says whether the meaning vector fill is done")
)

type lostMeaningTransaction struct{ err error }

func (e *lostMeaningTransaction) Error() string {
	return "the search's transaction was lost with a meaning item: " + e.err.Error()
}
func (e *lostMeaningTransaction) Unwrap() error { return e.err }

func (q *meaningQueue) setVector(ctx context.Context, vector []float32) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.arguments == nil {
		q.vector = vector
		q.arguments = searchMeaningQueryArguments(ctx, q.parameters, vector, q.identity)
	}
}

func meaningQueueLocks(projects, relations []string) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue(meaningVectorLocksSQL, projects)
	for _, relation := range relations {
		batch.Queue("select 1 from public." + relation + " limit 0")
	}
	return batch
}

func (q *meaningQueue) lockRelations() []string {
	relations := []string{"embedding_queue", "embeddings", "graph_nodes"}
	for _, arm := range q.arms {
		relations = append(relations, arm.relations...)
	}
	if q.cutItems != nil {
		relations = append(relations, searchAsOfItemRelations...)
	}
	if q.filteredSearch() {
		relations = append(relations, "search_items")
	}
	slices.Sort(relations)
	return slices.Compact(relations)
}

func (q *meaningQueue) join(ctx context.Context, tx pgx.Tx, vector []float32) error {
	defer q.recordColdDrops(SearchTraceOf(ctx))
	defer q.recordFilteredPasses(SearchTraceOf(ctx))
	q.setVector(ctx, vector)
	reads := false
	q.mu.Lock()
	for !q.built && q.fatal == nil {
		if q.opening == 0 && (!q.readerSet || q.readerFailed) {
			q.readerSet, q.reader, q.readerFailed, reads = true, meaningConn0, false, true
			break
		}
		q.changed.Wait()
	}
	fatal := q.fatal
	q.mu.Unlock()
	if fatal != nil {
		return fatal
	}
	if reads {
		read, err := q.readReach(ctx, tx, meaningConn0)
		if err != nil {
			if ctx.Err() != nil || SearchStatementEnded(err) {
				return err
			}
			slog.WarnContext(ctx, meaningVectorReadFailedLine, "error", err, "search_key", q.parameters.LogKey)
		}
		q.build(read, err != nil)
	}
	state := &meaningConnState{role: meaningConn0}
	err := q.serve(ctx, tx, state)
	if state.lowered && err == nil {
		_, err = tx.Exec(ctx, "select set_config('lock_timeout', $1, true)", state.lockTimeout)
	}
	return err
}

func (q *meaningQueue) serve(ctx context.Context, tx pgx.Tx, state *meaningConnState) error {
	q.mu.Lock()
	q.takers++
	q.mu.Unlock()
	for {
		item, ok := q.next(state.role)
		if ok {
			started := q.clock.Now()
			answer, err := q.runItem(ctx, tx, state, item)
			answer.elapsed = q.clock.Now().Sub(started)
			ok = !q.settle(ctx, state.role, item, answer, err)
		}
		if !ok {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.takers--
			q.changed.Broadcast()
			return q.fatal
		}
	}
}

func (q *meaningQueue) idle() bool {
	return q.running == 0 && len(q.shared) == 0 && len(q.firstOwn) == 0 && len(q.conn0Own) == 0
}

func (q *meaningQueue) next(role core.MeaningRole) (*meaningItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		if q.fatal != nil || (role != meaningConn0 && q.ending) {
			return nil, false
		}
		if item := q.pick(role); item != nil {
			q.running++
			if item.cold {
				q.countCold(1)
			}
			return item, true
		}
		if q.idle() {
			if !q.merged {
				q.merge()
				continue
			}
			return nil, false
		}
		if role == meaningOtherHelper && q.merged && len(q.shared) == 0 {
			return nil, false
		}
		q.changed.Wait()
	}
}

func (q *meaningQueue) pick(role core.MeaningRole) *meaningItem {
	take := func(items *[]*meaningItem) *meaningItem {
		if len(*items) == 0 {
			return nil
		}
		item := (*items)[0]
		*items = (*items)[1:]
		return item
	}
	switch role {
	case meaningFirstHelper:
		if item := take(&q.firstOwn); item != nil {
			return item
		}
		if q.s.MeaningFirstHelperOffShared {
			return nil
		}
	case meaningConn0:
		if q.ending && q.held > 0 {
			return nil
		}
		if item := take(&q.conn0Own); item != nil {
			return item
		}
		if !q.firstHeld {
			if item := take(&q.firstOwn); item != nil {
				return item
			}
		}
		if q.s.MeaningConn0OffShared && q.held > 0 {
			return nil
		}
	}
	return take(&q.shared)
}

func (q *meaningQueue) runItem(ctx context.Context, tx pgx.Tx, state *meaningConnState, item *meaningItem) (meaningItemAnswer, error) {
	var extra []string
	path := item.filteredPath()
	if hook := q.s.BeforeMeaningItem; hook != nil {
		seen := core.MeaningItemSeen{Conn: state.conn, Role: state.role, Kind: item.kind, Graph: item.arm.graph.Key, Projects: item.reads(), Cold: item.cold, Filtered: path}
		if item.cold || path != 0 {
			seen.Share = q.share()
		}
		extra = hook(ctx, seen)
	}
	answer := meaningItemAnswer{left: q.timeLeft()}
	answer.timeout = answer.left
	switch {
	case item.cold:
		timeout, ok := q.coldTimeout()
		if !ok {
			answer.dropped = true
			return answer, nil
		}
		answer.timeout = timeout
	case path != 0:
		timeout, ok := q.filteredTimeout(item)
		if !ok {
			answer.exhausted = true
			return answer, nil
		}
		answer.timeout = timeout
	}
	statement := q.statement(item)
	if rewrite := q.s.MeaningItemRewrite; rewrite != nil {
		statement.sql = rewrite(statement.sql)
	}
	arguments := q.itemArguments(statement, item)
	if err := q.conn0Lock(ctx, tx, state); err != nil {
		return answer, err
	}
	running := tx
	savepoint := state.role != meaningOtherHelper || item.cold || path != 0
	if savepoint {
		opened, err := tx.Begin(ctx)
		if err != nil {
			return answer, err
		}
		running = opened
	}
	if _, err := running.Exec(ctx, store.LocalSettingSQL, "statement_timeout", strconv.FormatInt(store.StatementTimeout(answer.timeout).Milliseconds(), 10)); err != nil {
		return answer, err
	}
	batch := &pgx.Batch{}
	var settings []core.MeaningSetting
	walk := item.kind == meaningWalkItem
	switch item.kind {
	case meaningWalkItem:
		settings = append(settings, core.MeaningSetting{Name: "hnsw.ef_search", Value: q.walkSearch(item.arm), Restore: meaningWalkSearchRestored}, core.MeaningSetting{Name: "enable_sort", Value: "off", Restore: "on"})
		settings = append(settings, q.s.MeaningWalkSettings...)
		if item.filtered != nil {
			settings = append(settings, core.MeaningSetting{Name: "hnsw.max_scan_tuples", Value: strconv.Itoa(item.arm.graph.FilteredScanTuples), Restore: strconv.Itoa(core.MeaningScanTuples)})
		}
	case meaningKeptItem:
		settings = meaningListSettings
	case meaningPassItem:
		settings = meaningPassSettings
	}
	for _, setting := range settings {
		store.QueueLocalSetting(batch, setting.Name, setting.Value)
	}
	for _, sql := range extra {
		batch.Queue(sql)
	}
	batch.Queue(statement.sql, arguments...)
	for _, setting := range slices.Backward(settings) {
		store.QueueLocalSetting(batch, setting.Name, setting.Restore)
	}
	if walk {
		batch.Queue(meaningGraphCheckSQL[item.arm.graph.Key], item.project)
	}
	if path != 0 && q.s.MeaningFilteredSeen != nil {
		q.s.MeaningFilteredSeen(core.MeaningFilteredEvent{Graph: item.arm.graph.Key, Project: item.project, Path: path, Started: true, Allowance: answer.timeout})
	}
	results := running.SendBatch(ctx, batch)
	err := func() error {
		for range len(settings) + len(extra) {
			if _, err := results.Exec(); err != nil {
				return err
			}
		}
		if err := results.QueryRow().Scan(&answer.flag, &answer.rows); err != nil {
			return err
		}
		for range settings {
			if _, err := results.Exec(); err != nil {
				return err
			}
		}
		if walk {
			return results.QueryRow().Scan(&answer.held)
		}
		return nil
	}()
	err = cmp.Or(err, results.Close())
	if err == nil && savepoint {
		err = running.Commit(ctx)
	}
	if err != nil {
		if savepoint && ctx.Err() == nil {
			answer.rolledBack = store.RollbackAndRelease(ctx, running) == nil
		}
		return answer, err
	}
	return answer, nil
}

func (q *meaningQueue) conn0Lock(ctx context.Context, tx pgx.Tx, state *meaningConnState) error {
	if state.role != meaningConn0 {
		return nil
	}
	q.mu.Lock()
	held := q.held
	q.mu.Unlock()
	switch {
	case held > 0 && !state.lowered:
		if err := tx.QueryRow(ctx, "select current_setting('lock_timeout'), set_config('lock_timeout', $1, true)", meaningArmsLockSetting).
			Scan(&state.lockTimeout, nil); err != nil {
			return err
		}
		state.lowered = true
	case held == 0 && state.lowered:
		if _, err := tx.Exec(ctx, store.LocalSettingSQL, "lock_timeout", state.lockTimeout); err != nil {
			return err
		}
		state.lowered = false
	}
	return nil
}

func (q *meaningQueue) settle(ctx context.Context, role core.MeaningRole, item *meaningItem, answer meaningItemAnswer, err error) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.changed.Broadcast()
	q.running--
	if item.cold {
		q.countCold(-1)
	}
	if !answer.dropped && !answer.exhausted {
		switch item.kind {
		case meaningWalkItem:
			q.slowestWalk = max(q.slowestWalk, answer.elapsed)
		case meaningExactItem, meaningShortItem, meaningCodeItem, meaningKeptItem:
			q.slowestExact = max(q.slowestExact, answer.elapsed)
		}
	}
	if err == nil {
		switch {
		case answer.dropped:
			q.causes = append(q.causes, SearchCauseGraphCold)
			q.coldDrops.add(item.arm.kind, item.project)
			return false
		case answer.exhausted:
			q.filteredTimedOut(item, answer.elapsed)
			return false
		}
		if recordErr := q.record(item, answer); recordErr != nil {
			q.fatal = recordErr
			return true
		}
		return false
	}
	state := store.ReadSQLState(err)
	local := state.Is(pgerrcode.QueryCanceled) && answer.timeout < answer.left && answer.rolledBack
	switch {
	case ctx.Err() != nil:
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case local && item.cold:
		q.causes = append(q.causes, SearchCauseGraphCold)
		return false
	case local && item.filteredPath() != 0:
		q.filteredTimedOut(item, answer.elapsed)
		return false
	case state.Is(pgerrcode.QueryCanceled):
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case role == meaningConn0 && !answer.rolledBack:
		q.fatal = cmp.Or[error](q.fatal, &lostMeaningTransaction{err: err})
		return true
	case state.Is(pgerrcode.LockNotAvailable) && role != meaningFirstHelper && q.firstHeld && !q.ending:
		q.firstOwn = append(q.firstOwn, item)
		return !answer.rolledBack
	case role == meaningConn0 && !state.Is(pgerrcode.LockNotAvailable):
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case role == meaningConn0:
		q.ending = true
		q.conn0Own = append(q.conn0Own, item)
		return false
	}
	if state.Is(pgerrcode.LockNotAvailable) {
		q.ending = true
	}
	q.conn0Own = append(q.conn0Own, item)
	return !answer.rolledBack || role == meaningOtherHelper
}

var meaningGraphCheckSQL = func() map[string]string {
	checks := map[string]string{}
	for _, kind := range store.MeaningGraphKinds {
		checks[kind.Key] = meaningGraphCurrentSQL("array[$1::text]", kind.Key)
	}
	return checks
}()
