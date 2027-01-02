package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestEachLoaderNamesTheNodeItLoads holds what nodeIdentities says of each row, which decides what
// ClosureSummary lists and counts, to what the same loaders load, for readers who see different
// rows and over a node of every kind the graph resolves: missing, gone, deleted, retired into its
// issue, private and reserved ones among them. The identities are read while one comment's author does not decode, which
// fails its loader and may not fail the count.
func TestEachLoaderNamesTheNodeItLoads(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	seedSummaryStates(t, ctx, database.Pool)
	rows := summaryCensusRows(t, ctx, database.Pool)
	lookups := make([]edgeRow, len(rows))
	for index, row := range rows {
		lookups[index] = edgeRow{otherKind: row.kind, otherID: row.id}
	}
	setCommentAuthor(t, ctx, database.Pool, summaryUndecodedComment, undecodableAuthor)
	if _, err := resolveNodes(ctx, database.Pool, accessOutsider, true, allScopes, lookups); err == nil {
		t.Fatalf("the comment %s loads though its author does not decode", summaryUndecodedComment)
	}
	named := make([]map[[2]string]nodeIdentity, len(summaryReaders))
	for index, reader := range summaryReaders {
		var err error
		if named[index], err = nodeIdentities(ctx, database.Pool, reader.who, rows); err != nil {
			t.Fatalf("name the nodes for %s while one does not load: %v", reader.name, err)
		}
	}
	setCommentAuthor(t, ctx, database.Pool, summaryUndecodedComment, decodableAuthor)
	kinds := map[string]bool{}
	for index, reader := range summaryReaders {
		nodes, err := resolveNodes(ctx, database.Pool, reader.who, true, allScopes, lookups)
		if err != nil {
			t.Fatalf("load the nodes for %s: %v", reader.name, err)
		}
		for _, row := range rows {
			lookup := [2]string{row.kind, row.id}
			node, loads := nodes[lookup]
			identity, names := named[index][lookup]
			kinds[row.kind] = kinds[row.kind] || loads
			if want := (nodeIdentity{kind: graphstore.AddressKind(node.Kind, node.ID), id: node.ID, project: node.Project, direct: node.direct}); names != loads || identity != want {
				t.Errorf("%s: %v is named %+v (%t) and loads as %+v (%t)", reader.name, lookup, identity, names, want, loads)
			}
		}
	}
	for _, kind := range ResolvableKinds() {
		if !kinds[kind] {
			t.Errorf("no node of the kind %s loads for any reader, so nothing holds its identity to its loader", kind)
		}
	}
	retired := [2]string{graphstore.KindArtifact, "PUB-2/retired"}
	if got, want := named[0][retired], (nodeIdentity{kind: graphstore.KindIssue, id: "PUB-2", project: "PUB"}); got != want {
		t.Errorf("the retired document %s is named %+v, want its issue %+v", retired[1], got, want)
	}
	if len(named[0]) >= len(named[1]) {
		t.Errorf("the outsider is named %d nodes and the insider %d, so no row tells the two apart", len(named[0]), len(named[1]))
	}
}

