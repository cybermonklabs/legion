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

// otherAuthor is the author of the nodes referencesPlantsSQL reserves, whom no reader of
// closureReaders is: so none of them may read a link from those nodes, and otherAuthor, the
// plants' control, reads every one.
var otherAuthor = model.Actor{Kind: "user", ID: "other-author"}

// referencesPlantsSQL plants links into the issue {key} and its own content from nodes some
// readers may not read, beside the reader matrix's membership (closureReaders). It needs the shape
// of {key} written first (referencesShapeSQL), whose near issues NEAR-1 to NEAR-3 and own document
// d1 and own comment 1 the links name.
//
// The readers' membership: alice, bob and carol are full members, and frank a restricted
// (limited) one. HIDE is a private project owned by alice, whose access list names carol.
//
// From nodes reserved for other-author, in the public project NEAR, so that the author reservation
// alone is what keeps them from the readers:
//   - a comment of NEAR-1 that mentions {key} from its block b0 and its own row;
//   - a document of NEAR-1 (plant-reserved) whose row mentions {key} and whose block c0 links block
//     b1 of {key}'s document d1;
//   - block b0 of a public comment of NEAR-2, the comment's one link into {key}'s content, to block
//     b1 of {key}'s own comment 1;
//   - block c0 of a public document of NEAR-3 (plant-reserved-block), the document's one link
//     into {key}'s content, to block b1 of {key}'s document d1.
//
// From the private project HIDE, by nodes no author reserves: a comment of HIDE-1 that mentions
// {key} from its block b0 and its own row, and a document of HIDE-1 (hidden) whose row mentions
// {key} and whose block c0 links block b1 of {key}'s document d1.
const referencesPlantsSQL = `
insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ('carol', 'full'), ('frank', 'restricted'), ('other-author', 'full')
  on conflict (email) do update set member_kind = excluded.member_kind;
insert into projects (key, name, default_assignee) values ('HIDE', 'HIDE', 'alice') on conflict do nothing;
update projects set owner = 'alice', visibility = 'private' where key = 'HIDE';
insert into project_access (project_key, principal_kind, principal, added_by) values ('HIDE', 'person', 'carol', '{"kind":"user","id":"alice"}')
  on conflict do nothing;
insert into issues (key, project_key, number, title, created_by, rank)
  values ('HIDE-1', 'HIDE', 1, 'The hidden issue', '{"kind":"user","id":"alice"}', 'U') on conflict do nothing;
insert into comments (id, issue_key, author, body) values
  (md5('{key}-plant-reserved-comment')::uuid, 'NEAR-1', '{"kind":"user","id":"other-author"}', 'A reserved comment that cites {key}'),
  (md5('{key}-plant-reserved-block-comment')::uuid, 'NEAR-2', '{"kind":"user","id":"bob"}', 'A public comment whose reserved block cites {key}'),
  (md5('{key}-plant-hidden-comment')::uuid, 'HIDE-1', '{"kind":"user","id":"alice"}', 'A hidden comment that cites {key}');
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-plant-' || c)::uuid, 'b0', 'comment/' || md5('{key}-plant-' || c)::uuid || '#b0', 0, 'paragraph', 'sha', 'Planted block', 1, now()
  from unnest(array['reserved-comment', 'reserved-block-comment', 'hidden-comment']) c;
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind) values
  (md5('{key}-plant-reserved-comment')::uuid, 'b0', 'comment/' || md5('{key}-plant-reserved-comment')::uuid || '#b0', 'issue', '{key}', 'mentions'),
  (md5('{key}-plant-reserved-block-comment')::uuid, 'b0', 'comment/' || md5('{key}-plant-reserved-block-comment')::uuid || '#b0', 'comment_block',
   'comment/' || md5('{key}-own-comment-1')::uuid || '#b1', 'mentions'),
  (md5('{key}-plant-hidden-comment')::uuid, 'b0', 'comment/' || md5('{key}-plant-hidden-comment')::uuid || '#b0', 'issue', '{key}', 'mentions');
insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
  (md5('{key}-plant-reserved-doc')::uuid, 'NEAR-1', 'NEAR', '{key}-plant-reserved', 'A reserved document', 'doc', '{"kind":"user","id":"other-author"}'),
  (md5('{key}-plant-reserved-block-doc')::uuid, 'NEAR-3', 'NEAR', '{key}-plant-reserved-block', 'A public document with a reserved block', 'doc', '{"kind":"user","id":"bob"}'),
  (md5('{key}-plant-hidden-doc')::uuid, 'HIDE-1', 'HIDE', '{key}-hidden', 'A hidden document', 'doc', '{"kind":"user","id":"alice"}');
insert into artifact_versions (artifact_id, number, authors)
  select md5('{key}-plant-' || d)::uuid, 1, '[{"kind":"user","id":"alice"}]'
  from unnest(array['reserved-doc', 'reserved-block-doc', 'hidden-doc']) d;
insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
  select a.id, 'c0', a.ref_key || '#c0', 'paragraph', 'sha', 'Planted document block', 1, now()
  from artifacts a where a.id in (md5('{key}-plant-reserved-doc')::uuid, md5('{key}-plant-reserved-block-doc')::uuid, md5('{key}-plant-hidden-doc')::uuid);
insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
  select a.id, 'c0', a.ref_key || '#c0', 'block', '{key}/d1#b1', 'mentions', 1
  from artifacts a where a.id in (md5('{key}-plant-reserved-doc')::uuid, md5('{key}-plant-reserved-block-doc')::uuid, md5('{key}-plant-hidden-doc')::uuid);
insert into refs (from_kind, from_id, to_kind, to_id, kind) values
  ('comment', md5('{key}-plant-reserved-comment')::uuid::text, 'issue', '{key}', 'mentions'),
  ('comment', md5('{key}-plant-hidden-comment')::uuid::text, 'issue', '{key}', 'mentions'),
  ('artifact', md5('{key}-plant-reserved-doc')::uuid::text, 'issue', '{key}', 'mentions'),
  ('artifact', md5('{key}-plant-hidden-doc')::uuid::text, 'issue', '{key}', 'mentions');
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
  select 'comment', md5('{key}-plant-reserved-comment')::uuid::text, 'comment', 'author', 'live', now(), '{"kind":"user","id":"other-author"}'::jsonb, 0
  union all
  select 'artifact', a.ref_key, 'doc', 'author', 'live', now(), '{"kind":"user","id":"other-author"}'::jsonb, 0
  from artifacts a where a.id = md5('{key}-plant-reserved-doc')::uuid
  union all
  select 'comment_block', 'comment/' || md5('{key}-plant-reserved-block-comment')::uuid || '#b0', 'paragraph', 'author', 'live', now(), '{"kind":"user","id":"other-author"}'::jsonb, 0
  union all
  select 'block', a.ref_key || '#c0', 'paragraph', 'author', 'live', now(), '{"kind":"user","id":"other-author"}'::jsonb, 0
  from artifacts a where a.id = md5('{key}-plant-reserved-block-doc')::uuid;
`

