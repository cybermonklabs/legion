//go:build testhooks

package refs

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// unreadRow is the row storeUnread and storeAsked answer, which scans nothing.
type unreadRow struct{}

func (unreadRow) Scan(...any) error { return errors.New("the store is not read here") }

// storeAsked is the Queryer of a read that reads the store: it counts each statement in asked and
// answers it with nothing to scan, so the read ends at its first statement.
type storeAsked struct{ asked *int }

func (s storeAsked) QueryRow(context.Context, string, ...any) pgx.Row {
	*s.asked++
	return unreadRow{}
}

func (s storeAsked) Query(context.Context, string, ...any) (pgx.Rows, error) {
	*s.asked++
	return nil, errors.New("the store is not read here")
}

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
// nothing of the store and parsing nothing. Each version is held under the schema version
// installed now (pmdoc.SchemaVersion), which BlockText's key names too; a version held under
// another schema version alone is not answered from memory, and its read asks the store for it,
// as the read of a version not held does.
func TestAThirtyThirdVersionEvictsTheOneReadLeastRecently(t *testing.T) {
	t.Parallel()
	const document = "00000000-0000-4000-8000-000000000001"
	installed := pmdoc.SchemaVersion()
	key := func(version int) versionKey {
		return versionKey{artifactID: document, version: version, schema: installed}
	}
	texts := func(version int) map[string]string { return map[string]string{"b": "version " + strconv.Itoa(version)} }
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
	if parses := cache.Parses(); parses != 0 {
		t.Fatalf("the cache parsed %d versions, want none: every version was put or held", parses)
	}

	other := versionKey{artifactID: document, version: versionTextsHeld + 3, schema: installed + 1}
	cache.put(other, texts(other.version))
	asked := 0
	if text, _, err := cache.BlockText(ctx, storeAsked{&asked}, document, other.version, "b"); err == nil || asked != 1 {
		t.Fatalf("block b of version %d, held under schema version %d alone, answers %q, error %v, after %d statements; want the one read of the store that a version not held under schema version %d makes",
			other.version, other.schema, text, err, asked, installed)
	}
}
