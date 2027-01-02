//go:build testhooks

package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/pgmigrate"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
)

type storeHooks struct {
	beforeSearchIndexStepCommit    func(ctx context.Context, tx pgx.Tx)
	afterNonTransactionalStatement func(ctx context.Context, conn *pgx.Conn) error
	beforeBaseline                 func(ctx context.Context)
	inBaseline                     func(ctx context.Context)
	retirementHooks                retirementHooks
	searchIndexHooks               searchIndexHooks
	afterOwedBuildFailure          func(ctx context.Context, index IndexName)
	largeTableBytes                int64
	readRoleName                   string
	retired                        []retiredIndex
	migrations                     []pgmigrate.Migration
}

type retirementHooks struct {
	afterDrop    func(ctx context.Context, object string)
	beforeCheck  func(ctx context.Context, index string)
	beforeCommit func(ctx context.Context, object string)
}

type searchIndexHooks struct {
	afterStatement func(ctx context.Context, statement string) error
}

// WithLargeTableBytes replaces LargeTableBytes as the store's bound (Store.LargeTableBytes), so a
// test's table of a few rows reads as large. A bound that is not positive is refused.
func WithLargeTableBytes(bytes int64) OpenOption {
	return func(options *openOptions) { options.hooks.largeTableBytes = &bytes }
}

// WithExtraMigrations joins the forward migrations and rollback scripts at the root of fsys, named
// as the embedded set's files are (<version>_<name>.up.sql and <version>_<name>.down.sql), to the
// embedded set, so a test process applies, and owes, marked builds of its own beside the release's.
// Open loads the joined set once for the store, and Migrate applies it; it refuses
// what pgmigrate.LoadBuilt refuses of fsys, and a file of a version an embedded file carries, a file
// of an embedded file's name among them.
func WithExtraMigrations(fsys fs.FS) OpenOption {
	return func(options *openOptions) { options.hooks.extraMigrations = fsys }
}

// WithRetiredIndexes retires the named indexes beside RetiredIndexes, each written
// schema.table.index: the store's owed set and its declarations (DeclaredIndexes) leave them out,
// and RetireIndexes deletes their declarations and drops each by its name, as it does a listed
// index. It is a test's own retirement of a marked build of its extra migrations.
func WithRetiredIndexes(indexes ...string) OpenOption {
	return func(options *openOptions) { options.hooks.retired = append(options.hooks.retired, indexes...) }
}

// CheckRetiredIndexes refuses an entry that is not written schema.table.index, as WithRetiredIndexes'
// Open does.
func CheckRetiredIndexes(entries ...string) error {
	_, err := parseRetiredIndexes(entries)
	return err
}

func parseRetiredIndexes(entries []string) ([]retiredIndex, error) {
	var retired []retiredIndex
	for _, entry := range entries {
		parts := strings.Split(entry, ".")
		if len(parts) != 3 || slices.Contains(parts, "") {
			return nil, fmt.Errorf("store.WithRetiredIndexes(%q): a retired index is written schema.table.index", entry)
		}
		retired = append(retired, retiredIndex{schema: parts[0], table: parts[1], name: parts[2]})
	}
	return retired, nil
}

func extendedMigrations(extra fs.FS) ([]pgmigrate.Migration, error) {
	embedded, err := embeddedMigrations()
	if err != nil {
		return nil, err
	}
	added, err := pgmigrate.LoadBuilt(extra, ".")
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(embedded))
	for _, migration := range embedded {
		names[migration.Version] = migration.Name
	}
	var problems []error
	for _, migration := range added {
		if name, ok := names[migration.Version]; ok {
			problems = append(problems, fmt.Errorf(
				"the extra migration %s carries version %d, as the embedded migration %s does: a runner records a migration by its version, so it would apply one of the two and pass over the other as already applied; give it a version no embedded migration carries",
				migration.Name, migration.Version, name))
		}
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	set := slices.Concat(embedded, added)
	slices.SortStableFunc(set, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) })
	if err := pgmigrate.ValidateBaselines(set); err != nil {
		return nil, err
	}
	return set, nil
}

func (h *openHooks) forStore() storeHooks { return h.store }

func (h *openHooks) loadStoreHooks() (storeHooks, error) {
	var hooks storeHooks
	if h.largeTableBytes != nil {
		if *h.largeTableBytes <= 0 {
			return storeHooks{}, fmt.Errorf("store.WithLargeTableBytes(%d): the large-table bound is a positive count of bytes", *h.largeTableBytes)
		}
		hooks.largeTableBytes = *h.largeTableBytes
	}
	var err error
	if hooks.retired, err = parseRetiredIndexes(h.retired); err != nil {
		return storeHooks{}, err
	}
	if h.extraMigrations != nil {
		if hooks.migrations, err = extendedMigrations(h.extraMigrations); err != nil {
			return storeHooks{}, fmt.Errorf("the extra migrations refused: %w", err)
		}
	}
	return hooks, nil
}

func (h *storeHooks) largeTable(bound int64) int64 { return cmp.Or(h.largeTableBytes, bound) }

func (h *storeHooks) migrationsFor(embedded []pgmigrate.Migration) []pgmigrate.Migration {
	if h.migrations != nil {
		return h.migrations
	}
	return embedded
}

func (h *storeHooks) retiredFor(listed []retiredIndex) []retiredIndex {
	return slices.Concat(listed, h.retired)
}

