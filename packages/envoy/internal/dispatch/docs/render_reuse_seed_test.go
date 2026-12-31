package docs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// renderReuseSeeded is the seeded document a render-reuse test's subtests start from. The first
// subtest that asks seeds it once into a template database, through SeedText, as
// newRenderReuseServiceTo seeds a test's own (fillRenderReuseSeed). Each subtest clones that
// database, so it seeds no 400 KiB document of its own and still writes to a database and a
// service no other subtest touches. A seed also changes the process that seeds: its commit credits
// the room (Ledger.creditRooms). Each subtest's service takes that change again
// (replaySeedCommit), and checkSeededPreconditions fails the subtest unless it then stands where a
// seed of its own would have left it.
type renderReuseSeeded struct {
	artifactID string
	// tree is the tree the seed wrote, read only: replaySeedCommit reads its ask blocks.
	tree *pmdoc.Node
	// stored is each relation of the template's database, read once the seed committed, and
	// seedRelations names those the seed changed.
	stored        map[string]string
	seedRelations []string
	// generation and head are the document's room state once the seed committed: what the seed's
	// commit announced to the rooms (announceAppends, then Ledger.publishSignals).
	generation, head int64
	// service and shadow are the seeding service's state and its shadow's, dumped once the seed
	// committed (dumpServiceState, dumpShadow).
	service, shadow string
}

// renderReuseSeeds holds each template's seed by its key (renderReuseSeedKey).
var renderReuseSeeds struct {
	sync.Mutex
	byKey map[string]*renderReuseSeeded
}

// renderReuseSeedKey names the template of the top-level test t runs under. Each top-level test
// has its own, so two tests that run at once never share a document's id, as two tests that each
// seed their own document never do; the subtests of one test run one after another.
func renderReuseSeedKey(t *testing.T) string {
	name, suffix, _ := strings.Cut(t.Name(), "/")
	if pair, _, _ := strings.Cut(suffix, "/"); strings.HasPrefix(pair, "pair_") {
		name += "/" + pair
	}
	return "docs_render_reuse_seeded_" + name
}

// renderReuseSeedOf answers the seed of the template of the test t runs under.
func renderReuseSeedOf(t *testing.T) *renderReuseSeeded {
	t.Helper()
	key := renderReuseSeedKey(t)
	renderReuseSeeds.Lock()
	seed := renderReuseSeeds.byKey[key]
	renderReuseSeeds.Unlock()
	if seed == nil {
		t.Fatalf("the template %s was made without its seed", key)
	}
	return seed
}

func renderReuseTestDeps(database *store.Store, logger *slog.Logger) Deps {
	deps := testServiceDeps(database)
	deps.Logger = logger
	deps.Metrics = metrics.New()
	return deps
}

func newSeededWarmRenderReuseRoomTo(t *testing.T, logger *slog.Logger) (*Service, string, *renderShadow) {
	t.Helper()
	makeService, arm := newSeededRenderReuseServiceTo, "clone-replay"
	if useIndependentFixtures.Load() {
		makeService, arm = newRenderReuseServiceTo, "independent"
	}

	started := time.Now()
	var fixtureElapsed, warmupElapsed time.Duration
	phase := "fixture"
	t.Cleanup(func() {
		verdict := "pass"
		switch {
		case t.Failed():
			verdict = "fail"
		case t.Skipped():
			verdict = "skip"
		}
		t.Logf("render reuse seed arm=%s verdict=%s phase=%s fixture=%s warmup=%s total=%s",
			arm, verdict, phase, fixtureElapsed, warmupElapsed, time.Since(started))
	})

	service, artifactID, sh := makeService(t, logger)
	fixtureElapsed = time.Since(started)
	phase = "warmup"
	warmRenderReuseRoom(t, service, artifactID, sh)
	warmupElapsed = time.Since(started) - fixtureElapsed
	phase = "workload-and-cleanup"
	return service, artifactID, sh
}

