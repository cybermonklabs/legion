package refs

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type storeSource struct {
	t      *testing.T
	source string
}

func (s storeSource) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "artifact_version_text(") {
		s.t.Errorf("a read of a held version loaded its complete Markdown: %q", sql)
		return unreadRow{}
	}
	return sourceRow(s.source)
}

func (s storeSource) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	s.t.Errorf("a read of a held version asked for rows from the store: %q", sql)
	return nil, errors.New("the store should return only the source identity")
}

type sourceRow string

func (r sourceRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return errors.New("a read of a held version should scan only its source identity")
	}
	*dest[0].(*string) = string(r)
	return nil
}

type unreadRow struct{}

func (unreadRow) Scan(...any) error { return errors.New("the store is not read here") }

type storeAsked struct{ asked *int }

func (s storeAsked) QueryRow(context.Context, string, ...any) pgx.Row {
	*s.asked++
	return unreadRow{}
}

func (s storeAsked) Query(context.Context, string, ...any) (pgx.Rows, error) {
	*s.asked++
	return nil, errors.New("the store is not read here")
}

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

func TestAThirtyThirdVersionEvictsTheOneReadLeastRecently(t *testing.T) {
	t.Parallel()
	const document = "00000000-0000-4000-8000-000000000001"
	installed := pmdoc.SchemaVersion()
	key := func(version int) versionKey {
		return versionKey{artifactID: document, version: version, schema: installed, source: strconv.Itoa(version)}
	}
	texts := func(version int) versionBlocks {
		return versionBlocks{texts: map[string]string{"b": "version " + strconv.Itoa(version)}, aligned: true}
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
	source := storeSource{t, key(2).source}
	if text, held, err := cache.BlockText(ctx, source, document, 2, "b"); err != nil || !held || text != "version 2" {
		t.Fatalf("block b of held version 2 answers %q, held %t, error %v, want %q", text, held, err, "version 2")
	}
	if text, held, err := cache.BlockText(ctx, source, document, 2, "c"); err != nil || held || text != "" {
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

func TestVersionFactsTreatOnlyRepeatedTypedIDsAsAmbiguous(t *testing.T) {
	t.Parallel()
	const first = ":::decision{#a}\nThe decision is the same.\n:::\n"
	const distinct = first + "\n:::decision{#b}\nThe decision is the same.\n:::\n"
	const repeated = first + "\n" + first + "\n:::decision{#b}\nAnother decision remains.\n:::\n"
	for _, fixture := range []struct {
		name, markdown string
		wantA          bool
	}{
		{name: "independent IDs with the same words", markdown: distinct, wantA: true},
		{name: "duplicate ID next to a different decision", markdown: repeated, wantA: false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			blocks := versionTextsOf(versions.Stored{Text: fixture.markdown})
			if !blocks.aligned {
				t.Fatal("expected a placed read of the whole fixture")
			}
			facts := versionFactsOf(blocks)
			if _, found := facts.find("a"); found != fixture.wantA {
				t.Errorf("facts provide a unique reading of a = %t, want %t", found, fixture.wantA)
			}
			if _, found := facts.find("b"); !found {
				t.Error("the separate decision b must always have a unique reading")
			}
		})
	}
}
