package texttrees_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// keyOf is text's key in mode.
func keyOf(text string, mode pmdoc.DisplayMode) texttrees.Key {
	return texttrees.Key{Sum: pmdoc.TextSum(text), Mode: mode}
}

// A stored tree is read back in an array of its own grown by append, whose capacity is the whole
// allocation the runtime rounded the tree's length up to. The display cache charges a tree its
// array's capacity (pmdoc.PutStoredDisplayTree), so an array made exactly the tree's length, as a
// scan into a []byte makes it, would hide that rounding from the charge while the heap still held
// it.
func TestAStoredTreeIsReadBackInAnArrayAsLongAsItsAllocation(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	// A tree of 1,000 bytes: no size the runtime allocates, so its allocation is longer than it.
	const frame = `{"type":"doc","text":""}`
	tree := json.RawMessage(`{"type":"doc","text":"` + strings.Repeat("a", 1000-len(frame)) + `"}`)
	key := keyOf("A text whose tree this test stores itself.", pmdoc.DisplayLatest)
	if err := table.StoreModeTrees(ctx, []texttrees.ModeTree{{Key: key, Tree: tree}}); err != nil {
		t.Fatalf("store the tree: %v", err)
	}
	stored, err := table.ReadKeys(ctx, []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read the tree: %v", err)
	}
	got := stored[key]
	if !bytes.Equal(got, tree) {
		t.Fatalf("the stored tree is read back as\n\t%s\nwant\n\t%s", got, tree)
	}
	allocated := cap(append(json.RawMessage(nil), tree...))
	if allocated == len(tree) {
		t.Fatalf("a tree of %d bytes is allocated exactly its length, so this test shows nothing: choose another length", len(tree))
	}
	if cap(got) != allocated {
		t.Errorf("the tree of %d bytes is read back in an array of %d, want the %d its allocation holds", len(got), cap(got), allocated)
	}
}

