package docs

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func mustPrepareSeed(t testing.TB, markdown string) PreparedSeed {
	t.Helper()
	seed, err := PrepareSeed(markdown)
	if err != nil {
		t.Fatalf("prepare the seed: %v", err)
	}
	return seed
}

const missingSeedPointer = `serves="dispatch://DOC-1/spec#b-missing"`

func TestPrepareSeedCountsTheTasksOfItsText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		want           pmdoc.TaskProgress
	}{
		{"three tasks", "# Plan\n\n- [x] First\n- [ ] Second\n- [ ] Third\n", pmdoc.TaskProgress{Done: 1, Total: 3}},
		{"no tasks", "# Plan\n\nNo work.\n", pmdoc.TaskProgress{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed := mustPrepareSeed(t, row.markdown)
			if got := seed.TaskProgress(); got != row.want || got != pmdoc.CountTasks(seed.readBack.Tree) {
				t.Fatalf("prepared task progress = %+v, want %+v and the count of the read-back", got, row.want)
			}
		})
	}
}

func TestPrepareSeedCarriesItsTreesRenderStampAndBlockPointers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		pointers       int
	}{
		{"with a pointer", ciCheckOf("c1", missingSeedPointer), 1},
		{"without pointers", "# Plan\n", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed := mustPrepareSeed(t, row.markdown)
			token, err := nodeToken(seed.readBack.Tree)
			if err != nil {
				t.Fatalf("token of the read-back: %v", err)
			}
			stamp := seed.rendered.seed.stamp
			if stamp.Token == nil || *stamp.Token != token || stamp.Renderer == nil || *stamp.Renderer != pmdoc.RendererVersion {
				t.Fatalf("prepared stamp = %v, want token %q and renderer %d", stamp, token, pmdoc.RendererVersion)
			}
			pointers := seed.rendered.seed.pointers
			if len(pointers) != row.pointers || !reflect.DeepEqual(pointers, pmdoc.BlockPointers(seed.readBack.Tree)) {
				t.Fatalf("prepared pointers = %+v, want %d pointers matching the read-back", pointers, row.pointers)
			}
			// With no pointer in the tree or markdown passed to the index, it can only use the
			// prepared pointer list.
			rendered := seed.rendered
			rendered.tree = &pmdoc.Node{Type: "doc"}
			got := blockPointers(nil, "", "No pointers.\n", offsetBlocks(rendered.offsets), rendered)
			if len(got) != row.pointers || len(got) > 0 && got[0].Target != pointers[0].Target {
				t.Fatalf("index pointers = %+v, want the prepared pointers %+v", got, pointers)
			}
		})
	}
}

func TestPrepareSeedCarriesItsIntroducedPointersAndChecks(t *testing.T) {
	t.Parallel()
	seed := mustPrepareSeed(t, ciCheckOf("c1", missingSeedPointer+" "+ciCheckKept))
	if want := pmdoc.IntroducedBlockPointers(seed.readBack.Tree, nil); len(want) != 1 || !reflect.DeepEqual(seed.introducedPointers, want) {
		t.Errorf("prepared introduced pointers = %+v, want %+v with one pointer", seed.introducedPointers, want)
	}
	if want := introducedCIChecks(seed.readBack.Tree, nil); len(want) != 1 || !reflect.DeepEqual(seed.checks, want) {
		t.Errorf("prepared introduced checks = %+v, want %+v with one check", seed.checks, want)
	}
}

func TestPrepareSeedRefusesAnUpdatePastTheItemCap(t *testing.T) {
	t.Parallel()
	const cap = 10
	if _, err := prepareSeed("# Small\n", cap); err != nil {
		t.Fatalf("prepare a seed below the item cap: %v", err)
	}
	markdown := strings.Repeat("A paragraph.\n\n", 20)
	seed := mustPrepareSeed(t, markdown)
	items, named := updateItems(seed.update)
	if !named || items <= cap {
		t.Fatalf("fixture update declares %d items (count read: %v), want more than %d", items, named, cap)
	}
	_, err := prepareSeed(markdown, cap)
	if want := "seed live document: " + itemCapRefusal(items, cap).Error(); !errors.Is(err, ErrDocumentTooLarge) || err.Error() != want {
		t.Fatalf("prepare a seed above the item cap = %v, want %q", err, want)
	}
}

func TestPrepareIssueSeedReadsMentionsEvenWhenBlocksAreDeferred(t *testing.T) {
	t.Parallel()
	const markdown = "# Title\n\nSee https://served.example.test/issues/DOC-1 and DOC-2.\n"
	origins := text.NewOrigins("https://primary.example.test", "https://served.example.test")
	for _, row := range []struct {
		name   string
		bound  int
		inline bool
	}{
		{"inline blocks", 20, true},
		{"deferred blocks", 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			service := &Service{origins: origins, blockIndexBound: row.bound}
			seed, err := service.PrepareIssueSeed(markdown)
			if err != nil {
				t.Fatal(err)
			}
			index := seed.rendered.seed.index
			if (index.blockIndex != nil) != row.inline {
				t.Fatalf("prepared inline blocks = %t, want %t (render has %d block offsets)", index.blockIndex != nil, row.inline, len(seed.rendered.offsets))
			}
			explicit, err := index.mentions.Resolve(nil)
			if err != nil || len(explicit) != 1 || explicit[0].Kind != "issue" || explicit[0].ID != "DOC-1" {
				t.Fatalf("prepared explicit mentions = %+v, err=%v; want dashboard link to DOC-1", explicit, err)
			}
			if got := index.mentions.Offsets(); len(got) != 2 {
				t.Fatalf("prepared explicit and bare mention offsets = %v, want two", got)
			}
		})
	}
}
