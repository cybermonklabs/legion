package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Fixed identities and times make the complete References comparable across isolated databases.
const closureReaderControlSQL = `
insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ('carol', 'full'), ('frank', 'restricted')
  on conflict (email) do update set member_kind = excluded.member_kind;
insert into projects (key, name, default_assignee) values
  ('CMP', 'Comparator public project', 'alice'), ('CMPHIDDEN', 'Comparator hidden project', 'alice');
update projects set owner = 'alice', visibility = 'private' where key = 'CMPHIDDEN';
insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at) values
  ('CMP-1', 'CMP', 1, 'Comparator target', '{"kind":"user","id":"alice"}', 'U', '2026-11-09T00:00:00Z', '2026-11-09T00:00:00Z'),
  ('CMP-2', 'CMP', 2, 'Comparator citing issue', '{"kind":"user","id":"alice"}', 'U', '2026-11-09T00:00:00Z', '2026-11-09T00:00:00Z'),
  ('CMPHIDDEN-1', 'CMPHIDDEN', 1, 'Comparator hidden parent', '{"kind":"user","id":"alice"}', 'U', '2026-11-09T00:00:00Z', '2026-11-09T00:00:00Z');
insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at) values
  ('c0710000-0000-4000-8000-000000000001', 'CMP-1', 'CMP', 'spec', 'Comparator spec', 'doc', true, '{"kind":"user","id":"alice"}', '2026-11-09T00:00:00Z'),
  ('c0710000-0000-4000-8000-000000000002', 'CMP-2', 'CMP', 'citing', 'Comparator citing document', 'doc', false, '{"kind":"user","id":"alice"}', '2026-11-09T00:00:00Z'),
  ('c0710000-0000-4000-8000-000000000003', 'CMPHIDDEN-1', 'CMPHIDDEN', 'hidden', 'Comparator hidden document', 'doc', false, '{"kind":"user","id":"alice"}', '2026-11-09T00:00:00Z');
insert into artifact_versions (artifact_id, number, authors, created_at)
  select id, 1, '[{"kind":"user","id":"alice"}]', '2026-11-09T00:00:00Z' from artifacts where project_key in ('CMP', 'CMPHIDDEN');
insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at) values
  ('c0710000-0000-4000-8000-000000000002', 'public', 'CMP-2/citing#public', 'paragraph', 'sha-public', 'A public citing block', 1, '2026-11-09T00:00:00Z', '2026-11-09T00:00:00Z'),
  ('c0710000-0000-4000-8000-000000000002', 'reserved', 'CMP-2/citing#reserved', 'paragraph', 'sha-reserved', 'A block reserved for Alice', 1, '2026-11-09T00:00:00Z', '2026-11-09T00:00:00Z');
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values
  ('block', 'CMP-2/citing#reserved', 'paragraph', 'author', 'live', '2026-11-09T00:00:00Z', '{"kind":"user","id":"alice"}', 0);
insert into comments (id, issue_key, author, body, anchor, created_at) values
  ('c0710000-0000-4000-8000-000000000101', 'CMP-1', '{"kind":"user","id":"alice"}', 'The target links out', '{"artifact_id":"c0710000-0000-4000-8000-000000000001"}', '2026-11-09T00:00:00Z'),
  ('c0710000-0000-4000-8000-000000000102', 'CMP-2', '{"kind":"user","id":"alice"}', 'A public citing comment', '{"artifact_id":"c0710000-0000-4000-8000-000000000002"}', '2026-11-09T00:00:00Z'),
  ('c0710000-0000-4000-8000-000000000103', 'CMPHIDDEN-1', '{"kind":"user","id":"alice"}', 'A comment with a hidden issue parent', null, '2026-11-09T00:00:00Z');
insert into asks (id, issue_key, author, question, anchor, created_at) values
  ('c0710000-0000-4000-8000-000000000201', 'CMP-2', '{"kind":"user","id":"alice"}', 'A citing question', '{"artifact_id":"c0710000-0000-4000-8000-000000000002"}', '2026-11-09T00:00:00Z');
insert into messages (id, issue_key, author, body, created_at) values
  ('c0710000-0000-4000-8000-000000000301', 'CMP-2', '{"kind":"user","id":"alice"}', 'A citing message', '2026-11-09T00:00:00Z');
insert into refs (from_kind, from_id, to_kind, to_id, kind) values
  ('comment', 'c0710000-0000-4000-8000-000000000101', 'artifact', 'CMP-2/citing', 'mentions'),
  ('artifact', 'c0710000-0000-4000-8000-000000000002', 'issue', 'CMP-1', 'mentions'),
  ('artifact', 'c0710000-0000-4000-8000-000000000003', 'issue', 'CMP-1', 'mentions'),
  ('comment', 'c0710000-0000-4000-8000-000000000102', 'issue', 'CMP-1', 'mentions'),
  ('comment', 'c0710000-0000-4000-8000-000000000103', 'issue', 'CMP-1', 'mentions'),
  ('ask', 'c0710000-0000-4000-8000-000000000201', 'issue', 'CMP-1', 'mentions'),
  ('message', 'c0710000-0000-4000-8000-000000000301', 'issue', 'CMP-1', 'mentions'),
  ('block', 'CMP-2/citing#public', 'issue', 'CMP-1', 'mentions'),
  ('block', 'CMP-2/citing#reserved', 'issue', 'CMP-1', 'mentions');
`

