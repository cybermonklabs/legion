package schemanodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// TestTheInstalledSchemaIsOneAtomicValue proves the installed schema is one immutable value
// behind one pointer: it is reinstalled from the store while many goroutines read it, every
// reader sees a whole value, a read that fails leaves the installed value and is made again, a
// value that fails validation leaves the process on the schema it has and is read again after the
// retry interval, and a store above this build's version is installed at this build's own
// version, with the elements it reads and nothing else. That the reinstall runs on a goroutine of
// its own rather than in a notification handler (this package's one registration is a Wake, and
// the server's is RegisterWake's), and that the server's installer closes its document sockets on
// a switch, is the code-rule analyzer schemawake's (internal/lint/schemawake).
func TestTheInstalledSchemaIsOneAtomicValue(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	pool := database.Pool
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))

	built := pmdoc.BuiltSchemaVersion()
	if built < 2 {
		t.Fatalf("this build's schema version is %d; the test needs two versions it can install", built)
	}
	addTheClaimType(t, ctx, pool)
	requireReadersSeeWholeValues(t, ctx, pool, built)
	requireAFailedReadKeepsTheValueAndIsMadeAgain(t, ctx)
	requireARefusedValueKeepsTheValueAndIsReadAgain(t, ctx, pool, built)
	requireAStoreAboveThisBuildIsInstalledAtItsOwnVersion(t, ctx, pool, built)
}

func requireReadersSeeWholeValues(t *testing.T, ctx context.Context, pool *store.Pool, built int) {
	t.Helper()
	flip := func(version int, claimState string) {
		if _, err := pool.Exec(ctx, `
			update graph_nodes
			set attributes = case when kind = $3 and coalesce((attributes->>'block_type')::boolean, false)
					then jsonb_set(attributes, '{version}', to_jsonb($1::int))
					else attributes end,
				state = case
					when kind = $3 and id = 'claim' then $2::text
					when attributes ? 'since' then case when (attributes->>'since')::int > $1 then 'gone' else 'live' end
					else state end
			where kind in ($3, $4)
		`, version, claimState, KindSupertag, KindAttribute); err != nil {
			t.Errorf("flip the store's schema to version %d: %v", version, err)
		}
	}
	flip(built-1, "gone")
	if err := InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the store's schema: %v", err)
	}

	reading, stopReading := context.WithCancel(ctx)
	var readers sync.WaitGroup
	t.Cleanup(func() {
		stopReading()
		readers.Wait()
	})
	var versionsSeen sync.Map
	tree, err := pmdoc.ParseRendering("Intro.\n")
	if err != nil {
		t.Fatalf("parse a document for the pointer read: %v", err)
	}
	for range 8 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for reading.Err() == nil {
				var value pmdoc.BlockSchema
				if err := json.Unmarshal(pmdoc.SchemaJSON(), &value); err != nil {
					t.Errorf("decode the installed schema: %v", err)
					return
				}
				holdsClaim := slices.ContainsFunc(value.Types, func(typ pmdoc.BlockTypeSchema) bool {
					return typ.Name == "claim"
				})
				if (value.Version == built) != holdsClaim {
					t.Errorf("a reader saw schema version %d with the claim type held %t: a half-built value", value.Version, holdsClaim)
					return
				}
				versionsSeen.Store(value.Version, struct{}{})
				_ = pmdoc.SchemaVersion()
				_ = pmdoc.LinkKinds()
				_ = pmdoc.HasLinkKinds()
				_ = pmdoc.IsTypedBlock("claim")
				_ = pmdoc.BlockPointers(tree)
				runtime.Gosched()
			}
		}()
	}

	wake := make(chan struct{}, 1)
	switched := make(chan struct{}, 1)
	installer := &Installer{Store: pool, Wake: wake, Retry: 10 * time.Millisecond, OnSwitch: func() {
		select {
		case switched <- struct{}{}:
		default:
		}
	}}
	runInstaller(t, ctx, installer, func() {
		for round := range 40 {
			version := built - 1
			if round%2 == 0 {
				version = built
				flip(built, "live")
			} else {
				flip(built-1, "gone")
			}
			select {
			case wake <- struct{}{}:
			default:
			}
			testwait.Receive(t, fmt.Sprintf("round %d: the installer's switch (OnSwitch) to version %d, which the round's flip wrote", round, version), switched)
			if installed := pmdoc.SchemaVersion(); installed != version {
				t.Fatalf("round %d: the installer switched to version %d, want version %d, which the round's flip wrote", round, installed, version)
			}
		}
	})
	stopReading()
	testwait.Returns(t, "the schema's readers to return once their context ended", readers.Wait)

	var seen []int
	versionsSeen.Range(func(version, _ any) bool {
		seen = append(seen, version.(int))
		return true
	})
	if len(seen) < 2 {
		t.Errorf("the readers saw the versions %v; the test proves nothing unless the schema was reinstalled under them", seen)
	}
	flip(built, "gone")
	if err := InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the store's schema at this build's version: %v", err)
	}
}

