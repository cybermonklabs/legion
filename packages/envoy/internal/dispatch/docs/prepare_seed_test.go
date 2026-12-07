package docs

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
			// With no pointer in the tree passed to the index, it can only use the prepared
			// pointer list.
			rendered := seed.rendered
			rendered.tree = &pmdoc.Node{Type: "doc"}
			got := blockPointers(offsetBlocks(rendered.offsets), rendered)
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

func TestPrepareSeedRetainsItsTypedNodesAndAskInputs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown    string
		typed, blockNodes bool
		asks              int
	}{
		{"empty", "", false, false, 0},
		{"paragraph", "A paragraph no pass writes a node of.\n", false, false, 0},
		{"requirement", ":::requirement{#r1}\nOne.\n:::\n", false, true, 0},
		{"check", ":::check{#c1 serves=\"dispatch://CORE-1/spec#b-r1\"}\nRun it.\n:::\n", false, true, 0},
		{"plan task", ":::plan_task{#t1 serves=\"dispatch://CORE-1/spec#b-r1\"}\nDo it.\n:::\n", false, true, 0},
		{"decision", ":::decision{#d1}\nChoose one.\n:::\n", true, false, 0},
		{"reading", "::::decision{#d1}\nChoose one.\n\n:::reading{#g1}\nRead as one.\n:::\n::::\n", true, false, 0},
		{"ask", ":::ask{#a1}\nWho owns it?\n\n- One: The first owner\n- Two: The second owner\n:::\n", true, false, 1},
		{"decision and requirement", ":::requirement{#r1}\nOne.\n:::\n\n:::decision{#d1}\nChoose one.\n:::\n", true, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed := mustPrepareSeed(t, row.markdown)
			if seed.typed != row.typed || seed.blockNodes != row.blockNodes || len(seed.asks) != row.asks {
				t.Fatalf("prepared typed=%t blockNodes=%t asks=%d, want typed=%t blockNodes=%t asks=%d",
					seed.typed, seed.blockNodes, len(seed.asks), row.typed, row.blockNodes, row.asks)
			}
			if len(seed.asks) > 0 {
				ask := seed.asks[0]
				if ask.id != "a1" || ask.question != "Who owns it?" || len(ask.options) != 2 || ask.node == nil {
					t.Fatalf("prepared ask input = %+v, want a1's question and both options from its tree", ask)
				}
			}
			if !row.typed && !row.blockNodes {
				// No writer or service exists here: touching the database before the Go
				// guard would fail, and even a queued statement violates the fast path.
				ledger := &Ledger{}
				if nodes := ledger.CreatedSpecNodes("not-read", seed); nodes != nil || len(ledger.queue) != 0 {
					t.Fatalf("untyped pass = %+v, queued %d steps; want no pass or statements", nodes, len(ledger.queue))
				}
			}
		})
	}
}

// A create opens its spec's asks before it stores the seed, so the block-side write of an ask's
// opening (askReadableWrite) is in the seed it stores. While a build that reads ask attributes
// from the block serves, that write gives a new ask its state, and the seed is rendered, read
// back and encoded again with it; on a fleet of one build it writes nothing and the seed stands
// as prepared.
func TestStoreRepairsWritesAnOpenedAsksBlockIntoTheSeed(t *testing.T) {
	t.Parallel()
	const markdown = ":::ask{#a1}\nWho owns it?\n\n- One: The first owner\n- Two: The second owner\n:::\n"
	open := model.Ask{ID: "00000000-0000-4000-8000-000000000001", State: "open"}
	for _, row := range []struct {
		name      string
		twoBuilds bool
	}{{"one build", false}, {"two builds", true}} {
		t.Run(row.name, func(t *testing.T) {
			seed := mustPrepareSeed(t, markdown)
			before := seed
			var opened settlementReconciliation
			opened.repairAsk(seed.asks[0].node, seed.asks[0].id, askReadableWrite(row.twoBuilds, open, ""), nil)
			if err := seed.storeRepairs(&opened); err != nil {
				t.Fatalf("store the repairs: %v", err)
			}
			if !row.twoBuilds {
				if opened.changedTree() || seed.rendered.markdown != before.rendered.markdown || !reflect.DeepEqual(seed.update, before.update) {
					t.Fatalf("one build changed the seed: %q", seed.rendered.markdown)
				}
				return
			}
			if !strings.Contains(seed.rendered.markdown, `state="open"`) || seed.readBack.Markdown != seed.rendered.markdown ||
				reflect.DeepEqual(seed.update, before.update) {
				t.Fatalf("two builds stored %q (read back %q), want the open state rendered, read back and encoded",
					seed.rendered.markdown, seed.readBack.Markdown)
			}
			var readBack *pmdoc.Node
			pmdoc.Walk(seed.readBack.Tree, func(node *pmdoc.Node) bool {
				if node.Type == "ask" {
					readBack = node
				}
				return readBack == nil
			})
			if readBack == nil || readBack.Attrs.Block["state"] != "open" {
				t.Fatalf("the read-back's ask is %+v, want its state open", readBack)
			}
			// Server-owned ask state is outside the edit token (TokenJSON). Rebuild the
			// stamp from the repaired tree, but preserve the caller's content token.
			wantStamp, err := stampTree(seed.readBack.Tree)
			if err != nil || seed.rendered.seed == before.rendered.seed ||
				!reflect.DeepEqual(seed.rendered.seed.stamp, wantStamp) || wantStamp.Token == nil ||
				before.rendered.seed.stamp.Token == nil || *wantStamp.Token != *before.rendered.seed.stamp.Token {
				t.Fatalf("repaired seed stamp = %+v (%v), want the repaired tree's stamp and unchanged content token", seed.rendered.seed.stamp, err)
			}
		})
	}
}
