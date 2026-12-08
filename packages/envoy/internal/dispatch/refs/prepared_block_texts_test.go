package refs

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestPreparedBlockTextsKeepHashesExcerptsAndDuplicateRules(t *testing.T) {
	t.Parallel()
	origins := text.NewOrigins("https://dispatch.example", "https://former.example")
	body := strings.Repeat("x", BlockExcerptRunes-10) + " https://former.example/issues/CORE-1 plus words past the cut"
	if BlockExcerpt(body, origins) == BlockExcerpt(body, text.Origins{}) {
		t.Fatal("fixture does not distinguish a server dashboard URL at the excerpt cut")
	}
	markdown, blocks := documentOf([]part{
		{"first", "paragraph", body},
		{"first", "paragraph", "The duplicate is not an index row."},
		{"", "paragraph", "An unidentified block."},
		{strings.Repeat("x", text.MaxBlockIDBytes+1), "paragraph", "A block id outside the bound."},
		{"last", "paragraph", "The last block."},
	})
	prepared := PrepareBlockTexts(markdown, blocks, origins)
	if len(prepared.nodes) != 2 || prepared.long != 1 {
		t.Fatalf("prepared %d nodes and %d long ids, want two unique indexable nodes and one long id", len(prepared.nodes), prepared.long)
	}
	at := time.Unix(100, 0)
	version := VersionBlocks{Number: 1, At: at, Markdown: markdown, Blocks: blocks, Origins: origins}
	for _, prior := range []BlockIndex{
		{},
		{blocks: map[string]storedBlock{"first": {sum: BlockTextSum(body), joined: at}, "removed": {sum: BlockTextSum("old"), joined: at}}},
	} {
		plain := BlockIndexing{refKey: "CORE-1/spec", version: 1}
		cached := plain
		nodes, fits := plain.indexedNodes(version)
		want := plain.planBlockTexts(prior, version, nodes, fits, at)
		version.Texts = prepared
		preparedNodes, preparedFits := cached.indexedNodes(version)
		got := cached.planBlockTexts(prior, version, preparedNodes, preparedFits, at)
		version.Texts = nil
		if !reflect.DeepEqual(preparedNodes, nodes) || !reflect.DeepEqual(preparedFits, fits) || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(cached, plain) {
			t.Fatalf("prepared block-text plan differs from the ordinary plan:\nprepared %+v\nordinary %+v", cached, plain)
		}
		for i, block := range prepared.nodes {
			text := markdown[block.From:block.To]
			if string(prepared.texts[i].sum[:]) != BlockTextSum(text) || prepared.texts[i].excerpt != BlockExcerpt(text, origins) {
				t.Errorf("block %q lost its stored hash or server-origin excerpt", block.ID)
			}
		}
	}
}

func TestEmptyStoredExcerptsStillCountQueuedReferenceTargets(t *testing.T) {
	t.Parallel()
	issue := Target{Kind: "issue", ID: "CORE-1"}
	artifact := Target{Kind: "artifact", ID: "CORE-1/spec"}
	excerpts := map[Target]model.GraphExcerpt{issue: {BlockID: "one", Text: "New words"}, artifact: {BlockID: "two", Text: "Other words"}}
	got := (ExcerptIndex{}).Moved(1, []Target{issue, artifact, issue, {Kind: "issue", ID: "CORE-2"}}, excerpts)
	if want := []Target{artifact, issue}; !reflect.DeepEqual(got, want) {
		t.Fatalf("moved targets = %+v, want %+v, once each and only where a queued target gets an excerpt", got, want)
	}
}

func TestQueuedExcerptRecordsKeepTheSameVersionAndOwedRules(t *testing.T) {
	t.Parallel()
	first := Target{Kind: "issue", ID: "CORE-1"}
	second := Target{Kind: "issue", ID: "CORE-2"}
	held := []Target{first, second}
	cuts := map[Target]model.GraphExcerpt{
		first: {BlockID: "one", Text: "First words"}, second: {BlockID: "two", Text: "Other words"},
	}
	index := (ExcerptIndex{}).Replaced(1, held, cuts, false)
	changed := map[Target]model.GraphExcerpt{
		first: {BlockID: "one", Text: "Changed words"}, second: cuts[second],
	}
	if got := index.Moved(1, held, changed); len(got) != 0 {
		t.Fatalf("a replay at the same version moved %+v, want stamped rows preserved", got)
	}
	replayed := index.Replaced(1, held, changed, false)
	if got := replayed.rows[first]; got.text == nil || *got.text != cuts[first].Text {
		t.Fatalf("a same-version replay replaced the recorded excerpt: %+v", got)
	}
	unchanged := index.Replaced(2, held, cuts, false)
	if got := unchanged.rows[first].version; got == nil || *got != 1 || unchanged.freshness != 2 {
		t.Fatalf("an unchanged cut lost its first stamp: %+v", unchanged)
	}
	if got := unchanged.Moved(3, held, changed); !reflect.DeepEqual(got, []Target{first}) {
		t.Fatalf("the later changed excerpt moved %+v, want CORE-1 alone", got)
	}
	recorded := unchanged.Replaced(3, held, changed, false)
	if *recorded.rows[first].version != 3 || *recorded.rows[second].version != 1 || *index.rows[first].version != 1 {
		t.Fatal("a later record lost per-row stamps or mutated an earlier plan")
	}
	dropped := recorded.Replaced(4, []Target{first}, changed, false)
	if _, kept := dropped.rows[second]; kept {
		t.Fatal("a dropped reference kept an excerpt row in the queued state")
	}
	for _, clear := range []bool{false, true} {
		owed := index.Replaced(2, held, nil, clear)
		if owed.owed != 2 || owed.freshness != 1 || (owed.rows[first].version == nil) != clear {
			t.Fatalf("queued owe (clear=%t) = %+v, want the record rule's owed state", clear, owed)
		}
		if got := owed.Moved(3, held, cuts); !reflect.DeepEqual(got, held) {
			t.Fatalf("recording an owed document moved %+v, want both now-served targets", got)
		}
		settled := owed.Replaced(3, held, cuts, false)
		if settled.owed != 0 || settled.freshness != 3 || len(settled.Moved(3, held, changed)) != 0 {
			t.Fatal("a recorded owe was not settled, or its same-version replay changed a cut")
		}
	}
}

func TestCitedBlocksSeeQueuedReferencesAndBlockLinks(t *testing.T) {
	t.Parallel()
	direct := Target{Kind: "block", ID: "CORE-1/spec#direct"}
	linked := Target{Kind: "block", ID: "CORE-1/spec#linked"}
	pass := BlockIndexing{refKey: "CORE-1/spec", textIDs: []string{"direct", "linked", "uncited"}}
	referenced := map[Target][]Target{{Kind: "artifact", ID: "pending-source"}: {direct}}
	indexes := map[string]BlockIndex{"pending-source": {links: []indexedLink{{blockPair: blockPair{target: linked}}, {blockPair: blockPair{target: direct}}}}}
	if got := pass.CitedBy(referenced, indexes); !reflect.DeepEqual(got, []Target{direct, linked}) {
		t.Fatalf("queued cited blocks = %+v, want both kinds of queued citation once each", got)
	}
	if got := pass.CitedBy(nil, nil); len(got) != 0 {
		t.Fatalf("an initially empty ledger cites %+v", got)
	}
}
