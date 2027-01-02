package refs

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type linkAudience int

const (
	seenByEveryone linkAudience = iota
	seenByTheAuthor
	seenByNobody
)

type ownBlockTarget struct {
	name, kind, node string
	via              model.ReferenceVia
	audience         linkAudience
}

func TestTheReferencesReadListsALinkIntoAnOwnBlockToEachReaderWhoMayReadIt(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	random := rand.New(rand.NewPCG(3570, 3862))
	createReferenceProject(t, tx, "CITE")
	createReferenceIssue(t, tx, "CITE-1", "CITE")

	item := func(kind ItemKind, issue string) string {
		id := seededUUID(random).String()
		insertItemWithID(t, tx, kind, id, issue)
		return id
	}
	itemBlock := func(kind ItemKind, id, block string, position int, removed bool) string {
		tables, err := kind.tables()
		if err != nil {
			t.Fatal(err)
		}
		part := "paragraph"
		if kind == ItemAsk {
			part = AskOptionPart
			if position == 0 {
				part = AskQuestionPart
			}
		}
		row := append(fixtureItemBlockRow(kind, id, block, position, part, "words", at), nil)
		if removed {
			row[3], row[len(row)-1] = nil, at
		}
		for _, table := range oneHopTables {
			if table.name == tables.blocks {
				copyText(t, tx, table.name, append(slices.Clone(table.columns), "removed_at"), [][]any{row})
			}
		}
		return itemBlockNodeID(kind, id, block)
	}
	ownDocument := func(slug string) (id, refKey string) {
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('CORE-1', 'CORE', $1, $1, 'doc', '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, slug).Scan(&id, &refKey); err != nil {
			t.Fatalf("create the own document %s: %v", slug, err)
		}
		return id, refKey
	}

	open, openKey := ownDocument("open-md")
	insertDocumentBlock(t, tx, open, "b1", openKey+"#b1")
	insertDocumentBlock(t, tx, open, "b2", openKey+"#b2")
	reserveForAuthor(t, tx, BlockNodeKind, openKey+"#b2")
	reserved, reservedKey := ownDocument("reserved-md")
	insertDocumentBlock(t, tx, reserved, "b1", reservedKey+"#b1")
	reserveForAuthor(t, tx, "artifact", reservedKey)
	openVia := model.ReferenceVia{Kind: "artifact", ID: openKey}
	targets := []ownBlockTarget{
		{"a document's block", BlockNodeKind, openKey + "#b1", openVia, seenByEveryone},
		{"a document's reserved block", BlockNodeKind, openKey + "#b2", openVia, seenByTheAuthor},
		{"a block no document holds", BlockNodeKind, openKey + "#b3", openVia, seenByNobody},
		{"a reserved document's block", BlockNodeKind, reservedKey + "#b1", model.ReferenceVia{Kind: "artifact", ID: reservedKey}, seenByTheAuthor},
	}
	for _, address := range []struct{ kind, stored ItemKind }{{ItemComment, ItemComment}, {ItemAsk, ItemAsk}, {ItemMessage, ItemComment}} {
		kind, stored, name := address.kind, address.stored, string(address.kind)
		open, reserved := item(kind, "CORE-1"), item(kind, "CORE-1")
		openVia := model.ReferenceVia{Kind: string(stored), ID: open}
		reservedVia := model.ReferenceVia{Kind: string(stored), ID: reserved}
		itemBlock(stored, open, "b1", 0, false)
		reserveForAuthor(t, tx, stored.BlockKind(), itemBlock(stored, open, "b2", 1, false))
		itemBlock(stored, open, "b3", 2, true)
		itemBlock(stored, reserved, "b1", 0, false)
		reserveForAuthor(t, tx, string(stored), reserved)
		targets = append(targets,
			ownBlockTarget{"a block of the " + name, kind.BlockKind(), itemBlockNodeID(kind, open, "b1"), openVia, seenByEveryone},
			ownBlockTarget{"a reserved block of the " + name, kind.BlockKind(), itemBlockNodeID(kind, open, "b2"), openVia, seenByTheAuthor},
			ownBlockTarget{"a removed block of the " + name, kind.BlockKind(), itemBlockNodeID(kind, open, "b3"), openVia, seenByNobody},
			ownBlockTarget{"a block of the reserved " + name, kind.BlockKind(), itemBlockNodeID(kind, reserved, "b1"), reservedVia, seenByTheAuthor},
			ownBlockTarget{"the " + name, name, open, openVia, seenByEveryone},
			ownBlockTarget{"the reserved " + name, name, reserved, reservedVia, seenByTheAuthor},
		)
	}

	readers := []struct {
		name string
		who  model.Actor
		sees linkAudience
	}{
		{"the author", privateAuthor, seenByTheAuthor},
		{"another person", privateReader, seenByEveryone},
		{"a caller who proves nobody", model.Actor{}, seenByEveryone},
	}
	names := map[string]string{}
	want := make([][]string, len(readers))
	expect := func(name, kind, id string, via model.ReferenceVia, audience linkAudience) {
		names[kind+" "+id] = name
		if audience == seenByNobody {
			return
		}
		for at, reader := range readers {
			if audience <= reader.sees {
				want[at] = append(want[at], name+" via "+via.Kind+" "+via.ID)
			}
		}
	}
	blockLink := func(kind ItemKind, issue string, target ownBlockTarget) (id, node string) {
		id = item(kind, issue)
		node = itemBlock(kind, id, "b1", 0, false)
		if _, err := tx.Exec(ctx, `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
			values ($1, $2::uuid, 'b1', 'mentions', $3, $4, now())`, string(kind), id, graphstore.StoredLinkKind(target.kind), target.node); err != nil {
			t.Fatalf("link the %s %s to %s: %v", kind, id, target.name, err)
		}
		return id, node
	}

	for number, target := range targets {
		slug := "citing-" + string(rune('a'+number))
		document, documentKey := createReferenceArtifact(t, tx, "", "CITE", slug)
		insertDocumentBlock(t, tx, document, "c1", documentKey+"#c1")
		insertHiddenFixtureBlockLink(t, tx, document, "c1", target.kind, target.node)
		expect("a document's link to "+target.name, "artifact", document, target.via, target.audience)
		for _, kind := range []ItemKind{ItemAsk, ItemComment} {
			id, _ := blockLink(kind, "CITE-1", target)
			expect("the "+string(kind)+"'s link to "+target.name, string(kind), id, target.via, target.audience)
		}
		plain := item(ItemComment, "CITE-1")
		insertReference(t, tx, "comment", plain, target.kind, target.node)
		expect("a comment's stored mention of "+target.name, "comment", plain, target.via, target.audience)

		hidden, hiddenNode := blockLink(ItemComment, "CITE-1", target)
		reserveForAuthor(t, tx, ItemComment.BlockKind(), hiddenNode)
		expect("a reserved block's link to "+target.name, "comment", hidden, target.via, max(target.audience, seenByTheAuthor))
		reserved, _ := blockLink(ItemComment, "CITE-1", target)
		reserveForAuthor(t, tx, "comment", reserved)
		expect("a reserved comment's link to "+target.name, "comment", reserved, target.via, max(target.audience, seenByTheAuthor))
		own, _ := blockLink(ItemComment, "CORE-1", target)
		expect("the issue's own link to "+target.name, "comment", own, target.via, seenByNobody)

		moved := item(ItemMessage, "CITE-1")
		insertReference(t, tx, "message", moved, target.kind, target.node)
		insertReference(t, tx, "comment", moved, target.kind, target.node)
		expect("a former message's mention of "+target.name, "comment", moved, target.via, target.audience)
		dropped := item(ItemMessage, "CITE-1")
		insertReference(t, tx, "message", dropped, target.kind, target.node)
		expect("a mention that a former message's comment no longer holds of "+target.name, "comment", dropped, target.via, seenByNobody)
		ownMoved := item(ItemMessage, "CORE-1")
		insertReference(t, tx, "message", ownMoved, target.kind, target.node)
		insertReference(t, tx, "comment", ownMoved, target.kind, target.node)
		expect("the issue's own former message's mention of "+target.name, "comment", ownMoved, target.via, seenByNobody)
	}

	for at, reader := range readers {
		var got []string
		for _, row := range referencesOf(t, tx, reader.who).LinkedFrom {
			got = append(got, names[row.Node.Kind+" "+row.Node.ID]+" via "+row.Via.Kind+" "+row.Via.ID)
		}
		slices.Sort(got)
		slices.Sort(want[at])
		for _, row := range got {
			if !slices.Contains(want[at], row) {
				t.Errorf("%s is shown %s, which that reader may not see", reader.name, row)
			}
		}
		for _, row := range want[at] {
			if !slices.Contains(got, row) {
				t.Errorf("%s is not shown %s", reader.name, row)
			}
		}
		if len(got) != len(want[at]) {
			t.Errorf("%s is shown %d linking nodes, want %d", reader.name, len(got), len(want[at]))
		}
	}
}
