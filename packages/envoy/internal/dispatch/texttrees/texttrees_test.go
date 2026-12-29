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
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

func keyOf(text string, mode pmdoc.DisplayMode) texttrees.Key {
	return texttrees.Key{Sum: pmdoc.TextSum(text), Mode: mode}
}

func TestAStoredTreeIsReadBackInAnArrayAsLongAsItsAllocation(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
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
	unstored, err := table.ReadKeys(ctx, []texttrees.Key{keyOf("Nothing stored this.", pmdoc.DisplayLatest)})
	if err != nil {
		t.Fatalf("read an unstored sum: %v", err)
	}
	if len(unstored) != 0 {
		t.Errorf("the read answered %d rows for a text nothing stored, want none", len(unstored))
	}
}

func TestStoringATextAgainKeepsTheRowItHas(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	table := texttrees.New(database.Pool)
	const body = "The *staging* run is green."
	if err := table.Store(ctx, pmdoc.DisplayLatest, body); err != nil {
		t.Fatalf("store the text: %v", err)
	}
	sum := pmdoc.TextSum(body)
	var created string
	if err := database.Pool.QueryRow(ctx,
		`select created_at::text from text_trees where sum = $1`, sum[:]).Scan(&created); err != nil {
		t.Fatalf("read the row's time: %v", err)
	}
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

//nolint:paralleltest // testing.AllocsPerRun counts every allocation of the process, and panics in a parallel test.
func TestATextRepeatedInOneStoreIsReadForDisplayOnce(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	prompt := strings.Repeat("Probe the **built** page <!-- twice --> and say what `each` row draws.\n\n", 200)
	once := []texttrees.ModeText{{Mode: pmdoc.DisplayLatest, Text: prompt}, {Mode: pmdoc.DisplayBody, Text: prompt}}
	const tasks = 24
	many := slices.Repeat(once, tasks)
	plain := slices.Repeat([]string{prompt}, tasks)
	for _, c := range []struct {
		name  string
		store func(repeated bool) error
	}{
		{"one mode", func(repeated bool) error {
			if repeated {
				return table.Store(ctx, pmdoc.DisplayLatest, plain...)
			}
			return table.Store(ctx, pmdoc.DisplayLatest, prompt)
		}},
		{"several modes", func(repeated bool) error {
			if repeated {
				return table.StoreModes(ctx, many)
			}
			return table.StoreModes(ctx, once)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			allocations := func(repeated bool) float64 {
				return testing.AllocsPerRun(3, func() {
					if err := c.store(repeated); err != nil {
						t.Fatal(err)
					}
				})
			}
			single, repeated := allocations(false), allocations(true)
			for _, text := range once {
				if _, held := pmdoc.HeldDisplayTree(pmdoc.TextSum(text.Text), text.Mode); held {
					t.Fatalf("the display cache holds the text in mode %d, so the stores read it from there and this test shows nothing", text.Mode)
				}
			}
			if repeated > 2*single {
				t.Errorf("a store of one text %d times over allocated %.0f times, want about the %.0f of a store of it once", tasks, repeated, single)
			}
		})
	}
	stored, err := table.ReadKeys(ctx, []texttrees.Key{keyOf(prompt, pmdoc.DisplayLatest), keyOf(prompt, pmdoc.DisplayBody)})
	if err != nil {
		t.Fatalf("read the trees of both modes: %v", err)
	}
	for _, text := range once {
		if got, want := stored[keyOf(prompt, text.Mode)], pmdoc.DisplayJSON(prompt, text.Mode); !bytes.Equal(got, want) {
			t.Errorf("mode %d stored a tree of %d bytes, want the %d bytes of its own reading", text.Mode, len(got), len(want))
		}
	}
}

func TestOverlappingStoresInOppositeOrdersBothLand(t *testing.T) {
	table := texttrees.New(storetest.Open(t).Pool)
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
		storetest.DropTextTreePartition(t, database.store, pmdoc.DisplayTreeVersionNow())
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

func TestTwoFirstStoresLandWhileThePartitionKeyIsHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, store.TextTreePartitionLockKey); err != nil {
		t.Fatalf("hold the partition key: %v", err)
	}
	if err := store.EnsureTextTreePartition(ctx, database.Pool, version+1); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("control: making the partition of version %d while the key is held answered %v, want 55P03", version+1, err)
	}
	table := texttrees.New(database.Pool)
	texts := []string{"The *first* store of a fresh database.", "The *second* store, beside the first."}
	stored := make(chan error, len(texts))
	for _, text := range texts {
		go func() { stored <- table.Store(ctx, pmdoc.DisplayLatest, text) }()
	}
	for range texts {
		if err := testwait.Receive(t, "a first store to end while the partition key is held", stored); err != nil {
			t.Errorf("a first store at version %d while the partition key is held: %v", version, err)
		}
	}
	for _, text := range texts {
		if _, held := partitionOf(t, database, text, pmdoc.DisplayLatest, version); !held {
			t.Errorf("no tree of %q is stored", text)
		}
	}
}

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

func TestAStoreWhosePartitionWasDroppedMakesItAgainAndStoresOnceMore(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	refused := &noPartitionInserts{}
	table := texttrees.New(storetest.Traced(t, database.Pool, refused, nil))
	version := pmdoc.DisplayTreeVersionNow()
	if err := table.Store(ctx, pmdoc.DisplayLatest, "The first text, whose store finds the partition."); err != nil {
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
