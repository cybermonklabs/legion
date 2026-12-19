package refs

import (
	"context"
	"encoding/json"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// blockRefProbeRestatement is the migration that restates graph_edges with the block_ref probe
// read by the tuple's source alone, and blockRefProbeKindTest the probe's test of the kind, which
// the kind control takes out.
const (
	blockRefProbeRestatement = "20261218043224_graph_edges_block_ref_probe_by_source"
	blockRefProbeKindTest    = "projected.kind = edge.stated and "
)

// edgeReaders is the reader matrix the inbound edge read is held over, six readers: no
// credential, which proves no author, as the deployment's shared bearer; alice, who owns the
// private project HIDE; bob, a full member HIDE does not list; carol, a full member HIDE's access
// list names; frank, a restricted (limited) member, whom no project lists; and a session the
// broker proved. The read holds a node to its author alone, so the persons differ in what they
// read by the reserved nodes only; their membership is written so that a read that holds rows to
// projects is held over the same matrix.
var edgeReaders = []model.Actor{
	{},
	{Kind: "user", ID: "alice"},
	{Kind: "user", ID: "bob"},
	{Kind: "user", ID: "carol"},
	{Kind: "user", ID: "frank"},
	{Kind: "session", ID: "session-edges", Proven: true},
}

// edgePlantAuthor wrote the nodes the six-reader fixture reserves (seedEdgeReaders), and is no
// reader of edgeReaders: the reserved plants' control.
var edgePlantAuthor = model.Actor{Kind: "user", ID: "other-author"}

// edgeReaderName names who in a failure.
func edgeReaderName(who model.Actor) string {
	if who.Kind == "" {
		return "no reader"
	}
	return who.Kind + " " + who.ID
}

// edgeTarget is a node the six-reader test reads the inbound edges of.
type edgeTarget struct {
	name  string
	query Query
}

// edgeSource is a source of links into every target of the fixture, by a text every edge from it
// carries (its document's ref_key, or its comment's id), and what it is, for a failure.
type edgeSource struct {
	mark, what string
}

// The fixture's sources of links (seedEdgeReaders), each linking into every target: the public
// block, which every reader reads; the reserved block and the reserved comment, which no reader of
// edgeReaders reads; the private project's block and comment; and a block whose mention's
// block_refs row holds another kind, which neither view answers.
var (
	edgePublicSource   = edgeSource{"EDGE-2/citing-public#b1", "a public document's block"}
	edgeReservedSource = []edgeSource{
		{"EDGE-2/citing-reserved", "a block reserved for other-author, of a public document"},
		{"", "a comment reserved for other-author"},
	}
	edgeHiddenSource = []edgeSource{
		{"HIDE-1/citing-hidden", "a block of the private project HIDE's document"},
		{"", "a comment of the private project HIDE"},
	}
	edgeUnheldSource = edgeSource{"EDGE-2/citing-public#b2", "a block whose mention's block_refs row holds another kind"}
)

// seedEdgeReaders writes the six-reader fixture and answers its targets, with the comment ids of
// the reserved and hidden sources filled into edgeReservedSource and edgeHiddenSource's marks:
//   - projects EDGE, public, and HIDE, private, owned by alice, whose access list names carol;
//     alice, bob and carol full members and frank a restricted one;
//   - the targets: issue EDGE-1, its document target and a comment of it;
//   - documents of EDGE-2 (citing-public, citing-reserved) and of HIDE-1 (citing-hidden), each
//     with a block b1 that mentions every target, a tuple of the store carried by its block_refs
//     row, which names the block's node; citing-reserved's b1 is reserved for other-author;
//   - block b2 of citing-public, whose tuple mentions every target and whose block_refs row of the
//     same targets holds the kind depends_on;
//   - a comment of EDGE-2 reserved for other-author and a comment of HIDE-1, each mentioning every
//     target by its refs row.
func seedEdgeReaders(t *testing.T, ctx context.Context, pool *store.Pool) []edgeTarget {
	t.Helper()
	seedInOneTransaction(t, ctx, pool, "six-reader fixture", []struct{ what, statement string }{
		{"write the readers", `
			insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ('carol', 'full'), ('frank', 'restricted'), ('other-author', 'full')
			on conflict (email) do update set member_kind = excluded.member_kind`},
		{"create the projects", `insert into projects (key, name, default_assignee) values ('EDGE', 'EDGE', 'alice'), ('HIDE', 'HIDE', 'alice')`},
		{"make HIDE private", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`},
		{"list carol on HIDE", `insert into project_access (project_key, principal_kind, principal, added_by) values ('HIDE', 'person', 'carol', '{"kind":"user","id":"alice"}')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank) values
			('EDGE-1', 'EDGE', 1, 'The target', '{"kind":"user","id":"alice"}', 'U'),
			('EDGE-2', 'EDGE', 2, 'The citing issue', '{"kind":"user","id":"alice"}', 'U'),
			('HIDE-1', 'HIDE', 1, 'The hidden issue', '{"kind":"user","id":"alice"}', 'U')`},
		{"create the documents", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
			(md5('edges-six-target')::uuid, 'EDGE-1', 'EDGE', 'target', 'target', 'doc', '{"kind":"user","id":"alice"}'),
			(md5('edges-six-citing-public')::uuid, 'EDGE-2', 'EDGE', 'citing-public', 'citing-public', 'doc', '{"kind":"user","id":"bob"}'),
			(md5('edges-six-citing-reserved')::uuid, 'EDGE-2', 'EDGE', 'citing-reserved', 'citing-reserved', 'doc', '{"kind":"user","id":"bob"}'),
			(md5('edges-six-citing-hidden')::uuid, 'HIDE-1', 'HIDE', 'citing-hidden', 'citing-hidden', 'doc', '{"kind":"user","id":"alice"}')`},
		{"version the documents", `
			insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[{"kind":"user","id":"alice"}]' from artifacts where id in (
				md5('edges-six-target')::uuid, md5('edges-six-citing-public')::uuid, md5('edges-six-citing-reserved')::uuid, md5('edges-six-citing-hidden')::uuid)`},
		{"create the comments", `
			insert into comments (id, issue_key, author, body) values
			(md5('edges-six-target-comment')::uuid, 'EDGE-1', '{"kind":"user","id":"alice"}', 'The target comment'),
			(md5('edges-six-reserved-comment')::uuid, 'EDGE-2', '{"kind":"user","id":"other-author"}', 'A reserved comment that cites every target'),
			(md5('edges-six-hidden-comment')::uuid, 'HIDE-1', '{"kind":"user","id":"alice"}', 'A hidden comment that cites every target')`},
		{"list the citing blocks", `
			create temporary table six_blocks on commit drop as
			select a.id as artifact_id, b.block_id, a.ref_key || '#' || b.block_id as node_id
			from artifacts a cross join (values ('b1'), ('b2')) b (block_id)
			where a.id in (md5('edges-six-citing-public')::uuid, md5('edges-six-citing-reserved')::uuid, md5('edges-six-citing-hidden')::uuid)
				and (b.block_id = 'b1' or a.id = md5('edges-six-citing-public')::uuid)`},
		{"list the targets", `
			create temporary table six_targets on commit drop as
			select 'issue' as to_kind, 'EDGE-1' as to_id
			union all select 'artifact', ref_key from artifacts where id = md5('edges-six-target')::uuid
			union all select 'comment', md5('edges-six-target-comment')::uuid::text`},
		{"store the blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'paragraph',
				case when artifact_id = md5('edges-six-citing-reserved')::uuid then 'author' else 'project' end,
				'live', now(),
				case when artifact_id = md5('edges-six-citing-reserved')::uuid then '{"kind":"user","id":"other-author"}'::jsonb else '{"kind":"user","id":"bob"}'::jsonb end,
				0
			from six_blocks`},
		{"store the reserved comment's node", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('comment', md5('edges-six-reserved-comment')::uuid::text, 'comment', 'author', 'live', now(), '{"kind":"user","id":"other-author"}', 0)`},
		{"index the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			select artifact_id, block_id, node_id, 'paragraph', 'sha', 'excerpt', 1, now(), 'block', node_id from six_blocks`},
		{"state each block's mention", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', b.node_id, 'mentions', t.to_kind, t.to_id, now(), '{"kind":"user","id":"bob"}', 0, true
			from six_blocks b cross join six_targets t order by b.node_id, t.to_kind, t.to_id`},
		{"carry each mention, b2's under another kind", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select b.artifact_id, b.block_id, b.node_id, t.to_kind, t.to_id,
				case when b.block_id = 'b2' then 'depends_on' else 'mentions' end, 1, 'block', b.node_id
			from six_blocks b cross join six_targets t`},
		{"mention every target from the reserved and the hidden comments", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'comment', c.id, t.to_kind, t.to_id, 'mentions'
			from (values (md5('edges-six-reserved-comment')::uuid::text), (md5('edges-six-hidden-comment')::uuid::text)) c (id)
			cross join six_targets t`},
	})
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the six-reader fixture: %v", err)
	}
	var document, comment, reserved, hidden string
	if err := pool.QueryRow(ctx, `
		select (select ref_key from artifacts where id = md5('edges-six-target')::uuid),
			md5('edges-six-target-comment')::uuid::text, md5('edges-six-reserved-comment')::uuid::text, md5('edges-six-hidden-comment')::uuid::text
	`).Scan(&document, &comment, &reserved, &hidden); err != nil {
		t.Fatalf("read the six-reader fixture's ids: %v", err)
	}
	edgeReservedSource[1].mark, edgeHiddenSource[1].mark = reserved, hidden
	return []edgeTarget{
		{"the issue EDGE-1", Query{Direction: "in", Kind: "issue", ID: "EDGE-1"}},
		{"the document " + document, Query{Direction: "in", Kind: "artifact", ID: document}},
		{"the comment " + comment, Query{Direction: "in", Kind: "comment", ID: comment}},
	}
}

// edgesAnswer is the inbound edges of target as who reads them through q, as JSON, one edge a
// line.
func edgesAnswer(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, target edgeTarget) []string {
	t.Helper()
	edges, err := Edges(ctx, q, who, target.query)
	if err != nil {
		t.Fatalf("read the edges into %s for %s: %v", target.name, edgeReaderName(who), err)
	}
	lines := make([]string, len(edges))
	for index, edge := range edges {
		encoded, err := json.Marshal(edge)
		if err != nil {
			t.Fatal(err)
		}
		lines[index] = string(encoded)
	}
	return lines
}

// carries says which of sources any edge of answer carries.
func carries(answer []string, sources []edgeSource) []edgeSource {
	var carried []edgeSource
	for _, source := range sources {
		for _, edge := range answer {
			if strings.Contains(edge, source.mark) {
				carried = append(carried, source)
				break
			}
		}
	}
	return carried
}

// migrationText is the embedded text of migration name's up file.
func migrationText(t *testing.T, name string) string {
	t.Helper()
	text, err := fs.ReadFile(store.Migrations(), "migrations/"+name+".up.sql")
	if err != nil {
		t.Fatalf("read migration %s: %v", name, err)
	}
	return string(text)
}

// The inbound edge read (refs.Edges, direction in, which sends readEdgeRows' statement) answers,
// into an issue, a document and a comment, for each reader of the matrix (edgeReaders), exactly
// what it answered through graph_edges as the migration before its restatement states it
// (blockRefProbeBefore): the test reads every answer through the view as the database migrated
// it, then restates the view as that migration states it, with the eighth column the reads select
// (viewBeforeText), in the same transaction, which it rolls back, and reads every answer again. The fixture (seedEdgeReaders) plants links into each
// target from nodes reserved for another author and from a private project.
//
// Reserved: no reader of the matrix reads a link from the reserved block or the reserved comment
// through either view; their author, other-author, the plants' control, reads both through both.
// The read keeps a reserved node out twice, in readEdgeRows' test of the far end (gatedEnd) and in
// the loader that names it, so either alone keeps the answer: with both taken out of the comment's
// path this test fails for every reader, through both views.
//
// Private: the private project HIDE's block and comment reach every reader of the matrix through
// both views today, HIDE's owner alice and carol, whom its list names, as well as bob, a member it
// does not list, frank, a restricted member, the reader that proves no author and the proven
// session. The read holds rows to no project: the api passes refs the reader as a model.Actor alone
// (api/references_budget.go:69 and the edge read's route alike), refs' visibility is the author
// reservation only (VisibilityArg is graphstore.ActingCredential, refs/visibility.go:388), no
// statement or loader of the read applies access.ProjectClause, and no migration writes a
// row-security policy. Another change hides those rows, a project-access filter on these reads or
// row security, and not this restatement, which answers as the view before it; once that change is
// on main beside this one, this test's expectation becomes "hidden" for every reader HIDE does not
// admit.
//
// It is not vacuous: every reader reads the public block's link into each target, neither view
// answers the block whose block_refs row holds another kind, and the view restated with its
// probe's test of the kind taken out answers that block for every reader (the kind control), so
// the comparison can fail. The control restates the view statement of kindsRestatement, the last
// restatement, which holds blockRefProbeRestatement's probe and the eighth column.
func TestTheInboundEdgeReadAnswersAsTheViewBeforeForSixReadersAndPlantedLinks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	targets := seedEdgeReaders(t, ctx, database.Pool)
	restatement := graphEdgesStatement + viewText(t, kindsRestatement)
	if count := strings.Count(restatement, blockRefProbeKindTest); count != 1 {
		t.Fatalf("%s holds %q %d times, not once", kindsRestatement, blockRefProbeKindTest, count)
	}
	readers := append(append([]model.Actor{}, edgeReaders...), edgePlantAuthor)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read := func() map[string][]string {
		answers := map[string][]string{}
		for _, target := range targets {
			for _, who := range readers {
				answers[target.name+" for "+edgeReaderName(who)] = edgesAnswer(t, ctx, tx, who, target)
			}
		}
		return answers
	}
	restate := func(what, text string) {
		t.Helper()
		if _, err := tx.Exec(ctx, text); err != nil {
			t.Fatalf("restate graph_edges %s: %v", what, err)
		}
	}
	migrated := read()
	restate("as "+blockRefProbeBefore+" states it", graphEdgesStatement+viewBeforeText(t))
	before := read()
	restate("with its probe's test of the kind taken out", strings.Replace(restatement, blockRefProbeKindTest, "", 1))
	withoutKind := read()

	for _, target := range targets {
		for _, who := range readers {
			key := target.name + " for " + edgeReaderName(who)
			now, then := migrated[key], before[key]
			if strings.Join(now, "\n") != strings.Join(then, "\n") {
				t.Errorf("the edges into %s differ from the view before's: %d edges through the migrated view, %d through %s",
					key, len(now), len(then), blockRefProbeBefore)
			}
			for side, answer := range map[string][]string{"the migrated view": now, blockRefProbeBefore: then} {
				if len(carries(answer, []edgeSource{edgePublicSource})) == 0 {
					t.Errorf("the edges into %s through %s carry no link from %s, so the comparison reads no planted link", key, side, edgePublicSource.what)
				}
				if carried := carries(answer, []edgeSource{edgeUnheldSource}); len(carried) > 0 {
					t.Errorf("the edges into %s through %s carry a link from %s", key, side, edgeUnheldSource.what)
				}
				reserved := carries(answer, edgeReservedSource)
				switch {
				case edgeReaderName(who) == edgeReaderName(edgePlantAuthor) && len(reserved) != len(edgeReservedSource):
					t.Errorf("the edges into %s through %s, read by the reserved nodes' author, carry %d of the %d reserved sources, so a plant holds no link the read must hide",
						key, side, len(reserved), len(edgeReservedSource))
				case edgeReaderName(who) != edgeReaderName(edgePlantAuthor):
					for _, source := range reserved {
						t.Errorf("the edges into %s through %s carry a link from %s", key, side, source.what)
					}
				}
				if hidden := carries(answer, edgeHiddenSource); len(hidden) != len(edgeHiddenSource) {
					t.Errorf("the edges into %s through %s carry %d of the private project's %d sources; today the read holds rows to no project, so every reader reads them",
						key, side, len(hidden), len(edgeHiddenSource))
				}
			}
			if len(carries(withoutKind[key], []edgeSource{edgeUnheldSource})) == 0 {
				t.Errorf("the edges into %s through the view with its probe's test of the kind taken out carry no link from %s, so the kind control cannot fail the comparison",
					key, edgeUnheldSource.what)
			}
		}
	}
}
