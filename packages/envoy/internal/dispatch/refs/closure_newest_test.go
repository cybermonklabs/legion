package refs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestNewestClosureLinksListsTheLinksOfClosureLinksInOneClosure holds the read that dates each node
// to the rows ClosureLinks answers: for each reader of the access fixture, held and not, and for
// an issue of each project and the fixture's own, its links out and in are ClosureLinks' of both
// directions, row for row and unnamed until Name names them as ClosureLinks' are named. It reads
// them in one closure: one statement of the links out and one of the links in.
func TestNewestClosureLinksListsTheLinksOfClosureLinksInOneClosure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedStatementAccess(t, ctx, database.Pool)
	linkToOwnBlocks(t, ctx, database.Pool, "PRIV-1", "PRIV")
	linkToOwnBlocks(t, ctx, database.Pool, "PUB-2", "PUB")
	listed := 0
	for _, issue := range []string{accessIssue, "PRIV-1", "PUB-2"} {
		for _, reader := range statementReaders {
			plain, err := ClosureLinks(ctx, database.Pool, reader.who, issue, text.Origins{})
			if err != nil {
				t.Fatalf("ClosureLinks of %s for %s: %v", issue, reader.name, err)
			}
			recorder := &statementRecorder{Queryer: database.Pool}
			newest, err := NewestClosureLinks(ctx, recorder, reader.who, issue, text.Origins{})
			if err != nil {
				t.Fatalf("NewestClosureLinks of %s for %s: %v", issue, reader.name, err)
			}
			for _, list := range []struct {
				name        string
				got, closed []model.ReferenceLink
			}{{"links", newest.Links, plain.Links}, {"linked_from", newest.LinkedFrom, plain.LinkedFrom}} {
				if !reflect.DeepEqual(list.got, list.closed) {
					t.Errorf("NewestClosureLinks of %s for %s answers its %s\n%+v\nwant ClosureLinks'\n%+v", issue, reader.name, list.name, list.got, list.closed)
					continue
				}
				named, want := slices.Clone(list.got), slices.Clone(list.closed)
				newest.Name(named)
				plain.Name(want)
				if !reflect.DeepEqual(named, want) {
					t.Errorf("NewestClosureLinks of %s for %s names its %s\n%+v\nwant\n%+v", issue, reader.name, list.name, named, want)
				}
				listed += len(list.got)
			}
			out, in := 0, 0
			for _, statement := range recorder.statements {
				if !strings.HasPrefix(statement.sql, ClosureTag) {
					continue
				}
				if strings.Contains(statement.sql, "sources (kind, id)") {
					out++
				}
				if strings.Contains(statement.sql, "targets (kind, id)") {
					in++
				}
			}
			if out != 1 || in != 1 {
				t.Errorf("NewestClosureLinks of %s for %s sent %d statements of the links out and %d of the links in, want one of each", issue, reader.name, out, in)
			}
		}
	}
	if listed == 0 {
		t.Fatal("no read lists a row, so none is compared")
	}
}