// newSeededRenderReuseServiceTo is newRenderReuseServiceTo on a clone of the seeded template: a
// service built and prepared as newRenderReuseServiceTo builds and prepares one, standing where
// newRenderReuseServiceTo's seed leaves it.
func newSeededRenderReuseServiceTo(t *testing.T, logger *slog.Logger) (*Service, string, *renderShadow) {
	t.Helper()
	database, seed := openRenderReuseSeed(t)
	service := newTestServiceWithDeps(t, renderReuseTestDeps(database, logger))
	sh := prepareRenderReuseService(t, service, seed.artifactID)
	unreplayed := dumpServiceState(service, seed.artifactID)
	replaySeedCommit(service, seed)
	checkSeededPreconditions(t, seed, service, sh, unreplayed)
	return service, seed.artifactID, sh
}

// openRenderReuseSeed opens a clone of the template of the test t runs under, seeding the template
// first where no test has yet, and answers the seed it holds.
func openRenderReuseSeed(t *testing.T) (*store.Store, *renderReuseSeeded) {
	t.Helper()
	key := renderReuseSeedKey(t)
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: key,
		Fill: func(ctx context.Context, database *store.Store) error {
			return fillRenderReuseSeed(ctx, t, key, database)
		},
	})
	return database, renderReuseSeedOf(t)
}

// fillRenderReuseSeed seeds the template as newRenderReuseServiceTo seeds a test's database: the
// same initial document, service dependencies and room setup, and the same seed
// (seedServiceText). Once the seed committed it records what checkSeededPreconditions compares
// each clone with, then stops the service; a comparison of a clone's database fails where the stop
// changed a relation it compares.
func fillRenderReuseSeed(ctx context.Context, t *testing.T, key string, database *store.Store) error {
	t.Helper()
	artifactID := createDocument(t, database, "# First")
	service := New(renderReuseTestDeps(database, nil))
	service.SetFormGate(formKept)
	readyRenderReuseService(t, service)
	sh := watchRendersOn(service, artifactID)
	unseeded, err := storedState(ctx, database.Pool, nil)
	if err != nil {
		return err
	}
	seeded := seedServiceText(t, service, artifactID, renderReuseDocument())
	seed := &renderReuseSeeded{artifactID: artifactID, tree: seeded.Tree,
		service: dumpServiceState(service, artifactID), shadow: dumpShadow(sh)}
	seed.stored, err = storedState(ctx, database.Pool, nil)
	if err == nil {
		err = database.Pool.QueryRow(ctx, `select generation, head from doc_room_state where artifact_id = $1`,
			artifactID).Scan(&seed.generation, &seed.head)
	}
	for name, rows := range seed.stored {
		if unseeded[name] != rows {
			seed.seedRelations = append(seed.seedRelations, name)
		}
	}
	slices.Sort(seed.seedRelations)
	sh.close()
	if stopErr := service.Shutdown(ctx); stopErr != nil {
		err = errors.Join(err, fmt.Errorf("stop the seeding service: %w", stopErr))
	}
	if err != nil {
		return err
	}
	renderReuseSeeds.Lock()
	defer renderReuseSeeds.Unlock()
	if renderReuseSeeds.byKey == nil {
		renderReuseSeeds.byKey = make(map[string]*renderReuseSeeded)
	}
	renderReuseSeeds.byKey[key] = seed
	return nil
}

// replaySeedCommit does to service what the commit of seedServiceText's seed does to the process
// that seeds (Ledger.Commit). A seed's ledger holds no live write, no flush, no version and no
// event, so of that commit only two steps act on the process: publishSignals publishes the head
// signal the seed's append announced (announceAppends), which counts its room-sync sends and hands
// it to the room bus, and creditRooms credits the room and registers the author of each of its ask
// blocks in the room's state, which the process keeps only while something holds the room
// (releaseIfUnusedLocked). checkSeededPreconditions shows nothing else is left.
func replaySeedCommit(service *Service, seed *renderReuseSeeded) {
	ledger := &Ledger{service: service}
	ledger.seeded(seed.artifactID, renderedTree{tree: seed.tree}, askBlockIDs(seed.tree), model.Actor{Kind: "user", ID: "seed"}, true)
	ledger.signals = append(ledger.signals, headSignal(seed.artifactID, seed.generation, seed.head))
	ledger.publishSignals()
	ledger.creditRooms()
}

