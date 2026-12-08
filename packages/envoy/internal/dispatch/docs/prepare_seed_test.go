package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func mustPrepareSeed(t testing.TB, markdown string) PreparedSeed {
	t.Helper()
	seed, err := PrepareSeed(markdown, testOrigins)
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
	if _, err := prepareSeed("# Small\n", testOrigins, cap); err != nil {
		t.Fatalf("prepare a seed below the item cap: %v", err)
	}
	markdown := strings.Repeat("A paragraph.\n\n", 20)
	seed := mustPrepareSeed(t, markdown)
	items, named := updateItems(seed.update)
	if !named || items <= cap {
		t.Fatalf("fixture update declares %d items (count read: %v), want more than %d", items, named, cap)
	}
	_, err := prepareSeed(markdown, testOrigins, cap)
	if want := "seed live document: " + itemCapRefusal(items, cap).Error(); !errors.Is(err, ErrDocumentTooLarge) || err.Error() != want {
		t.Fatalf("prepare a seed above the item cap = %v, want %q", err, want)
	}
}

// A seed holding no ask and no requirement, check or plan task builds no create pass: a decision
// and a reading give the pass nothing to write, since the version's own index writes their nodes.
func TestPrepareSeedRetainsItsBlockNodesAndAskInputs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		blockNodes     bool
		asks           int
	}{
		{"empty", "", false, 0},
		{"paragraph", "A paragraph no pass writes a node of.\n", false, 0},
		{"requirement", ":::requirement{#r1}\nOne.\n:::\n", true, 0},
		{"check", ":::check{#c1 serves=\"dispatch://CORE-1/spec#b-r1\"}\nRun it.\n:::\n", true, 0},
		{"plan task", ":::plan_task{#t1 serves=\"dispatch://CORE-1/spec#b-r1\"}\nDo it.\n:::\n", true, 0},
		{"decision", ":::decision{#d1}\nChoose one.\n:::\n", false, 0},
		{"reading", "::::decision{#d1}\nChoose one.\n\n:::reading{#g1}\nRead as one.\n:::\n::::\n", false, 0},
		{"ask", ":::ask{#a1}\nWho owns it?\n\n- One: The first owner\n- Two: The second owner\n:::\n", false, 1},
		{"decision and requirement", ":::requirement{#r1}\nOne.\n:::\n\n:::decision{#d1}\nChoose one.\n:::\n", true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed := mustPrepareSeed(t, row.markdown)
			if seed.blockNodes != row.blockNodes || len(seed.asks) != row.asks {
				t.Fatalf("prepared blockNodes=%t asks=%d, want blockNodes=%t asks=%d",
					seed.blockNodes, len(seed.asks), row.blockNodes, row.asks)
			}
			if len(seed.asks) > 0 {
				ask := seed.asks[0]
				if ask.id != "a1" || ask.question != "Who owns it?" || len(ask.options) != 2 || ask.node == nil {
					t.Fatalf("prepared ask input = %+v, want a1's question and both options from its tree", ask)
				}
			}
			if row.asks == 0 && !row.blockNodes {
				// No writer or service exists here: touching the database before the Go
				// guard would fail, and even a queued statement violates the fast path.
				ledger := &Ledger{}
				if nodes := ledger.CreatedSpecNodes("not-read", seed); nodes != nil || len(ledger.queue) != 0 {
					t.Fatalf("pass = %+v, queued %d steps; want no pass or statements", nodes, len(ledger.queue))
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
	const markdown = ":::ask{#a1}\nWho owns it?\n\n- One: The first owner\n- Two: The second owner\n:::\n\nSee https://dispatch.example/issues/DOC-1.\n"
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
			mentions := versionMentions(refs.NewReader(t.Context(), nil, model.Actor{}, "artifact", "", testOrigins), seed.rendered.markdown,
				preparedReferences(seed.rendered, seed.rendered.markdown, testOrigins))
			wantMentions, _ := text.PrepareMentions(seed.rendered.markdown, testOrigins).Resolve(nil)
			beforeMentions, _ := before.rendered.seed.mentions.Resolve(nil)
			if len(mentions) != 1 || !reflect.DeepEqual(mentions, wantMentions) || mentions[0].Offset == beforeMentions[0].Offset {
				t.Fatalf("repaired seed mentions = %+v, want the new rendering's offsets %+v", mentions, wantMentions)
			}
			if !reflect.DeepEqual(seed.rendered.seed.texts, refs.PrepareBlockTexts(seed.rendered.markdown, offsetBlocks(seed.rendered.offsets), testOrigins)) {
				t.Fatal("repaired seed kept block hashes or excerpts from the old rendering")
			}
		})
	}
}