// A text's tree is stored once and read back as the bytes pmdoc.DisplayJSON answers, which is what
// a response carries: a read serves the stored bytes rather than reading the markdown again.
func TestAStoredTreeIsReadBackAsTheTreeTheTextIsShownAs(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	const body = "Check **this** before the deploy, in [staging](https://example.test)."
	const question = "Ship the ~~draft~~ release today?"
	if err := table.Store(ctx, pmdoc.DisplayLatest, body, question); err != nil {
		t.Fatalf("store two texts: %v", err)
	}
	stored, err := table.ReadKeys(ctx, []texttrees.Key{keyOf(body, pmdoc.DisplayLatest), keyOf(question, pmdoc.DisplayLatest)})
	if err != nil {
		t.Fatalf("read the two trees: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("the read answered %d rows, want the two stored", len(stored))
	}
	for _, text := range []string{body, question} {
		want := pmdoc.DisplayJSON(text, pmdoc.DisplayLatest)
		if got := stored[keyOf(text, pmdoc.DisplayLatest)]; !bytes.Equal(got, want) {
			t.Errorf("the stored tree of %q is\n\t%s\nwant\n\t%s", text, got, want)
		}
	}
	// A key nothing stored is simply absent, which is how its caller knows to read the text.
	unstored, err := table.ReadKeys(ctx, []texttrees.Key{keyOf("Nothing stored this.", pmdoc.DisplayLatest)})
	if err != nil {
		t.Fatalf("read an unstored sum: %v", err)
	}
	if len(unstored) != 0 {
		t.Errorf("the read answered %d rows for a text nothing stored, want none", len(unstored))
	}
}

// A text stored again keeps the row it has: the key is the reading, so a second store of the same
// text writes nothing and refuses nothing.
func TestStoringATextAgainKeepsTheRowItHas(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	table := texttrees.New(database.Pool)
	const body = "The *staging* run is green."
	if err := table.Store(ctx, pmdoc.DisplayLatest, body); err != nil {
		t.Fatalf("store the text: %v", err)
	}
	// The sum is handed to a query of the test's own as the bytes the column holds: pgx encodes a
	// byte slice as bytea and knows no plan for the array pmdoc.TextSum answers.
	sum := pmdoc.TextSum(body)
	var created string
	if err := database.Pool.QueryRow(ctx,
		`select created_at::text from text_trees where sum = $1`, sum[:]).Scan(&created); err != nil {
		t.Fatalf("read the row's time: %v", err)
	}
	// The same text twice in one batch, and then a batch of its own: neither writes a second row.
	if err := table.Store(ctx, pmdoc.DisplayLatest, body, body); err != nil {
		t.Fatalf("store the text twice over: %v", err)
	}
	if err := table.Store(ctx, pmdoc.DisplayLatest, body); err != nil {
		t.Fatalf("store the text again: %v", err)
	}
	var rows int
	var stillCreated string
	if err := database.Pool.QueryRow(ctx,
		`select count(*), min(created_at)::text from text_trees where sum = $1`, sum[:]).Scan(&rows, &stillCreated); err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	if rows != 1 {
		t.Errorf("the table holds %d rows for one text, want 1", rows)
	}
	if stillCreated != created {
		t.Errorf("the row was written again at %s, want the %s it had", stillCreated, created)
	}
}

// The two display modes of one text are two trees (pmdoc.ReadForDisplay), so they are two rows,
// and a read in one mode never answers the other's.
func TestTheTwoModesOfOneTextAreTwoRows(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	table := texttrees.New(database.Pool)
	const text = ":::ask{state=\"answered\"}\nIs it ready?\n:::\n"
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store the latest reading: %v", err)
	}
	if err := table.Store(ctx, pmdoc.DisplayVersion, text); err != nil {
		t.Fatalf("store the version reading: %v", err)
	}
	sum := pmdoc.TextSum(text)
	var rows int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from text_trees where sum = $1`, sum[:]).Scan(&rows); err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	if rows != 2 {
		t.Fatalf("the table holds %d rows for one text in two modes, want 2", rows)
	}
	for _, mode := range []pmdoc.DisplayMode{pmdoc.DisplayLatest, pmdoc.DisplayVersion} {
		stored, err := table.ReadKeys(ctx, []texttrees.Key{keyOf(text, mode)})
		if err != nil {
			t.Fatalf("read mode %d: %v", mode, err)
		}
		want := pmdoc.DisplayJSON(text, mode)
		if got := stored[keyOf(text, mode)]; !bytes.Equal(got, want) {
			t.Errorf("mode %d answered\n\t%s\nwant\n\t%s", mode, got, want)
		}
	}
}

// A tree stored at one display parser version is not read at another: a build whose reading of a
// text has changed reads every text again rather than serving a tree the build before it made.
func TestATreeStoredAtOneVersionIsNotReadAtAnother(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	const text = "A tree the version before this one stored."
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at this version: %v", err)
	}
	restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
	defer restore()
	stored, err := table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)})
	if err != nil {
		t.Fatalf("read at the next version: %v", err)
	}
	if len(stored) != 0 {
		t.Fatalf("the read at version %d answered the tree stored at %d",
			pmdoc.DisplayTreeVersionNow(), pmdoc.DisplayTreeVersion)
	}
	// The next version stores its own reading beside the one before it, which stays where it is.
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at the next version: %v", err)
	}
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)}); err != nil {
		t.Fatalf("read the next version's row: %v", err)
	}
	if len(stored) != 1 {
		t.Errorf("the read at version %d answered %d rows, want its own", pmdoc.DisplayTreeVersionNow(), len(stored))
	}
	restore()
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)}); err != nil {
		t.Fatalf("read this version's row again: %v", err)
	}
	if len(stored) != 1 {
		t.Errorf("the row stored at version %d is gone after the next version stored its own", pmdoc.DisplayTreeVersion)
	}
}

// A tree stored at display parser version 4, which read an address written after `](` on past its
// `)` and so held an email typed straight after that `)` as text, is not served at this build's
// version: the text is read again, and the email is the link this build's reading makes of it
// (text.DispatchSpans ends such an address at its `)`).
func TestATreeStoredBeforeALinkAddressEndedAtItsParenthesisIsReadAgain(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	const text = `Mail \[w](dispatch://ACME-1)me@example.com now.`
	key := keyOf(text, pmdoc.DisplayLatest)
	old := json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[` +
		`{"type":"text","text":"Mail [w](dispatch://ACME-1)me@example.com now."}]}]}`)
	restore := pmdoc.SetDisplayTreeVersionForTest(4)
	err := table.StoreModeTrees(ctx, []texttrees.ModeTree{{Key: key, Tree: old}})
	restore()
	if err != nil {
		t.Fatalf("store the tree version 4 read: %v", err)
	}
	stored, err := table.ReadKeys(ctx, []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read at version %d: %v", pmdoc.DisplayTreeVersion, err)
	}
	if len(stored) != 0 {
		t.Fatalf("the read at version %d answered the tree stored at version 4: %s", pmdoc.DisplayTreeVersion, stored[key])
	}
	reading := pmdoc.DisplayJSON(text, pmdoc.DisplayLatest)
	if !bytes.Contains(reading, []byte(`"href":"mailto:me@example.com"`)) {
		t.Fatalf("this build reads %q as\n\t%s\nwhich links no email", text, reading)
	}
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at version %d: %v", pmdoc.DisplayTreeVersion, err)
	}
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{key}); err != nil {
		t.Fatalf("read this version's row: %v", err)
	}
	if got := stored[key]; !bytes.Equal(got, reading) {
		t.Errorf("the tree stored at version %d is\n\t%s\nwant\n\t%s", pmdoc.DisplayTreeVersion, got, reading)
	}
}

// An empty text has no tree and no row: a write that stored nothing leaves the table as it was.
func TestAnEmptyTextStoresNothing(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	table := texttrees.New(database.Pool)
	if err := table.Store(ctx, pmdoc.DisplayLatest, ""); err != nil {
		t.Fatalf("store an empty text: %v", err)
	}
	if err := table.Store(ctx, pmdoc.DisplayLatest); err != nil {
		t.Fatalf("store no text at all: %v", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from text_trees`).Scan(&rows); err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	if rows != 0 {
		t.Errorf("the table holds %d rows after storing an empty text, want none", rows)
	}
}

