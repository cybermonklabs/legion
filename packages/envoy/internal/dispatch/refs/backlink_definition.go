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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A count definition is the identity of what the stored counts count: the sha256, in lower-case
// hex, of canonical JSON (json.Marshal of maps, which sorts their keys; names, and no catalog oid)
// of two parts.
//
//   - The build's part (backlinkBuild): the statement the issue's count is counted with, the node
//     kinds it binds (nodeKinds), the relations with the columns, the views and the SQL functions
//     it reads (the three lists below), the credential rule, which is the sha256 of the code that
//     turns a reader into the credential the statement binds (backlinkCredentialRuleSource), the
//     credential that rule binds for one actor of each of its branches (backlinkCredentialActors),
//     and the visibility predicate every arm of the statement renders. A change to that code, but
//     not to its comments or to code it does not reach, so makes a new definition whatever outputs
//     it gives: each stored part is keyed by the author the SQL renders, and the read finds its
//     reader's part through the same rule, so a changed rule is counted again rather than trusted.
//   - The catalog's part: issue_backlink_count_fingerprint_of (migration
//     20261222200000_issue_backlink_counts) over the build's own three lists, as the catalog reads
//     it: each listed relation's kind and listed columns, each listed view's columns and query,
//     each listed function's definition, and the text of every issue_backlink_mark_* trigger and
//     of the function it runs.
//
// The lists are what this build's statement reads, so each build carries the lists of its own
// statement: a migration that changes a column, a function or a view one build's statement reads
// changes that build's fingerprint, while another build whose statement does not read it keeps its
// own, and a migration that changes nothing a statement reads (a new table, a column it does not
// read) leaves it. TestTriggerInventoryFromIssueStatement/fingerprint-covers-the-statement holds
// the three lists to the relations, columns, views and functions the statement's own pg_depend
// rows name, and the SQL functions' and views' bodies recursively.
//
// A count pass stores a count only under a catalog its own transaction read as the definition's
// (backlink_worker.go). Registration reads the full fingerprint and G2's database-local catalog
// row stamp together and stores the stamp outside the identity. The stored read compares G2 first
// and the full fingerprint where G2 differs, deparsing nothing on the fast path
// (backlink_store.go). A change that moves both the G2 stamp and the full fingerprint makes reads
// miss at once. A fingerprint-only change is followed at the identity loop's next refresh
// (RunBacklinkIdentity): at the registry's notice of a process that joined or left, which a
// release's processes send once its migrations have committed, or at the first count it refuses
// (ErrBacklinkCatalogMoved). A G2-only change is answered through the fingerprint until such a
// refresh, or the loop's hourly read of G2, refreshes the stamp under the same definition, without
// a refill. A changed definition is registered and counted again by the fill (backlink_fill.go).
//
// What the fingerprint cannot see is a listed function's or view's body coming to read a
// function, table or view the lists do not name. So the build also carries the md5 of each listed
// function's and view's definition as its own migrations make them (backlinkCountDefinitions):
// while the installed definition of any of them differs, the process cannot check what its
// statement now reads, and it registers no definition, counts nothing and answers no stored count,
// until every md5 matches again.

// backlinkCountRelations is every relation the issue's count reads, with the columns it reads of
// each, in the form issue_backlink_count_fingerprint_of takes them: `relation:column,column,...`,
// the relations by name and the columns sorted. They are backlinkCountedRelations, the relations
// the triggers mark.
var backlinkCountRelations = func() []string {
	relations := make([]string, len(backlinkCountedRelations))
	for i, relation := range backlinkCountedRelations {
		relations[i] = relation.name + ":" + strings.Join(relation.counted, ",")
	}
	return relations
}()

// backlinkCountViews is every view the issue's count reads, by name: none, since every arm reads
// its tables and no arm reads graph_edges.
var backlinkCountViews = []string{}

// backlinkCountFunctions is every SQL function the issue's count calls, as `name(argument types)`
// in Postgres's own spelling (oidvectortypes), sorted: the test of a pointer's targets, the
// targets of a block's pointer attribute, and the canonical login a person's author comparison
// folds both sides with.
var backlinkCountFunctions = []string{
	"block_pointer_targets(text, text)",
	"block_ref_listed(text[], text)",
	"user_threads_login(text)",
}

// backlinkCountDefinitions is the md5 of each listed function's pg_get_functiondef and of each
// listed view's pg_get_viewdef, keyed as backlinkCountFunctions and backlinkCountViews name them,
// as this build's own migrations leave them. TestTheBuildsExpectedDefinitionsAreCurrent migrates a
// database and holds each to the installed definition, so a migration that changes one of them
// changes its md5 here in the same change, and a build whose md5 is not the installed one's knows
// it cannot check what that body now reads.
var backlinkCountDefinitions = map[string]string{
	"block_pointer_targets(text, text)": "c4f2723d236d91554f8fafa26e0aa93a",
	"block_ref_listed(text[], text)":    "a9ae5f8101f7b3214a9213aa916f37cb",
	"user_threads_login(text)":          "4c5d30481dbc9daee86690e92e2171e8",
}