// checkSeededPreconditions fails t unless the relations the seed wrote hold in the clone's
// database what they held in the template's once the seed committed, and service and sh hold what
// the seeding service and its shadow held then. unreplayed is service's dump before it took the
// seed's commit (replaySeedCommit): where it equals the seeding service's, the dump cannot show
// what a seed leaves, and the check reports UNKNOWN. TestRenderReuseASeededCloneStartsWhereItsOwnSeedWould
// compares every relation, once.
func checkSeededPreconditions(t *testing.T, seed *renderReuseSeeded, service *Service, sh *renderShadow, unreplayed string) {
	t.Helper()
	if len(seed.seedRelations) == 0 {
		t.Fatal("UNKNOWN: the seed changed no relation of the template's database, so the clone's cannot show it")
	}
	checkSeededStore(t, seed, service, seed.seedRelations)
	if unreplayed == seed.service {
		t.Fatal("UNKNOWN: the service dumps as the seeding service did before it takes the seed's commit, so the dump cannot show what a seed leaves")
	}
	if got := dumpServiceState(service, seed.artifactID); got != seed.service {
		t.Errorf("the service does not stand where the seed left the seeding service:\n%s", diffDumps(seed.service, got))
	}
	if got := dumpShadow(sh); got != seed.shadow {
		t.Errorf("the shadow does not stand where the seed left the seeding service's:\n%s", diffDumps(seed.shadow, got))
	}
	if t.Failed() {
		t.FailNow()
	}
}

// checkSeededStore fails t unless each of relations, or each relation where relations is nil,
// holds in service's database what it held in the template's once the seed committed.
func checkSeededStore(t *testing.T, seed *renderReuseSeeded, service *Service, relations []string) {
	t.Helper()
	tables, err := storedState(context.Background(), service.store.Pool, relations)
	if err != nil {
		t.Fatal(err)
	}
	want := len(relations)
	if relations == nil {
		want = len(seed.stored)
	}
	if want == 0 || len(tables) != want {
		t.Fatalf("UNKNOWN: the clone holds %d of the relations, want %d", len(tables), want)
	}
	for name, rows := range tables {
		if seed.stored[name] != rows {
			t.Errorf("the clone's %s is not the seeded template's", name)
		}
	}
}

// storedState reads each table of the database, or each of only where only is not empty, every row
// of it as text in a stable order, hashed, with its count of rows, and each sequence's last value.
func storedState(ctx context.Context, pool *store.Pool, only []string) (map[string]string, error) {
	rows, err := pool.Query(ctx, `
		select c.oid::regclass::text, query_to_xml(case c.relkind
			when 'S' then format('select last_value, is_called from %s', c.oid::regclass)
			else format('select md5(coalesce(string_agg(t::text, E''\n'' order by t::text), '''')) as h, count(*) as n from %s t', c.oid::regclass)
			end, false, true, '')::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p', 'S')
			and n.nspname not in ('pg_catalog', 'information_schema')
			and n.nspname not like 'pg\_toast%' and n.nspname not like 'pg\_temp%'
			and (coalesce(cardinality($1::text[]), 0) = 0 or c.oid::regclass::text = any($1::text[]))
	`, only)
	if err != nil {
		return nil, fmt.Errorf("read the database's relations: %w", err)
	}
	defer rows.Close()
	tables := make(map[string]string)
	for rows.Next() {
		var name, hashed string
		if err := rows.Scan(&name, &hashed); err != nil {
			return nil, fmt.Errorf("read the database's relations: %w", err)
		}
		tables[name] = hashed
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the database's relations: %w", err)
	}
	return tables, nil
}