// Every method of a table with no pool behind it answers an error and none of them panics: storing
// a tree is never allowed to fail the write it belongs to, and a server with no database refuses
// that write itself.
func TestATableWithNoPoolAnswersAnError(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(nil)
	if err := table.Store(ctx, pmdoc.DisplayLatest, "A text."); err == nil {
		t.Error("the store on a table with no pool answered no error")
	}
	if _, err := table.ReadKeys(ctx, []texttrees.Key{keyOf("A text.", pmdoc.DisplayLatest)}); err == nil {
		t.Error("the read on a table with no pool answered no error")
	}
}

// StoreModes stores rows across modes in one statement, and ReadKeys reads rows across modes in
// one query while returning only the exact (sum, mode) pairs asked - not another mode's row for a
// sum asked in one mode.
func TestStoreModesAndReadKeysSpanModesInOneRoundTrip(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	table := texttrees.New(database.Pool)
	const docText = "Keep <!-- comment --> here."
	const bodyText = "Drop <!-- comment --> here."
	const shared = "Both <!-- comment --> modes."
	if err := table.StoreModes(ctx, []texttrees.ModeText{
		{Mode: pmdoc.DisplayLatest, Text: docText},
		{Mode: pmdoc.DisplayBody, Text: bodyText},
		{Mode: pmdoc.DisplayLatest, Text: shared},
		{Mode: pmdoc.DisplayBody, Text: shared},
	}); err != nil {
		t.Fatalf("store across modes: %v", err)
	}
	// Ask for docText in latest, bodyText in body, and shared in body only (leaving shared in
	// latest unasked even though its row exists and both modes and the sum appear in the query).
	asked := []texttrees.Key{
		{Sum: pmdoc.TextSum(docText), Mode: pmdoc.DisplayLatest},
		{Sum: pmdoc.TextSum(bodyText), Mode: pmdoc.DisplayBody},
		{Sum: pmdoc.TextSum(shared), Mode: pmdoc.DisplayBody},
	}
	got, err := table.ReadKeys(ctx, asked)
	if err != nil {
		t.Fatalf("read across modes: %v", err)
	}
	if len(got) != len(asked) {
		t.Fatalf("ReadKeys returned %d rows, want %d (unasked (sum, mode) pairs must be filtered out)", len(got), len(asked))
	}
	for _, check := range []struct {
		key  texttrees.Key
		text string
	}{
		{asked[0], docText},
		{asked[1], bodyText},
		{asked[2], shared},
	} {
		want := pmdoc.DisplayJSON(check.text, check.key.Mode)
		if string(got[check.key]) != string(want) {
			t.Errorf("ReadKeys[%+v] = %s, want %s", check.key, got[check.key], want)
		}
	}
	unasked := texttrees.Key{Sum: pmdoc.TextSum(shared), Mode: pmdoc.DisplayLatest}
	if _, held := got[unasked]; held {
		t.Errorf("ReadKeys returned unasked key %+v", unasked)
	}
}

