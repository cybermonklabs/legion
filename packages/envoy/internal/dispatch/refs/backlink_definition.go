package refs

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var backlinkCountRelations = func() []string {
	relations := make([]string, len(backlinkCountedRelations))
	for i, relation := range backlinkCountedRelations {
		relations[i] = relation.name + ":" + strings.Join(relation.counted, ",")
	}
	return relations
}()

var backlinkCountViews = []string{}

var backlinkCountFunctions = []string{
	"block_pointer_targets(text, text)",
	"block_ref_listed(text[], text)",
	"user_threads_login(text)",
}

var backlinkCountDefinitions = map[string]string{
	"block_pointer_targets(text, text)": "c4f2723d236d91554f8fafa26e0aa93a",
	"block_ref_listed(text[], text)":    "a9ae5f8101f7b3214a9213aa916f37cb",
	"user_threads_login(text)":          "4c5d30481dbc9daee86690e92e2171e8",
}

//go:embed backlink_credential_rule.txt
var backlinkCredentialRuleSource string

func backlinkCredentialRule(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

func backlinkVisibility() map[string]any {
	return map[string]any{
		"node":  visibleWhere("node.kind", "node.id", authorIsOfRow("visible_node", backlinkSeen)),
		"row":   visibleHeldRow("node", authorIsOfRow("node", backlinkSeen)),
		"kinds": VisibilityKinds(),
	}
}

type backlinkBuild struct {
	statement                   string
	nodeKinds                   []string
	relations, views, functions []string
	catalogRowsFunction         string
	keysFunction                string
	credentialRule              string
	credentials                 map[string]any
	visibility                  map[string]any
	definitions                 map[string]string
}

var thisBacklinkBuild = sync.OnceValue(func() *backlinkBuild {
	statement, _ := backlinkCountSQL("issue", nil, true)
	return &backlinkBuild{
		statement:           statement,
		nodeKinds:           nodeKinds,
		relations:           backlinkCountRelations,
		views:               backlinkCountViews,
		functions:           backlinkCountFunctions,
		catalogRowsFunction: backlinkCatalogRowsFunction.name,
		keysFunction:        backlinkKeysFunction.name,
		credentialRule:      backlinkCredentialRule(backlinkCredentialRuleSource),
		credentials:         backlinkCredentials(),
		visibility:          backlinkVisibility(),
		definitions:         backlinkCountDefinitions,
	}
})

func (b *backlinkBuild) part() map[string]any {
	return map[string]any{
		"statement":             b.statement,
		"node_kinds":            b.nodeKinds,
		"relations":             b.relations,
		"views":                 b.views,
		"functions":             b.functions,
		"catalog_rows_function": b.catalogRowsFunction,
		"keys_function":         b.keysFunction,
		"credential_rule":       b.credentialRule,
		"credentials":           b.credentials,
		"visibility":            b.visibility,
	}
}

// BacklinkDefinition is one count definition: the identity a build's counts are stored, read and
// owed under.
type BacklinkDefinition struct {
	// ID is the definition's identity, the sha256 of both parts in 64 lower-case hex digits: the id
	// of its row of issue_backlink_count_definitions, which its counts, its issue marks and its
	// queue rows name.
	ID string
	// Build is the sha256 of the build's part alone (build_hash), and Catalog the catalog's part,
	// issue_backlink_count_fingerprint_of over the build's lists as the catalog read when the
	// definition was registered.
	Build, Catalog string

	build    *backlinkBuild
	inputs   []byte
	identity *BacklinkIdentity
}

func backlinkDefinitionOf(build *backlinkBuild, catalog string) (BacklinkDefinition, error) {
	part := build.part()
	inputs, err := json.Marshal(part)
	if err != nil {
		return BacklinkDefinition{}, fmt.Errorf("render the backlink count definition's build part: %w", err)
	}
	whole, err := json.Marshal(map[string]any{"build": part, "catalog": catalog})
	if err != nil {
		return BacklinkDefinition{}, fmt.Errorf("render the backlink count definition: %w", err)
	}
	id, buildHash := sha256.Sum256(whole), sha256.Sum256(inputs)
	return BacklinkDefinition{
		ID:      hex.EncodeToString(id[:]),
		Build:   hex.EncodeToString(buildHash[:]),
		Catalog: catalog,
		build:   build,
		inputs:  inputs,
	}, nil
}

type backlinkCatalog struct {
	fingerprint, rows string
	keys              bool
	installed         map[string]string
	storedRows        *string
	missing           []string
}

var backlinkCatalogSQL = `
	select public.issue_backlink_count_fingerprint_of($1, $2, $3),
		` + backlinkCatalogRowsFunction.call("$1, $2, $3") + `,
		` + backlinkKeysFunction.present() + `,
		array(select coalesce(pg_catalog.md5(pg_catalog.pg_get_viewdef(pg_catalog.to_regclass('public.' || pg_catalog.quote_ident(v.name)))), '')
			from pg_catalog.unnest($2::text[]) with ordinality v (name, place) order by v.place),
		array(select coalesce(pg_catalog.md5(pg_catalog.pg_get_functiondef(pg_catalog.to_regprocedure('public.' || f.name))), '')
			from pg_catalog.unnest($3::text[]) with ordinality f (name, place) order by f.place),
		(select d.catalog_rows from public.issue_backlink_count_definitions d where d.id = $4)`

var backlinkCatalogRowsReadSQL = `select ` + backlinkCatalogRowsFunction.call("$1, $2, $3") + `, ` + backlinkKeysFunction.present()

func readBacklinkCatalog(ctx context.Context, q store.Queryer, build *backlinkBuild, definition string) (backlinkCatalog, error) {
	var catalog backlinkCatalog
	var views, functions []string
	if err := q.QueryRow(ctx, backlinkCatalogSQL, build.relations, build.views, build.functions, definition).
		Scan(&catalog.fingerprint, &catalog.rows, &catalog.keys, &views, &functions, &catalog.storedRows); err != nil {
		if store.ReadSQLState(err).Is(pgerrcode.UndefinedFunction) {
			return backlinkCatalog{missing: []string{backlinkFingerprintSignature, backlinkCatalogRowsFunction.signature()}}, nil
		}
		return backlinkCatalog{}, fmt.Errorf("read the catalog the backlink count reads: %w", err)
	}
	if !catalog.keys {
		catalog.missing = []string{backlinkKeysFunction.signature()}
	}
	catalog.installed = make(map[string]string, len(views)+len(functions))
	for i, name := range build.views {
		catalog.installed[name] = views[i]
	}
	for i, name := range build.functions {
		catalog.installed[name] = functions[i]
	}
	return catalog, nil
}

func (b *backlinkBuild) unverifiable(catalog backlinkCatalog) []string {
	differ := slices.Clone(catalog.missing)
	for name, installed := range catalog.installed {
		if want, ok := b.definitions[name]; !ok || installed != want {
			differ = append(differ, name)
		}
	}
	slices.Sort(differ)
	return differ
}

func registerBacklinkDefinition(ctx context.Context, pool BacklinkPool, build *backlinkBuild) (BacklinkDefinition, []string, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return BacklinkDefinition{}, nil, fmt.Errorf("register the backlink count definition: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockBacklinkDefinitions(ctx, tx); err != nil {
		return BacklinkDefinition{}, nil, fmt.Errorf("register the backlink count definition: %w", err)
	}
	catalog, err := readBacklinkCatalog(ctx, tx, build, "")
	if err != nil {
		return BacklinkDefinition{}, nil, err
	}
	if differ := build.unverifiable(catalog); len(differ) > 0 {
		return BacklinkDefinition{}, differ, nil
	}
	definition, err := backlinkDefinitionOf(build, catalog.fingerprint)
	if err != nil {
		return BacklinkDefinition{}, nil, err
	}
	if _, err := tx.Exec(ctx, `
		insert into public.issue_backlink_count_definitions (id, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at)
		values ($1, $2, $3, $4, $5::jsonb, pg_catalog.now(), pg_catalog.now())
		on conflict (id) do update set seen_at = excluded.seen_at, catalog_rows = excluded.catalog_rows
	`, definition.ID, definition.Build, definition.Catalog, catalog.rows, string(definition.inputs)); err != nil {
		return BacklinkDefinition{}, nil, fmt.Errorf("register backlink count definition %s: %w", definition.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return BacklinkDefinition{}, nil, fmt.Errorf("register backlink count definition %s: %w", definition.ID, err)
	}
	return definition, nil, nil
}

// BacklinkIdentityFallbackTick is how often the identity loop reads G2 with no wake
// (RunBacklinkIdentity), for DDL run outside any migration: no trigger fires for it, an event
// trigger needs a superuser, and no process joins the registry after it.
const BacklinkIdentityFallbackTick = time.Hour

type backlinkWake chan struct{}

func newBacklinkWake() backlinkWake { return make(backlinkWake, 1) }

func (w backlinkWake) signal() {
	select {
	case w <- struct{}{}:
	default:
	}
}

func (w backlinkWake) clear() {
	select {
	case <-w:
	default:
	}
}

type backlinkBroadcast struct {
	mu      sync.Mutex
	waiting chan struct{}
}

func newBacklinkBroadcast() *backlinkBroadcast {
	return &backlinkBroadcast{waiting: make(chan struct{})}
}

func (b *backlinkBroadcast) wait() <-chan struct{} {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waiting
}

func (b *backlinkBroadcast) signal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	close(b.waiting)
	b.waiting = make(chan struct{})
}

// BacklinkIdentity is a process's count definition, kept current: the definition its worker
// counts and fills under and its reads answer stored counts of, registered before the process
// serves (Refresh) and again whenever the catalog its build reads moves (RunBacklinkIdentity).
// It holds none while the catalog holds a listed view's or function's definition this build's
// migrations did not make, and none before its first registration. It also carries the wakes of
// the process's backlink loops: each registration of a definition the process did not hold wakes
// the mark loop and the fill (Refresh); each release of a claim wakes a mark loop whose last pass
// skipped an issue another worker's claim held (CountCommitted, and the end of a round of the fill
// that counted an issue), a fill whose last round counted nothing (CountCommitted, and a pass of
// the mark loop that counted an issue) and every pass of the fill that found no free slot
// (CountCommitted); each round of the fill that finds the fill ended wakes a sweep loop whose last
// attempt the unended fill held (RunBacklinkFill); and each count the mark loop or the fill finds
// refused because the catalog moved, each stored read of its definition that finds a function it
// calls gone, and each report that finds no row of its definition, wakes the identity loop
// (catalogMovedBy, BacklinkDefinition.ReadFailed, RunBacklinkReport).
type BacklinkIdentity struct {
	pool    BacklinkPool
	process string
	log     *slog.Logger
	build   *backlinkBuild
	current atomic.Pointer[BacklinkDefinition]

	refresh sync.Mutex
	logged  map[string]string
	rows    string
	keys    bool

	marksRegistered, fillRegistered, released, fillCommitted, filled, catalogMoved backlinkWake
	fillReleased                                                                   *backlinkBroadcast
}

// NewBacklinkIdentity is this build's identity in the process named process (docs.Service.ProcessID)
// over pool, which writes its lines to logger, or to the default logger for nil. It holds no
// definition until its first Refresh.
func NewBacklinkIdentity(pool BacklinkPool, process string, logger *slog.Logger) *BacklinkIdentity {
	return newBacklinkIdentity(pool, process, logger, thisBacklinkBuild())
}

func newBacklinkIdentity(pool BacklinkPool, process string, logger *slog.Logger, build *backlinkBuild) *BacklinkIdentity {
	return &BacklinkIdentity{pool: pool, process: process, log: logger, build: build, logged: map[string]string{},
		marksRegistered: newBacklinkWake(), fillRegistered: newBacklinkWake(), released: newBacklinkWake(),
		fillCommitted: newBacklinkWake(), filled: newBacklinkWake(), catalogMoved: newBacklinkWake(),
		fillReleased: newBacklinkBroadcast()}
}

func (i *BacklinkIdentity) logger() *slog.Logger {
	if i.log != nil {
		return i.log
	}
	return slog.Default()
}

// Current is the process's definition, and false while it holds none.
func (i *BacklinkIdentity) Current() (BacklinkDefinition, bool) {
	definition := i.current.Load()
	if definition == nil {
		return BacklinkDefinition{}, false
	}
	return *definition, true
}

// Refresh reads the catalog the build's statement reads, in one statement, and keeps the process's
// definition current with it. While the installed definition of a listed view or function is not
// the build's own, or a function the stored read calls is gone, the process holds no definition,
// and it logs `dispatch: backlink count definition unverifiable` once for each object and
// installed definition it sees. Otherwise it registers the build's definition over that catalog
// where the process holds none, holds one over another fingerprint, or holds one whose row is gone
// (retired by a distribution, or deleted), logs `dispatch: backlink count definition registered`,
// and wakes the mark loop and the fill at once, without waiting for either, so both start under
// the definition then. An unchanged fingerprint refreshes a moved G2 stamp on the same registered
// row without waking either loop or refilling; an unchanged stamp writes nothing. The fingerprint
// and stamp used for a refresh come from the same observation, whose stamp the identity loop's
// fallback compares G2 with (RunBacklinkIdentity).
func (i *BacklinkIdentity) Refresh(ctx context.Context) error {
	i.refresh.Lock()
	defer i.refresh.Unlock()
	held := i.current.Load()
	id := ""
	if held != nil {
		id = held.ID
	}
	catalog, err := readBacklinkCatalog(ctx, i.pool, i.build, id)
	if err != nil {
		return err
	}
	i.rows, i.keys = catalog.rows, catalog.keys
	if differ := i.build.unverifiable(catalog); len(differ) > 0 {
		i.unverifiable(differ, catalog)
		return nil
	}
	clear(i.logged)
	if held != nil && held.Catalog == catalog.fingerprint && catalog.storedRows != nil {
		if *catalog.storedRows != catalog.rows {
			if _, err := i.pool.Exec(ctx, `
				update public.issue_backlink_count_definitions set catalog_rows = $3
				where id = $1 and catalog_fingerprint = $2 and catalog_rows <> $3
			`, held.ID, catalog.fingerprint, catalog.rows); err != nil {
				return fmt.Errorf("refresh the catalog row stamp of backlink count definition %s: %w", held.ID, err)
			}
		}
		return nil
	}
	definition, differ, err := registerBacklinkDefinition(ctx, i.pool, i.build)
	if err != nil {
		return err
	}
	if len(differ) > 0 {
		catalog, err := readBacklinkCatalog(ctx, i.pool, i.build, "")
		if err != nil {
			return err
		}
		i.rows, i.keys = catalog.rows, catalog.keys
		i.unverifiable(differ, catalog)
		return nil
	}
	definition.identity = i
	i.current.Store(&definition)
	i.marksRegistered.signal()
	i.fillRegistered.signal()
	i.logger().Info("dispatch: backlink count definition registered", "process", i.process, "definition", definition.ID,
		"build", definition.Build, "catalog", definition.Catalog)
	return nil
}

func (i *BacklinkIdentity) unverifiable(differ []string, catalog backlinkCatalog) {
	i.current.Store(nil)
	for _, object := range differ {
		installed := catalog.installed[object]
		if logged, ok := i.logged[object]; ok && logged == installed {
			continue
		}
		i.logged[object] = installed
		i.logger().Warn("dispatch: backlink count definition unverifiable", "process", i.process, "object", object)
	}
}

// CountCommitted wakes the process's mark loop where its last pass skipped an issue another
// worker's claim held (RunBacklinkMarks), and its fill where its last round counted nothing
// (RunBacklinkFill): a claim has been let go, so each passes again at once. It also wakes every
// pass of the process's fill that found no free slot, since the count may have held one. The
// process calls it for each notice on BacklinkCountsChannel, which a count that stored a changed
// part set sends at its commit, and on BacklinkClaimsChannel, which a release that notified no
// count sends where an issue mark of the issue waits (backlinkReleaseNoticeSQL), in any process,
// and after each LISTEN of its hub, since Postgres replays no notice sent while nothing listened.
// It never blocks.
func (i *BacklinkIdentity) CountCommitted() {
	i.released.signal()
	i.fillCommitted.signal()
	i.fillReleased.signal()
}

func (i *BacklinkIdentity) catalogMovedBy(err error) {
	if errors.Is(err, ErrBacklinkCatalogMoved) {
		i.catalogMoved.signal()
	}
}

// ReadFailed wakes the identity loop of the process that holds d (RunBacklinkIdentity) where err,
// the error of a stored read of d, says a function the read calls does not exist (SQLSTATE 42883).
// A caller of QueueStoredBacklinkCountRow passes it the error its batch's Close returns: the row's
// own on a connection that has prepared the row's statement, and the prepare's on one that has
// not, where the batch fails before its scan runs. A definition no process holds, the zero one
// among them, wakes nothing.
func (d BacklinkDefinition) ReadFailed(err error) {
	if d.identity != nil && store.ReadSQLState(err).Is(pgerrcode.UndefinedFunction) {
		d.identity.catalogMoved.signal()
	}
}

func (i *BacklinkIdentity) catalogRowsMoved(ctx context.Context) (bool, error) {
	i.refresh.Lock()
	defer i.refresh.Unlock()
	var rows string
	var keys bool
	if err := i.pool.QueryRow(ctx, backlinkCatalogRowsReadSQL, i.build.relations, i.build.views, i.build.functions).Scan(&rows, &keys); err != nil {
		return false, fmt.Errorf("read the catalog row stamp the backlink count reads: %w", err)
	}
	return rows != i.rows || keys != i.keys, nil
}

func (i *BacklinkIdentity) worker(definition BacklinkDefinition) *BacklinkWorker {
	return &BacklinkWorker{Pool: i.pool, Definition: definition.ID, Process: i.process, Logger: i.log, build: definition.build,
		fillWake: i.fillReleased}
}

// RunBacklinkIdentity keeps identity current until ctx ends: it reads the catalog again
// (BacklinkIdentity.Refresh) at its start and at each of these:
//
//   - a signal of membership (a pglisten.Hub Wake on processes.MembershipChannel, which the hub
//     also signals after each LISTEN): a process joined or left the registry, and a release's
//     processes join it once the release's migrations have committed, so a migration that moves
//     what the build's statement reads, whatever its number, is followed by the build's definition
//     over the new catalog, and one that changes a listed view's or function's definition puts the
//     process out of counting;
//   - a count or a round of the process's mark loop or fill refused because the catalog moved
//     (ErrBacklinkCatalogMoved, BacklinkIdentity.catalogMovedBy);
//   - a stored read of the process's definition, by the issue read's row statement or by
//     ReadStoredBacklinkCount, that fails because a function it calls does not exist (SQLSTATE
//     42883, BacklinkDefinition.ReadFailed): the refresh finds the function gone and holds no
//     definition, so the next read answers through the live statement;
//   - a report of the process's reporter that finds no row of its definition to refresh seen_at
//     on (RunBacklinkReport): with no row, distribution queues the definition no mark, so no count
//     of the mark loop meets ErrBacklinkCatalogMoved, and a fill that has ended runs no round;
//   - after a read that failed, which it logs when it follows one that did not fail, and only
//     then, a wait that starts at backlinkRetryFirst and doubles with each failure in a row up to
//     backlinkRetryMax;
//   - a signal of fallback (a BacklinkIdentityFallbackTick ticker in a process) at which G2 is not
//     the stamp the last read found, or the keys function is there where it was not or gone where
//     it was (backlinkCatalogRowsReadSQL), or at which that read fails: DDL run outside any
//     migration moves G2, or drops or makes the keys function, and wakes the loop no other way. A
//     fallback that finds both where they were leaves the loop waiting, and a change that moves the
//     fingerprint and not G2 is followed at the first count it refuses.
func RunBacklinkIdentity(ctx context.Context, identity *BacklinkIdentity, membership <-chan struct{}, fallback <-chan time.Time) {
	retry := duty.Backoff{First: backlinkRetryFirst, Max: backlinkRetryMax}
	failing := false
	for {
		identity.catalogMoved.clear()
		err := identity.Refresh(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !failing {
			identity.logger().Error("dispatch: keep the backlink count definition current", "process", identity.process, "error", err)
		}
		failing = err != nil
		var again <-chan time.Time
		if failing {
			again = time.After(retry.Next())
		} else {
			retry.Reset()
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				return
			case <-membership:
			case <-identity.catalogMoved:
			case <-again:
			case <-fallback:
				moved, err := identity.catalogRowsMoved(ctx)
				if ctx.Err() != nil {
					return
				}
				if err == nil && !moved {
					continue
				}
			}
			break wait
		}
	}
}