func TestPrepareSeedKeepsDashboardMentionsAtEveryServerOrigin(t *testing.T) {
	t.Parallel()
	origins := text.NewOrigins("https://dispatch.example", "https://served.example", "https://former.example")
	const markdown = "See https://dispatch.example/issues/DOC-1, https://served.example/issues/DOC-2, https://former.example/issues/DOC-3 and https://elsewhere.example/issues/DOC-4.\n"
	for _, row := range []struct {
		name    string
		origins text.Origins
		want    int
	}{{"all server origins", origins, 3}, {"no server origins", text.Origins{}, 0}} {
		t.Run(row.name, func(t *testing.T) {
			seed, err := PrepareSeed(markdown, row.origins)
			if err != nil {
				t.Fatal(err)
			}
			reader := refs.NewReader(t.Context(), nil, model.Actor{}, "artifact", "", row.origins)
			located := versionMentions(reader, seed.rendered.markdown, preparedReferences(seed.rendered, seed.rendered.markdown, row.origins))
			var issues []text.Located
			for _, mention := range located {
				if mention.Kind == "issue" {
					issues = append(issues, mention)
				}
			}
			if len(issues) != row.want {
				t.Fatalf("prepared dashboard mentions = %+v, want %d issue references", located, row.want)
			}
			for _, mention := range issues {
				if !strings.Contains(seed.rendered.markdown[mention.Offset:], "/issues/"+mention.IssueKey) {
					t.Errorf("mention %+v does not start at its dashboard URL", mention)
				}
			}
		})
	}
}

// A seed's prepared scan and block cuts are reused only under the origins the indexing service
// reads with (preparedReferences). A seed prepared under another list indexes the dashboard
// references and excerpt cuts of the service's own origins, as a seed prepared under them does.
func TestASeedPreparedUnderOtherOriginsIndexesAsUnderTheServicesOwn(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("x", refs.BlockExcerptRunes-10) + " https://dispatch.example/issues/DOC-1 and words past the cut."
	other := text.NewOrigins("https://elsewhere.example")
	if refs.BlockExcerpt(body, testOrigins) == refs.BlockExcerpt(body, other) {
		t.Fatal("fixture does not distinguish the service's dashboard URL at the excerpt cut")
	}
	markdown := "# Origins\n\n" + body + "\n"
	indexed := func(origins text.Origins) string {
		t.Helper()
		service, artifactID := newTestService(t)
		seed, err := PrepareSeed(markdown, origins)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		actor := model.Actor{Kind: "user", ID: "alice"}
		stored, err := service.SeedText(joined, artifactID, seed, actor)
		if err != nil {
			t.Fatal(err)
		}
		version, err := ledger.QueueVersion(joined, artifactID, stored, []model.Actor{actor}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := service.IndexDocumentReferences(joined, artifactID, version.Number, stored); err != nil {
			t.Fatal(err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		// Block ids are minted per preparation, so the index is compared by its text and cuts.
		var snapshot string
		if err := service.store.Pool.QueryRow(ctx, `
			select jsonb_build_object(
				'blocks', (select jsonb_agg(jsonb_build_array(type, text_sha256, excerpt) order by type, text_sha256)
					from document_blocks where artifact_id = $1),
				'refs', (select jsonb_agg(jsonb_build_array(to_kind, to_id, excerpt_text) order by to_kind, to_id)
					from refs where from_kind = 'artifact' and from_id = $2)
			)::text
		`, artifactID, artifactID).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	own := indexed(testOrigins)
	if !strings.Contains(own, `"DOC-1"`) {
		t.Fatalf("the seed prepared under the service's origins indexed no dashboard reference: %s", own)
	}
	if got := indexed(other); got != own {
		t.Fatalf("a seed prepared under other origins indexed\n%s\nwant the index of the service's own origins\n%s", got, own)
	}
}
