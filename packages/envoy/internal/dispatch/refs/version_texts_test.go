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
// instead. A held version answers its block's text in the grammar it was held with, and that it
// holds no other block, reading nothing of the store and parsing nothing.
func TestAThirtyThirdVersionEvictsTheOneReadLeastRecently(t *testing.T) {
	t.Parallel()
	const document = "00000000-0000-4000-8000-000000000001"
	key := func(version int) versionKey { return versionKey{artifactID: document, version: version} }
	texts := func(version int) heldVersion {
		return heldVersion{texts: map[string]string{"b": "version " + strconv.Itoa(version)}, math: version%2 == 0}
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
	if text, math, held, err := cache.BlockText(ctx, storeUnread{t}, document, 2, "b"); err != nil || !held || text != "version 2" || !math {
		t.Fatalf("block b of held version 2 answers %q, math %t, held %t, error %v, want %q in the math grammar it was put with", text, math, held, err, "version 2")
	}
	if text, math, held, err := cache.BlockText(ctx, storeUnread{t}, document, 2, "c"); err != nil || held || text != "" || math {
		t.Fatalf("block c of held version 2, which it does not hold, answers %q, math %t, held %t, error %v, want no text", text, math, held, err)
	}
	if parses := cache.Parses(); parses != 0 {
		t.Fatalf("the cache parsed %d versions, want none: every version was put or held", parses)
	}
}

// A version's block texts are cut from its stored markdown read by its renderer stamp and rendered
// in the grammar that stamp reads, as the block index cuts them, on a build that creates math and
// on one that does not alike: a math-grammar stamp reads `$x$` as a formula and `\$y\$` as text
// dollars, so the cut writes the text escaped again and is held in the math grammar; a
// base-grammar stamp, and none, read every dollar as text, and the cut holds them bare in the base
// grammar, even where this build would write them escaped. Read by this build's input grammar, the
// math-stamped version would lose the formula and the escapes on a build that does not create
// math, and a base-stamped one would read its dollars as a formula on one that does, so neither's
// text would match the row the block index cut of it. A math-grammar stamp over text that holds no
// formula is cut in the math grammar too, as its own bytes: held as base, its bare `$y$` would be
// a text the version never held.
func TestVersionTextsOfReadsAVersionByItsStamp(t *testing.T) {
	// Not parallel: it makes the process create math (pmdoc.CreateStagedForTest), which every
	// parse and render in the process reads.
	math, base := pmdoc.MathRendererVersion, pmdoc.RendererVersion
	for _, creating := range []bool{false, true} {
		for _, row := range []struct {
			name     string
			markdown string
			stamp    *int
			text     string
			math     bool
		}{
			{"a math-grammar stamp", "$x$ and \\$y\\$\n", &math, "$x$ and \\$y\\$", true},
			{"a base-grammar stamp", "$x$ and \\$y\\$\n", &base, "$x$ and $y$", false},
			{"no stamp", "$x$ and \\$y\\$\n", nil, "$x$ and $y$", false},
			{"a math-grammar stamp over text with no formula", "\\$y\\$ only\n", &math, "\\$y\\$ only", true},
		} {
			restore := func() {}
			if creating {
				restore = pmdoc.CreateStagedForTest()
			}
			held := versionTextsOf(row.markdown, row.stamp)
			restore()
			if len(held.texts) != 1 {
				t.Fatalf("%s, creating math %t: the version holds %d block texts, want the paragraph's alone: %v", row.name, creating, len(held.texts), held.texts)
			}
			for _, text := range held.texts {
				if text != row.text || held.math != row.math {
					t.Errorf("%s, creating math %t: the paragraph's text is %q, math %t; want %q, math %t", row.name, creating, text, held.math, row.text, row.math)
				}
			}
		}
	}
}