// backlinkCredentialRuleSource is the code that turns a reader into the credential the count binds
// ($3, VisibilityArg): graphstore.ActingCredential and every function, method, const, var and type
// it reaches, comments left out, as TestTheCredentialRuleIsTheCodeItReaches writes it.
//
//go:embed backlink_credential_rule.txt
var backlinkCredentialRuleSource string

// backlinkCredentialRule is the sha256, in lower-case hex, of source.
func backlinkCredentialRule(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

// backlinkVisibility is the visibility predicate the arms of the statement render (visibility.go):
// over a node an arm reads by its kind and id, over a node's row an arm holds, each with the
// comparison of the row's own kind (authorIsOfRow) bound to the credential at $3, and the kinds
// the registry holds one for.
func backlinkVisibility() map[string]any {
	return map[string]any{
		"node":  visibleWhere("node.kind", "node.id", authorIsOfRow("visible_node", backlinkSeen)),
		"row":   visibleHeldRow("node", authorIsOfRow("node", backlinkSeen)),
		"kinds": VisibilityKinds(),
	}
}

// backlinkBuild is what a build counts an issue's backlinks with, and so the build's part of its
// count definition: the statement, the node kinds it binds, the three lists of what it reads, the
// credential rule's hash, the credentials of backlinkCredentialActors and the visibility predicate.
// definitions is no part of the identity: it is the md5 of each listed function's and view's
// definition as the build's migrations make them (backlinkCountDefinitions), which the process
// holds the installed ones to before it registers.
type backlinkBuild struct {
	statement                   string
	nodeKinds                   []string
	relations, views, functions []string
	credentialRule              string
	credentials                 map[string]any
	visibility                  map[string]any
	definitions                 map[string]string
}

// thisBacklinkBuild is this build's: the issue read's own statement of an issue's count
// (backlinkCountSQL) and what it reads. It is made at its first use rather than at the package's
// initialization, since nodeKinds is filled in init.
var thisBacklinkBuild = sync.OnceValue(func() *backlinkBuild {
	statement, _ := backlinkCountSQL("issue", nil, true)
	return &backlinkBuild{
		statement:      statement,
		nodeKinds:      nodeKinds,
		relations:      backlinkCountRelations,
		views:          backlinkCountViews,
		functions:      backlinkCountFunctions,
		credentialRule: backlinkCredentialRule(backlinkCredentialRuleSource),
		credentials:    backlinkCredentials(),
		visibility:     backlinkVisibility(),
		definitions:    backlinkCountDefinitions,
	}
})

// part is the build's part of its definition, as the identity hashes it.
func (b *backlinkBuild) part() map[string]any {
	return map[string]any{
		"statement":       b.statement,
		"node_kinds":      b.nodeKinds,
		"relations":       b.relations,
		"views":           b.views,
		"functions":       b.functions,
		"credential_rule": b.credentialRule,
		"credentials":     b.credentials,
		"visibility":      b.visibility,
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

	build  *backlinkBuild
	inputs []byte
}

// backlinkDefinitionOf is build's definition over the catalog's part catalog.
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

// backlinkCatalog is one catalog observation of a build: its full fingerprint and database-local
// G2 stamp, the md5 of each listed view's and function's installed definition ("" if missing),
// and the named definition's stored stamp, nil if it is not registered.
type backlinkCatalog struct {
	fingerprint, rows string
	installed         map[string]string
	storedRows        *string
}

// backlinkCatalogSQL reads the fingerprint and G2 in the same statement, so neither can certify
// catalog rows observed at another moment. $1 to $3 are the build's lists as the fingerprint takes
// them, and $4 is the definition whose stored stamp it reads. Each object is looked up by name.
var backlinkCatalogSQL = `
	select public.issue_backlink_count_fingerprint_of($1, $2, $3),
		(` + backlinkCatalogRowsSQL("$1", "$2", "$3") + `),
		array(select coalesce(pg_catalog.md5(pg_catalog.pg_get_viewdef(pg_catalog.to_regclass('public.' || pg_catalog.quote_ident(v.name)))), '')
			from pg_catalog.unnest($2::text[]) with ordinality v (name, place) order by v.place),
		array(select coalesce(pg_catalog.md5(pg_catalog.pg_get_functiondef(pg_catalog.to_regprocedure('public.' || f.name))), '')
			from pg_catalog.unnest($3::text[]) with ordinality f (name, place) order by f.place),
		(select d.catalog_rows from public.issue_backlink_count_definitions d where d.id = $4)`

// backlinkCatalogRowsReadSQL reads G2 alone over the build's lists ($1 to $3, as backlinkCatalogSQL
// takes them): the identity loop's fallback (RunBacklinkIdentity), which deparses nothing.
var backlinkCatalogRowsReadSQL = `select (` + backlinkCatalogRowsSQL("$1", "$2", "$3") + `)`

// readBacklinkCatalog reads what the catalog says of build through q, and definition's stored
// stamp if it is registered. It writes nothing.
func readBacklinkCatalog(ctx context.Context, q store.Queryer, build *backlinkBuild, definition string) (backlinkCatalog, error) {
	var catalog backlinkCatalog
	var views, functions []string
	if err := q.QueryRow(ctx, backlinkCatalogSQL, build.relations, build.views, build.functions, definition).
		Scan(&catalog.fingerprint, &catalog.rows, &views, &functions, &catalog.storedRows); err != nil {
		return backlinkCatalog{}, fmt.Errorf("read the catalog the backlink count reads: %w", err)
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

// unverifiable is each listed view and function, by name, whose installed definition is not the
// one build's migrations make (backlinkBuild.definitions), sorted: what the build cannot check its
// statement still reads only what its lists name.
func (b *backlinkBuild) unverifiable(catalog backlinkCatalog) []string {
	var differ []string
	for _, name := range slices.Concat(b.views, b.functions) {
		if want, ok := b.definitions[name]; !ok || catalog.installed[name] != want {
			differ = append(differ, name)
		}
	}
	slices.Sort(differ)
	return differ
}

// registerBacklinkDefinition registers build's definition over the catalog as it reads now, in a
// transaction of its own under the lock distribution takes (backlinkDefinitionsLock): the
// definition's row with both identity parts and its catalog row stamp, or, for one registered
// already, its seen_at and stamp refreshed. So every distribution from then on moves each raw
// mark into the definition's queue too, and a prior distribution moved only marks whose writes
// committed before the registration, which the definition's fill counts after. The fingerprint and
// stamp come from one observation, even if DDL commits before the write.
// While the installed definition of a listed view or function is not the build's own
// (backlinkBuild.unverifiable), it registers nothing and answers those objects.
func registerBacklinkDefinition(ctx context.Context, pool BacklinkPool, build *backlinkBuild) (BacklinkDefinition, []string, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return BacklinkDefinition{}, nil, fmt.Errorf("register the backlink count definition: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, backlinkDefinitionsLock); err != nil {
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

// backlinkWake is the wake of one of a process's backlink loops: a buffer of one, which signal
// fills without blocking, so a signal sent while the loop is busy waits for its next wait and a
// second one sent meanwhile folds into the first. The loop empties it (clear) before it reads its
// work, since that read sees whatever a signal sent before it announces. Each wake has one reader.
type backlinkWake chan struct{}

func newBacklinkWake() backlinkWake { return make(backlinkWake, 1) }

// signal fills w, unless a signal is in it already.
func (w backlinkWake) signal() {
	select {
	case w <- struct{}{}:
	default:
	}
}

// clear empties w, so the loop's next wait is for a signal sent from now on.
func (w backlinkWake) clear() {
	select {
	case <-w:
	default:
	}
}

// backlinkBroadcast is a wake every waiter hears at once: each signal closes the channel the
// waiters took (wait) and puts a new one in its place, where a backlinkWake's one buffered signal
// reaches one reader. The fill's passes of a process wait on one (BacklinkIdentity.fillReleased).
// A nil one never signals.
type backlinkBroadcast struct {
	mu      sync.Mutex
	waiting chan struct{}
}

func newBacklinkBroadcast() *backlinkBroadcast {
	return &backlinkBroadcast{waiting: make(chan struct{})}
}

// wait is the channel the next signal closes; nil for a nil b.
func (b *backlinkBroadcast) wait() <-chan struct{} {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waiting
}

// signal wakes every waiter, of a channel taken before it, and never blocks.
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
// refused because the catalog moved wakes the identity loop (catalogMovedBy).
type BacklinkIdentity struct {
	pool    BacklinkPool
	process string
	log     *slog.Logger
	build   *backlinkBuild
	current atomic.Pointer[BacklinkDefinition]

	// refresh is held by each Refresh, and guards logged, each object the process has logged it
	// cannot verify, with the installed md5 it logged it for, so a change is logged once, and rows,
	// the G2 stamp the last Refresh read, which the identity loop's fallback compares G2 with.
	refresh sync.Mutex
	logged  map[string]string
	rows    string

	// marksRegistered and fillRegistered are the mark loop's (RunBacklinkMarks) and the fill's
	// (RunBacklinkFill) wakes at each registration of a definition the process did not hold;
	// released and fillCommitted the mark loop's and the fill's at each commit that let go of a
	// claim their last pass or round may have found held, and fillCommitted also at each change of
	// the registry's members that wakes the mark loop. filled is the sweep loop's
	// (RunBacklinkSweep) at each round of the fill that finds the fill ended, and catalogMoved the
	// identity loop's at each count refused because the catalog moved. fillReleased is the fill's
	// passes' at each count's commit, which may have freed a slot: up to N of them wait on it at
	// once.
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
// the build's own, the process holds no definition, and it logs `dispatch: backlink count
// definition unverifiable` once for each object and installed definition it sees. Otherwise it
// registers the build's definition over that catalog where the process holds none, holds one over
// another fingerprint, or holds one whose row is gone (retired by a distribution, or deleted by a
// test's reset), logs `dispatch: backlink count definition registered`, and wakes the mark loop
// and the fill at once, without waiting for either, so both start under the definition then. An
// unchanged fingerprint refreshes a moved G2 stamp on the same registered row without waking
// either loop or refilling; an unchanged stamp writes nothing. The fingerprint and stamp used for
// a refresh come from the same observation, whose stamp the identity loop's fallback compares G2
// with (RunBacklinkIdentity).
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
	i.rows = catalog.rows
	if differ := i.build.unverifiable(catalog); len(differ) > 0 {
		i.unverifiable(differ, catalog)
		return nil
	}
	clear(i.logged)
	if held != nil && held.Catalog == catalog.fingerprint && catalog.storedRows != nil {
		if *catalog.storedRows != catalog.rows {
			// Bind both values from the read above: evaluating G2 again here could pair a new
			// stamp with an old fingerprint after concurrent DDL.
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
		// A migration committed between the read above and the registration's own.
		catalog, err := readBacklinkCatalog(ctx, i.pool, i.build, "")
		if err != nil {
			return err
		}
		i.rows = catalog.rows
		i.unverifiable(differ, catalog)
		return nil
	}
	i.current.Store(&definition)
	i.marksRegistered.signal()
	i.fillRegistered.signal()
	i.logger().Info("dispatch: backlink count definition registered", "process", i.process, "definition", definition.ID,
		"build", definition.Build, "catalog", definition.Catalog)
	return nil
}

// unverifiable drops the process's definition, since it cannot check what its statement now reads,
// and logs each of differ the process has not logged at the definition catalog says is installed.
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

// catalogMovedBy wakes the identity loop (RunBacklinkIdentity) where err is a count or a round
// refused because the catalog moved (ErrBacklinkCatalogMoved), so the process registers the
// definition the catalog now calls for. It never blocks.
func (i *BacklinkIdentity) catalogMovedBy(err error) {
	if errors.Is(err, ErrBacklinkCatalogMoved) {
		i.catalogMoved.signal()
	}
}

// catalogRowsMoved reads G2 alone (backlinkCatalogRowsReadSQL) and says whether it is not the stamp
// the last Refresh read.
func (i *BacklinkIdentity) catalogRowsMoved(ctx context.Context) (bool, error) {
	i.refresh.Lock()
	defer i.refresh.Unlock()
	var rows string
	if err := i.pool.QueryRow(ctx, backlinkCatalogRowsReadSQL, i.build.relations, i.build.views, i.build.functions).Scan(&rows); err != nil {
		return false, fmt.Errorf("read the catalog row stamp the backlink count reads: %w", err)
	}
	return rows != i.rows, nil
}

// worker is a worker of definition in this process, whose fill passes wait on the process's
// fill wake.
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
//   - after a read that failed, which it logs when it follows one that did not fail, and only
//     then, a wait that starts at backlinkRetryFirst and doubles with each failure in a row up to
//     backlinkRetryMax;
//   - a signal of fallback (a BacklinkIdentityFallbackTick ticker in a process) at which G2 is not
//     the stamp the last read found (backlinkCatalogRowsReadSQL), or at which that read fails: DDL
//     run outside any migration moves G2 and wakes the loop no other way. A fallback that finds G2
//     where it was leaves the loop waiting, and a change that moves the fingerprint and not G2 is
//     followed at the first count it refuses.
func RunBacklinkIdentity(ctx context.Context, identity *BacklinkIdentity, membership <-chan struct{}, fallback <-chan time.Time) {
	retry := duty.Backoff{First: backlinkRetryFirst, Max: backlinkRetryMax}
	failing := false
	for {
		// A move signalled before this point is one the read below sees.
		identity.catalogMoved.clear()
		err := identity.Refresh(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !failing {
			identity.logger().Error("dispatch: keep the backlink count definition current", "process", identity.process, "error", err)
		}
		failing = err != nil
		// The retry of a read that failed: none, unless it failed.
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
