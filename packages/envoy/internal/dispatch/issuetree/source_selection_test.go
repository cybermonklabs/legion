package issuetree

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refsindex"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type selectionDocument struct{ id, ref string }

type selectionBlock struct{ id, kind, text string }

func selectionFixture(t *testing.T, database *store.Store) (pgx.Tx, *StoreSource) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("roll the row's fixture back: %v", err)
		}
	})
	selectionExec(t, tx, `insert into projects (key,name,default_assignee) values ('TREE','Source selection','alice')`)
	selectionExec(t, tx, `insert into issues (key,project_key,number,title,created_by,rank)
		values ('TREE-1','TREE',1,'Source selection','{"kind":"user","id":"alice"}','a')`)
	return tx, NewStoreSource(tx, "TREE-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
}

func selectionExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func selectionDoc(t *testing.T, tx pgx.Tx, slug, role string, primary bool) selectionDocument {
	t.Helper()
	var doc selectionDocument
	if err := tx.QueryRow(t.Context(), `insert into artifacts (issue_key,project_key,slug,name,kind,is_primary,role,created_by)
		values ('TREE-1','TREE',$1,$1,'doc',$2,nullif($3,''),'{"kind":"user","id":"alice"}')
		returning id::text,ref_key`, slug, primary, role).Scan(&doc.id, &doc.ref); err != nil {
		t.Fatal(err)
	}
	return doc
}

func selectionIndex(t *testing.T, tx pgx.Tx, doc selectionDocument, blocks ...selectionBlock) {
	t.Helper()
	var markdown strings.Builder
	indexed := make([]pmdoc.BlockOffset, len(blocks))
	for i, block := range blocks {
		from := markdown.Len()
		markdown.WriteString(block.text)
		indexed[i] = pmdoc.BlockOffset{ID: block.id, Type: block.kind, From: from, To: markdown.Len()}
	}
	selectionIndexDocument(t, tx, doc, markdown.String(), indexed)
}

func selectionIndexDocument(t *testing.T, tx pgx.Tx, doc selectionDocument, markdown string, indexed []pmdoc.BlockOffset) {
	t.Helper()
	var at time.Time
	if err := tx.QueryRow(t.Context(), `insert into artifact_versions (artifact_id,number,markdown,authors)
		values ($1,1,$2,'[{"kind":"user","id":"alice"}]') returning created_at`, doc.id, markdown).Scan(&at); err != nil {
		t.Fatal(err)
	}
	_, won, stated, err := refsindex.IndexBlocks(t.Context(), tx, versions.HeadForm, doc.id, 1, at, markdown, indexed,
		nil, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil || !won {
		t.Fatalf("index the selection document (won %t): %v", won, err)
	}
	if err := graphstore.Caused(t.Context(), tx, stated, graphstore.NoEvent); err != nil {
		t.Fatal(err)
	}
}

func selectionServes(t *testing.T, tx pgx.Tx, doc selectionDocument, block, target string) {
	t.Helper()
	selectionExec(t, tx, `insert into block_refs (artifact_id,block_id,from_node,to_kind,to_id,kind,created_version,to_types)
		values ($1,$2,$3,'block',$4,'serves',1,array['requirement'])`, doc.id, block, doc.ref+"#"+block, target)
	selectionExec(t, tx, `insert into text_links (from_kind,from_id,block_id,kind,to_kind,to_id,created_at,created_version)
		values ('artifact',$1::uuid,$2,'serves','block',$3,now(),1)`, doc.id, block, target)
}

func selectionReread(source *StoreSource) *StoreSource {
	reread := *source
	reread.placed = map[branchOwner]bool{}
	return &reread
}

func selectionChildren(t *testing.T, source *StoreSource, parent Position, want ...string) {
	t.Helper()
	source = selectionReread(source)
	var got []string
	for page := 0; ; page++ {
		if page > len(want) {
			t.Fatalf("%s %s did not finish its child cursor", parent.Kind, parent.ID)
		}
		sets, err := source.Children(t.Context(), []Position{parent}, 1)
		if err != nil {
			t.Fatalf("read %s %s: %v", parent.Kind, parent.ID, err)
		}
		if len(sets) != 1 {
			t.Fatalf("read %s %s returned %d sets, want one", parent.Kind, parent.ID, len(sets))
		}
		set := sets[0]
		if set.Total != len(want) || set.Remaining != len(want)-len(got) || len(set.Rows) != min(1, set.Remaining) {
			t.Fatalf("%s %s after %d children: total=%d remaining=%d rows=%d, want total=%d remaining=%d",
				parent.Kind, parent.ID, len(got), set.Total, set.Remaining, len(set.Rows), len(want), len(want)-len(got))
		}
		if len(set.Rows) == 0 {
			break
		}
		child := set.Rows[0]
		if slices.Contains(got, child.Node.ID) || child.Order <= parent.After {
			t.Fatalf("%s %s repeated or did not advance past %q: %+v", parent.Kind, parent.ID, parent.After, child)
		}
		if child.Node.Parent == nil || child.Node.Parent.Kind != parent.Kind || child.Node.Parent.ID != parent.ID {
			t.Fatalf("child %s has parent %+v, want %s %s", child.Node.ID, child.Node.Parent, parent.Kind, parent.ID)
		}
		got = append(got, child.Node.ID)
		parent.After = child.Order
	}
	slices.Sort(got)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s %s children = %v, want %v", parent.Kind, parent.ID, got, want)
	}
}