const closureReaderHiddenParentComment = "c0710000-0000-4000-8000-000000000103"

func closureReaderControlDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedInOneTransaction(t, context.Background(), database.Pool, "comparator reader controls", scriptSteps("seed comparator reader controls", closureReaderControlSQL))
	return database
}

func TestTheFrozenClosureReaderMigrationRecordsReferences(t *testing.T) {
	t.Parallel()
	database := closureReaderControlDatabase(t)
	readers := []model.Actor{
		model.ServerReader,
		{Kind: "user", ID: "alice"},
		{Kind: "user", ID: "bob"},
		{Kind: "user", ID: "carol"},
		{Kind: "user", ID: "frank"},
		{Kind: "session", ID: "session-edges", Proven: true},
	}
	for _, who := range readers {
		who.Viewer = model.ServerViewer
		answer, err := main2847aebbClosure(t, context.Background(), database.Pool, who, "CMP-1", closureOrigins)
		if err != nil {
			t.Fatalf("comparator for %s: %v", edgeReaderName(who), err)
		}
		if len(answer.Members) == 0 || len(answer.Links) == 0 || len(answer.LinkedFrom) == 0 {
			t.Fatalf("comparator for %s has %d members, %d links and %d linked-from rows; the comparison needs rows of each", edgeReaderName(who), len(answer.Members), len(answer.Links), len(answer.LinkedFrom))
		}
		t.Logf("CLOSURE_COMPARATOR_REFERENCES %s %s", edgeReaderName(who), marshalReferences(t, answer))
	}
}

func TestTheFrozenClosureComparatorUsesItsReadersViewer(t *testing.T) {
	t.Parallel()
	database := closureReaderControlDatabase(t)
	ctx := context.Background()
	hiddenParent := func(answer References) model.GraphNode {
		t.Helper()
		for _, row := range answer.LinkedFrom {
			if row.Node.Kind == "comment" && row.Node.ID == closureReaderHiddenParentComment {
				return row.Node
			}
		}
		t.Fatal("the comparator omitted the hidden-parent fixture comment before the name comparison")
		return model.GraphNode{}
	}
	for _, id := range []string{"bob", "frank"} {
		who := model.Actor{Kind: "user", ID: id, Viewer: model.ServerViewer}
		baseline, err := main2847aebbClosure(t, ctx, database.Pool, who, "CMP-1", closureOrigins)
		if err != nil {
			t.Fatalf("comparator for %s with the server's viewer: %v", id, err)
		}
		viewer, err := access.RecordedViewer(ctx, database.Pool, who)
		if err != nil {
			t.Fatal(err)
		}
		if viewer.All || !viewer.AnyPrivate || slices.Contains(viewer.Sees, "CMPHIDDEN") {
			t.Fatalf("%s's own viewer is %#v, want one that cannot see CMPHIDDEN", id, viewer)
		}
		who.Viewer = &viewer
		held, err := main2847aebbClosure(t, ctx, database.Pool, who, "CMP-1", closureOrigins)
		if err != nil {
			t.Fatalf("comparator for %s with its own viewer: %v", id, err)
		}
		before, after := hiddenParent(baseline), hiddenParent(held)
		if before.Parent == nil || before.Parent.Kind != "issue" || before.Parent.ID != "CMPHIDDEN-1" || before.IssueKey == nil || *before.IssueKey != "CMPHIDDEN-1" {
			t.Fatalf("the comparator with the server's viewer did not keep %s's hidden issue: %#v", id, before)
		}
		if after.Parent != nil || after.IssueKey != nil {
			t.Fatalf("%s's own viewer kept the hidden parent or issue key: %#v", id, after)
		}
		if marshalReferences(t, baseline) == marshalReferences(t, held) {
			t.Fatalf("swapping only %s's viewer did not change the comparator's References", id)
		}
		t.Logf("CLOSURE_COMPARATOR_SERVER_VIEWER %s %s", id, marshalReferences(t, baseline))
		t.Logf("CLOSURE_COMPARATOR_OWN_VIEWER %s %s", id, marshalReferences(t, held))
	}
}

func TestTheFrozenClosureComparatorKeepsTheReadersAuthorReservation(t *testing.T) {
	t.Parallel()
	database := closureReaderControlDatabase(t)
	for _, reader := range []struct {
		id       string
		reserved bool
	}{{"alice", true}, {"bob", false}} {
		who := model.Actor{Kind: "user", ID: reader.id, Viewer: model.ServerViewer}
		answer, err := main2847aebbClosure(t, context.Background(), database.Pool, who, "CMP-1", closureOrigins)
		if err != nil {
			t.Fatalf("comparator for %s: %v", reader.id, err)
		}
		public, reserved := false, false
		for _, row := range answer.LinkedFrom {
			if row.Node.Kind != "block" {
				continue
			}
			switch row.Node.ID {
			case "CMP-2/citing#public":
				public = true
			case "CMP-2/citing#reserved":
				reserved = true
			}
		}
		if !public || reserved != reader.reserved {
			t.Fatalf("comparator for %s: public block=%t, Alice's reserved block=%t; want true and %t", reader.id, public, reserved, reader.reserved)
		}
		t.Logf("CLOSURE_COMPARATOR_AUTHOR %s public=%t reserved=%t %s", reader.id, public, reserved, marshalReferences(t, answer))
	}
}
