package refs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storeUnread is the Queryer of a read that reads nothing of the store: each statement fails t.
type storeUnread struct{ t *testing.T }

func (s storeUnread) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	s.t.Errorf("a read of a held version asked the store %q", sql)
	return unreadRow{}
}

func (s storeUnread) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	s.t.Errorf("a read of a held version asked the store %q", sql)
	return nil, errors.New("the store is not read here")
}

// unreadRow is the row storeUnread answers, which scans nothing.
type unreadRow struct{}

func (unreadRow) Scan(...any) error { return errors.New("the store is not read here") }

// heldVersions is the numbers of the versions c holds, the most recently read first, read off its
// list without marking any read. It fails t unless c's map finds each of them at its own element
// and holds no other.
func heldVersions(t *testing.T, c *VersionTexts) []int {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	held := make([]int, 0, c.order.Len())
	for element := c.order.Front(); element != nil; element = element.Next() {
		key := element.Value.(*versionEntry).key
		if c.entries[key] != element {
			t.Fatalf("version %d is on the cache's list and its map does not find it there", key.version)
		}
		held = append(held, key.version)
	}
	if len(c.entries) != len(held) {
		t.Fatalf("the cache's map holds %d versions and its list %d", len(c.entries), len(held))
	}
	return held
}

// A thirty-third version a VersionTexts takes evicts the one read least recently: thirty-three
// versions put in turn leave the last thirty-two held, the newest first, and the first gone. A
// read of the oldest held moves it to the newest, so the next version evicts the one after it
// instead. A held version answers its block's text, and that it holds no other block, reading
// nothing of the store and parsing nothing. Of a block whose id it holds more than once, it
// answers the first text.
func TestAThirtyThirdVersionEvictsTheOneReadLeastRecently(t *testing.T) {
	t.Parallel()
	const document = "00000000-0000-4000-8000-000000000001"
	key := func(version int) versionKey { return versionKey{artifactID: document, version: version} }
	texts := func(version int) versionBlocks {
		return versionBlocks{
			texts:    map[string]string{"b": "version " + strconv.Itoa(version), "r": "first"},
			repeated: map[string]struct{}{"r": {}},
		}
	}
	var cache VersionTexts
	for version := 1; version <= versionTextsHeld+1; version++ {
		cache.put(key(version), texts(version))
	}
	want := make([]int, 0, versionTextsHeld)
	for version := versionTextsHeld + 1; version > 1; version-- {
		want = append(want, version)
	}
	if held := heldVersions(t, &cache); !slices.Equal(held, want) {
		t.Fatalf("after %d versions the cache holds %v, the newest first, want %v: version 1 gone", versionTextsHeld+1, held, want)
	}

	if _, found := cache.get(key(2)); !found {
		t.Fatal("version 2, the oldest the cache holds, is not held")
	}
	cache.put(key(versionTextsHeld+2), texts(versionTextsHeld+2))
	want = append([]int{versionTextsHeld + 2, 2}, want[:versionTextsHeld-2]...)
	if held := heldVersions(t, &cache); !slices.Equal(held, want) {
		t.Fatalf("after a read of version 2 and a version %d the cache holds %v, the newest first, want %v: version 3 gone",
			versionTextsHeld+2, held, want)
	}

	ctx := context.Background()
	if text, held, err := cache.BlockText(ctx, storeUnread{t}, document, 2, "b"); err != nil || !held || text != "version 2" {
		t.Fatalf("block b of held version 2 answers %q, held %t, error %v, want %q", text, held, err, "version 2")
	}
	if text, held, err := cache.BlockText(ctx, storeUnread{t}, document, 2, "c"); err != nil || held || text != "" {
		t.Fatalf("block c of held version 2, which it does not hold, answers %q, held %t, error %v, want no text", text, held, err)
	}
	if text, held, err := cache.BlockText(ctx, storeUnread{t}, document, 2, "r"); err != nil || !held || text != "first" {
		t.Fatalf("block r of held version 2, which holds that id twice, answers %q, held %t, error %v, want the first, %q", text, held, err, "first")
	}
	if parses := cache.Parses(); parses != 0 {
		t.Fatalf("the cache parsed %d versions, want none: every version was put or held", parses)
	}
}