func selectionPage(t *testing.T, source *StoreSource) displaymodel.IssueTreeRead {
	t.Helper()
	source = selectionReread(source)
	root := displaymodel.IssueTreeNode{Kind: "issue", ID: "TREE-1", Text: "Source selection"}
	page, err := Page(t.Context(), unprepared{source}, Position{Kind: root.Kind, ID: root.ID}, &root,
		displaymodel.IssueTreeRead{Issue: root.ID}, func(p Position) *string { return &p.After }, MaxChildren)
	if err != nil {
		t.Fatalf("walk the database source: %v", err)
	}
	return page
}

func TestStoreSourceCheckParentSelection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, document := range []struct{ name, slug, role string }{
		{"ordinary", "notes-md", ""},
		{"role", "verification-md", "verification"},
	} {
		for _, serving := range []struct {
			name       string
			targets    []string
			hideSecond bool
			underNeed  bool
		}{
			{name: "one", targets: []string{"need-a"}, underNeed: true},
			{name: "none"},
			{name: "two", targets: []string{"need-a", "need-b"}},
			{name: "one-visible", targets: []string{"need-a", "need-b"}, hideSecond: true, underNeed: true},
			{name: "only-hidden", targets: []string{"need-b"}, hideSecond: true},
		} {
			t.Run(document.name+"/"+serving.name, func(t *testing.T) {
				tx, source := selectionFixture(t, database)
				spec := selectionDoc(t, tx, "spec", "", true)
				selectionIndex(t, tx, spec,
					selectionBlock{"need-a", "requirement", "First visible requirement.\n"},
					selectionBlock{"need-b", "requirement", "Second requirement.\n"})
				doc := selectionDoc(t, tx, document.slug, document.role, false)
				selectionIndex(t, tx, doc,
					selectionBlock{"check-a", "check", "First check.\n"},
					selectionBlock{"check-b", "check", "Second check.\n"})
				for _, block := range []string{"check-a", "check-b"} {
					for _, target := range serving.targets {
						selectionServes(t, tx, doc, block, spec.ref+"#"+target)
					}
				}
				if serving.hideSecond {
					selectionExec(t, tx, `update graph_nodes set visibility='author',made_by='{"kind":"user","id":"bob"}'
						where kind='block' and id=$1`, spec.ref+"#need-b")
				}
				checks := []string{doc.ref + "#check-a", doc.ref + "#check-b"}
				rootChildren := []string{spec.ref + "#need-a"}
				if !serving.hideSecond {
					rootChildren = append(rootChildren, spec.ref+"#need-b")
				}
				var requirementChildren, artifactChildren []string
				if document.name == "ordinary" {
					rootChildren = append(rootChildren, doc.ref)
				}
				if serving.underNeed {
					requirementChildren = checks
				} else if document.name == "ordinary" {
					artifactChildren = checks
				} else {
					rootChildren = append(rootChildren, checks...)
				}
				page := selectionPage(t, source)
				wantNodes := 5
				if document.name == "ordinary" {
					wantNodes++
				}
				if serving.hideSecond {
					wantNodes--
				}
				if len(page.Nodes) != wantNodes || page.Cursor != nil || page.Remaining != nil || page.Nodes[0].ChildCount != len(rootChildren) {
					t.Fatalf("full page nodes=%d root count=%d cursor=%v remaining=%v, want nodes=%d root count=%d and no continuation",
						len(page.Nodes), page.Nodes[0].ChildCount, page.Cursor, page.Remaining, wantNodes, len(rootChildren))
				}
				selectionChildren(t, source, Position{Kind: "issue", ID: "TREE-1"}, rootChildren...)
				selectionChildren(t, source, Position{Kind: "block", ID: spec.ref + "#need-a"}, requirementChildren...)
				if !serving.hideSecond {
					selectionChildren(t, source, Position{Kind: "block", ID: spec.ref + "#need-b"})
				}
				if document.name == "ordinary" {
					selectionChildren(t, source, Position{Kind: "artifact", ID: doc.ref}, artifactChildren...)
				}
			})
		}
	}
}

