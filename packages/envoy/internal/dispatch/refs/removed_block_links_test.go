//go:build testhooks

package refs

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func blocksWithLinks(t *testing.T, tx pgx.Tx, id string) []string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select block_id || ' ' || to_id from text_links where from_id = $1::uuid and block_id <> '' order by 1`, id)
	if err != nil {
		t.Fatalf("read the links of %s: %v", id, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the links of %s: %v", id, err)
	}
	return held
}

func requireBlocksWithLinks(t *testing.T, tx pgx.Tx, id, when string, want ...string) {
	t.Helper()
	if held := blocksWithLinks(t, tx, id); !slices.Equal(held, want) {
		t.Fatalf("%s, text_links holds %q, want %q", when, held, want)
	}
}

// No list of links asks whether the block that a link starts at still stands, so the transaction that takes a block
// out of a text has to take its links out of text_links too.
//
// Control: without queueDroppedTextLinks, or without the triggers on the old tables, the removed block keeps its link.
func TestTheTransactionThatRemovesABlockRemovesItsLinks(t *testing.T) {
	t.Parallel()
	t.Run("a document", func(t *testing.T) {
		t.Parallel()
		document := newParentDocument(t, parentDatabase(t), "REMOVED", "removed-md")
		writer := model.Actor{Kind: "user", ID: "alice"}
		index := func(number int, want []string, blocks ...string) {
			t.Helper()
			var doc blockDoc
			var markdown strings.Builder
			for _, id := range blocks {
				line := fmt.Sprintf("See dispatch://CORE-%s.\n", id[1:])
				doc.blocks = append(doc.blocks, pmdoc.BlockOffset{ID: id, Type: "paragraph", From: markdown.Len(), To: markdown.Len() + len(line)})
				markdown.WriteString(line + "\n")
			}
			doc.markdown = markdown.String()
			record := document.writeVersion(t, number, doc.markdown, writer)
			located := text.ExtractAt(doc.markdown, text.NewOrigins("https://dispatch.example"))
			tx, err := document.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the index of version %d: %v", number, err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			_, won, stated, err := IndexBlocks(t.Context(), tx, versions.HeadForm, document.artifact, number, record.at, doc.markdown, doc.blocks, located, nil,
				text.Origins{}, TypedFacts{})
			if err != nil || !won {
				t.Fatalf("index version %d (won %t): %v", number, won, err)
			}
			if err := graphstore.Caused(t.Context(), tx, stated, record.event); err != nil {
				t.Fatalf("append what version %d stated: %v", number, err)
			}
			requireBlocksWithLinks(t, tx, document.artifact, fmt.Sprintf("before the commit of version %d", number), want...)
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit the index of version %d: %v", number, err)
			}
		}
		index(1, []string{"p1 CORE-1", "p2 CORE-2"}, "p1", "p2")
		index(2, []string{"p1 CORE-1"}, "p1")
		requireBlockState(t, document, "p2", graphstore.StateGone, graphstore.VisibilityProject, []string{graphstore.StateLive, graphstore.StateGone})
	})

	t.Run("a comment and a question", func(t *testing.T) {
		t.Parallel()
		tx := askPartFixture(t)
		const comment = "55555555-0000-4000-8000-0000000000c1"
		insertItemWithID(t, tx, ItemComment, comment, "CORE-1")
		at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		indexItemAsAWriteDoes(t, tx, ItemComment, comment, "See dispatch://CORE-1.\n\nSee dispatch://CORE-2.", text.Origins{}, at)
		requireBlocksWithLinks(t, tx, comment, "with two paragraphs", "b1 CORE-1", "b2 CORE-2")
		indexItemAsAWriteDoes(t, tx, ItemComment, comment, "See dispatch://CORE-1.", text.Origins{}, at.Add(time.Minute))
		requireBlocksWithLinks(t, tx, comment, "after the edit that removed the second", "b1 CORE-1")

		first, second := model.AskOption{Label: "As dispatch://CORE-1 says"}, model.AskOption{Label: "As dispatch://CORE-2 says"}
		ask := insertAsk(t, tx, "CORE-1", "Which?", first, second)
		indexAskPartsAt(t, tx, ask, 1)
		requireBlocksWithLinks(t, tx, ask.ID, "with two options", "b2 CORE-1", "b3 CORE-2")
		writeAskOptions(t, tx, &ask, first)
		indexAskPartsAt(t, tx, ask, 2)
		requireBlocksWithLinks(t, tx, ask.ID, "after the edit that removed the second option", "b2 CORE-1")
	})

	t.Run("a save of the build before", func(t *testing.T) {
		t.Parallel()
		w := newLinkWorld(t)
		for _, cited := range []linkedText{w.texts[0], w.texts[2], w.texts[4]} {
			source, err := textLinkSourceOf(cited.Kind)
			if err != nil {
				t.Fatal(err)
			}
			w.linkBlocks(t, cited, "CUT", 1, 2)
			tx := w.begin(t)
			requireBlocksWithLinks(t, tx, cited.ID, "after the "+cited.Kind+" got its links", "b1 CUT-1", "b2 CUT-2")
			w.exec(t, tx, `delete from `+source.links+` where `+source.item+` = $1 and block_id = 'b2'`, cited.ID)
			if cited.Kind == graphstore.KindArtifact {
				w.exec(t, tx, `update graph_nodes set state = 'gone' where kind = 'block' and id = $1`, w.refKeys[cited.ID]+"#b2")
			}
			w.commit(t, tx)
			requireBlocksWithLinks(t, w.begin(t), cited.ID, "after the commit that removed b2 from the "+cited.Kind, "b1 CUT-1")
		}
	})
}