// TestTheMentionsComeNewestFirstAndAPageLoadsOnlyItsOwn holds the order of ClosureSummary and
// ClosureMentions, the newest link of each node first and nodes of one time by id, to planted times
// that run against the ids, a node linked both ways by its newest link of the two, and
// the rule that a node which does not load fails the answers that hold it alone, while every answer
// counts it.
func TestTheMentionsComeNewestFirstAndAPageLoadsOnlyItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const comment = "0000000%d-0000-4000-8000-000000000000"
	id := func(n int) string { return fmt.Sprintf(comment, n) }
	statements := []struct{ what, statement string }{
		{"the issues", `insert into projects (key, name, default_assignee) values ('ACME', 'ACME', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'The issue', '` + decodableAuthor + `', 'U'), ('ACME-2', 'ACME', 2, 'Another', '` + decodableAuthor + `', 'V')`},
		{"the documents", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
			('00000000-0000-4000-8000-00000000000a', 'ACME-1', 'ACME', 'own', 'own', 'doc', '` + decodableAuthor + `')`},
		{"its version", `insert into artifact_versions (artifact_id, number, authors) values ('00000000-0000-4000-8000-00000000000a', 1, '[` + decodableAuthor + `]')`},
	}
	for n := 1; n <= 9; n++ {
		statements = append(statements, struct{ what, statement string }{"a comment", `insert into comments (id, issue_key, author, body)
			values ('` + id(n) + `', 'ACME-2', '` + decodableAuthor + `', 'comment')`})
	}
	link := func(n int, toKind, to, age string) string {
		return `('comment', '` + id(n) + `', '` + toKind + `', '` + to + `', 'mentions', '2026-01-02T00:00:00Z'::timestamptz - interval '` + age + `')`
	}
	linkOut := func(n int, age string) string {
		return `('artifact', '00000000-0000-4000-8000-00000000000a', 'comment', '` + id(n) + `', 'mentions', '2026-01-02T00:00:00Z'::timestamptz - interval '` + age + `')`
	}
	statements = append(statements, struct{ what, statement string }{"the links", `insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ` + strings.Join([]string{
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
		link(1, "mentions", "issue", "ACME-1", "9 hours"),
		link(2, "mentions", "issue", "ACME-1", "3 hours"),
		link(3, "mentions", "issue", "ACME-1", "3 hours"),
		link(4, "mentions", "issue", "ACME-1", "2 hours"),
		link(5, "mentions", "issue", "ACME-1", "8 hours"), link(5, "mentions", "artifact", "ACME-1/own", "1 hour"),
		link(6, "mentions", "issue", "ACME-1", "0 hours"), link(6, "invented_blocks", "artifact", "ACME-1/own", "99 hours"),
		link(7, "mentions", "issue", "ACME-1", "-1 hours"),
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
		link(1, "mentions", "issue", "ACME-1", "9 hours"),
		link(2, "mentions", "issue", "ACME-1", "3 hours"),
		link(3, "mentions", "issue", "ACME-1", "3 hours"),
		link(4, "mentions", "issue", "ACME-1", "2 hours"),
		link(5, "mentions", "issue", "ACME-1", "8 hours"), link(5, "mentions", "artifact", "ACME-1/own", "1 hour"),
		link(6, "mentions", "issue", "ACME-1", "0 hours"), link(6, "blocks", "artifact", "ACME-1/own", "99 hours"),
		link(7, "mentions", "issue", "ACME-1", "-1 hours"),
=======
		link(1, "issue", "ACME-1", "9 hours"),
		link(2, "issue", "ACME-1", "3 hours"),
		link(3, "issue", "ACME-1", "3 hours"),
		link(4, "issue", "ACME-1", "2 hours"),
		link(5, "issue", "ACME-1", "8 hours"), link(5, "artifact", "ACME-1/own", "1 hour"),
		link(6, "issue", "ACME-1", "0 hours"),
		link(7, "issue", "ACME-1", "-1 hours"),
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
		linkOut(7, "90 hours"), linkOut(8, "20 hours"), linkOut(9, "10 hours"),
	}, ", ")})
	seedInOneTransaction(t, ctx, database.Pool, "mentions by time", statements)
	if _, err := database.Pool.Exec(ctx, `with part as (
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ($1::uuid, 'b1', 'comment/' || $1 || '#b1', 0, 'paragraph', 'sum', 'comment', 1, now())
		)
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		values ('comment', $1::uuid, 'b1', 'serves', 'artifact', 'ACME-1/own', '2026-01-02T00:00:00Z'::timestamptz - interval '99 hours')`, id(6)); err != nil {
		t.Fatalf("link the document from a block of a comment: %v", err)
	}
	setCommentAuthor(t, ctx, database.Pool, id(1), undecodableAuthor)

	everyRow := func(string) bool { return true }
	ids := func(links []SummaryLink) (ids []string) {
		for _, link := range links {
			ids = append(ids, link.Node.ID)
		}
		return ids
	}
	newest := []string{id(5), id(4), id(2), id(3)}
	both, _, err := ClosureMentions(ctx, database.Pool, model.ServerReader, "ACME-1", everyRow, false, 0, 1, text.Origins{})
	if err != nil || !slices.Equal(ids(both), []string{id(7)}) || !both[0].AlsoReferences {
		t.Errorf("the first mention out is %+v (%v), want %s: its link in is the newest of all, and its link out the oldest", both, err, id(7))
	}
	_, in, err := ClosureSummary(ctx, database.Pool, model.ServerReader, "ACME-1", everyRow, 4, text.Origins{})
	if err != nil {
		t.Fatalf("the summary fails for a node past its rows: %v", err)
	}
	if !slices.Equal(ids(in.Deliberate), []string{id(6)}) || !slices.Equal(ids(in.Mentions), newest) || in.MentionCount != 5 {
		t.Errorf("the summary lists %v, then %v of %d mentions; want %v, then %v of 5", ids(in.Deliberate), ids(in.Mentions), in.MentionCount, []string{id(6)}, newest)
	}
	for offset := range 4 {
		page, total, err := ClosureMentions(ctx, database.Pool, model.ServerReader, "ACME-1", everyRow, true, offset, 1, text.Origins{})
		if err != nil || total != 5 || !slices.Equal(ids(page), newest[offset:offset+1]) {
			t.Errorf("the page at %d answers %v of %d (%v), want %v of 5", offset, ids(page), total, err, newest[offset:offset+1])
		}
	}
	if page, total, err := ClosureMentions(ctx, database.Pool, model.ServerReader, "ACME-1", everyRow, true, 5, 1, text.Origins{}); err != nil || total != 5 || len(page) != 0 {
		t.Errorf("the page past the end answers %v of %d (%v), want no row of 5", ids(page), total, err)
	}
	if _, _, err := ClosureMentions(ctx, database.Pool, model.ServerReader, "ACME-1", everyRow, true, 4, 1, text.Origins{}); err == nil {
		t.Errorf("the page that holds %s answers, though its author does not decode", id(1))
	}
	if _, _, err := ClosureSummary(ctx, database.Pool, model.ServerReader, "ACME-1", everyRow, 5, text.Origins{}); err == nil {
		t.Errorf("the summary that holds %s answers, though its author does not decode", id(1))
	}
}

// TestASummaryHoldsNoMentionFromADirectPost cites an issue from a post of a direct conversation, and
// the post from a comment of the issue. A direct post counts as no reference of what it names, so
// Closure, the summary and its pages hold it among the links into the issue for no reader, and they
// hold a comment of a project document that cites the issue too. The issue's own content names the
// post, so the post is among the links out of the issue for a reader of the conversation, where seen
// refuses each node of no project, and is not said to reference the issue.
func TestASummaryHoldsNoMentionFromADirectPost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values
		('comment', $1, 'issue', $2, 'mentions'), ('message', $1, 'issue', $2, 'mentions'),
		('comment', $3, 'issue', $2, 'mentions'), ('comment', $4, 'comment', $1, 'mentions')`,
		accessDirectMessage, accessIssue, accessPublicDocComment, accessPublicComment); err != nil {
		t.Fatalf("cite %s from the direct post and from a document's comment, and the post from the issue's comment: %v", accessIssue, err)
	}
	hasProject := func(project string) bool { return project != "" }
	lists := func(links []model.ReferenceLink, id string) bool {
		return slices.ContainsFunc(links, func(link model.ReferenceLink) bool { return link.Node.ID == id })
	}
	holds := func(links []SummaryLink, id string) bool {
		return slices.ContainsFunc(links, func(link SummaryLink) bool { return link.Node.ID == id })
	}
	for _, reader := range []struct {
		name string
		who  model.Actor
		sees bool
	}{{"the insider alice", accessInsider, true}, {"the outsider bob", accessOutsider, false}} {
		whole, err := Closure(ctx, database.Pool, reader.who, accessIssue, text.Origins{})
		if err != nil {
			t.Fatalf("read the whole lists for %s: %v", reader.name, err)
		}
		out, in, err := ClosureSummary(ctx, database.Pool, reader.who, accessIssue, hasProject, 1000, text.Origins{})
		if err != nil {
			t.Fatalf("read the summary for %s: %v", reader.name, err)
		}
		page, total, err := ClosureMentions(ctx, database.Pool, reader.who, accessIssue, hasProject, true, 0, 1000, text.Origins{})
		if err != nil {
			t.Fatalf("read the mentions for %s: %v", reader.name, err)
		}
		for id, want := range map[string]bool{accessDirectMessage: false, accessPublicDocComment: true} {
			if listed, summed, paged := lists(whole.LinkedFrom, id), holds(slices.Concat(in.Deliberate, in.Mentions), id), holds(page, id); listed != want || summed != want || paged != want {
				t.Errorf("%s: of the links into the issue, the whole list holds the comment %s: %t, the summary: %t, and its page: %t, want %t",
					reader.name, id, listed, summed, paged, want)
			}
		}
		if in.MentionCount != len(in.Mentions) || total != len(page) {
			t.Errorf("%s: the summary counts %d of %d mentions and the page %d of %d, want each counted one listed",
				reader.name, in.MentionCount, len(in.Mentions), total, len(page))
		}
		if listed, summed := lists(whole.Links, accessDirectMessage), holds(out.Mentions, accessDirectMessage); listed != reader.sees || summed != reader.sees {
			t.Errorf("%s: of the links out of the issue, the whole list holds the direct post: %t, and the summary: %t, want %t",
				reader.name, listed, summed, reader.sees)
		}
		for _, link := range out.Mentions {
			if link.Node.ID == accessDirectMessage && link.AlsoReferences {
				t.Errorf("%s: the summary says that the direct post the issue names references the issue too", reader.name)
			}
		}
	}
}