func TestStoreSourceCheckParentMustBeReachable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, fixture := range []struct {
		name, outer, inner string
		hidden             bool
		reachable          bool
	}{
		{name: "typed", outer: "callout", reachable: true},
		{name: "quote", outer: "blockquote"},
		{name: "list", outer: "bullet_list"},
		{name: "typed-under-quote", outer: "blockquote", inner: "callout"},
		{name: "hidden-typed", outer: "callout", hidden: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			tx, source := selectionFixture(t, database)
			spec := selectionDoc(t, tx, "spec", "", true)
			const markdown = "Outer container.\nInner container.\nRequirement.\n"
			blocks := []pmdoc.BlockOffset{
				{ID: "outer", Type: fixture.outer, From: 0, To: len(markdown)},
			}
			if fixture.inner != "" {
				blocks = append(blocks, pmdoc.BlockOffset{
					ID: "inner", Type: fixture.inner, From: len("Outer container.\n"), To: len(markdown),
				})
			}
			blocks = append(blocks, pmdoc.BlockOffset{
				ID: "need", Type: "requirement", From: len("Outer container.\nInner container.\n"), To: len(markdown),
			})
			selectionIndexDocument(t, tx, spec, markdown, blocks)
			if fixture.hidden {
				selectionExec(t, tx, `update graph_nodes set visibility='author',made_by='{"kind":"user","id":"bob"}'
					where kind='block' and id=$1`, spec.ref+"#outer")
			}
			doc := selectionDoc(t, tx, "notes-md", "", false)
			selectionIndex(t, tx, doc, selectionBlock{"proof", "check", "The check.\n"})
			check := doc.ref + "#proof"
			selectionServes(t, tx, doc, "proof", spec.ref+"#need")
			rootChildren := []string{doc.ref}
			if fixture.reachable {
				rootChildren = append(rootChildren, spec.ref+"#outer")
				selectionChildren(t, source, Position{Kind: "block", ID: spec.ref + "#outer"}, spec.ref+"#need")
				selectionChildren(t, source, Position{Kind: "block", ID: spec.ref + "#need"}, check)
				selectionChildren(t, source, Position{Kind: "artifact", ID: doc.ref})
			} else {
				selectionChildren(t, source, Position{Kind: "artifact", ID: doc.ref}, check)
				selectionChildren(t, source, Position{Kind: "block", ID: spec.ref + "#need"})
			}
			selectionChildren(t, source, Position{Kind: "issue", ID: "TREE-1"}, rootChildren...)
			page := selectionPage(t, source)
			count := 0
			for _, node := range page.Nodes {
				if node.ID != check {
					continue
				}
				count++
				parentKind, parentID := "artifact", doc.ref
				if fixture.reachable {
					parentKind, parentID = "block", spec.ref+"#need"
				}
				if node.Parent == nil || node.Parent.Kind != parentKind || node.Parent.ID != parentID {
					t.Errorf("check parent = %+v, want %s %s", node.Parent, parentKind, parentID)
				}
			}
			if count != 1 || page.Nodes[0].ChildCount != len(rootChildren) || page.Cursor != nil || page.Remaining != nil {
				t.Fatalf("check placements=%d root count=%d cursor=%v remaining=%v, want one check and %d root children without continuation",
					count, page.Nodes[0].ChildCount, page.Cursor, page.Remaining, len(rootChildren))
			}
		})
	}
}