// TestNewestFirstOrdersNodesByTheNewestOfTheLinksTheirRowMerges dates each node of an issue's
// references by the newest created_at among every link its row merges, whatever table holds the
// link, whatever its kind, and wherever the read maps it to its node: out, a document reached by a
// mention and by a pointer from a block, an issue reached by its own address and by a retired
// document's, and an issue reached by a comment and by a block of an ask; in, a comment that cites
// the issue and its document, an issue whose two retired documents cite it, and a document whose
// blocks cite the issue by its key and a block of its document by that block's range. Each node's
// oldest link is older than a node listed after it, so a read that dated a node by its oldest
// link, or by one link alone, would list it later. Nodes of one time are listed by kind, then id.
func TestNewestFirstOrdersNodesByTheNewestOfTheLinksTheirRowMerges(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	at := func(minute int) time.Time { return time.Date(2026, time.January, 1, 0, minute, 0, 0, time.UTC) }
	link := func(fromKind, fromID, toKind, toID string, minute int) {
		t.Helper()
		execFixture(t, tx, fmt.Sprintf("link %s %s to %s %s", fromKind, fromID, toKind, toID), `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ($1, $2, $3, $4, 'mentions', $5)`,
			fromKind, fromID, toKind, toID, at(minute))
	}
	blockLink := func(document, block, from, toKind, toID, kind string, minute int) {
		t.Helper()
		execFixture(t, tx, fmt.Sprintf("link %s to %s %s", from, toKind, toID), `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
			values ($1::uuid, $2, $3, $4, $5, $6, 1, $7)`, document, block, from, toKind, toID, kind, at(minute))
	}
	for _, project := range []string{"OTHER", "ZED"} {
		createReferenceProject(t, tx, project)
		createReferenceIssue(t, tx, project+"-1", project)
	}
	execFixture(t, tx, "create CORE-2", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-2', 'CORE', 2, 'Retired its documents', '{"kind":"user","id":"alice"}', 'V')`)
	retired := func(slug string) (string, string) {
		t.Helper()
		var id, refKey string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('CORE-2', 'CORE', $1, $1, 'doc', false, '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, slug).Scan(&id, &refKey); err != nil {
			t.Fatalf("create the retired document %s: %v", slug, err)
		}
		execFixture(t, tx, "retire "+slug, `insert into artifact_retirements (artifact_id) values ($1::uuid)`, id)
		return id, refKey
	}
	decisions, decisionsKey := retired(RetiredDecisionsSlug)
	notes, _ := retired("notes")
	own, ownKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "own")
	insertDocumentBlock(t, tx, own, "b1", ownKey+"#b1")
	other, otherKey := createReferenceArtifact(t, tx, "OTHER-1", "OTHER", "other")
	insertDocumentBlock(t, tx, other, "b1", otherKey+"#b1")
	first, second := createReferenceComment(t, tx, "CORE-1"), createReferenceComment(t, tx, "CORE-1")
	tied := []string{"comment " + createReferenceComment(t, tx, "ZED-1"), "comment " + createReferenceComment(t, tx, "ZED-1")}
	slices.Sort(tied)
	ask := "5e0c7d1a-2b3c-4d5e-8f90-a1b2c3d4e5f8"
	insertItemWithID(t, tx, ItemAsk, ask, "CORE-1")
	tables, err := ItemAsk.tables()
	if err != nil {
		t.Fatal(err)
	}
	askBlock := itemBlockNodeID(ItemAsk, ask, "b1")
	execFixture(t, tx, "index the ask's block", `
		insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
		values ($1::uuid, 'b1', $2, 0, 'paragraph', 'sha', 'cites', 1, now())`, ask, askBlock)
	execFixture(t, tx, "link the ask's block to OTHER-1", `
		insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind, created_at)
		values ($1::uuid, 'b1', $2, 'issue', 'OTHER-1', 'mentions', $3)`, ask, askBlock, at(3))

	link("comment", first, "artifact", otherKey, 1)
	blockLink(own, "b1", ownKey+"#b1", "block", otherKey+"#b1", "serves", 5)
	link("comment", first, "issue", "CORE-2", 2)
	link("comment", second, "artifact", decisionsKey, 6)
	link("comment", second, "issue", "OTHER-1", 0)
	for _, node := range tied {
		link("comment", first, "comment", strings.TrimPrefix(node, "comment "), 0)
	}
	link("comment", first, "issue", "ZED-1", 0)

	citing, sentinel := createReferenceComment(t, tx, "OTHER-1"), createReferenceComment(t, tx, "OTHER-1")
	link("comment", citing, "issue", "CORE-1", 7)
	link("comment", citing, "artifact", ownKey, 12)
	link("artifact", decisions, "issue", "CORE-1", 8)
	link("artifact", notes, "issue", "CORE-1", 13)
	blockLink(other, "b2", otherKey+"#b2", "issue", "CORE-1", "mentions", 9)
	blockLink(other, "b3", otherKey+"#b3", "block", ownKey+"#b1", "mentions", 14)
	link("comment", sentinel, "issue", "CORE-1", 10)

	read, err := NewestClosureLinks(ctx, tx, model.ServerReader, "CORE-1", text.Origins{})
	if err != nil {
		t.Fatalf("NewestClosureLinks of CORE-1: %v", err)
	}
	nodes := func(links []model.ReferenceLink) []string {
		listed := make([]string, len(links))
		for index, link := range links {
			listed[index] = link.Node.Kind + " " + link.Node.ID
		}
		return listed
	}
	for _, list := range []struct {
		name      string
		direction Directions
		links     []model.ReferenceLink
		want      []string
	}{
		{"out", LinksOut, read.Links, slices.Concat([]string{"issue CORE-2", "artifact " + other, "issue OTHER-1"}, tied, []string{"issue ZED-1"})},
		{"in", LinksIn, read.LinkedFrom, []string{"artifact " + other, "issue CORE-2", "comment " + citing, "comment " + sentinel}},
	} {
		ordered := slices.Clone(list.links)
		read.NewestFirst(list.direction, ordered)
		if got := nodes(ordered); !slices.Equal(got, list.want) {
			t.Errorf("the links %s newest first are\n\t%v\nwant\n\t%v", list.name, got, list.want)
		}
	}
	for _, row := range read.Links {
		if row.Node.ID == other && !slices.Equal(row.Kinds, []string{"mentions", "serves"}) {
			t.Errorf("the document out is listed with the kinds %v, want its mention and its pointer merged", row.Kinds)
		}
	}
}