func requireAFailedReadKeepsTheValueAndIsMadeAgain(t *testing.T, ctx context.Context) {
	t.Helper()
	if interval := (&Installer{}).retryInterval(); interval != RetryInterval {
		t.Errorf("an installer given no retry interval reads a failed store again after %v, want RetryInterval (%v): the server's installer sets none", interval, RetryInterval)
	}
	before := pmdoc.SchemaJSON()
	const retry = 20 * time.Millisecond
	fake := clocktest.New(time.Date(2026, time.November, 23, 0, 0, 0, 0, time.UTC))
	unreachable := &unreachableStore{clock: fake, reads: make(chan time.Time, storeReadsKept)}
	runInstaller(t, ctx, &Installer{Store: unreachable, Retry: retry, Clock: fake}, func() {
		requireReadAgainAfter(t, "a store that cannot be read", fake, unreachable.reads, retry)
	})
	if string(pmdoc.SchemaJSON()) != string(before) {
		t.Errorf("a read that failed changed the installed schema")
	}
}

func requireARefusedValueKeepsTheValueAndIsReadAgain(t *testing.T, ctx context.Context, pool *store.Pool, built int) {
	t.Helper()
	before := pmdoc.SchemaJSON()
	setStoreVersion(t, ctx, pool, 0)
	switches := 0
	const retry = 20 * time.Millisecond
	fake := clocktest.New(time.Date(2026, time.November, 23, 0, 0, 0, 0, time.UTC))
	counted := &countedStore{pool: pool, clock: fake, reads: make(chan time.Time, storeReadsKept)}
	installer := &Installer{Store: counted, Retry: retry, Clock: fake, OnSwitch: func() { switches++ }}
	runInstaller(t, ctx, installer, func() {
		requireReadAgainAfter(t, "a store whose schema fails validation", fake, counted.reads, retry)
	})
	if string(pmdoc.SchemaJSON()) != string(before) {
		t.Errorf("a schema that fails validation was installed")
	}
	if switches != 0 {
		t.Errorf("a schema that fails validation ran OnSwitch %d times, want none: the process serves the schema it served, so no document socket is owed a close", switches)
	}
	setStoreVersion(t, ctx, pool, built)
}

func runInstaller(t *testing.T, ctx context.Context, installer *Installer, check func()) {
	t.Helper()
	running, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		installer.Run(running)
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	check()
	stop()
	testwait.Receive(t, "the installer's Run to return once its context ended", done)
}

const readsAgain = 15

func requireReadAgainAfter(t *testing.T, what string, fake *clocktest.Fake, reads <-chan time.Time, retry time.Duration) {
	t.Helper()
	last := testwait.Receive(t, what+" to be read", reads)
	for again := 1; again <= readsAgain; again++ {
		fake.AwaitArmedAt(t, fmt.Sprintf("read %d of %d again of %s", again, readsAgain, what), last.Add(retry))
		select {
		case early := <-reads:
			t.Fatalf("%s was read again %v after the read before it, before its retry interval %v (read %d of %d again): a retry that does not wait reads that store as fast as it fails",
				what, early.Sub(last), retry, again, readsAgain)
		default:
		}
		fake.Advance(retry)
		next := testwait.Receive(t, fmt.Sprintf("%s to be read again once the retry interval passed (read %d of %d again)", what, again, readsAgain), reads)
		if gap := next.Sub(last); gap < retry {
			t.Fatalf("read %d of %d again of %s came %v after the read before it on the installer's clock, want at least the retry interval %v", again, readsAgain, what, gap, retry)
		}
		last = next
	}
}