func TestStoreSourceSkipsUnprojectableBlocks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, role := range []string{"", "verification"} {
		t.Run(fmt.Sprintf("role=%q", role), func(t *testing.T) {
			tx, source := selectionFixture(t, database)
			spec := selectionDoc(t, tx, "spec", "", true)
			selectionIndex(t, tx, spec, selectionBlock{"need", "requirement", "Visible requirement.\n"})
			doc := selectionDoc(t, tx, strings.Repeat("d", 2600-len("TREE-1/")), role, false)
			selectionIndex(t, tx, doc,
				selectionBlock{"x", "callout", "A short callout.\n"},
				selectionBlock{"c", "check", "A short check.\n"})
			selectionServes(t, tx, doc, "c", spec.ref+"#need")
			var unplaced int
			if err := tx.QueryRow(t.Context(), `select count(*) from document_blocks
				where artifact_id=$1 and position is null and node_kind is null`, doc.id).Scan(&unplaced); err != nil {
				t.Fatal(err)
			}
			if len(doc.ref) != 2600 || unplaced != 2 {
				t.Fatalf("long reference has %d bytes and %d unplaced rows, want 2600 and 2", len(doc.ref), unplaced)
			}
			page := selectionPage(t, source)
			wantRoot := []string{spec.ref + "#need"}
			if role == "" {
				wantRoot = append(wantRoot, doc.ref)
			}
			if len(page.Nodes) != len(wantRoot)+1 || page.Nodes[0].ChildCount != len(wantRoot) {
				t.Fatalf("unprojectable blocks changed page membership or counts: %+v", page.Nodes)
			}
			selectionChildren(t, source, Position{Kind: "issue", ID: "TREE-1"}, wantRoot...)
			selectionChildren(t, source, Position{Kind: "artifact", ID: doc.ref})
			selectionChildren(t, source, Position{Kind: "block", ID: spec.ref + "#need"})
			_, documents, err := source.Documents(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if role == "" {
				if len(documents) != 1 || documents[0].ArtifactID != doc.id || documents[0].BlockCount != 2 {
					t.Fatalf("the document's metadata = %+v, want the two blocks its own read lists", documents)
				}
			} else if len(documents) != 0 {
				t.Fatalf("a role document appeared as an ordinary document: %+v", documents)
			}
			branch, err := source.ResolveBranch(t.Context(), doc.ref)
			if err != nil || branch.Kind != "artifact" || branch.ID != doc.ref {
				t.Fatalf("long document reference no longer resolves: kind=%s id bytes=%d err=%v", branch.Kind, len(branch.ID), err)
			}
			branch, err = source.ResolveBranch(t.Context(), doc.ref+"#x")
			if err != nil || branch.Kind != "block" || branch.ID != doc.ref+"#x" {
				t.Fatalf("long block reference no longer resolves: kind=%s id bytes=%d err=%v", branch.Kind, len(branch.ID), err)
			}
			selectionChildren(t, source, branch)
			direct, err := Page(t.Context(), unprepared{source}, branch, nil, displaymodel.IssueTreeRead{},
				func(p Position) *string { return &p.After }, MaxChildren)
			if err != nil || len(direct.Nodes) != 0 || direct.Cursor != nil || direct.Remaining != nil {
				t.Fatalf("long block branch = %+v, err=%v, want an empty page without refusal", direct, err)
			}
		})
	}
}

func TestStoreSourceBlockAddressEligibilityUsesBytes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tx, source := selectionFixture(t, database)
	doc := selectionDoc(t, tx, strings.Repeat("d", 1022-len("TREE-1/")), "", false)
	selectionIndex(t, tx, doc,
		selectionBlock{"x", "callout", "At the address bound.\n"},
		selectionBlock{"xx", "callout", "Past the address bound.\n"},
		selectionBlock{"é", "callout", "Past the byte bound, not the character bound.\n"})
	page := selectionPage(t, source)
	if len(page.Nodes) != 3 || page.Nodes[1].ID != doc.ref || page.Nodes[1].ChildCount != 1 || page.Nodes[2].ID != doc.ref+"#x" {
		t.Fatalf("address byte eligibility gave nodes %+v, want issue, document and its one 1024-byte block", page.Nodes)
	}
	selectionChildren(t, source, Position{Kind: "artifact", ID: doc.ref}, doc.ref+"#x")
	_, documents, err := source.Documents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(documents) != 1 || documents[0].BlockCount != 3 {
		t.Fatalf("the document's metadata = %+v, want the three blocks its own read lists", documents)
	}
}

func TestStoreSourceRefusesPendingDocumentOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, pending := range []struct{ name, sql string }{
		{"position", `update document_blocks set position=null where artifact_id=$1`},
		{"missing-index", `delete from document_block_versions where artifact_id=$1`},
	} {
		t.Run(pending.name, func(t *testing.T) {
			tx, source := selectionFixture(t, database)
			doc := selectionDoc(t, tx, "notes-md", "", false)
			selectionIndex(t, tx, doc, selectionBlock{"pending", "check", "The index must finish.\n"})
			selectionExec(t, tx, pending.sql, doc.id)
			_, err := source.Children(t.Context(), []Position{{Kind: "artifact", ID: doc.ref}}, MaxChildren)
			if !errors.Is(err, ErrDocumentOrderOwed) {
				t.Errorf("source reads a genuinely pending %s as %v, want ErrDocumentOrderOwed", pending.name, err)
			}
			root := displaymodel.IssueTreeNode{Kind: "issue", ID: "TREE-1"}
			_, err = Page(t.Context(), unprepared{source}, Position{Kind: root.Kind, ID: root.ID}, &root,
				displaymodel.IssueTreeRead{}, func(p Position) *string { return &p.After }, MaxChildren)
			if !errors.Is(err, ErrDocumentOrderOwed) {
				t.Errorf("Page reads a genuinely pending %s as %v, want ErrDocumentOrderOwed", pending.name, err)
			}
		})
	}
}

func TestStoreSourceReadsBlockTextAtIndexedVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const first, second = "The indexed text.\n", "Text after the indexed version."
	for _, index := range []struct {
		name, sql, text string
		version         int
	}{
		{"indexed", `select $1::uuid`, first, 1},
		{"owed to a pass", `update document_block_versions set version=null where artifact_id=$1`, first, 1},
		{"owed to a pass that wrote the block", `with written as (update document_blocks set changed_version=2 where artifact_id=$1)
			update document_block_versions set version=null where artifact_id=$1`, second, 2},
	} {
		t.Run(index.name, func(t *testing.T) {
			tx, source := selectionFixture(t, database)
			doc := selectionDoc(t, tx, "spec", "", true)
			selectionIndex(t, tx, doc, selectionBlock{"need", "requirement", first})
			selectionExec(t, tx, `insert into document_block_texts (artifact_id,block_id,version,kept_text)
				values ($1,'need',2,$2)`, doc.id, second)
			selectionExec(t, tx, index.sql, doc.id)
			sets, err := source.Children(t.Context(), []Position{{Kind: "issue", ID: "TREE-1"}}, MaxChildren)
			if err != nil {
				t.Fatal(err)
			}
			if len(sets) != 1 || len(sets[0].Rows) != 1 || sets[0].Rows[0].Node.Text != index.text ||
				sets[0].Rows[0].Node.Document.TextVersion != index.version {
				t.Fatalf("source reads %+v, want the block with the text %q of version %d", sets, index.text, index.version)
			}
			page := selectionPage(t, source)
			if len(page.Nodes) != 2 || page.Nodes[1].Text != index.text {
				t.Fatalf("Page reads %+v, want the block with the text %q", page.Nodes, index.text)
			}
		})
	}
}

func selectionOwnedNodes(t *testing.T, tx pgx.Tx, owner Position) (Position, Position) {
	t.Helper()
	selectionExec(t, tx, `insert into graph_nodes
		(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
		values ('lens','selection-lens','lens','project','live','{}','2026-12-01','{"kind":"user","id":"alice"}',0,'TREE'),
			('risk','selection-risk','risk','project','live','{"heading":"Owned risk"}','2026-12-01','{"kind":"user","id":"alice"}',0,'TREE'),
			('constraint','selection-control','constraint','project','live','{"standard":"Visible control"}','2026-12-01','{"kind":"user","id":"alice"}',0,'TREE')`)
	selectionExec(t, tx, `insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		values ('lens','selection-lens','part_of',$1,$2,'2026-12-01','{"kind":"user","id":"alice"}',0,true),
			('risk','selection-risk','part_of','lens','selection-lens','2026-12-01','{"kind":"user","id":"alice"}',0,true),
			('constraint','selection-control','part_of','issue','TREE-1','2026-12-01','{"kind":"user","id":"alice"}',0,true)`,
		owner.Kind, owner.ID)
	return Position{Kind: "lens", ID: "selection-lens"}, Position{Kind: "risk", ID: "selection-risk"}
}

