package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// respellNewestVersion replaces words of the newest version of a document in its stored text alone.
func respellNewestVersion(t *testing.T, database *store.Store, document, words, with string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update artifact_versions v set markdown = replace(v.markdown, $2, $3), renderer_version = null
		where v.artifact_id = $1 and v.number = (select max(number) from artifact_versions where artifact_id = $1)
		  and position($2 in v.markdown) > 0
	`, document, words, with)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("replace %q in the newest version of %s: %d rows, %v; want 1", words, document, tag.RowsAffected(), err)
	}
}

func oweIndexWithoutSettlement(t *testing.T, database *store.Store, document string) {
	t.Helper()
	settle(t, database, document)
	if _, err := database.Pool.Exec(t.Context(), `update document_block_versions set version = null where artifact_id = $1`, document); err != nil {
		t.Fatalf("owe %s a block index: %v", document, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into refs_one_source_seed_owed (kind, id) values ('artifact', $1)`, document); err != nil {
		t.Fatalf("owe %s an index by the one source rule: %v", document, err)
	}
}

func newestVersionOf(t *testing.T, database *store.Store, document string) (number int, text string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(),
		`select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, document).Scan(&number, &text); err != nil {
		t.Fatalf("read the newest version of %s: %v", document, err)
	}
	return number, text
}

// besidesTheIndex is what an index pass may not change: the versions, the asks, what the graph says
// of them, and whether a settlement is due.
func besidesTheIndex(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(t.Context(), `
		with own as (select * from asks where block_artifact_id = $1::uuid)
		select jsonb_pretty(jsonb_build_object(
			'versions', (select jsonb_agg(to_jsonb(v) order by v.number) from artifact_versions v where v.artifact_id = $1::uuid),
			'asks', (select jsonb_agg(to_jsonb(own) order by own.id) from own),
			'nodes', (select jsonb_agg(to_jsonb(n) order by n.id) from graph_nodes n join own on n.kind = 'ask' and n.id = own.id::text),
			'tuples', (select jsonb_agg(to_jsonb(g) order by g.seq) from graph_tuples g join own on g.from_kind = 'ask' and g.from_id = own.id::text),
			'settlements', (select count(*) from doc_settlements_pending where artifact_id = $1::uuid)))
	`, document).Scan(&held); err != nil {
		t.Fatalf("read what stands beside the index of %s: %v", document, err)
	}
	return held
}

func indexedIDsAndWords(t *testing.T, database *store.Store, document string) (ids, words []string) {
	t.Helper()
	rows, err := indexedBlocks(t.Context(), database.Pool, document)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		ids, words = append(ids, row.id), append(words, row.typ+" "+row.sum)
	}
	slices.Sort(ids)
	slices.Sort(words)
	return ids, words
}

func TestAPassIndexesTheTextOfAVersionThatTheDocumentNoLongerHolds(t *testing.T) {
	t.Parallel()
	const ask = "Ship it after dispatch://CORE-2.\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	for _, test := range []struct {
		name    string
		version string
		part    func(t *testing.T, database *store.Store, service *Service, document string)
	}{
		{
			name: "it holds the words of an answer", version: ask,
			part: func(t *testing.T, database *store.Store, service *Service, document string) {
				settleCurrentGeneration(t, service, document)
				words := "The quiet one."
				answerAskOnItsNode(t, service, blockAskOn(t, service, document, "region").ID,
					model.AskAnswer{User: "alice", Selected: []string{}, Text: &words, At: time.Now().UTC()})
				settleCurrentGeneration(t, service, document)
				respellNewestVersion(t, database, document, "\"}\nWhich region?", "\" selected=\"[]\" answer=\"The quiet one.\"}\nWhich region?")
			},
		},
		{
			name: "it holds one blank line more", version: "Run this after dispatch://CORE-2:\n\n```text\nfirst\n\n\nsecond\n```\n",
			part: func(t *testing.T, _ *store.Store, service *Service, document string) {
				editLiveTree(t, service, document, replaceRun("first\n\n\nsecond", "first\n\nsecond"))
				waitForLandedAppends(t, service, document)
			},
		},
		{
			name: "it holds a backslash twice", version: "Proves dispatch://CORE-2.\n\n:::check{#c1 surface=\"cli\" run=\"grep 'x\\.yaml' ci\" when=\"before_merge\"}\nThe file is named.\n:::\n",
			part: func(t *testing.T, database *store.Store, _ *Service, document string) {
				respellNewestVersion(t, database, document, `x\.yaml`, `x\\.yaml`)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			document := createOwedDocument(t, database, service, "CORE-1", "", "spec", test.version, "")
			if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.OwedDocuments != 0 {
				t.Fatalf("the index of version 1: tick = %#v", tick)
			}
			test.part(t, database, service, document)
			oweIndexWithoutSettlement(t, database, document)
			live, liveBlocks, err := service.TextWithBlocks(t.Context(), document)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			newest, stored := newestVersionOf(t, database, document)
			if live == stored {
				t.Fatalf("the document reads as its newest version, so this case proves nothing: %q", live)
			}
			before := besidesTheIndex(t, database, document)

			tick := reconcileBlockIndex(t, service, "")
			if tick.Documents != 1 || tick.LiveAhead != 0 || tick.OwedDocuments != 0 {
				t.Errorf("tick = %#v, want the document indexed and nothing owed", tick)
			}
			if at := blockIndexAt(t, database, document); at == nil || *at != newest {
				t.Errorf("the index stands at %v, want the newest version %d", derefOrNil(at), newest)
			}
			if owed, err := refs.RefsOneSourceSeedOwed.Count(t.Context(), database.Pool); err != nil || owed != 0 {
				t.Errorf("the pass left %d documents owed an index by the one source rule (%v), want none", owed, err)
			}
			tree, err := pmdoc.ParseRendering(stored)
			if err != nil {
				t.Fatalf("parse the version: %v", err)
			}
			markdown, offsets, err := documentMarkdownWithOffsets(tree)
			if err != nil {
				t.Fatalf("render the version: %v", err)
			}
			var wantIDs, wantWords []string
			for _, block := range liveBlocks {
				wantIDs = append(wantIDs, block.ID)
			}
			for _, block := range offsets {
				wantWords = append(wantWords, block.Type+" "+refs.BlockTextSum(markdown[block.From:block.To]))
			}
			slices.Sort(wantIDs)
			slices.Sort(wantWords)
			ids, words := indexedIDsAndWords(t, database, document)
			if !slices.Equal(ids, wantIDs) {
				t.Errorf("the index holds the blocks %v, want those of the document %v", ids, wantIDs)
			}
			if !slices.Equal(words, wantWords) {
				t.Errorf("the index holds other words than version %d %q:\n got %v\nwant %v", newest, stored, words, wantWords)
			}
			if after := besidesTheIndex(t, database, document); after != before {
				t.Errorf("the pass changed more than the index:\nbefore %s\nafter %s", before, after)
			}
			if now, _, err := service.TextWithBlocks(t.Context(), document); err != nil || now != live {
				t.Errorf("after the pass the document reads %q (%v), want %q", now, err, live)
			}
		})
	}
}

func TestAPassKeepsTheRowsOfAVersionWhoseTextItCannotRead(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	document := createOwedDocument(t, database, service, "CORE-1", "", "spec", shipItSpec, "")
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("the index of version 1: tick = %#v", tick)
	}
	held, _ := indexedIDsAndWords(t, database, document)
	respellNewestVersion(t, database, document, "Ship it", ":::check{#c9 unread=\"1\"}\nA later build wrote this.\n:::\n\nShip it")
	_, stored := newestVersionOf(t, database, document)
	if _, err := pmdoc.ParseRendering(stored); err == nil {
		t.Fatal("this build reads the version, so this test proves nothing")
	}
	oweIndexWithoutSettlement(t, database, document)

	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 0 || tick.OwedDocuments != 1 {
		t.Errorf("tick = %#v, want the document left owed", tick)
	}
	if at := blockIndexAt(t, database, document); at != nil {
		t.Errorf("the index stands at %d, want none", *at)
	}
	if ids, _ := indexedIDsAndWords(t, database, document); len(ids) == 0 || !slices.Equal(ids, held) {
		t.Errorf("the index holds the blocks %v, want those it held, %v", ids, held)
	}
}

func TestABlockWhoseWordsNothingElseHoldsIsBackInTheIndexWithTheNextVersion(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	document := createOwedDocument(t, database, service, "CORE-1", "", "spec", "Both hold this.\n\nThe price is 5.\n", "")
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("the index of version 1: tick = %#v", tick)
	}
	both, price := holderOf(t, service, document, "Both hold this."), holderOf(t, service, document, "The price is 5.")
	respellNewestVersion(t, database, document, "The price is 5.", "The price was 4.")
	oweIndexWithoutSettlement(t, database, document)
	requireRows := func(when string, want ...string) {
		t.Helper()
		slices.Sort(want)
		if ids, _ := indexedIDsAndWords(t, database, document); !slices.Equal(ids, want) {
			t.Errorf("%s the index holds the blocks %v, want %v", when, ids, want)
		}
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.OwedDocuments != 0 {
		t.Fatalf("the index of the version's text: tick = %#v", tick)
	}
	requireRows("after the pass", both)

	editLiveTree(t, service, document, replaceRun("Both hold this.", "Both held this."))
	settleCurrentGeneration(t, service, document)
	reconcileBlockIndex(t, service, "")
	requireRows("after the next version", both, price)
	var state string
	if err := database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id like '%' || $2`,
		refs.BlockNodeKind, price).Scan(&state); err != nil || state != graphstore.StateLive {
		t.Errorf("after the next version the node of the block is %q (%v), want it live", state, err)
	}
}
