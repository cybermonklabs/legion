package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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

// A link from a node of a private project reaches, in the references read (Closure), only the
// readers of the matrix (edgeReaders) whom the project admits, since the read answers a node its
// reader may not read as it answers a missing one (each kind's access rule, which declareNodeKind
// names). So both linked_from rows of the private project HIDE, its comment's and its document's,
// reach alice, HIDE's owner, and carol, whom its access list names, and neither reaches bob, a full
// member HIDE does not list, frank, a restricted member, or the proven session, which names no owner.
func TestAPrivateProjectsLinksReachOnlyTheReadersItAdmits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, sparseShape)
	plants := seedReferencesPlants(t, database.Pool, "SHAPE-1")
	for _, who := range edgeReaders {
		who = recordedReader(t, database.Pool, who)
		references, err := Closure(ctx, database.Pool, who, "SHAPE-1", closureOrigins)
		if err != nil {
			t.Fatalf("the read for %s: %v", edgeReaderName(who), err)
		}
		named := linkedFrom(references, plants.private)
		switch admitted := slices.Contains(edgeHideReaders, edgeReaderName(who)); {
		case admitted && len(named) != len(plants.private):
			t.Errorf("the read of SHAPE-1 reaches %s, whom HIDE admits, with %d of the private project's %d planted sources %v, not every one",
				edgeReaderName(who), len(named), len(plants.private), plants.private)
		case !admitted && len(named) > 0:
			t.Errorf("the read of SHAPE-1 reaches %s, whom HIDE does not admit, with the private project's planted sources %v",
				edgeReaderName(who), named)
		}
	}
}