func requireAStoreAboveThisBuildIsInstalledAtItsOwnVersion(t *testing.T, ctx context.Context, pool *store.Pool, built int) {
	t.Helper()
	before := pmdoc.SchemaJSON()
	const writer = `{"kind": "system", "id": "schemanodes-test-newer"}`
	newer := built + 1
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values
			('supertag', 'future', 'supertag', 'project', 'live',
				jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host',
					'version', $2::int, 'position', 98, 'since', $2::int, 'creatable_since', $2::int),
				now(), $1::jsonb, 0),
			('attribute', 'callout/tone', 'attribute', 'project', 'live',
				jsonb_build_object('name', 'tone', 'store_name', 'tone', 'position', 2, 'kind', 'string',
					'since', $2::int, 'creatable_since', $2::int),
				now(), $1::jsonb, 0)`, []any{writer, newer}},
		{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		values ('attribute', 'callout/tone', 'attribute_of', 'supertag', 'callout', now(), $1::jsonb, 0, null, true)`, []any{writer}},
		{`update graph_nodes
		set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int)),
			state = case when id = 'claim' then 'live' else state end
		where kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false)`, []any{newer}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("move the store to version %d: %v", newer, err)
		}
	}
	switches := 0
	installer := &Installer{Store: pool, OnSwitch: func() { switches++ }}
	if !installer.reload(ctx) {
		t.Fatalf("the read of a store at version %d, one above this build, was reported as a read to make again: this build installs it at its own version", newer)
	}
	installed := decodeSchema(t, pmdoc.SchemaJSON())
	if installed.Version != built || pmdoc.SchemaVersion() != built {
		t.Errorf("a store at version %d installed version %d (SchemaVersion %d), want this build's own %d", newer, installed.Version, pmdoc.SchemaVersion(), built)
	}
	if pmdoc.IsTypedBlock("future") {
		t.Errorf("a store at version %d installed the typed block future, which that version introduces: this build reads only what its own version reads", newer)
	}
	if !pmdoc.IsTypedBlock("claim") {
		t.Errorf("a store at version %d did not install the claim type, which declares no since and so is read from version 1", newer)
	}
	for _, typ := range installed.Types {
		if typ.Name == "callout" && typ.Attributes.Get("tone").Kind != "" {
			t.Errorf("a store at version %d installed callout's tone, which that version introduces", newer)
		}
	}
	if switches != 1 {
		t.Errorf("the read that installed the claim type ran OnSwitch %d times, want once: what the process serves moved, and the server closes its document sockets there", switches)
	}
	if _, err := pmdoc.ParseForWrite(":::future{#f1}\nBody.\n:::\n", nil); err == nil {
		t.Errorf("a write of the typed block future was accepted by a build that installed a store above its own version without it")
	}
	away := switches
	installer.reload(ctx)
	if switches != away {
		t.Errorf("a second read of the same store ran OnSwitch %d more times, want none: nothing moved, so no document socket is owed a close", switches-away)
	}

	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`delete from graph_tuples where from_kind = 'attribute' and from_id = 'callout/tone'`, nil},
		{`delete from graph_nodes where (kind, id) in (('supertag', 'future'), ('attribute', 'callout/tone'))`, nil},
		{`update graph_nodes
		set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int)),
			state = case when id = 'claim' then 'gone' else state end
		where kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false)`, []any{built}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("put the store back at version %d: %v", built, err)
		}
	}
	installer.reload(ctx)
	if string(pmdoc.SchemaJSON()) != string(before) {
		t.Errorf("the store put back at version %d installed\n%s\nwant the schema served before it moved\n%s", built, pmdoc.SchemaJSON(), before)
	}
	if switches != 2 {
		t.Errorf("the store put back at version %d left OnSwitch run %d times in all, want twice: once for the claim type coming, once for it going", built, switches)
	}
}

func addTheClaimType(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const writer = `{"kind": "system", "id": "schemanodes-test"}`
	if _, err := pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values
			('supertag', 'claim', 'supertag', 'project', 'live',
				jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host',
					'version', $2::int, 'position', 99),
				now(), $1::jsonb, 0),
			('attribute', 'claim/supports', 'attribute', 'project', 'live',
				jsonb_build_object('name', 'supports', 'store_name', 'supports', 'position', 0, 'kind', 'block[]',
					'targets', jsonb_build_array('requirement')),
				now(), $1::jsonb, 0)
	`, writer, pmdoc.BuiltSchemaVersion()); err != nil {
		t.Fatalf("write the claim type: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		values ('attribute', 'claim/supports', 'attribute_of', 'supertag', 'claim', now(), $1::jsonb, 0, null, true)
	`, writer); err != nil {
		t.Fatalf("tie the claim type's attribute to it: %v", err)
	}
}

func setStoreVersion(t *testing.T, ctx context.Context, pool *store.Pool, version int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		update graph_nodes
		set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int))
		where kind = $2 and coalesce((attributes->>'block_type')::boolean, false)
	`, version, KindSupertag); err != nil {
		t.Fatalf("set the store's schema version to %d: %v", version, err)
	}
}

func decodeSchema(t *testing.T, body []byte) pmdoc.BlockSchema {
	t.Helper()
	var value pmdoc.BlockSchema
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode a block schema: %v", err)
	}
	return value
}

const storeReadsKept = 8

type unreachableStore struct {
	clock *clocktest.Fake
	reads chan time.Time
}

var errUnreachable = errors.New("the store is unreachable")

func (s *unreachableStore) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	recordRead(s.reads, s.clock.Now())
	return nil, errUnreachable
}

type countedStore struct {
	pool  *store.Pool
	clock *clocktest.Fake
	reads chan time.Time
}

func (s *countedStore) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	recordRead(s.reads, s.clock.Now())
	return s.pool.BeginTx(ctx, options)
}

func recordRead(reads chan<- time.Time, at time.Time) {
	select {
	case reads <- at:
	default:
	}
}
