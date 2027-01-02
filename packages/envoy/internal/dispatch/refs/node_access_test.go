package refs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	accessOutsider = model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{"PUB"}}}
	accessInsider  = model.Actor{Kind: "user", ID: "alice",
		Viewer: &model.Viewer{Person: "alice", AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}}
	restrictedOutsider = model.Actor{Kind: "user", ID: "frank",
		Viewer: &model.Viewer{Person: "frank", AtOwnSignIn: true, Restricted: true, AnyPrivate: true, Sees: []string{"PUB"}}}
	restrictedInsider = model.Actor{Kind: "user", ID: "erin",
		Viewer: &model.Viewer{Person: "erin", AtOwnSignIn: true, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}}
)

const (
	accessIssue          = "PUB-1"
	accessPrivateSession = "session-of-priv"
	accessPublicSession  = "session-of-pub"
	accessPrivateRole    = "legion-priv-worker"
	accessPublicRole     = "legion-pub-worker"

	accessPrivateComment      = "acce5500-0000-4000-8000-000000000101"
	accessPublicComment       = "acce5500-0000-4000-8000-000000000102"
	accessPrivateDocComment   = "acce5500-0000-4000-8000-000000000103"
	accessPublicDocComment    = "acce5500-0000-4000-8000-000000000104"
	accessPrivateAsk          = "acce5500-0000-4000-8000-000000000201"
	accessPublicAsk           = "acce5500-0000-4000-8000-000000000202"
	accessPrivateDocAsk       = "acce5500-0000-4000-8000-000000000203"
	accessPublicDocAsk        = "acce5500-0000-4000-8000-000000000204"
	accessPrivateMessage      = "acce5500-0000-4000-8000-000000000301"
	accessPublicMessage       = "acce5500-0000-4000-8000-000000000302"
	accessDirectMessage       = "acce5500-0000-4000-8000-000000000303"
	accessResultOnPrivate     = "acce5500-0000-4000-8000-000000000401"
	accessResultOfPrivate     = "acce5500-0000-4000-8000-000000000402"
	accessPublicResult        = "acce5500-0000-4000-8000-000000000403"
	accessPrivateLens         = "acce5500-0000-4000-8000-000000000501"
	accessPublicLens          = "acce5500-0000-4000-8000-000000000502"
	accessPrivateRisk         = "acce5500-0000-4000-8000-000000000511"
	accessPublicRisk          = "acce5500-0000-4000-8000-000000000512"
	accessPrivateConstraint   = "acce5500-0000-4000-8000-000000000521"
	accessPublicConstraint    = "acce5500-0000-4000-8000-000000000522"
	accessPrivateInteraction  = "acce5500-0000-4000-8000-000000000531"
	accessPublicInteraction   = "acce5500-0000-4000-8000-000000000532"
	accessUnownedInteraction  = "acce5500-0000-4000-8000-000000000533"
	accessReservedInteraction = "acce5500-0000-4000-8000-000000000534"
	accessPrivateRequirement  = "acce5500-0000-4000-8000-000000000541"
	accessPublicRequirement   = "acce5500-0000-4000-8000-000000000542"
	accessPrivateCheck        = "acce5500-0000-4000-8000-000000000551"
	accessPublicCheck         = "acce5500-0000-4000-8000-000000000552"
	accessPrivateDocument     = "acce5500-0000-4000-8000-000000000601"
	accessPublicDocument      = "acce5500-0000-4000-8000-000000000602"
	accessConversationFile    = "acce5500-0000-4000-8000-000000000604"
	accessPrivateOwed         = "acce5500-0000-4000-8000-000000000605"
	accessPublicOwed          = "acce5500-0000-4000-8000-000000000606"
	accessPublicChecks        = "acce5500-0000-4000-8000-000000000607"
	accessPrivateChecks       = "acce5500-0000-4000-8000-000000000608"
	accessPrivateProjectDoc   = "acce5500-0000-4000-8000-000000000609"
	accessPublicProjectDoc    = "acce5500-0000-4000-8000-000000000610"
)

