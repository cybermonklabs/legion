//go:build testhooks

package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type storeUnread struct{ t *testing.T }

func (s storeUnread) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	s.t.Errorf("a read of a held version asked the store %q", sql)
	return unreadRow{}
}

func (s storeUnread) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	s.t.Errorf("a read of a held version asked the store %q", sql)
	return nil, errors.New("the store is not read here")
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
	installed := pmdoc.ServedSchema()
	key := func(version int) versionKey {
		return versionKey{artifactID: document, version: version, schema: installed}
	}
	texts := func(version int) versionBlocks {
		return versionBlocks{texts: map[string]string{"b": "version " + strconv.Itoa(version)}}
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
	if text, held, err := cache.BlockText(ctx, storeUnread{t}, doctext.Go(), document, 2, "b"); err != nil || !held || text != "version 2" {
		t.Fatalf("block b of held version 2 answers %q, held %t, error %v, want %q", text, held, err, "version 2")
	}
	if text, held, err := cache.BlockText(ctx, storeUnread{t}, doctext.Go(), document, 2, "c"); err != nil || held || text != "" {
		t.Fatalf("block c of held version 2, which it does not hold, answers %q, held %t, error %v, want no text", text, held, err)
	}
	if parses := cache.Parses(); parses != 0 {
		t.Fatalf("the cache parsed %d versions, want none: every version was put or held", parses)
	}

	other := versionKey{artifactID: document, version: versionTextsHeld + 3, schema: pmdoc.Schema{}}
	cache.put(other, texts(other.version))
	asked := 0
	if text, _, err := cache.BlockText(ctx, storeAsked{&asked}, doctext.Go(), document, other.version, "b"); err == nil || asked != 1 {
		t.Fatalf("block b of version %d, held under another schema alone, answers %q, error %v, after %d statements; want the one read of the store that a version not held under the served schema makes",
			other.version, text, err, asked)
	}
}

type storedVersionRow struct {
	number int
	text   string
}

func (r storedVersionRow) Scan(targets ...any) error {
	if len(targets) != 5 {
		return fmt.Errorf("a stored version scans 5 columns, not %d", len(targets))
	}
	text := r.text
	*targets[0].(*int), *targets[1].(**string), *targets[2].(*bool), *targets[3].(*int), *targets[4].(**int) = r.number, &text, false, 0, nil
	return nil
}

type storeOfOneVersion struct{ row storedVersionRow }

func (s storeOfOneVersion) QueryRow(context.Context, string, ...any) pgx.Row { return s.row }

func (s storeOfOneVersion) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("the store is not read here")
}

func TestAVersionThatCannotBeReadIsNeverAVersionWithoutTheBlock(t *testing.T) {
	t.Parallel()
	const document = "00000000-0000-4000-8000-000000000003"
	unreadableStore := storeOfOneVersion{row: storedVersionRow{number: 4, text: "<div>\nblock HTML\n</div>\n"}}
	var cache VersionTexts
	for _, when := range []string{"read from the store", "read from the cache"} {
		_, held, err := cache.BlockText(context.Background(), unreadableStore, doctext.Go(), document, 4, "b")
		var unreadable *UnreadableVersionError
		if held || !errors.As(err, &unreadable) || unreadable.ArtifactID != document || unreadable.Version != 4 || unreadable.Cause == nil {
			t.Fatalf("a block of an unreadable version, %s, answers held %t and %v; want an error that names version 4 of %s and why it cannot be read",
				when, held, err, document)
		}
	}
	if parses := cache.Parses(); parses != 1 {
		t.Errorf("the cache parsed the unreadable version %d times, want once", parses)
	}
}

func TestAVersionWithoutAnAnswerIsReadAgain(t *testing.T) {
	t.Parallel()
	const document, text = "00000000-0000-4000-8000-000000000004", ":::requirement{ #r1 }\n__Strong__ words.\n:::"
	store := storeOfOneVersion{row: storedVersionRow{number: 1, text: text + "\n"}}
	var cache VersionTexts
	_, held, err := cache.BlockText(context.Background(), store, doctexttest.Failing(doctext.ErrUnavailable), document, 1, "r1")
	if unreadable := (*UnreadableVersionError)(nil); held || !errors.Is(err, doctext.ErrUnavailable) || errors.As(err, &unreadable) {
		t.Fatalf("a read without an answer says held %t and %v, want ErrUnavailable and no word about the version", held, err)
	}
	if got, held, err := cache.BlockText(context.Background(), store, doctext.Go(), document, 1, "r1"); err != nil || !held || got != text {
		t.Errorf("the read after it answers %q, held %t, %v; want the block as the version stores it, %q", got, held, err, text)
	}
}

// A version that the block schema of its first read refuses is read again after the install of one that
// knows its blocks.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestABlockTextReadAfterASchemaInstallAnswersTheInstalledSchemasRendering(t *testing.T) {
	const document, block = "00000000-0000-4000-8000-000000000002", ":::callout{#c1}\nInside the callout.\n:::"
	known := pmdoctest.CalloutKindCreatableSince(t, 1)
	unknown := known
	unknown.Types = slices.DeleteFunc(slices.Clone(known.Types), func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == "callout" })
	pmdoctest.UseBlockSchema(t, unknown)
	versionStore := storeOfOneVersion{row: storedVersionRow{number: 1, text: block + "\n\nA paragraph.\n"}}
	var cache VersionTexts
	_, held, err := cache.BlockText(context.Background(), versionStore, doctext.Go(), document, 1, "c1")
	if unreadable := (*UnreadableVersionError)(nil); held || !errors.As(err, &unreadable) {
		t.Fatalf("block c1 under a schema without callouts answers held %t, error %v; want an UnreadableVersionError", held, err)
	}
	if err := pmdoc.Install(known); err != nil {
		t.Fatalf("install the schema that knows the callout: %v", err)
	}
	if got, held, err := cache.BlockText(context.Background(), versionStore, doctext.Go(), document, 1, "c1"); err != nil || !held || got != block {
		t.Errorf("block c1 after the install answers %q, held %t, error %v; want %q", got, held, err, block)
	}
}

type storeThatClears struct {
	storeOfOneVersion
	cache *VersionTexts
}

func (s storeThatClears) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	s.cache.Clear()
	return s.storeOfOneVersion.QueryRow(ctx, sql, args...)
}

// A read that began before Clear keeps no text for a later read: after a restore, the same version
// can come again with other markdown. The third read shows that a read begun after Clear keeps its text.
func TestAVersionTextReadBegunBeforeClearKeepsNoText(t *testing.T) {
	t.Parallel()
	const document = "00000000-0000-4000-8000-000000000003"
	const old, restored = "Text from the previous row.", "Text from the seed."
	stored := func(text string) storeOfOneVersion {
		return storeOfOneVersion{row: storedVersionRow{number: 1, text: ":::requirement{#r1}\n" + text + "\n:::\n"}}
	}
	var cache VersionTexts
	read := func(q store.Queryer, want string) {
		t.Helper()
		if text, held, err := cache.BlockText(context.Background(), q, doctext.Go(), document, 1, "r1"); err != nil || !held || !strings.Contains(text, want) {
			t.Fatalf("block r1 answers %q, held %t, error %v; want %q", text, held, err, want)
		}
	}
	read(storeThatClears{storeOfOneVersion: stored(old), cache: &cache}, old)
	read(stored(restored), restored)
	read(storeUnread{t}, restored)
	if parses := cache.Parses(); parses != 2 {
		t.Errorf("the cache parsed %d versions, want the one of the read that Clear overtook and the one after it", parses)
	}
}