// Two stores naming the same new texts in opposite orders both land, whichever starts first: the
// insert takes the texts' sums in their own order (StoreModeTrees), so neither waits on the other
// in a cycle, which Postgres ends by killing one of them (40P01). They are a read's store of the
// trees it read beside a write's store of what it committed, each its own statement outside any
// transaction. Every round stores fresh texts, since only a sum not yet stored is one two inserts
// wait on each other for, and each store is bounded, so one held waiting fails the round rather
// than the run. The version's partition is made first, as the boot makes it: two stores that race
// to make it skip the one refused the partition key (store.ErrTextTreeStoreSkipped).
func TestOverlappingStoresInOppositeOrdersBothLand(t *testing.T) {
	database := storetest.Open(t)
	if err := store.EnsureTextTreePartition(context.Background(), database.Pool, pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatalf("make the partition of the version the stores write: %v", err)
	}
	table := texttrees.New(database.Pool)
	const rounds, size = 100, 64
	for round := range rounds {
		trees := make([]texttrees.ModeTree, size)
		for index := range trees {
			text := fmt.Sprintf("Round %d, text %d: the *store* lands.", round, index)
			trees[index] = texttrees.ModeTree{Key: keyOf(text, pmdoc.DisplayLatest), Tree: pmdoc.DisplayTreeToStore(text, pmdoc.DisplayLatest)}
		}
		reversed := slices.Clone(trees)
		slices.Reverse(reversed)
		batches := [][]texttrees.ModeTree{trees, reversed}
		if round%2 == 1 {
			batches[0], batches[1] = batches[1], batches[0]
		}
		start := make(chan struct{})
		failed := make(chan error, len(batches))
		var stores sync.WaitGroup
		for _, batch := range batches {
			stores.Go(func() {
				<-start
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				failed <- table.StoreModeTrees(ctx, batch)
			})
		}
		close(start)
		stores.Wait()
		close(failed)
		for err := range failed {
			if err != nil {
				t.Fatalf("round %d: a store of %d texts beside one of the same texts in the opposite order failed: %v", round, size, err)
			}
		}
	}
}

// partitionOf is the partition of text_trees the row of text in mode at version landed in, and
// whether there is such a row.
func partitionOf(t *testing.T, database *store.Store, text string, mode pmdoc.DisplayMode, version int) (string, bool) {
	t.Helper()
	sum := pmdoc.TextSum(text)
	var table string
	err := database.Pool.QueryRow(context.Background(), `select tableoid::regclass::text from text_trees
		where sum = $1 and mode = $2 and version = $3`, sum[:], int16(mode), version).Scan(&table)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatalf("read where the row of %q landed: %v", text, err)
	}
	return table, true
}