// A version's stored markdown that holds a typed block twice under one parent, as a paste of the
// block beside itself stores it, holds that id repeated, whose first holder's text BlockText still
// answers, and two typed blocks of the same words under their own ids are not repeated. The read
// that cuts the texts mints a new id for a later holder of an id, so only a read of the stored
// markdown itself sees the repeat.
func TestAVersionHoldingAPasteBesideItselfRepeatsTheBlocksID(t *testing.T) {
	t.Parallel()
	const decision = ":::decision{#d0}\nThe spec keeps one decision.\n:::\n\n"
	for _, test := range []struct {
		name, markdown string
		repeated       bool
	}{
		{"a paste beside itself", decision + decision + ":::decision{#d1}\nAnother.\n:::\n", true},
		{"a paste of a reading beside itself", "::::decision{#d1}\nWith a reading.\n\n:::reading{#g1}\nThe reading.\n:::\n\n:::reading{#g1}\nThe reading.\n:::\n::::\n", true},
		{"the same words under two ids", decision + ":::decision{#d2}\nThe spec keeps one decision.\n:::\n", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			id := "d0"
			if strings.Contains(test.name, "reading") {
				id = "g1"
			}
			blocks := versionTextsOf(test.markdown)
			if _, held := blocks.texts[id]; !held {
				t.Fatalf("the version holds no text of %s: %v", id, blocks.texts)
			}
			if _, repeated := blocks.repeated[id]; repeated != test.repeated {
				t.Fatalf("%s repeated = %t, want %t", id, repeated, test.repeated)
			}
		})
	}
}

// storedVersions is the Queryer of a document whose versions' stored markdown it holds by number:
// it answers each read of a version's markdown, and counts them, and keeps the block sums each
// insert into document_version_sums records, by version, where recorded is not nil.
type storedVersions struct {
	markdown map[int]string
	reads    *int
	recorded map[int][]byte
}

func (s storedVersions) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "insert into document_version_sums") {
		if s.recorded != nil {
			s.recorded[args[1].(int)] = args[2].([]byte)
		}
		return recordedRow{}
	}
	*s.reads++
	return markdownRow(s.markdown[args[1].(int)])
}

// recordedRow is the row of an insert that recorded its row.
type recordedRow struct{}

func (recordedRow) Scan(dest ...any) error {
	*dest[0].(*bool) = true
	return nil
}

func (s storedVersions) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("the store answers no query here")
}

// markdownRow is the row of one version's markdown.
type markdownRow string

func (m markdownRow) Scan(dest ...any) error {
	*dest[0].(*string) = string(m)
	return nil
}