func seedNodeAccess(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const alice = `'{"kind":"user","id":"alice"}'`
	seedInOneTransaction(t, ctx, pool, "node access fixture", []struct{ what, statement string }{
		{"write the people", `insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ('carol', 'restricted'), ('dave', 'full')
			on conflict (email) do update set member_kind = excluded.member_kind`},
		{"create the projects", `insert into projects (key, name, default_assignee) values ('PUB', 'PUB', 'alice'), ('PRIV', 'PRIV', 'alice')`},
		{"make PRIV private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`},
		{"list carol on PRIV", `insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'carol', ` + alice + `)`},
		{"create the issues", `insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'The issue every case cites', ` + alice + `, 'U'),
			('PUB-2', 'PUB', 2, 'Another issue of PUB', ` + alice + `, 'U'),
			('PRIV-1', 'PRIV', 1, 'An issue of PRIV', ` + alice + `, 'U'),
			('PRIV-2', 'PRIV', 2, 'Another issue of PRIV', ` + alice + `, 'U')`},
		{"create the documents", `insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, created_by) values
			('` + accessPrivateDocument + `', 'PRIV-1', 'PRIV', null, 'secret', 'secret', 'doc', ` + alice + `),
			('` + accessPublicDocument + `', 'PUB-1', 'PUB', null, 'open', 'open', 'doc', ` + alice + `),
			('` + accessConversationFile + `', null, null, '` + accessPrivateSession + `', 'notes', 'notes', 'doc', ` + alice + `),
			('` + accessPrivateOwed + `', 'PRIV-1', 'PRIV', null, 'owed', 'owed', 'doc', ` + alice + `),
			('` + accessPublicOwed + `', 'PUB-1', 'PUB', null, 'owed', 'owed', 'doc', ` + alice + `),
			('` + accessPublicChecks + `', 'PUB-1', 'PUB', null, 'checks', 'checks', 'doc', ` + alice + `),
			('` + accessPrivateChecks + `', 'PRIV-1', 'PRIV', null, 'checks', 'checks', 'doc', ` + alice + `),
			('` + accessPrivateProjectDoc + `', null, 'PRIV', null, 'charter', 'charter', 'doc', ` + alice + `),
			('` + accessPublicProjectDoc + `', null, 'PUB', null, 'charter', 'charter', 'doc', ` + alice + `)`},
		{"version the documents", `insert into artifact_versions (artifact_id, number, authors, markdown)
			select id, 1, '[{"kind":"user","id":"alice"}]', case when slug = 'owed' then E'# Owed\n\nAn owed block.\n' end from artifacts`},
		{"index the documents' blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b1', ref_key || '#b1', 'paragraph', 'sha', 'Block of ' || slug, 1, now() from artifacts
			where id in ('` + accessPrivateDocument + `', '` + accessPublicDocument + `')`},
		{"cite the issue from the block of PRIV's document", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select id, 'b1', ref_key || '#b1', 'issue', '` + accessIssue + `', 'mentions', 1 from artifacts
			where id = '` + accessPrivateDocument + `'`},
		{"create the comments", `insert into comments (id, issue_key, author, body) values
			('` + accessPrivateComment + `', 'PRIV-1', ` + alice + `, 'A comment of PRIV that cites PUB-1'),
			('` + accessPublicComment + `', 'PUB-1', ` + alice + `, 'A comment of PUB')`},
		{"create the comments of the projects' documents", `insert into comments (id, artifact_id, author, body) values
			('` + accessPrivateDocComment + `', '` + accessPrivateProjectDoc + `', ` + alice + `, 'A comment on a document of PRIV'),
			('` + accessPublicDocComment + `', '` + accessPublicProjectDoc + `', ` + alice + `, 'A comment on a document of PUB')`},
		{"cite the issue from PRIV's comment", `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '` + accessPrivateComment + `', 'issue', '` + accessIssue + `')`},
		{"index the comments' blocks", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, removed_at)
			select c.id, b.block_id, 'comment/' || c.id || '#' || b.block_id, b.position, 'paragraph', 'sha', 'Block of a comment', 1, now(),
				case when b.position is null then now() end
			from comments c cross join (values ('b1', 0), ('b2', null)) b (block_id, position)
			where c.id in ('` + accessPrivateComment + `', '` + accessPublicComment + `', '` + accessPrivateDocComment + `', '` + accessPublicDocComment + `')`},
		{"create the asks", `insert into asks (id, issue_key, author, question) values
			('` + accessPrivateAsk + `', 'PRIV-1', ` + alice + `, 'An ask of PRIV'),
			('` + accessPublicAsk + `', 'PUB-1', ` + alice + `, 'An ask of PUB')`},
		{"create the asks of the projects' documents", `insert into asks (id, artifact_id, author, question) values
			('` + accessPrivateDocAsk + `', '` + accessPrivateProjectDoc + `', ` + alice + `, 'An ask on a document of PRIV'),
			('` + accessPublicDocAsk + `', '` + accessPublicProjectDoc + `', ` + alice + `, 'An ask on a document of PUB')`},
		{"index the asks' blocks", `insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select id, 'b1', 'ask/' || id || '#b1', 0, 'paragraph', 'sha', 'Block of an ask', 1, now() from asks
			where id in ('` + accessPrivateAsk + `', '` + accessPublicAsk + `', '` + accessPrivateDocAsk + `', '` + accessPublicDocAsk + `')`},
		{"create the messages", `insert into comments (id, issue_key, direct_session_id, author, body, moved) values
			('` + accessPrivateMessage + `', 'PRIV-1', null, ` + alice + `, 'A message of PRIV', true),
			('` + accessPublicMessage + `', 'PUB-1', null, ` + alice + `, 'A message of PUB', true),
			('` + accessDirectMessage + `', null, '` + accessPrivateSession + `', ` + alice + `, 'A direct message to the session of PRIV', true)`},
		{"index the blocks of the messages' comments", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select id, 'b1', 'comment/' || id || '#b1', 0, 'paragraph', 'sha', 'Block of a message', 1, now() from comments
			where id in ('` + accessPrivateMessage + `', '` + accessPublicMessage + `')`},
		{"store the architecture sources", `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by) values
			('PRIV', 1, 'example/priv', 'main', 1, '{"kind":"system","id":"node-access"}'),
			('PUB', 1, 'example/pub', 'main', 1, '{"kind":"system","id":"node-access"}')`},
		{"store the architecture snapshots", `insert into architecture_snapshots (id, project_key, commit, files) values (9001, 'PRIV', 'c1', '{}'), (9002, 'PUB', 'c1', '{}')`},
		{"store the components", `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('PRIV', 'vault', 'The vault', 'The vault of PRIV', null, 9001, 1),
			('PUB', 'gate', 'The gate', 'The gate of PUB', null, 9002, 1)`},
		{"record the results", `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor) values
			('` + accessResultOnPrivate + `', 'PRIV-1', 'PUB-1', '` + accessPublicChecks + `', 'check', 1, 'sha', 'tester', repeat('a', 40), 'pass', ` + alice + `),
			('` + accessResultOfPrivate + `', 'PUB-1', 'PRIV-1', '` + accessPrivateChecks + `', 'check', 1, 'sha', 'tester', repeat('b', 40), 'pass', ` + alice + `),
			('` + accessPublicResult + `', 'PUB-1', 'PUB-1', '` + accessPublicChecks + `', 'check', 1, 'sha', 'tester', repeat('c', 40), 'pass', ` + alice + `)`},
		{"store the nodes the store holds alone", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, parties) values
			('person', 'carol', 'person', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('person', 'dave', 'person', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('session', '` + accessPrivateSession + `', 'session', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('session', '` + accessPublicSession + `', 'session', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('role', '` + accessPrivateRole + `', 'role', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('role', '` + accessPublicRole + `', 'role', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('page', 'role/` + accessPrivateRole + `', 'page', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('page', 'role/` + accessPublicRole + `', 'page', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('lens', '` + accessPrivateLens + `', 'lens', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('lens', '` + accessPublicLens + `', 'lens', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('block', 'lens/` + accessPrivateLens + `#finding', 'block', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('block', 'lens/` + accessPublicLens + `#finding', 'block', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('risk', '` + accessPrivateRisk + `', 'risk', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('risk', '` + accessPublicRisk + `', 'risk', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('constraint', '` + accessPrivateConstraint + `', 'constraint', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('constraint', '` + accessPublicConstraint + `', 'constraint', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('interaction', '` + accessPrivateInteraction + `', 'interaction', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('interaction', '` + accessPublicInteraction + `', 'interaction', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('interaction', '` + accessUnownedInteraction + `', 'interaction', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('interaction', '` + accessReservedInteraction + `', 'interaction', 'author', 'live', now(), ` + alice + `, 0, null, null),
			('requirement', '` + accessPrivateRequirement + `', 'requirement', 'project', 'proposed', now(), ` + alice + `, 0, 'PRIV', null),
			('requirement', '` + accessPublicRequirement + `', 'requirement', 'project', 'settled', now(), ` + alice + `, 0, 'PUB', null),
			('check', '` + accessPrivateCheck + `', 'check', 'project', 'proposed', now(), ` + alice + `, 0, 'PRIV', null),
			('check', '` + accessPublicCheck + `', 'check', 'project', 'settled', now(), ` + alice + `, 0, 'PUB', null)`},
		{"place the sessions in their projects", `insert into session_projects (session_id, project_key) values
			('` + accessPrivateSession + `', 'PRIV'), ('` + accessPublicSession + `', 'PUB')`},
		{"tie the session of PRIV to alice", `insert into session_owners (session_id, login) values ('` + accessPrivateSession + `', 'alice')`},
		{"mark the session pairs filled", `insert into session_projects_filled default values`},
	})
}

type nodeAccessCase struct {
	kind              string
	byRefKey          bool
	hidden, readable  []string
	outsider, insider model.Actor
}

func nodeAccessCases() []nodeAccessCase {
	itemBlock := func(item, id string) string { return item + "/" + id + "#b1" }
	finding := func(lens string) string { return graphstore.FindingID(lens, "finding") }
	cases := []nodeAccessCase{
		{kind: "issue", hidden: []string{"PRIV-1"}, readable: []string{accessIssue}},
		{kind: "artifact", byRefKey: true, hidden: []string{"PRIV-1/secret", "agent/" + accessPrivateSession + "/notes"}, readable: []string{"PUB-1/open"}},
		{kind: "artifact", hidden: []string{accessPrivateDocument, accessConversationFile}, readable: []string{accessPublicDocument}},
		{kind: "block", hidden: []string{"PRIV-1/secret#b1"}, readable: []string{"PUB-1/open#b1"}},
		{kind: "ask", hidden: []string{accessPrivateAsk, accessPrivateDocAsk}, readable: []string{accessPublicAsk, accessPublicDocAsk}},
		{kind: "ask_block", hidden: []string{itemBlock("ask", accessPrivateAsk), itemBlock("ask", accessPrivateDocAsk)},
			readable: []string{itemBlock("ask", accessPublicAsk), itemBlock("ask", accessPublicDocAsk)}},
		{kind: "comment", hidden: []string{accessPrivateComment, accessPrivateDocComment, accessPrivateMessage, accessDirectMessage},
			readable: []string{accessPublicComment, accessPublicDocComment}},
		{kind: "comment_block", hidden: []string{itemBlock("comment", accessPrivateComment), itemBlock("comment", accessPrivateDocComment)},
			readable: []string{itemBlock("comment", accessPublicComment), itemBlock("comment", accessPublicDocComment)}},
		{kind: "message", hidden: []string{accessPrivateMessage, accessDirectMessage}, readable: []string{accessPublicMessage}},
		{kind: "message_block", hidden: []string{itemBlock("message", accessPrivateMessage)}, readable: []string{itemBlock("message", accessPublicMessage)}},
		{kind: "component", hidden: []string{"PRIV/vault"}, readable: []string{"PUB/gate"}},
		{kind: ResultNodeKind, hidden: []string{accessResultOnPrivate, accessResultOfPrivate}, readable: []string{accessPublicResult}},
		{kind: graphstore.KindPerson, hidden: []string{"carol"}, readable: []string{"dave"}, outsider: restrictedOutsider, insider: restrictedInsider},
		{kind: graphstore.KindSession, hidden: []string{accessPrivateSession}, readable: []string{accessPublicSession}},
		{kind: graphstore.KindRole, hidden: []string{accessPrivateRole}, readable: []string{accessPublicRole}},
		{kind: graphstore.KindPage, hidden: []string{graphstore.RolePageID(accessPrivateRole)}, readable: []string{graphstore.RolePageID(accessPublicRole)}},
		{kind: graphstore.KindLensKind, readable: []string{"best-practice", "botec"}},
		{kind: graphstore.KindConstraint, hidden: []string{accessPrivateConstraint}, readable: []string{accessPublicConstraint}},
		{kind: graphstore.KindRequirement, hidden: []string{accessPrivateRequirement}, readable: []string{accessPublicRequirement}},
		{kind: graphstore.KindCheck, hidden: []string{accessPrivateCheck}, readable: []string{accessPublicCheck}},
		{kind: graphstore.KindLens, hidden: []string{accessPrivateLens}, readable: []string{accessPublicLens}},
		{kind: graphstore.KindLensBlock, hidden: []string{finding(accessPrivateLens)}, readable: []string{finding(accessPublicLens)}},
		{kind: graphstore.KindRisk, hidden: []string{accessPrivateRisk}, readable: []string{accessPublicRisk}},
		{kind: graphstore.KindInteraction, hidden: []string{accessPrivateInteraction, accessReservedInteraction},
			readable: []string{accessPublicInteraction, accessUnownedInteraction}},
	}
	for index := range cases {
		if cases[index].outsider.Viewer == nil {
			cases[index].outsider, cases[index].insider = accessOutsider, accessInsider
		}
	}
	return cases
}

func (c nodeAccessCase) check(t *testing.T, ctx context.Context, q store.Queryer) {
	t.Helper()
	var rows []edgeRow
	for _, id := range slices.Concat(c.hidden, c.readable) {
		rows = append(rows, edgeRow{otherKind: c.kind, otherID: id})
	}
	for _, reader := range []struct {
		name string
		who  model.Actor
		want []string
	}{
		{"the outsider " + c.outsider.ID, c.outsider, c.readable},
		{"the insider " + c.insider.ID, c.insider, slices.Concat(c.hidden, c.readable)},
	} {
		nodes, err := resolveNodes(ctx, q, reader.who, c.byRefKey, allScopes, rows)
		if err != nil {
			t.Fatalf("resolve the %s nodes for %s: %v", c.kind, reader.name, err)
		}
		var got []string
		for key := range nodes {
			if key[0] == c.kind {
				got = append(got, key[1])
			}
		}
		slices.Sort(got)
		want := slices.Sorted(slices.Values(reader.want))
		if !slices.Equal(got, want) {
			t.Errorf("%s resolves the %s nodes %v (by ref_key %t), want %v", reader.name, c.kind, got, c.byRefKey, want)
		}
	}
}

// ResolvableKinds is every node kind a read of the graph answers nodes of (ResolvesNodeKind),
// sorted (nodeKinds): the kinds of VisibilityKinds less those the registry holds a predicate for
// and no loader, the block schema's supertag and attribute. model.GraphNode's kind enum is these.
func ResolvableKinds() []string { return slices.Clone(nodeKinds) }

func TestEveryResolvedKindHoldsItsNodeToTheReadersAccess(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	cases := nodeAccessCases()
	for _, kind := range ResolvableKinds() {
		t.Run(kind, func(t *testing.T) {
			seeded := false
			for _, kindCase := range cases {
				if kindCase.kind == kind {
					seeded = true
					kindCase.check(t, ctx, database.Pool)
				}
			}
			if !seeded {
				t.Errorf("the table holds no seed of the node kind %s, so nothing here holds its nodes to the reader's access", kind)
			}
		})
	}
	t.Run("OwedBlockNode", func(t *testing.T) {
		for _, read := range []struct {
			who   model.Actor
			block string
			seen  bool
		}{
			{accessOutsider, "PRIV-1/owed#b1", false},
			{accessInsider, "PRIV-1/owed#b1", true},
			{accessOutsider, "PUB-1/owed#b1", true},
		} {
			block, owed, err := OwedBlockNode(ctx, database.Pool, read.who, read.block)
			if err != nil {
				t.Fatalf("read the owed block %s for %s: %v", read.block, read.who.ID, err)
			}
			if !owed {
				t.Fatalf("the block index of %s is not owed, so the read checks nothing", read.block)
			}
			if block.Seen != read.seen {
				t.Errorf("%s reads the owed block %s as seen %t, want %t", read.who.ID, read.block, block.Seen, read.seen)
			}
		}
	})
	t.Run("RemovedItemBlockNode", func(t *testing.T) {
		for _, read := range []struct {
			who   model.Actor
			block string
			found bool
		}{
			{accessOutsider, "comment/" + accessPrivateComment + "#b2", false},
			{accessInsider, "comment/" + accessPrivateComment + "#b2", true},
			{accessOutsider, "comment/" + accessPublicComment + "#b2", true},
		} {
			_, found, err := RemovedItemBlockNode(ctx, database.Pool, read.who, ItemComment, read.block, 2)
			if err != nil {
				t.Fatalf("read the removed block %s for %s: %v", read.block, read.who.ID, err)
			}
			if found != read.found {
				t.Errorf("%s finds the removed block %s %t, want %t", read.who.ID, read.block, found, read.found)
			}
		}
	})
	t.Run("DeletedDocumentBlockNames", func(t *testing.T) {
		if _, err := database.Pool.Exec(ctx, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			select id, now(), created_by, 1 from artifacts where id = any($1::uuid[])`, []string{accessPrivateDocument, accessPublicDocument}); err != nil {
			t.Fatalf("mark the two documents deleted: %v", err)
		}
		blocks := []DocumentBlockAddress{{Document: "PRIV-1/secret", Block: "b1"}, {Document: "PUB-1/open", Block: "b1"}}
		for _, read := range []struct {
			who  model.Actor
			want []int
		}{{accessOutsider, []int{1}}, {restrictedOutsider, []int{1}}, {accessInsider, []int{0, 1}}, {model.ServerReader, []int{0, 1}}} {
			names, err := DeletedDocumentBlockNames(ctx, database.Pool, read.who, blocks)
			if err != nil {
				t.Fatalf("name the blocks of the deleted documents for %s: %v", read.who.ID, err)
			}
			if got := slices.Sorted(maps.Keys(names)); !slices.Equal(got, read.want) {
				t.Errorf("%s reads the delete marks of the blocks %v of %v, want %v", read.who.ID, got, blocks, read.want)
			}
		}
		if _, err := DeletedDocumentBlockNames(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, blocks); !errors.Is(err, ErrNoViewer) {
			t.Errorf("an actor with no viewer reads the delete marks with the error %v, want ErrNoViewer", err)
		}
	})
}

func TestTheRegistryRefusesAResolvedKindWithNoAccessRule(t *testing.T) {
	t.Parallel()
	if err := registryRefusal(nodeRegistry); err != nil {
		t.Fatalf("the registry this build holds is refused: %v", err)
	}
	withoutRule := maps.Clone(nodeRegistry)
	withoutRule["issue"] = resolvedKind(loadIssueNodes)
	err := registryRefusal(withoutRule)
	if err == nil || !strings.Contains(err.Error(), "the node kind issue ") {
		t.Errorf("a registry whose issue entry resolves with no access rule is refused with %v, want a refusal that names the kind issue", err)
	}
	unresolved := maps.Clone(nodeRegistry)
	unresolved["supertag"] = unresolvedKind()
	if err := registryRefusal(unresolved); err != nil {
		t.Errorf("a kind no read resolves, which carries no loader and no access rule, is refused: %v", err)
	}
}

func readsANode(statement string) bool {
	return (strings.Contains(statement, VisibilityMarker) || strings.Contains(statement, "going_request_sources")) &&
		!strings.Contains(statement, EdgesTag) && statement != ClosureTag+linksOutQuery() && statement != ClosureTag+linksInQuery()
}

func TestAReadThatSeesEveryRowBindsNoAccessRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run, _ := seedShortCardReplayRun(t, ctx, tx, accessOutsider)
	if _, err := tx.Exec(ctx, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', $2)`, run, accessIssue); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	record := func(who model.Actor) map[string][]string {
		t.Helper()
		reads := map[string]func(q *recordingQueryer) error{
			"Node of " + accessIssue: func(q *recordingQueryer) error {
				_, _, err := Node(ctx, q, who, "issue", accessIssue, true)
				return err
			},
			"Edges into " + accessIssue: func(q *recordingQueryer) error {
				_, err := Edges(ctx, q, who, Query{Direction: "in", Kind: "issue", ID: accessIssue})
				return err
			},
			"Closure of " + accessIssue: func(q *recordingQueryer) error {
				_, err := Closure(ctx, q, who, accessIssue, text.Origins{})
				return err
			},
			"ShortCardSourcesReadable": func(q *recordingQueryer) error {
				_, err := ShortCardSourcesReadable(ctx, q, *who.Viewer, run)
				return err
			},
			"interactionFrames": func(q *recordingQueryer) error {
				_, err := interactionFrames(ctx, q, who, run)
				return err
			},
			"Node of saved interaction": func(q *recordingQueryer) error {
				_, _, err := Node(ctx, q, who, graphstore.KindInteraction, run, false)
				return err
			},
		}
		statements := map[string][]string{}
		for name, read := range reads {
			recorder := &recordingQueryer{inner: database.Pool}
			if err := read(recorder); err != nil {
				t.Fatalf("%s for %s: %v", name, who.ID, err)
			}
			statements[name] = recorder.statements
		}
		return statements
	}
	for name, who := range map[string]model.Actor{
		"the server":                             model.ServerReader,
		"an open viewer with no private project": {Kind: "user", ID: "bob", Viewer: &model.Viewer{Open: true}},
	} {
		for read, statements := range record(who) {
			for index, statement := range statements {
				if strings.Contains(statement, access.Marker) {
					t.Errorf("statement %d of the %s read, for %s, binds an access rule, though the reader sees every row:\n%s", index+1, read, name, statement)
				}
			}
		}
	}
	for read, statements := range record(accessOutsider) {
		nodeReads := 0
		for index, statement := range statements {
			if !readsANode(statement) {
				continue
			}
			nodeReads++
			if !strings.Contains(statement, access.Marker) {
				t.Errorf("statement %d of the %s read, for the outsider, reads a node and binds no access rule:\n%s", index+1, read, statement)
			}
		}
		if nodeReads == 0 {
			t.Errorf("the %s read, for the outsider, sent no statement that reads a node, so it checks nothing", read)
		}
	}
}
