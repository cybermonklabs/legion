package refs

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// text_links names a part of a question, a part of a comment and a finding a block, whichever build saved the link. The
// old tables have a kind of its own for each.
//
// Controls: without the names in text_links_follow the links of the build before keep the old kinds, and without them in
// text_links_back the build before finds a kind it does not know.
func TestALinkIntoAPartHasOneNameForEachBuild(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	document, comment := w.texts[0], w.texts[4]
	const id = "9c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5"
	parts := []Target{{Kind: "ask_block", ID: "ask/" + id + "#question"}, {Kind: "comment_block", ID: "comment/" + id + "#b1"}, {Kind: "lens_block", ID: "lens/" + id + "#first"}}
	w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version, node_kind, node_address)
		select $1, 'b1', '', kind, id, 1, 'block', $2 from unnest($3::text[], $4::text[]) as part (kind, id)`,
		document.ID, w.refKeys[document.ID]+"#b1", []string{parts[0].Kind, parts[1].Kind, parts[2].Kind}, []string{parts[0].ID, parts[1].ID, parts[2].ID})
	tx := w.begin(t)
	if err := store.RunWrite(t.Context(), tx, func(b *store.WriteBatch) error {
		links := make([]indexedLink, len(parts))
		for index, part := range parts {
			links[index] = indexedLink{createdAt: time.Now(), blockPair: blockPair{
				blockID: "b1", kind: graphstore.LinkMentions, target: Target{Kind: graphstore.StoredLinkKind(part.Kind), ID: part.ID},
			}}
		}
		queueTextLinks(b, comment.Kind, comment.ID, nil, links, false)
		return nil
	}); err != nil {
		t.Fatalf("save the links of a comment: %v", err)
	}
	w.commit(t, tx)

	named := func(when string) {
		t.Helper()
		want := []string{"block ask/" + id + "#question", "block comment/" + id + "#b1", "block lens/" + id + "#first"}
		for _, text := range []linkedText{document, comment} {
			if got := w.lines(t, `select to_kind || ' ' || to_id from text_links where from_id = $1 order by 1`, text.ID); !slices.Equal(got, want) {
				t.Errorf("%s, text_links has the links %q of the %s, want %q", when, got, text.Kind, want)
			}
		}
		want = []string{"ask_block ask/" + id + "#question", "comment_block comment/" + id + "#b1", "lens_block lens/" + id + "#first"}
		for table, item := range map[string]string{"block_refs": document.ID, "comment_block_refs": comment.ID} {
			column := map[string]string{"block_refs": "artifact_id", "comment_block_refs": "comment_id"}[table]
			if got := w.lines(t, `select to_kind || ' ' || to_id from `+table+` where `+column+` = $1 order by 1`, item); !slices.Equal(got, want) {
				t.Errorf("%s, %s has the links %q, want %q", when, table, got, want)
			}
		}
	}
	named("after a save of each build")
	w.requireEqual(t, "after a save of each build")

	const oldRows = `select tableoid::regclass || ' ' || ctid || ' ' || xmin from block_refs union all select tableoid::regclass || ' ' || ctid || ' ' || xmin from comment_block_refs order by 1`
	before := w.lines(t, oldRows)
	const oldNames = `update text_links set to_kind = public.text_link_old_kind(to_kind, to_id) where to_kind = 'block'`
	w.spoil(t, oldNames)
	if texts, err := w.links.OpenOldNames(t.Context(), w.database.Pool); err != nil || texts != 2 {
		t.Fatalf("OpenOldNames marked %d texts, %v, want 2", texts, err)
	}
	if open, err := w.newJob().End(t.Context()); err != nil || open != 0 {
		t.Fatalf("the end of the copy left %d open texts, %v", open, err)
	}
	named("after the pass")
	if after := w.lines(t, oldRows); !slices.Equal(after, before) {
		t.Errorf("the pass wrote rows of the old tables: %q, and before %q", after, before)
	}
	w.requireEqual(t, "after the pass")

	w.spoil(t, oldNames)
	w.requireDiffers(t, "with kinds of the release before in text_links", "artifact "+document.ID+" differs old name", "comment "+comment.ID+" differs old name")
}

// A document that was indexed before its blocks had nodes names the types that an attribute allows in the row of the
// link alone. Once it is indexed again, its blocks have nodes, and a read takes the types from there.
func TestADocumentWithALinkThatNoAnswerListsIsIndexedAgain(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	unlisted, listed := w.texts[0], w.texts[1]
	for _, link := range []struct {
		text    linkedText
		target  string
		allowed []string
	}{
		{unlisted, w.refKeys[listed.ID] + "#b1", []string{"decision"}},
		{listed, w.refKeys[unlisted.ID] + "#b1", []string{"decision", "paragraph"}},
		{listed, "LNK/no-such-document#b1", []string{"decision"}},
	} {
		w.save(t, `insert into block_refs (artifact_id, block_id, from_node, kind, to_kind, to_id, to_types, created_version) values ($1, 'b2', $2, 'needs', 'block', $3, $4, 1)`,
			link.text.ID, w.refKeys[link.text.ID]+"#b2", link.target, link.allowed)
	}
	w.save(t, `delete from refs_forms_owed`)
	for _, queued := range []int64{1, 0} {
		if documents, err := w.links.OweUnlistedLinks(t.Context(), w.database.Pool); err != nil || documents != queued {
			t.Errorf("OweUnlistedLinks queued %d documents, %v, want %d", documents, err, queued)
		}
	}
	if owed := w.lines(t, `select kind || ' ' || id from refs_forms_owed`); !slices.Equal(owed, []string{"artifact " + unlisted.ID}) {
		t.Errorf("refs_forms_owed holds %q, want the document whose link no answer lists", owed)
	}
}