// referencesPlants is the sources of the links seedReferencesPlants planted, each as the node a
// linked-from row names: the reserved ones, which no reader of closureReaders may read, and the
// private project's.
type referencesPlants struct {
	reserved, private []plantedSource
}

// plantedSource is a planted link's source as a linked-from row names it: its kind and its id, and
// what it is, for a failure.
type plantedSource struct {
	kind, id, what string
}

// seedReferencesPlants writes referencesPlantsSQL for the issue key into pool in one transaction,
// analyzes, and answers the sources it planted.
func seedReferencesPlants(t *testing.T, pool *store.Pool, key string) referencesPlants {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plants of %s: %v", key, err)
	}
	defer tx.Rollback(ctx)
	for statement := range strings.SplitSeq(strings.ReplaceAll(referencesPlantsSQL, "{key}", key), ";\n") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("plant the links into %s: %v\n%s", key, err, statement)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the plants of %s: %v", key, err)
	}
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
		reserved: []plantedSource{
			{"comment", id("reserved-comment"), "a comment reserved for other-author"},
			{"artifact", id("reserved-doc"), "a document reserved for other-author"},
			{"comment", id("reserved-block-comment"), "a public comment whose one link is from a block reserved for other-author"},
			{"artifact", id("reserved-block-doc"), "a public document whose one link is from a block reserved for other-author"},
		},
		private: []plantedSource{
			{"comment", id("hidden-comment"), "a comment of the private project HIDE"},
			{"artifact", id("hidden-doc"), "a document of the private project HIDE"},
		},
	}
}

// linkedFrom says which of sources references' linked-from rows name.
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