func (h *storeHooks) alsoRetires(index IndexName) bool {
	return slices.ContainsFunc(h.retired, func(retired retiredIndex) bool {
		return retired.schema == index.Schema && retired.name == index.Index
	})
}

func (h *storeHooks) beforeBaselineRun(ctx context.Context) {
	if h.beforeBaseline != nil {
		h.beforeBaseline(ctx)
	}
}

func (h *storeHooks) afterBaselineRecord(ctx context.Context) {
	if h.inBaseline != nil {
		h.inBaseline(ctx)
	}
}

func (h *storeHooks) afterStatement(ctx context.Context, conn *pgx.Conn, failed error) error {
	if failed != nil || h.afterNonTransactionalStatement == nil {
		return failed
	}
	return h.afterNonTransactionalStatement(ctx, conn)
}

func (h *storeHooks) afterFailedOwedBuild(ctx context.Context, index IndexName) {
	if h.afterOwedBuildFailure != nil {
		h.afterOwedBuildFailure(ctx, index)
	}
}

func (h *storeHooks) beforeRetirementCheck(ctx context.Context, index string) {
	if h.retirementHooks.beforeCheck != nil {
		h.retirementHooks.beforeCheck(ctx, index)
	}
}

func (h *storeHooks) afterRetirementDrop(ctx context.Context, object string) {
	if h.retirementHooks.afterDrop != nil {
		h.retirementHooks.afterDrop(ctx, object)
	}
}

func (h *storeHooks) beforeRetirementCommit(ctx context.Context, object string) {
	if h.retirementHooks.beforeCommit != nil {
		h.retirementHooks.beforeCommit(ctx, object)
	}
}

func (h *storeHooks) afterSearchIndexStatement(ctx context.Context, statement string, failed error) error {
	if failed != nil || h.searchIndexHooks.afterStatement == nil {
		return failed
	}
	return h.searchIndexHooks.afterStatement(ctx, statement)
}

func (h *storeHooks) readRoleFor(role string) string { return cmp.Or(h.readRoleName, role) }

func (h *storeHooks) beforeStepCommit(ctx context.Context, tx pgx.Tx) {
	if h.beforeSearchIndexStepCommit != nil {
		h.beforeSearchIndexStepCommit(ctx, tx)
	}
}

// IndexBuildBudget is the budget each migration run of the store gives its marked builds of tables
// at or below the store's bound: the one WithIndexBuildBudget gave Open, or none, 0, as in a store
// opened without it and in a Store literal.
func (s *Store) IndexBuildBudget() time.Duration { return s.budget }

type dbSamplerHooks struct {
	loaded func()
}

func (h *dbSamplerHooks) afterLoad() {
	if h.loaded != nil {
		h.loaded()
	}
}

var undeclaredRuleObserver func(ctx context.Context, route string, rule ownerrule.Rule)

// ObserveUndeclaredRulesForTest has observe hear each refusal of a rule that a route does not declare. A
// test binary sets it before its tests run.
func ObserveUndeclaredRulesForTest(observe func(ctx context.Context, route string, rule ownerrule.Rule)) {
	undeclaredRuleObserver = observe
}

func afterUndeclaredRule(ctx context.Context, route string, rule ownerrule.Rule) {
	if undeclaredRuleObserver != nil {
		undeclaredRuleObserver(ctx, route, rule)
	}
}

type stepsObserverKey struct{}

// WithStepsObserverForTest runs observe after the last step of each transaction that takes a request's
// steps under ctx, inside that transaction, so it sees what the steps wrote, such as the mark of the
// request's Idempotency-Key. Its error refuses the COMMIT. A write beside the request
// (AsideFromRequest) takes no step and is not observed.
func WithStepsObserverForTest(ctx context.Context, observe BeforeCommit) context.Context {
	return context.WithValue(ctx, stepsObserverKey{}, observe)
}

func observedSteps(ctx context.Context, steps BeforeCommit) BeforeCommit {
	observe, _ := ctx.Value(stepsObserverKey{}).(BeforeCommit)
	if steps == nil {
		return nil
	}
	return chainBeforeCommit(steps, observe)
}

type sessionStepRowsKey struct{}

type sessionStepObserverKey struct{}

// WithSessionStepRowsForTest sets the positive number of tuples in one step.
func WithSessionStepRowsForTest(ctx context.Context, rows int) context.Context {
	if rows < 1 {
		panic("a session tuple step needs a positive row count")
	}
	return context.WithValue(ctx, sessionStepRowsKey{}, rows)
}

// WithSessionStepObserverForTest calls observer after each committed step, returning its error.
func WithSessionStepObserverForTest(ctx context.Context, observer func(SessionTuplesState) error) context.Context {
	return context.WithValue(ctx, sessionStepObserverKey{}, observer)
}

func sessionStepRows(ctx context.Context, rows int) int {
	if set, ok := ctx.Value(sessionStepRowsKey{}).(int); ok {
		return set
	}
	return rows
}

func afterSessionStep(ctx context.Context, state SessionTuplesState) error {
	if observer, _ := ctx.Value(sessionStepObserverKey{}).(func(SessionTuplesState) error); observer != nil {
		return observer(state)
	}
	return nil
}

// RequestTimerForTest is the tracer that times a request on a store and bounds its waits for a
// connection, before tracer.
func RequestTimerForTest(tracer pgx.QueryTracer, bounds connwait.Bounds) pgx.QueryTracer {
	return withRequestTime(tracer, requestTimer{bounds: &bounds, places: &requestPlaces{}})
}