// If this test fails because it is brittle, delete it.
func TestRenderReuseASeededCloneStartsWhereItsOwnSeedWould(t *testing.T) {
	t.Parallel()
	type dumped struct{ memory, shadow, stored string }
	var own, clone, unreplayed dumped
	t.Run("own seed", func(t *testing.T) {
		service, artifactID, sh := newRenderReuseService(t)
		own = dumped{dumpServiceState(service, artifactID), dumpShadow(sh), storedOutline(t, service.store.Pool, artifactID)}
	})
	t.Run("clone", func(t *testing.T) {
		service, artifactID, sh := newSeededRenderReuseServiceTo(t, nil)
		checkSeededStore(t, renderReuseSeedOf(t), service, nil)
		clone = dumped{dumpServiceState(service, artifactID), dumpShadow(sh), storedOutline(t, service.store.Pool, artifactID)}
	})
	t.Run("clone without the seed commit's replay", func(t *testing.T) {
		database, seed := openRenderReuseSeed(t)
		service := newTestServiceWithDeps(t, renderReuseTestDeps(database, nil))
		sh := prepareRenderReuseService(t, service, seed.artifactID)
		unreplayed = dumped{memory: dumpServiceState(service, seed.artifactID), shadow: dumpShadow(sh)}
	})
	if own.memory == "" || clone.memory == "" || unreplayed.memory == "" || own.stored == "" || clone.stored == "" {
		t.Fatal("UNKNOWN: a set-up was never dumped")
	}
	if clone.memory != own.memory {
		t.Errorf("the clone's service does not stand where its own seed leaves one:\n%s", diffDumps(own.memory, clone.memory))
	}
	if clone.shadow != own.shadow {
		t.Errorf("the clone's shadow does not stand where its own seed leaves one:\n%s", diffDumps(own.shadow, clone.shadow))
	}
	if clone.stored != own.stored {
		t.Errorf("the clone's database does not hold what its own seed stores:\n%s", diffDumps(own.stored, clone.stored))
	}
	if unreplayed.memory == own.memory {
		t.Error("a clone that skips the seed commit's replay dumps as an own seed does, so the comparison cannot see what the replay restores")
	}
}

// storedOutline reads what two seeds of one document store alike, whatever ids, clocks and
// encodings they drew: each relation's count of rows, each sequence's value, and the document
// artifactID's stored updates hold, by their versions and their rendering.
func storedOutline(t *testing.T, pool *store.Pool, artifactID string) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	rows, err := pool.Query(ctx, `
		select c.oid::regclass::text, query_to_xml(case c.relkind
			when 'S' then format('select last_value, is_called from %s', c.oid::regclass)
			else format('select count(*) as n from %s', c.oid::regclass)
			end, false, true, '')::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p', 'S')
			and n.nspname not in ('pg_catalog', 'information_schema')
			and n.nspname not like 'pg\_toast%' and n.nspname not like 'pg\_temp%'
		order by 1
	`)
	if err != nil {
		t.Fatalf("count the database's rows: %v", err)
	}
	relations := 0
	for rows.Next() {
		var name, counted string
		if err := rows.Scan(&name, &counted); err != nil {
			t.Fatalf("count the database's rows: %v", err)
		}
		fmt.Fprintf(&b, "%s %s\n", name, strings.Join(strings.Fields(counted), ""))
		relations++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("count the database's rows: %v", err)
	}
	updates, err := pool.Query(ctx, `select version, update from doc_updates where artifact_id = $1 order by version`, artifactID)
	if err != nil {
		t.Fatalf("read the document's updates: %v", err)
	}
	doc := newDocumentCopy()
	var versions []int64
	for updates.Next() {
		var version int64
		var update []byte
		if err := updates.Scan(&version, &update); err != nil {
			t.Fatalf("read the document's updates: %v", err)
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("apply the document's update %d: %v", version, err)
		}
		versions = append(versions, version)
	}
	updates.Close()
	if err := updates.Err(); err != nil {
		t.Fatalf("read the document's updates: %v", err)
	}
	if relations == 0 || len(versions) == 0 {
		t.Fatalf("UNKNOWN: read %d relations and %d updates of the document", relations, len(versions))
	}
	markdown, _, err := shadowRender(doc)
	if err != nil || markdown == nil {
		t.Fatalf("render the stored document: %v", err)
	}
	fmt.Fprintf(&b, "doc_updates of the document: versions %v, markdown len=%d sha256=%x\n", versions, len(*markdown), sha256.Sum256([]byte(*markdown)))
	return b.String()
}