// Each version of an owed history is read once for every block of its document: the first read
// of a block parses each earlier build's version once, the owed version's own included, whose
// texts the read of its text holds already, and every later read, of any block, after a
// write that records its own listing and after the reconciliation carries rows through one of
// those versions, reads nothing of the store and parses nothing, even once the versions' texts
// have left the cache. Each read still answers its own block: one a version changed, and one a
// version holds twice beside itself, does not read unchanged. Each parsed version's sums are
// recorded once, and another process that reads them from those records answers every block the
// same, parsing nothing.
func TestEachVersionOfAnOwedHistoryIsReadOnceForEveryBlock(t *testing.T) {
	t.Parallel()
	const document = "00000000-0000-4000-8000-000000000002"
	decision := func(id, words string) string { return ":::decision{#" + id + "}\n" + words + "\n:::\n\n" }
	same, changed, pasted := decision("a", "Kept."), decision("b", "Changed later."), decision("c", "Pasted later.")
	reads := 0
	recorded := map[int][]byte{}
	stored := storedVersions{reads: &reads, recorded: recorded, markdown: map[int]string{
		2: same + changed + pasted,
		3: same + changed + pasted + pasted,
		4: same + decision("b", "Changed.") + pasted,
		5: same + changed + pasted,
	}}
	sumOf := func(markdown, id string) string { return BlockTextSum(versionTextsOf(markdown).texts[id]) }
	var cache VersionTexts
	ctx := context.Background()
	read := func(q store.Queryer, id, markdown string, owed int, listed []historyVersion, want bool) {
		t.Helper()
		unchanged, err := unchangedSince(ctx, q, &cache, document, id, sumOf(markdown, id), 1, owed, listed, nil)
		if err != nil || unchanged != want {
			t.Fatalf("block %s through version %d reads unchanged %t, error %v, want %t", id, owed, unchanged, err, want)
		}
	}
	if text, held, err := cache.BlockText(ctx, stored, document, 5, "a"); err != nil || !held || text != versionTextsOf(same).texts["a"] {
		t.Fatalf("block a of the owed version 5 answers %q, held %t, error %v", text, held, err)
	}
	read(stored, "a", same, 5, nil, true)
	if reads != 4 || cache.Parses() != 4 {
		t.Fatalf("the owed version's text and the first read read %d versions and parsed %d, want each of the 4 once", reads, cache.Parses())
	}
	read(stored, "b", changed, 5, nil, false)
	read(stored, "c", pasted, 5, nil, false)
	if reads != 4 || cache.Parses() != 4 {
		t.Fatalf("the reads of b and c read %d versions and parsed %d in all, want the first read's 4", reads, cache.Parses())
	}

	cache.mu.Lock()
	clear(cache.entries)
	cache.order.Init()
	cache.mu.Unlock()
	written := []factsRow{{version: 6, kind: "written", xmin: "x6", blocks: []byte(`[{"id": "a", "sum": "` + sumOf(same, "a") + `"}, {"id": "b", "sum": "` + sumOf(changed, "b") + `"}]`)}}
	listed, _, err := cache.historyFacts(document, 1, written, cache.heldSourcesOf(document))
	if err != nil {
		t.Fatal(err)
	}
	read(storeUnread{t}, "a", same, 6, listed, true)
	read(storeUnread{t}, "b", changed, 6, listed, false)

	carried := []factsRow{{version: 2, kind: "carried", xmin: "x2", blocks: []byte(`[{"id": "a"}]`)}, {version: 6, kind: "written", xmin: "x6"}}
	listed, _, err = cache.historyFacts(document, 1, carried, cache.heldSourcesOf(document))
	if err != nil {
		t.Fatal(err)
	}
	read(storeUnread{t}, "a", same, 6, listed, true)
	if cache.Parses() != 4 {
		t.Fatalf("the reads after version 6's write and the carry through version 2 parsed %d versions in all, want the first read's 4", cache.Parses())
	}

	if len(recorded) != 4 {
		t.Fatalf("the reads recorded the sums of versions %v, want each of 2 to 5 once", slices.Sorted(maps.Keys(recorded)))
	}
	var other VersionTexts
	var rows []factsRow
	for version := 2; version <= 5; version++ {
		rows = append(rows, factsRow{version: version, kind: "stored", blocks: recorded[version]})
	}
	_, sums, err := other.historyFacts(document, 1, rows, other.heldSourcesOf(document))
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range []struct {
		id, markdown string
		want         bool
	}{{"a", same, true}, {"b", changed, false}, {"c", pasted, false}} {
		unchanged, err := unchangedSince(ctx, storeUnread{t}, &other, document, block.id, sumOf(block.markdown, block.id), 1, 5, nil, sums)
		if err != nil || unchanged != block.want {
			t.Fatalf("another process reads block %s from the recorded sums as unchanged %t, error %v, want %t", block.id, unchanged, err, block.want)
		}
	}
	if other.Parses() != 0 {
		t.Fatalf("another process reading the recorded sums parsed %d versions, want none", other.Parses())
	}
}

// cancellingVersions is storedVersions whose reads after its after-th stop the read's context, as
// a client that stops waiting does, and which refuses every read once the context is done.
type cancellingVersions struct {
	storedVersions
	cancel context.CancelFunc
	after  int
}

func (s cancellingVersions) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return errRow{err}
	}
	row := s.storedVersions.QueryRow(ctx, sql, args...)
	if *s.reads == s.after {
		s.cancel()
	}
	return row
}

// errRow is the row of a refused read.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// A read whose client stops waiting part way through an owed history keeps every version it read:
// the read answers the context's error, and the next read of any block of the document reads and
// parses only the versions the first did not reach, so a history longer than a client waits is
// still answered after enough tries.
func TestAStoppedReadKeepsTheVersionsItRead(t *testing.T) {
	t.Parallel()
	const document = "00000000-0000-4000-8000-000000000003"
	same := ":::decision{#a}\nKept.\n:::\n\n"
	reads := 0
	stored := storedVersions{reads: &reads, markdown: map[int]string{2: same, 3: same + "Two.\n", 4: same + "Three.\n", 5: same + "Four.\n"}}
	sum := BlockTextSum(versionTextsOf(same).texts["a"])
	var cache VersionTexts
	stopped, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := unchangedSince(stopped, cancellingVersions{storedVersions: stored, cancel: cancel, after: 2}, &cache, document, "a", sum, 1, 5, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("the read its client stopped answers error %v, want %v", err, context.Canceled)
	}
	if reads != 2 || cache.Parses() != 2 {
		t.Fatalf("the stopped read read %d versions and parsed %d, want the 2 before its client stopped", reads, cache.Parses())
	}
	unchanged, err := unchangedSince(context.Background(), stored, &cache, document, "a", sum, 1, 5, nil, nil)
	if err != nil || !unchanged {
		t.Fatalf("the next read answers unchanged %t, error %v, want true", unchanged, err)
	}
	if reads != 4 || cache.Parses() != 4 {
		t.Fatalf("the two reads read %d versions and parsed %d in all, want each of the 4 once", reads, cache.Parses())
	}
}