const (
	summaryRetired            = "ad315500-0000-4000-8000-000000000001"
	summaryPrivateRetired     = "ad315500-0000-4000-8000-000000000002"
	summaryRetiredDeleted     = "ad315500-0000-4000-8000-000000000003"
	summaryRetiredRestored    = "ad315500-0000-4000-8000-000000000004"
	summaryRetiredCharter     = "ad315500-0000-4000-8000-000000000005"
	summaryDeleted            = "ad315500-0000-4000-8000-000000000006"
	summaryStaleLens          = "ad315500-0000-4000-8000-000000000007"
	summaryFreshLens          = "ad315500-0000-4000-8000-000000000008"
	summaryReservedConstraint = "ad315500-0000-4000-8000-000000000009"
	summaryUndecodedComment   = "ad315500-0000-4000-8000-000000000010"

	undecodableAuthor = `"not an actor"`
	decodableAuthor   = `{"kind":"user","id":"alice"}`
)

var summaryReaders = []struct {
	name string
	who  model.Actor
}{
	{"the outsider bob", accessOutsider},
	{"the insider alice", accessInsider},
	{"the restricted outsider frank", restrictedOutsider},
	{"the restricted insider erin", restrictedInsider},
	{"the server", model.ServerReader},
}

func seedSummaryStates(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedNodeAccess(t, ctx, pool)
	const alice = `'` + decodableAuthor + `'`
	documents := `'` + strings.Join([]string{summaryRetired, summaryPrivateRetired, summaryRetiredDeleted,
		summaryRetiredRestored, summaryRetiredCharter, summaryDeleted}, `', '`) + `'`
	seedInOneTransaction(t, ctx, pool, "summary fixture", []struct{ what, statement string }{
		{"create the retired and deleted documents", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
			('` + summaryRetired + `', 'PUB-2', 'PUB', 'retired', 'retired', 'doc', ` + alice + `),
			('` + summaryPrivateRetired + `', 'PRIV-2', 'PRIV', 'retired', 'retired', 'doc', ` + alice + `),
			('` + summaryRetiredDeleted + `', 'PUB-2', 'PUB', 'retired-deleted', 'retired-deleted', 'doc', ` + alice + `),
			('` + summaryRetiredRestored + `', 'PUB-2', 'PUB', 'retired-restored', 'retired-restored', 'doc', ` + alice + `),
			('` + summaryRetiredCharter + `', null, 'PUB', 'retired-charter', 'retired-charter', 'doc', ` + alice + `),
			('` + summaryDeleted + `', 'PUB-2', 'PUB', 'deleted', 'deleted', 'doc', ` + alice + `)`},
		{"version them", `insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[` + decodableAuthor + `]' from artifacts where id in (` + documents + `)`},
		{"index a block of the document a delete marks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ('` + summaryDeleted + `', 'b1', 'PUB-2/deleted#b1', 'paragraph', 'sha', 'Block of a deleted document', 1, now())`},
		{"retire five of them", `insert into artifact_retirements (artifact_id) values
			('` + summaryRetired + `'), ('` + summaryPrivateRetired + `'), ('` + summaryRetiredDeleted + `'),
			('` + summaryRetiredRestored + `'), ('` + summaryRetiredCharter + `')`},
		{"mark two of them deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values
			('` + summaryRetiredDeleted + `', now(), ` + alice + `, 1),
			('` + summaryDeleted + `', now(), ` + alice + `, 1)`},
		{"count a delete a restore undid", `insert into artifact_deletions (artifact_id, delete_count) values ('` + summaryRetiredRestored + `', 1)`},
		{"index a block of the direct post", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ('` + accessDirectMessage + `', 'b1', 'comment/` + accessDirectMessage + `#b1', 0, 'paragraph', 'sha', 'Block of a direct post', 1, now())`},
		{"write the comment whose author a test spoils", `insert into comments (id, issue_key, author, body)
			values ('` + summaryUndecodedComment + `', 'PUB-2', ` + alice + `, 'A comment on PUB-2 that cites PUB-1')`},
		{"store the gone person, the stale and the fresh lens and the reserved constraint", `insert into graph_nodes
			(kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties) values
			('person', 'gone', 'person', 'project', 'gone', '{}', now(), ` + alice + `, 0, null, null),
			('lens', '` + summaryStaleLens + `', 'lens', 'project', 'live', '{"artifact_id": "` + summaryRetired + `"}', now(), ` + alice + `, 0, 'PUB', null),
			('lens', '` + summaryFreshLens + `', 'lens', 'project', 'live', '{"artifact_id": "` + accessPublicDocument + `"}', now(), ` + alice + `, 0, 'PUB', null),
			('constraint', '` + summaryReservedConstraint + `', 'constraint', 'author', 'live', '{}', now(), ` + alice + `, 0, 'PUB', null)`},
		{"place both lenses on PUB-1's document", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('lens', '` + summaryStaleLens + `', 'part_of', 'artifact', 'PUB-1/open', now(), ` + alice + `, 0, true),
			('lens', '` + summaryFreshLens + `', 'part_of', 'artifact', 'PUB-1/open', now(), ` + alice + `, 0, true)`},
	})
}

func summaryCharterRef(t *testing.T, ctx context.Context, q store.Queryer) string {
	t.Helper()
	var refKey string
	if err := q.QueryRow(ctx, `select ref_key from artifacts where id = $1`, summaryRetiredCharter).Scan(&refKey); err != nil {
		t.Fatalf("read the address of the retired project document: %v", err)
	}
	return refKey
}

func setCommentAuthor(t *testing.T, ctx context.Context, pool *store.Pool, comment, author string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update comments set author = $1::jsonb where id = $2`, author, comment); err != nil {
		t.Fatalf("store the author %s on the comment %s: %v", author, comment, err)
	}
}

func summaryCensusRows(t *testing.T, ctx context.Context, q store.Queryer) []linkRow {
	t.Helper()
	via := model.ReferenceVia{Kind: string(ItemComment), ID: accessPublicComment}
	var rows []linkRow
	add := func(kind string, ids ...string) {
		for _, id := range ids {
			rows = append(rows, linkRow{kind: kind, id: id, kinds: []string{"mentions"}, via: via})
		}
	}
	for _, kindCase := range nodeAccessCases() {
		if kindCase.kind != graphstore.KindArtifact || kindCase.byRefKey {
			add(kindCase.kind, slices.Concat(kindCase.hidden, kindCase.readable)...)
		}
	}
	rows = append(rows,
		linkRow{kind: graphstore.KindIssue, id: "PUB-2", kinds: []string{"blocks"}, via: via},
		linkRow{kind: graphstore.KindArtifact, id: "PUB-2/retired", kinds: []string{"mentions"},
			via: model.ReferenceVia{Kind: string(ItemAsk), ID: accessPublicAsk}},
		linkRow{kind: graphstore.KindArtifact, id: "PUB-2/retired-restored", kinds: []string{"implements", "mentions"}, via: via},
	)
	add(graphstore.KindArtifact, "PRIV-2/retired", "PUB-2/retired-deleted", summaryCharterRef(t, ctx, q), "PUB-2/deleted", "PUB-1/missing")
	add(BlockNodeKind, "PUB-2/deleted#b1", "PUB-1/open#missing")
	add(ItemComment.BlockKind(), "comment/"+accessPublicComment+"#b2")
	add(ItemMessage.BlockKind(), "message/"+accessDirectMessage+"#b1")
	add(string(ItemComment), summaryUndecodedComment, strings.ToUpper(accessPublicComment))
	add(graphstore.KindPerson, "gone", "nobody")
	add(graphstore.KindLens, summaryStaleLens, summaryFreshLens)
	add(graphstore.KindLensBlock, "PUB-1/open#b1")
	add(graphstore.KindConstraint, summaryReservedConstraint)
	add(graphstore.KindIssue, "PUB-404")
	add("supertag", "check")
	add("attribute", "check/branches")
	add("invented_future_kind", "anything")
	return rows
}