func selectionBranch(t *testing.T, source *StoreSource, at Position, visible bool) {
	t.Helper()
	got, err := source.ResolveBranch(t.Context(), at.ID)
	if err != nil {
		t.Fatalf("resolve %s %s: %v", at.Kind, at.ID, err)
	}
	want := Position{}
	if visible {
		want = at
	}
	if got != want {
		t.Errorf("resolve %s %s = %+v, want %+v", at.Kind, at.ID, got, want)
	}
}

// TestStoreSourceRelationalOwnerBranches places a node on an owner of each kind. The owner message is
// a post of an older build, which also placed its node on that name: both read as the post's comment.
func TestStoreSourceRelationalOwnerBranches(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, kind := range []string{"artifact", "block", "comment", "ask", "message"} {
		t.Run(kind, func(t *testing.T) {
			tx, source := selectionFixture(t, database)
			owner := Position{Kind: kind}
			root := Position{Kind: "issue", ID: "TREE-1"}
			var document selectionDocument
			switch kind {
			case "artifact", "block":
				document = selectionDoc(t, tx, "notes-md", "", false)
				owner.ID = document.ref
				if kind == "block" {
					selectionIndex(t, tx, document, selectionBlock{"owner", "callout", "A visible owner.\n"})
					owner.ID += "#owner"
				}
			case "comment":
				owner.ID = "00000000-0000-4000-8000-000000000001"
				selectionExec(t, tx, `insert into comments (id,issue_key,author,body)
					values ($1,'TREE-1','{"kind":"user","id":"alice"}','Visible comment')`, owner.ID)
			case "ask":
				owner.ID = "00000000-0000-4000-8000-000000000002"
				selectionExec(t, tx, `insert into asks (id,issue_key,author,question)
					values ($1,'TREE-1','{"kind":"user","id":"alice"}','Visible question?')`, owner.ID)
			case "message":
				owner = Position{Kind: "comment", ID: "00000000-0000-4000-8000-000000000003"}
				selectionExec(t, tx, `insert into comments (id,issue_key,author,body,moved)
					values ($1,'TREE-1','{"kind":"user","id":"alice"}','Visible message',true)`, owner.ID)
			}
			lens, risk := selectionOwnedNodes(t, tx, Position{Kind: kind, ID: owner.ID})
			rootOwner := owner.ID
			if kind == "block" {
				rootOwner = document.ref
				selectionChildren(t, source, Position{Kind: "artifact", ID: document.ref}, owner.ID)
			}
			selectionChildren(t, source, root, rootOwner, "selection-control")
			selectionChildren(t, source, owner, lens.ID)
			selectionChildren(t, source, lens, risk.ID)
			selectionBranch(t, source, owner, true)
			selectionBranch(t, source, lens, true)
			selectionBranch(t, source, risk, true)
			page := selectionPage(t, source)
			for _, at := range []Position{owner, lens, risk} {
				count := 0
				for _, node := range page.Nodes {
					if node.Kind == at.Kind && node.ID == at.ID {
						count++
						wantChildren := 1
						if at == risk {
							wantChildren = 0
						}
						if node.ChildCount != wantChildren {
							t.Errorf("%s child count = %d, want %d", at.ID, node.ChildCount, wantChildren)
						}
					}
				}
				if count != 1 {
					t.Errorf("full tree contains %s %s %d times, want once", at.Kind, at.ID, count)
				}
			}
			if document.id != "" {
				selectionExec(t, tx, `update graph_nodes set attributes=jsonb_build_object('artifact_id',$1::text)
					where kind='lens' and id='selection-lens'`, document.id)
				selectionChildren(t, source, lens, risk.ID)
				selectionBranch(t, source, lens, true)
				selectionBranch(t, source, risk, true)
			}
			selectionExec(t, tx, `insert into graph_nodes
				(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
				values ($1,$2,$1,'author','live','{}','2026-12-01','{"kind":"user","id":"bob"}',0,'TREE')
				on conflict (kind,id) do update set visibility='author',made_by=excluded.made_by`, owner.Kind, owner.ID)
			selectionChildren(t, source, owner)
			selectionChildren(t, source, lens)
			selectionBranch(t, source, lens, false)
			selectionBranch(t, source, risk, false)
			selectionBranch(t, source, Position{Kind: "constraint", ID: "selection-control"}, true)
		})
	}
	for _, kind := range []string{"file", "image"} {
		t.Run(kind, func(t *testing.T) {
			tx, source := selectionFixture(t, database)
			owner := Position{Kind: "artifact"}
			if err := tx.QueryRow(t.Context(), `insert into artifacts (issue_key,project_key,slug,name,kind,created_by)
				values ('TREE-1','TREE','diagram-png','diagram.png',$1,'{"kind":"user","id":"alice"}') returning ref_key`, kind).Scan(&owner.ID); err != nil {
				t.Fatal(err)
			}
			lens, risk := selectionOwnedNodes(t, tx, owner)
			selectionChildren(t, source, owner, lens.ID)
			selectionChildren(t, source, lens, risk.ID)
			for _, at := range []Position{owner, lens, risk} {
				selectionBranch(t, source, at, true)
			}
			selectionChildren(t, source, Position{Kind: "issue", ID: "TREE-1"}, "selection-control")
		})
	}
	t.Run("untyped-block-parent", func(t *testing.T) {
		tx, source := selectionFixture(t, database)
		doc := selectionDoc(t, tx, "notes-md", "", false)
		const markdown = "Outer owner.\nInner owner.\n"
		selectionIndexDocument(t, tx, doc, markdown, []pmdoc.BlockOffset{
			{ID: "outer", Type: "blockquote", From: 0, To: len(markdown)},
			{ID: "owner", Type: "callout", From: len("Outer owner.\n"), To: len(markdown)},
		})
		outer := Position{Kind: "block", ID: doc.ref + "#outer"}
		owner := Position{Kind: "block", ID: doc.ref + "#owner"}
		lens, risk := selectionOwnedNodes(t, tx, owner)
		selectionChildren(t, source, outer, owner.ID)
		selectionChildren(t, source, owner, lens.ID)
		selectionChildren(t, source, lens, risk.ID)
		for _, at := range []Position{outer, owner, lens, risk} {
			selectionBranch(t, source, at, true)
		}
		selectionChildren(t, source, Position{Kind: "artifact", ID: doc.ref})
		page := selectionPage(t, source)
		if !slices.ContainsFunc(page.Nodes, func(node displaymodel.IssueTreeNode) bool {
			return node.Kind == "constraint" && node.ID == "selection-control"
		}) {
			t.Errorf("visible control disappeared: %+v", page.Nodes)
		}
		for _, node := range page.Nodes {
			if slices.Contains([]string{outer.ID, owner.ID, lens.ID, risk.ID}, node.ID) {
				t.Errorf("default projection exposes a descendant of an untyped container: %+v", node)
			}
		}
	})
}