// plantedReads seeds the sparse shape of SHAPE-1 and its plants into a database of its own, and
// answers, for each reader of readers, main 2847aebb's read and the read's (Closure) of SHAPE-1,
// failing t where the two differ as JSON.
func plantedReads(t *testing.T, readers []model.Actor) (referencesPlants, map[string][2]References) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, sparseShape)
	plants := seedReferencesPlants(t, database.Pool, "SHAPE-1")
	reads := map[string][2]References{}
	for _, who := range readers {
		main, err := main2847aebbClosure(t, ctx, database.Pool, who, "SHAPE-1", closureOrigins)
		if err != nil {
			t.Fatalf("main's read for %s: %v", closureReaderName(who), err)
		}
		head, err := Closure(ctx, database.Pool, who, "SHAPE-1", closureOrigins)
		if err != nil {
			t.Fatalf("the read for %s: %v", closureReaderName(who), err)
		}
		if marshalReferences(t, head) != marshalReferences(t, main) {
			t.Errorf("the references of SHAPE-1 with links planted into it, for %s, differ from main's:\n%s", closureReaderName(who), referencesDiff(t, head, main))
		}
		reads[closureReaderName(who)] = [2]References{main, head}
	}
	return plants, reads
}

// No reader of the matrix (closureReaders) reads a link from a node reserved for another author,
// in the read (Closure) or in main 2847aebb's (main2847aebbClosure), and the two answer alike:
// referencesPlantsSQL plants four such links into SHAPE-1's content, from a reserved comment, a
// reserved document, and a reserved block of a public comment and of a public document, whose
// comment and document link into SHAPE-1's content by that block alone. Each would be a row of
// linked_from for a read that did not hold the source to its author.
//
// The plants' control: other-author, who wrote the reserved nodes, reads every one of the four
// sources in both reads, so a plant that put no link in the read's way fails here.
func TestNoReaderOfTheMatrixReadsALinkFromANodeReservedForAnotherAuthor(t *testing.T) {
	t.Parallel()
	plants, reads := plantedReads(t, append(slices.Clone(closureReaders), otherAuthor))
	for _, who := range closureReaders {
		for side, references := range reads[closureReaderName(who)] {
			for _, source := range linkedFrom(references, plants.reserved) {
				t.Errorf("%s's read of SHAPE-1 (%s) answers a linked_from row for %s (%s %s)",
					[2]string{"main 2847aebb", "this build"}[side], closureReaderName(who), source.what, source.kind, source.id)
			}
		}
	}
	for side, references := range reads[closureReaderName(otherAuthor)] {
		if named := linkedFrom(references, plants.reserved); len(named) != len(plants.reserved) {
			t.Errorf("%s's read of SHAPE-1 for other-author, the author of the reserved nodes, names %d of the %d planted sources, so a plant holds no link the read must hide",
				[2]string{"main 2847aebb", "this build"}[side], len(named), len(plants.reserved))
		}
	}
}

// A link from a node of a private project reaches, in the read (Closure), exactly the readers of
// the matrix (closureReaders) it reaches in main 2847aebb's read (main2847aebbClosure): this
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
	plants, reads := plantedReads(t, closureReaders)
	for _, who := range closureReaders {
		main, head := reads[closureReaderName(who)][0], reads[closureReaderName(who)][1]
		mainNames, headNames := linkedFrom(main, plants.private), linkedFrom(head, plants.private)
		if len(mainNames) != len(headNames) {
			t.Errorf("the private project's links reach %s in %d rows of this build's read and %d of main's", closureReaderName(who), len(headNames), len(mainNames))
		}
		if len(mainNames) != len(plants.private) {
			t.Errorf("main 2847aebb's read reaches %s with %d of the private project's %d planted sources, not every one, as this test's comment says it does today",
				closureReaderName(who), len(mainNames), len(plants.private))
		}
		t.Logf("the private project's links reach %s in %d of %d rows, in main's read and in this build's", closureReaderName(who), len(mainNames), len(plants.private))
	}
	for side, references := range reads[closureReaderName(model.Actor{Kind: "user", ID: "alice"})] {
		if named := linkedFrom(references, plants.private); len(named) != len(plants.private) {
			t.Errorf("%s's read of SHAPE-1 for alice, the private project's owner, names %d of its %d planted sources",
				[2]string{"main 2847aebb", "this build"}[side], len(named), len(plants.private))
		}
	}
}