// dumpServiceState renders every value service reaches, field by field, as lines of a path and a
// value, the process's id and artifactID named rather than spelled, so two services that hold the
// same state dump the same text. It skips what holds no state of the service's own: the store and
// its pools, which differ between databases, and the logger. A mutex, a wait group, a timer, a
// function, a channel and a time show only whether they are set. It ends with whether the
// process-wide guardedRooms holds the room. It reads the room bus by what its Snapshot copies, once
// the bus runs no send, so what the bus holds is what the service's publishes left.
func dumpServiceState(service *Service, artifactID string) string {
	if service.roomBus != nil {
		<-service.roomBus.Idle()
	}
	d := newStateDumper(map[string]string{service.processID: "<process>", artifactID: "<artifact>"})
	d.value("service", reflect.ValueOf(service))
	_, guarded := guardedRooms.Load(artifactID)
	d.line("guardedRooms[<artifact>]", fmt.Sprint(guarded))
	return d.out.String()
}

// dumpShadow is dumpServiceState for a shadow: all it holds but the service it watches.
func dumpShadow(sh *renderShadow) string {
	d := newStateDumper(map[string]string{sh.artifactID: "<artifact>"})
	d.skip[reflect.TypeFor[*Service]()] = true
	d.value("shadow", reflect.ValueOf(sh))
	return d.out.String()
}

type stateDumper struct {
	out   strings.Builder
	names map[string]string
	seen  map[stateDumpPointer]string
	skip  map[reflect.Type]bool
}

type stateDumpPointer struct {
	at  uintptr
	typ reflect.Type
}

func newStateDumper(names map[string]string) *stateDumper {
	return &stateDumper{
		names: names,
		seen:  make(map[stateDumpPointer]string),
		skip: map[reflect.Type]bool{
			reflect.TypeFor[*store.Store]():  true,
			reflect.TypeFor[*store.Pool]():   true,
			reflect.TypeFor[*pgxpool.Pool](): true,
			reflect.TypeFor[*slog.Logger]():  true,
		},
	}
}

// fork is a dumper for one entry of a map: it knows each pointer d has seen, so an entry that
// reaches back to what holds its map names it, and it adds none of its own to d, so what one entry
// reaches is dumped in full whatever order the entries are read in.
func (d *stateDumper) fork() *stateDumper {
	return &stateDumper{names: d.names, seen: maps.Clone(d.seen), skip: d.skip}
}

func (d *stateDumper) line(path, value string) {
	d.out.WriteString(path)
	d.out.WriteString(" = ")
	d.out.WriteString(value)
	d.out.WriteByte('\n')
}

func (d *stateDumper) text(s string) string {
	for spelled, named := range d.names {
		s = strings.ReplaceAll(s, spelled, named)
	}
	if len(s) > 256 {
		return fmt.Sprintf("string len=%d sha256=%x", len(s), sha256.Sum256([]byte(s)))
	}
	return fmt.Sprintf("%q", s)
}

// readable answers v so that its unexported fields, elements and methods can be read: v itself
// where it was not read through an unexported field, else v at its address, or a copy of v where it
// has none.
func readable(v reflect.Value) (reflect.Value, bool) {
	if v.CanAddr() {
		return reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem(), true
	}
	if !v.CanInterface() {
		return v, false
	}
	copied := reflect.New(v.Type()).Elem()
	copied.Set(v)
	return copied, true
}