func TestStoreSourceResolvesACheckpointOnlyInAReadableProject(t *testing.T) {
	t.Parallel()
	tx, _ := selectionFixture(t, storetest.Open(t))
	source := NewStoreSource(tx, "TREE-1", model.Actor{Kind: "user", ID: "alice"},
		model.Viewer{Person: "alice", Open: true, Sees: []string{"TREE"}})
	selectionExec(t, tx, `insert into projects (key,name,default_assignee) values ('OTHER','Other project','bob')`)
	doc := selectionDoc(t, tx, "notes-md", "", false)
	for _, project := range []string{"TREE", "OTHER"} {
		selectionExec(t, tx, `update artifacts set project_key=$2 where id=$1::uuid`, doc.id, project)
		if _, found, err := source.ResolveArtifactOrder(t.Context(), doc.id); err != nil || found != (project == "TREE") {
			t.Errorf("a checkpoint at a document of project %s: found=%t err=%v, want found=%t", project, found, err, project == "TREE")
		}
	}
}

func TestStoreSourceRelationalOwnerPrivacy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, fixture := range []struct {
		name, change string
		block        bool
		documentID   bool
	}{
		{name: "hidden-document", change: `update graph_nodes set visibility='author',made_by='{"kind":"user","id":"bob"}' where kind='artifact' and id=$1`},
		{name: "inaccessible-document", documentID: true, change: `update artifacts set project_key='OTHER' where id=$1::uuid`},
		{name: "different-issue", documentID: true, change: `update artifacts set issue_key='TREE-2' where id=$1::uuid`},
		{name: "retired-document", documentID: true, change: `insert into artifact_retirements (artifact_id) values ($1::uuid)`},
		{name: "deleted-document", documentID: true, change: `insert into artifact_deletions (artifact_id,deleted_at,deleted_by,delete_count) values ($1::uuid,'2026-12-02','{"kind":"user","id":"alice"}',1)`},
		{name: "absent-document", documentID: true, change: `delete from artifacts where id=$1::uuid`},
		{name: "hidden-block", block: true, change: `update graph_nodes set visibility='author',made_by='{"kind":"user","id":"bob"}' where kind='block' and id=$1||'#owner'`},
		{name: "hidden-block-parent", block: true, change: `update graph_nodes set visibility='author',made_by='{"kind":"user","id":"bob"}' where kind='block' and id=$1||'#outer'`},
		{name: "hidden-intermediate", change: `update graph_nodes set visibility='author',made_by='{"kind":"user","id":"bob"}' where kind='lens' and id='selection-lens'`},
		{name: "gone-intermediate", change: `update graph_nodes set state='gone' where kind='lens' and id='selection-lens'`},
		{name: "absent-intermediate", change: `delete from graph_nodes where kind='lens' and id='selection-lens'`},
		{name: "inaccessible-intermediate", change: `update graph_nodes set project_key='OTHER' where kind='lens' and id='selection-lens'`},
		{name: "retracted-placement", change: `insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted) values ('lens','selection-lens','part_of','artifact',$1,'2026-12-02','{"kind":"user","id":"alice"}',0,false)`},
		{name: "stale-document-row", change: `update graph_nodes set attributes='{"artifact_id":"00000000-0000-4000-8000-000000000099"}' where kind='lens' and id='selection-lens'`},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			tx, _ := selectionFixture(t, database)
			source := NewStoreSource(tx, "TREE-1", model.Actor{Kind: "user", ID: "alice"},
				model.Viewer{Person: "alice", Open: true, Sees: []string{"TREE"}})
			selectionExec(t, tx, `insert into projects (key,name,default_assignee) values ('OTHER','Other project','bob')`)
			selectionExec(t, tx, `insert into issues (key,project_key,number,title,created_by,rank)
				values ('TREE-2','TREE',2,'Other issue','{"kind":"user","id":"alice"}','b')`)
			doc := selectionDoc(t, tx, "notes-md", "", false)
			owner := Position{Kind: "artifact", ID: doc.ref}
			if fixture.block {
				const markdown = "Outer owner.\nInner owner.\n"
				selectionIndexDocument(t, tx, doc, markdown, []pmdoc.BlockOffset{
					{ID: "outer", Type: "callout", From: 0, To: len(markdown)},
					{ID: "owner", Type: "callout", From: len("Outer owner.\n"), To: len(markdown)},
				})
				owner = Position{Kind: "block", ID: doc.ref + "#owner"}
			}
			selectionExec(t, tx, `insert into graph_nodes
				(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
				values ('artifact',$1,'artifact','project','live','{}','2026-12-01','{"kind":"user","id":"alice"}',0,'TREE')
				on conflict (kind,id) do nothing`, doc.ref)
			lens, risk := selectionOwnedNodes(t, tx, owner)
			var args []any
			if strings.Contains(fixture.change, "$1") {
				id := doc.ref
				if fixture.documentID {
					id = doc.id
				}
				args = []any{id}
			}
			selectionExec(t, tx, fixture.change, args...)
			selectionChildren(t, source, lens)
			selectionChildren(t, source, owner)
			if fixture.block {
				selectionBranch(t, source, owner, false)
				control := selectionDoc(t, tx, "control-md", "", false)
				selectionIndex(t, tx, control, selectionBlock{"visible", "callout", "Visible block control.\n"})
				selectionBranch(t, source, Position{Kind: "block", ID: control.ref + "#visible"}, true)
			}
			selectionBranch(t, source, lens, false)
			selectionBranch(t, source, risk, false)
			selectionBranch(t, source, Position{Kind: "constraint", ID: "selection-control"}, true)
			page := selectionPage(t, source)
			if !slices.ContainsFunc(page.Nodes, func(node displaymodel.IssueTreeNode) bool {
				return node.Kind == "constraint" && node.ID == "selection-control"
			}) {
				t.Errorf("visible control disappeared: %+v", page.Nodes)
			}
			for _, node := range page.Nodes {
				if node.ID == lens.ID || node.ID == risk.ID {
					t.Errorf("issue-root tree exposes %s behind %s", node.ID, fixture.name)
				}
			}
		})
	}
}