// Two databases of one test process both store at one version, and both stores land: the set of
// versions known to have a partition is each pool's, so the second database's first store makes its
// own partition before its insert rather than trusting the first database's. Each test database is
// cloned from a template migrated from empty, whose legacy partition covers no version, so every
// database needs its own. The second database's statements are traced: an insert that Postgres
// refuses for want of a partition (23514) would mean the store trusted a set it does not own and
// landed only through the retry after the refusal.
func TestTwoDatabasesOfOneProcessBothStoreAtOneVersion(t *testing.T) {
	ctx := context.Background()
	first, second := storetest.Open(t), storetest.Open(t)
	refused := &noPartitionInserts{}
	tracedSecond := storetest.Traced(t, second.Pool, refused, nil)
	const text = "Stored in *two* databases at one version."
	for index, database := range []struct {
		store *store.Store
		pool  *store.Pool
	}{{first, first.Pool}, {second, tracedSecond}} {
		if err := texttrees.New(database.pool).Store(ctx, pmdoc.DisplayLatest, text); err != nil {
			t.Fatalf("store in database %d: %v", index+1, err)
		}
		table, held := partitionOf(t, database.store, text, pmdoc.DisplayLatest, pmdoc.DisplayTreeVersionNow())
		if want := fmt.Sprintf("text_trees_v%d", pmdoc.DisplayTreeVersionNow()); !held || table != want {
			t.Errorf("database %d holds the row in %q (held %t), want %s", index+1, table, held, want)
		}
	}
	if refused.count != 0 {
		t.Errorf("Postgres refused %d of the second database's inserts for want of a partition, want none: its store must make its own partition first", refused.count)
	}
}

// A store at a version no partition covers makes text_trees_v<N> and lands there.
func TestAStoreAtAVersionWithNoPartitionMakesItAndLandsThere(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersion + 5
	restore := pmdoc.SetDisplayTreeVersionForTest(version)
	defer restore()
	const text = "A text read at a version nothing has stored yet."
	if err := texttrees.New(database.Pool).Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at version %d: %v", version, err)
	}
	if table, held := partitionOf(t, database, text, pmdoc.DisplayLatest, version); !held || table != fmt.Sprintf("text_trees_v%d", version) {
		t.Errorf("the row landed in %q (held %t), want text_trees_v%d", table, held, version)
	}
}

// noPartitionInserts counts the statements on the pool it traces that Postgres refused because no
// partition of text_trees covered a row: 23514 naming text_trees and no constraint.
type noPartitionInserts struct {
	mu    sync.Mutex
	count int
}

func (n *noPartitionInserts) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (n *noPartitionInserts) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	state := store.ReadSQLState(data.Err)
	if state.Is(pgerrcode.CheckViolation) && state.PgError().TableName == "text_trees" && state.PgError().ConstraintName == "" {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.count++
	}
}

// A store at a version whose partition this pool has made, which retention dropped since, finds no
// partition (23514), forgets the version, makes the partition again and stores once more: the
// pool's set still holds the version, so the insert, not an ensure, is what finds the partition gone.
func TestAStoreWhosePartitionWasDroppedMakesItAgainAndStoresOnceMore(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	refused := &noPartitionInserts{}
	table := texttrees.New(storetest.Traced(t, database.Pool, refused, nil))
	version := pmdoc.DisplayTreeVersionNow()
	if err := table.Store(ctx, pmdoc.DisplayLatest, "The first text, which makes the partition."); err != nil {
		t.Fatalf("store the first text: %v", err)
	}
	partition := fmt.Sprintf("text_trees_v%d", version)
	if _, err := database.Pool.Exec(ctx, `alter table public.text_trees detach partition public.`+partition); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `drop table public.`+partition); err != nil {
		t.Fatal(err)
	}
	const text = "The second text, stored after its partition was dropped."
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store after the partition was dropped: %v", err)
	}
	if refused.count != 1 {
		t.Errorf("Postgres refused %d inserts for want of a partition, want the one the retry follows", refused.count)
	}
	if landed, held := partitionOf(t, database, text, pmdoc.DisplayLatest, version); !held || landed != partition {
		t.Errorf("the row landed in %q (held %t), want %s", landed, held, partition)
	}
}