var (
	mutexType     = reflect.TypeFor[sync.Mutex]()
	rwMutexType   = reflect.TypeFor[sync.RWMutex]()
	waitGroupType = reflect.TypeFor[sync.WaitGroup]()
	syncMapType   = reflect.TypeFor[sync.Map]()
	timeType      = reflect.TypeFor[time.Time]()
	timerType     = reflect.TypeFor[time.Timer]()
	atomicValue   = reflect.TypeFor[atomic.Value]()
)

func (d *stateDumper) value(path string, v reflect.Value) {
	if !v.IsValid() {
		d.line(path, "<invalid>")
		return
	}
	if d.skip[v.Type()] {
		d.line(path, "<skipped "+v.Type().String()+">")
		return
	}
	if v.CanAddr() && !v.CanInterface() {
		// Read through an unexported field: v at its address can be read, and so can what it holds.
		v = reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem()
	}
	switch v.Kind() {
	case reflect.Bool:
		d.line(path, fmt.Sprint(v.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		d.line(path, fmt.Sprint(v.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		d.line(path, fmt.Sprint(v.Uint()))
	case reflect.Float32, reflect.Float64:
		d.line(path, fmt.Sprint(v.Float()))
	case reflect.Complex64, reflect.Complex128:
		d.line(path, fmt.Sprint(v.Complex()))
	case reflect.String:
		d.line(path, d.text(v.String()))
	case reflect.Func:
		d.line(path, fmt.Sprintf("func set=%t", !v.IsNil()))
	case reflect.Chan:
		if v.IsNil() {
			d.line(path, "chan nil")
		} else {
			d.line(path, fmt.Sprintf("chan cap=%d len=%d", v.Cap(), v.Len()))
		}
	case reflect.UnsafePointer:
		d.line(path, fmt.Sprintf("pointer set=%t", !v.IsNil()))
	case reflect.Pointer:
		if v.IsNil() {
			d.line(path, "nil")
			return
		}
		key := stateDumpPointer{at: v.Pointer(), typ: v.Type()}
		if first, ok := d.seen[key]; ok {
			d.line(path, "-> "+first)
			return
		}
		d.seen[key] = path
		switch held := v.Interface().(type) {
		case *roombus.Bus:
			d.value(path+".Snapshot()", reflect.ValueOf(held.Snapshot()))
			return
		case *metrics.Counter:
			samples := held.Samples()
			counts := make(map[string]int64, len(samples))
			for _, sample := range samples {
				counts[fmt.Sprint(sample.Labels)] = sample.Value
			}
			d.value(path+".Samples()", reflect.ValueOf(counts))
			return
		}
		d.value(path+".*", v.Elem())
	case reflect.Interface:
		if v.IsNil() {
			d.line(path, "nil")
			return
		}
		elem := v.Elem()
		d.value(path+".("+elem.Type().String()+")", elem)
	case reflect.Slice:
		if v.IsNil() {
			d.line(path, "nil slice")
			return
		}
		d.sequence(path, v)
	case reflect.Array:
		d.sequence(path, v)
	case reflect.Map:
		if v.IsNil() {
			d.line(path, "nil map")
			return
		}
		readableMap, ok := readable(v)
		if !ok {
			d.line(path, "<unreadable map>")
			return
		}
		d.line(path, fmt.Sprintf("map len=%d", v.Len()))
		var keys, values []reflect.Value
		iter := readableMap.MapRange()
		for iter.Next() {
			keys, values = append(keys, iter.Key()), append(values, iter.Value())
		}
		d.entries(path, keys, values)
	case reflect.Struct:
		d.structValue(path, v)
	default:
		d.line(path, "<"+v.Kind().String()+">")
	}
}

func (d *stateDumper) sequence(path string, v reflect.Value) {
	readableSequence, ok := readable(v)
	if !ok {
		d.line(path, "<unreadable "+v.Type().String()+">")
		return
	}
	if v.Type().Elem().Kind() == reflect.Uint8 {
		bytes := make([]byte, v.Len())
		reflect.Copy(reflect.ValueOf(bytes), readableSequence)
		d.line(path, fmt.Sprintf("bytes len=%d sha256=%x", len(bytes), sha256.Sum256(bytes)))
		return
	}
	d.line(path, fmt.Sprintf("len=%d", v.Len()))
	for index := range v.Len() {
		d.value(fmt.Sprintf("%s[%d]", path, index), readableSequence.Index(index))
	}
}

// entries dumps a map's entries in the order of their keys' dumps, then of their values', each
// through a fork of d, so two maps that hold the same entries dump the same text whatever order
// they range in.
func (d *stateDumper) entries(path string, keys, values []reflect.Value) {
	type entry struct{ key, dump string }
	dumped := make([]entry, len(keys))
	for index := range keys {
		keyDump := d.fork()
		keyDump.value("", keys[index])
		key := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(keyDump.out.String(), " = "), "\n"), "\n", "; ")
		valueDump := d.fork()
		valueDump.value(path+"["+key+"]", values[index])
		dumped[index] = entry{key: key, dump: valueDump.out.String()}
	}
	slices.SortFunc(dumped, func(a, b entry) int {
		if order := strings.Compare(a.key, b.key); order != 0 {
			return order
		}
		return strings.Compare(a.dump, b.dump)
	})
	for _, e := range dumped {
		d.out.WriteString(e.dump)
	}
}

func (d *stateDumper) structValue(path string, v reflect.Value) {
	switch v.Type() {
	case mutexType, rwMutexType, waitGroupType, timerType:
		d.line(path, "<"+v.Type().String()+">")
		return
	}
	v, ok := readable(v)
	if !ok {
		d.line(path, "<unreadable "+v.Type().String()+">")
		return
	}
	switch v.Type() {
	case timeType:
		d.line(path, fmt.Sprintf("time set=%t", !v.Interface().(time.Time).IsZero()))
		return
	case syncMapType:
		var keys, values []reflect.Value
		v.Addr().Interface().(*sync.Map).Range(func(key, value any) bool {
			keys, values = append(keys, reflect.ValueOf(key)), append(values, reflect.ValueOf(value))
			return true
		})
		d.line(path, fmt.Sprintf("sync.Map len=%d", len(keys)))
		d.entries(path, keys, values)
		return
	case atomicValue:
		d.value(path+".Load()", reflect.ValueOf(v.Addr().Interface().(*atomic.Value).Load()))
		return
	}
	if v.Type().PkgPath() == "sync/atomic" && strings.HasPrefix(v.Type().Name(), "Pointer[") {
		d.value(path+".Load()", v.Addr().MethodByName("Load").Call(nil)[0])
		return
	}
	if v.NumField() == 0 {
		d.line(path, "{}")
		return
	}
	for index := range v.NumField() {
		field := v.Type().Field(index)
		if field.Name == "_" {
			continue
		}
		d.value(path+"."+field.Name, v.Field(index))
	}
}

// diffDumps names the lines of want that got lacks and those of got that want lacks.
func diffDumps(want, got string) string {
	count := func(text string) map[string]int {
		counts := make(map[string]int)
		for _, line := range strings.Split(text, "\n") {
			counts[line]++
		}
		return counts
	}
	wantCounts, gotCounts := count(want), count(got)
	var b strings.Builder
	shown := 0
	for _, line := range strings.Split(want, "\n") {
		if gotCounts[line] < wantCounts[line] && shown < 40 {
			fmt.Fprintf(&b, "- %s\n", line)
			shown++
		}
	}
	for _, line := range strings.Split(got, "\n") {
		if wantCounts[line] < gotCounts[line] && shown < 80 {
			fmt.Fprintf(&b, "+ %s\n", line)
			shown++
		}
	}
	return b.String()
}
