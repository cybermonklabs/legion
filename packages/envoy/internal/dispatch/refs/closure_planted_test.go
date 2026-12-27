package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const referencesPlantsSQL = `
insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ('carol', 'full'), ('frank', 'restricted')
  on conflict (email) do update set member_kind = excluded.member_kind;
insert into projects (key, name, default_assignee) values ('HIDE', 'HIDE', 'alice') on conflict do nothing;
update projects set owner = 'alice', visibility = 'private' where key = 'HIDE';
insert into project_access (project_key, principal_kind, principal, added_by) values ('HIDE', 'person', 'carol', '{"kind":"user","id":"alice"}')
  on conflict do nothing;
insert into issues (key, project_key, number, title, created_by, rank)
  values ('HIDE-1', 'HIDE', 1, 'The hidden issue', '{"kind":"user","id":"alice"}', 'U') on conflict do nothing;
insert into comments (id, issue_key, author, body) values
  (md5('{key}-plant-hidden-comment')::uuid, 'HIDE-1', '{"kind":"user","id":"alice"}', 'A hidden comment that cites {key}');
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  values (md5('{key}-plant-hidden-comment')::uuid, 'b0', 'comment/' || md5('{key}-plant-hidden-comment')::uuid || '#b0', 0, 'paragraph', 'sha', 'Planted block', 1, now());
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind) values
  (md5('{key}-plant-hidden-comment')::uuid, 'b0', 'comment/' || md5('{key}-plant-hidden-comment')::uuid || '#b0', 'issue', '{key}', 'mentions');
insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
  (md5('{key}-plant-hidden-doc')::uuid, 'HIDE-1', 'HIDE', '{key}-hidden', 'A hidden document', 'doc', '{"kind":"user","id":"alice"}');
insert into artifact_versions (artifact_id, number, authors)
  values (md5('{key}-plant-hidden-doc')::uuid, 1, '[{"kind":"user","id":"alice"}]');
insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
  select a.id, 'c0', a.ref_key || '#c0', 'paragraph', 'sha', 'Planted document block', 1, now()
  from artifacts a where a.id = md5('{key}-plant-hidden-doc')::uuid;
insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
  select a.id, 'c0', a.ref_key || '#c0', 'block', '{key}/d1#b1', 'mentions', 1
  from artifacts a where a.id = md5('{key}-plant-hidden-doc')::uuid;
insert into refs (from_kind, from_id, to_kind, to_id, kind) values
  ('comment', md5('{key}-plant-hidden-comment')::uuid::text, 'issue', '{key}', 'mentions'),
  ('artifact', md5('{key}-plant-hidden-doc')::uuid::text, 'issue', '{key}', 'mentions');
`

type referencesPlants struct {
	private []plantedSource
}

type plantedSource struct {
	kind, id, what string
}

func seedReferencesPlants(t *testing.T, pool *store.Pool, key string) referencesPlants {
	t.Helper()
	ctx := context.Background()
	seedInOneTransaction(t, ctx, pool, "plants of "+key, scriptSteps("plant the links into "+key, strings.ReplaceAll(referencesPlantsSQL, "{key}", key)))
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the plants of %s: %v", key, err)
	}
	id := func(name string) string {
		var uuid string
		if err := pool.QueryRow(ctx, `select md5($1)::uuid::text`, key+"-plant-"+name).Scan(&uuid); err != nil {
			t.Fatal(err)
		}
		return uuid
	}
	return referencesPlants{
		private: []plantedSource{
			{"comment", id("hidden-comment"), "a comment of the private project HIDE"},
			{"artifact", id("hidden-doc"), "a document of the private project HIDE"},
		},
	}
}

func linkedFrom(references References, sources []plantedSource) []plantedSource {
	var named []plantedSource
	for _, source := range sources {
		if slices.ContainsFunc(references.LinkedFrom, func(row model.ReferenceLink) bool {
			return row.Node.Kind == source.kind && row.Node.ID == source.id
		}) {
			named = append(named, source)
		}
	}
	return named
}

func plantedReads(t *testing.T, readers []model.Actor) (referencesPlants, map[string][2]References) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, sparseShape)
	plants := seedReferencesPlants(t, database.Pool, "SHAPE-1")
	reads := map[string][2]References{}
	for _, who := range readers {
		who = recordedReader(t, database.Pool, who)
		main, err := main2847aebbClosure(t, ctx, database.Pool, who, "SHAPE-1", closureOrigins)
		if err != nil {
			t.Fatalf("main's read for %s: %v", edgeReaderName(who), err)
		}
		head, err := Closure(ctx, database.Pool, who, "SHAPE-1", closureOrigins)
		if err != nil {
			t.Fatalf("the read for %s: %v", edgeReaderName(who), err)
		}
		if marshalReferences(t, head) != marshalReferences(t, main) {
			t.Errorf("the references of SHAPE-1 with links planted into it, for %s, differ from main's:\n%s", edgeReaderName(who), referencesDiff(t, head, main))
		}
		reads[edgeReaderName(who)] = [2]References{main, head}
	}
	return plants, reads
}

// A link from a node of a private project reaches, in the read (Closure), exactly the readers of
// the matrix (edgeReaders) it reaches in main 2847aebb's read (main2847aebbClosure): this
// change keeps the read's answer, and hides nothing the read answered before it. Neither read holds
// a row to the projects its reader may see today: the api passes refs the reader as a model.Actor
// alone (api/references_budget.go:69, from issue_references.go:92); refs' visibility is the author
// reservation only (VisibilityArg is graphstore.ActingCredential, refs/visibility.go:388); no
// statement or loader of the read applies access.ProjectClause; and no migration writes a
// row-security policy. So today both linked_from rows of the private project HIDE, its comment's
// and its document's, reach every reader of the matrix: bob, a full member HIDE does not list,
// frank, a restricted member, the reader that proves no author and the proven session, as well as
// alice, HIDE's owner, and carol, whom its access list names. Another change hides them, a
// project-access filter on these reads or row security, and not this one; once it is on main
// beside this change, this test's expectation becomes "hidden" for every reader HIDE does not
// admit.
//
// It is not vacuous: alice, HIDE's owner, reads both sources in both reads.
func TestAPrivateProjectsLinksReachWhomMainsReadAnswersUntilAProjectFilterOrRowSecurityHidesThem(t *testing.T) {
	t.Parallel()
	plants, reads := plantedReads(t, edgeReaders)
	for _, who := range edgeReaders {
		main, head := reads[edgeReaderName(who)][0], reads[edgeReaderName(who)][1]
		mainNames, headNames := linkedFrom(main, plants.private), linkedFrom(head, plants.private)
		if len(mainNames) != len(headNames) {
			t.Errorf("the private project's links reach %s in %d rows of this build's read and %d of main's", edgeReaderName(who), len(headNames), len(mainNames))
		}
		if len(mainNames) != len(plants.private) {
			t.Errorf("main 2847aebb's read reaches %s with %d of the private project's %d planted sources, not every one, as this test's comment says it does today",
				edgeReaderName(who), len(mainNames), len(plants.private))
		}
		t.Logf("the private project's links reach %s in %d of %d rows, in main's read and in this build's", edgeReaderName(who), len(mainNames), len(plants.private))
	}
	for side, references := range reads[edgeReaderName(model.Actor{Kind: "user", ID: "alice"})] {
		if named := linkedFrom(references, plants.private); len(named) != len(plants.private) {
			t.Errorf("%s's read of SHAPE-1 for alice, the private project's owner, names %d of its %d planted sources",
				[2]string{"main 2847aebb", "this build"}[side], len(named), len(plants.private))
		}
	}
}
