package refs

import (
	"context"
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
	accessOutsider = model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB"}}}
	accessInsider  = model.Actor{Kind: "user", ID: "alice",
		Viewer: &model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}}
	restrictedOutsider = model.Actor{Kind: "user", ID: "frank",
		Viewer: &model.Viewer{Person: "frank", Restricted: true, AnyPrivate: true, Sees: []string{"PUB"}}}
	restrictedInsider = model.Actor{Kind: "user", ID: "erin",
		Viewer: &model.Viewer{Person: "erin", Restricted: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}}
)

const (
	accessIssue          = "PUB-1"
	accessPrivateSession = "session-of-priv"
	accessPublicSession  = "session-of-pub"
	accessPrivateRole    = "legion-priv-worker"
	accessPublicRole     = "legion-pub-worker"

	accessPrivateComment      = "acce5500-0000-4000-8000-000000000101"
	accessPublicComment       = "acce5500-0000-4000-8000-000000000102"
	accessPrivateAsk          = "acce5500-0000-4000-8000-000000000201"
	accessPublicAsk           = "acce5500-0000-4000-8000-000000000202"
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
	accessPrivateDocument     = "acce5500-0000-4000-8000-000000000601"
	accessPublicDocument      = "acce5500-0000-4000-8000-000000000602"
	accessMovedDocument       = "acce5500-0000-4000-8000-000000000603"
	accessConversationFile    = "acce5500-0000-4000-8000-000000000604"
	accessPrivateOwed         = "acce5500-0000-4000-8000-000000000605"
	accessPublicOwed          = "acce5500-0000-4000-8000-000000000606"
	accessPublicChecks        = "acce5500-0000-4000-8000-000000000607"
	accessPrivateChecks       = "acce5500-0000-4000-8000-000000000608"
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
			('PUB-2', 'PUB', 2, 'The issue the moved document leaves', ` + alice + `, 'U'),
			('PRIV-1', 'PRIV', 1, 'An issue of PRIV', ` + alice + `, 'U'),
			('PRIV-2', 'PRIV', 2, 'The issue of PRIV the moved document moves into', ` + alice + `, 'U')`},
		{"create the documents", `insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, created_by) values
			('` + accessPrivateDocument + `', 'PRIV-1', 'PRIV', null, 'secret', 'secret', 'doc', ` + alice + `),
			('` + accessPublicDocument + `', 'PUB-1', 'PUB', null, 'open', 'open', 'doc', ` + alice + `),
			('` + accessMovedDocument + `', 'PUB-2', 'PUB', null, 'moved', 'moved', 'doc', ` + alice + `),
			('` + accessConversationFile + `', null, null, '` + accessPrivateSession + `', 'notes', 'notes', 'doc', ` + alice + `),
			('` + accessPrivateOwed + `', 'PRIV-1', 'PRIV', null, 'owed', 'owed', 'doc', ` + alice + `),
			('` + accessPublicOwed + `', 'PUB-1', 'PUB', null, 'owed', 'owed', 'doc', ` + alice + `),
			('` + accessPublicChecks + `', 'PUB-1', 'PUB', null, 'checks', 'checks', 'doc', ` + alice + `),
			('` + accessPrivateChecks + `', 'PRIV-1', 'PRIV', null, 'checks', 'checks', 'doc', ` + alice + `)`},
		{"version the documents", `insert into artifact_versions (artifact_id, number, authors, markdown)
			select id, 1, '[{"kind":"user","id":"alice"}]', case when slug = 'owed' then E'# Owed\n\nAn owed block.\n' end from artifacts`},
		{"index the documents' blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b1', ref_key || '#b1', 'paragraph', 'sha', 'Block of ' || slug, 1, now() from artifacts
			where id in ('` + accessPrivateDocument + `', '` + accessPublicDocument + `', '` + accessMovedDocument + `')`},
		{"cite the issue from the blocks of PRIV's and the moved document", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select id, 'b1', ref_key || '#b1', 'issue', '` + accessIssue + `', 'mentions', 1 from artifacts
			where id in ('` + accessPrivateDocument + `', '` + accessMovedDocument + `')`},
		{"move the document into PRIV", `update artifacts set issue_key = 'PRIV-2', project_key = 'PRIV' where id = '` + accessMovedDocument + `'`},
		{"create the comments", `insert into comments (id, issue_key, author, body) values
			('` + accessPrivateComment + `', 'PRIV-1', ` + alice + `, 'A comment of PRIV that cites PUB-1'),
			('` + accessPublicComment + `', 'PUB-1', ` + alice + `, 'A comment of PUB')`},
		{"cite the issue from PRIV's comment", `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '` + accessPrivateComment + `', 'issue', '` + accessIssue + `')`},
		{"index the comments' blocks", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, removed_at)
			select c.id, b.block_id, 'comment/' || c.id || '#' || b.block_id, b.position, 'paragraph', 'sha', 'Block of a comment', 1, now(),
				case when b.position is null then now() end
			from comments c cross join (values ('b1', 0), ('b2', null)) b (block_id, position)
			where c.id in ('` + accessPrivateComment + `', '` + accessPublicComment + `')`},
		{"create the asks", `insert into asks (id, issue_key, author, question) values
			('` + accessPrivateAsk + `', 'PRIV-1', ` + alice + `, 'An ask of PRIV'),
			('` + accessPublicAsk + `', 'PUB-1', ` + alice + `, 'An ask of PUB')`},
		{"index the asks' blocks", `insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select id, 'b1', 'ask/' || id || '#b1', 0, 'paragraph', 'sha', 'Block of an ask', 1, now() from asks
			where id in ('` + accessPrivateAsk + `', '` + accessPublicAsk + `')`},
		{"create the messages", `insert into messages (id, issue_key, target, author, body) values
			('` + accessPrivateMessage + `', 'PRIV-1', null, ` + alice + `, 'A message of PRIV'),
			('` + accessPublicMessage + `', 'PUB-1', null, ` + alice + `, 'A message of PUB'),
			('` + accessDirectMessage + `', null, 'session:` + accessPrivateSession + `', ` + alice + `, 'A direct message to the session of PRIV')`},
		{"index the messages' blocks", `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			select id, 'b1', 'message/' || id || '#b1', 0, 'paragraph', 'sha', 'Block of a message', now(), now() from messages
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
			('block', 'lens/` + accessPrivateLens + `#finding', 'finding', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('block', 'lens/` + accessPublicLens + `#finding', 'finding', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('risk', '` + accessPrivateRisk + `', 'risk', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('risk', '` + accessPublicRisk + `', 'risk', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('constraint', '` + accessPrivateConstraint + `', 'constraint', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('constraint', '` + accessPublicConstraint + `', 'constraint', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('interaction', '` + accessPrivateInteraction + `', 'interaction', 'project', 'live', now(), ` + alice + `, 0, 'PRIV', null),
			('interaction', '` + accessPublicInteraction + `', 'interaction', 'project', 'live', now(), ` + alice + `, 0, 'PUB', null),
			('interaction', '` + accessUnownedInteraction + `', 'interaction', 'project', 'live', now(), ` + alice + `, 0, null, null),
			('interaction', '` + accessReservedInteraction + `', 'interaction', 'author', 'live', now(), ` + alice + `, 0, null, null),
			('message', '` + accessDirectMessage + `', 'message', 'project', 'live', now(), ` + alice + `, 0, null,
				array['person:alice', 'session:` + accessPrivateSession + `'])`},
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
		{kind: "block", hidden: []string{"PUB-2/moved#b1"}},
		{kind: "ask", hidden: []string{accessPrivateAsk}, readable: []string{accessPublicAsk}},
		{kind: "ask_block", hidden: []string{itemBlock("ask", accessPrivateAsk)}, readable: []string{itemBlock("ask", accessPublicAsk)}},
		{kind: "comment", hidden: []string{accessPrivateComment}, readable: []string{accessPublicComment}},
		{kind: "comment_block", hidden: []string{itemBlock("comment", accessPrivateComment)}, readable: []string{itemBlock("comment", accessPublicComment)}},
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
	return strings.Contains(statement, VisibilityMarker) && !strings.Contains(statement, EdgesTag) &&
		statement != ClosureTag+linksOutQuery() && statement != ClosureTag+linksInQuery()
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
				_, err := ShortCardSourcesReadable(ctx, q, who, run)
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

func TestLoaderScopesSkipOnlyAccessDeniedSources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin scope fixtures: %v", err)
	}
	defer tx.Rollback(ctx)
	document := func(issue, project, slug string, primary bool) string {
		return insertScopeRow(t, tx, slug, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, $3, $3, 'doc', $4, '{"kind":"user","id":"alice"}')
			returning id::text`, issue, project, slug, primary)
	}
	spec := document("PUB-1", "PUB", "spec", true)
	hiddenSpec := document("PUB-2", "PRIV", "spec", true)
	directDocument := document("PUB-1", "PUB", "direct", false)
	reserved := document("PUB-1", "PUB", "reserved", false)
	combined := document("PRIV-1", "PRIV", "reserved", false)
	for _, id := range []string{reserved, combined} {
		var key string
		if err := tx.QueryRow(ctx, `select ref_key from artifacts where id = $1`, id).Scan(&key); err != nil {
			t.Fatalf("read reserved document key: %v", err)
		}
		reserveForAuthor(t, tx, "artifact", key)
	}
	anchor := func(table, id, doc string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `update `+table+` set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, id, doc); err != nil {
			t.Fatalf("anchor %s %s: %v", table, id, err)
		}
	}
	hiddenAsk := insertScopeAsk(t, tx, "PUB-1", "anchor", accessPrivateDocument)
	hiddenComment := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: accessPrivateDocument})
	fileComment := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: accessConversationFile})
	blockAsk := insertScopeBlockAsk(t, tx, "PUB-1", accessPrivateDocument, "q1")
	anchor("asks", blockAsk, accessPublicDocument)
	reservedAsk := insertScopeAsk(t, tx, "PUB-1", "anchor", reserved)
	combinedAsk := insertScopeAsk(t, tx, "PUB-1", "anchor", combined)
	reservedComment := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: reserved})
	combinedComment := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: combined})
	anchor("asks", accessPrivateAsk, accessPublicDocument)
	anchor("comments", accessPrivateComment, accessPublicDocument)
	hiddenAskReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", askID: accessPrivateAsk})
	hiddenReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", replyTo: accessPrivateComment})
	deepHiddenReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", replyTo: hiddenReply})
	askFallback := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: accessPrivateDocument, askID: blockAsk})
	publicReservedAsk := insertScopeAsk(t, tx, "PUB-1", "anchor", accessPublicDocument)
	reserveForAuthor(t, tx, "ask", publicReservedAsk)
	authorOnlyAskReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", askID: publicReservedAsk})
	authorOnlyAskParentReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", replyTo: authorOnlyAskReply})
	authorOnlyAskBlockReply := insertScopeRow(t, tx, "reply to the reserved ask reply's block", `
		insert into comments (issue_key, author, body, reply_to, replies_to_block)
		select 'PUB-1', '{"kind":"user","id":"alice"}', 'reply', c.id, 'comment/' || c.id::text || '#b1' from comments c where c.id = $1
		returning id::text`, authorOnlyAskReply)
	directBeforeReservedAsk := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: directDocument, askID: publicReservedAsk})
	combinedIntermediateAsk := insertScopeAsk(t, tx, "PRIV-1", "anchor", accessPublicDocument)
	reserveForAuthor(t, tx, "ask", combinedIntermediateAsk)
	combinedAskReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", askID: combinedIntermediateAsk})
	combinedIntermediateComment := insertScopeComment(t, tx, scopeComment{issueKey: "PRIV-1", anchor: accessPublicDocument})
	reserveForAuthor(t, tx, "comment", combinedIntermediateComment)
	combinedReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", replyTo: combinedIntermediateComment})
	reservedIntermediateComment := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: accessPublicDocument})
	reserveForAuthor(t, tx, "comment", reservedIntermediateComment)
	authorOnlyReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", replyTo: reservedIntermediateComment})
	hiddenReservedAsk := insertScopeAsk(t, tx, "PRIV-1", "anchor", reserved)
	hiddenReservedAskReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", askID: hiddenReservedAsk})
	hiddenReservedComment := insertScopeComment(t, tx, scopeComment{issueKey: "PRIV-1", anchor: reserved})
	hiddenReservedCommentReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", replyTo: hiddenReservedComment})
	hiddenCombinedDocumentAsk := insertScopeAsk(t, tx, "PRIV-1", "anchor", combined)
	hiddenCombinedDocumentAskReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", askID: hiddenCombinedDocumentAsk})
	directThread := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: directDocument})
	hiddenOtherSpec := document("PRIV-2", "PRIV", "spec", true)
	publicReservedBlockAsk := insertScopeBlockAsk(t, tx, "PUB-1", accessPublicDocument, "q2")
	reservedAnchorBeforeAsk := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: reserved, askID: publicReservedBlockAsk, replyTo: directThread})
	hiddenAnchorBeforeAsk := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", anchor: accessPrivateDocument, askID: publicReservedBlockAsk, replyTo: directThread})
	reservedOwnerBeforeAsk := insertScopeComment(t, tx, scopeComment{artifactID: reserved, askID: publicReservedBlockAsk, replyTo: directThread})
	hiddenSpecAfterAsk := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-2", askID: publicReservedBlockAsk})
	bareComment := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1"})
	cycleComment := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", replyTo: bareComment})
	if _, err := tx.Exec(ctx, `update comments set reply_to = $1 where id = $2`, cycleComment, bareComment); err != nil {
		t.Fatalf("close comment cycle: %v", err)
	}
	parentReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", replyTo: hiddenComment})
	parentAskReply := insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", askID: hiddenAsk})
	parentBlockReply := insertScopeRow(t, tx, "reply to the anchored comment's block", `
		insert into comments (issue_key, author, body, reply_to, replies_to_block)
		select 'PUB-1', '{"kind":"user","id":"alice"}', 'reply', c.id, 'comment/' || c.id::text || '#b1' from comments c where c.id = $1
		returning id::text`, hiddenComment)
	message := insertScopeMessage(t, tx, "PUB-2")
	messageReply := insertScopeRow(t, tx, "message reply", `
		insert into messages (issue_key, author, body, in_reply_to)
		values ('PUB-2', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text`, message)
	messageBlockReply := insertScopeRow(t, tx, "message block reply", `
		insert into messages (issue_key, author, body, in_reply_to, replies_to_block)
		select 'PUB-2', '{"kind":"user","id":"alice"}', 'reply', m.id, 'message/' || m.id::text || '#b1' from messages m where m.id = $1
		returning id::text`, message)
	for _, item := range []struct{ kind, id string }{
		{"ask", hiddenAsk}, {"comment", hiddenComment},
		{"comment", authorOnlyAskReply},
	} {
		if _, err := tx.Exec(ctx, `
			insert into `+item.kind+`_blocks (`+item.kind+`_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, removed_at)
			select $1::uuid, block_id, $2 || '/' || $1::text || '#' || block_id, position, 'paragraph', 'sha', 'block', 1, now(),
			       case when position is null then now() end
			from (values ('b1', 0), ('b2', null)) b(block_id, position)`, item.id, item.kind); err != nil {
			t.Fatalf("index the %s's blocks: %v", item.kind, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		select m.id, 'b1', 'message/' || m.id::text || '#b1', 0, 'paragraph', 'sha', 'block', now(), now() from messages m where m.id = $1`, message); err != nil {
		t.Fatalf("index message block: %v", err)
	}
	type scopeCase struct {
		name, kind, id         string
		outsider, insider      string
		parent, removed, every bool
	}
	cases := []scopeCase{
		{name: "ask anchor", kind: "ask", id: hiddenAsk, insider: accessPrivateDocument},
		{name: "comment anchor", kind: "comment", id: hiddenComment, insider: accessPrivateDocument},
		{name: "conversation anchor", kind: "comment", id: fileComment, insider: accessConversationFile},
		{name: "block before anchor", kind: "ask", id: blockAsk, insider: accessPrivateDocument},
		{name: "comment anchor before ask", kind: "comment", id: askFallback, insider: accessPrivateDocument},
		{name: "reserved ask anchor", kind: "ask", id: reservedAsk, insider: reserved},
		{name: "combined ask anchor", kind: "ask", id: combinedAsk, insider: combined},
		{name: "reserved comment anchor", kind: "comment", id: reservedComment, insider: reserved},
		{name: "combined comment anchor", kind: "comment", id: combinedComment, insider: combined},
		{name: "hidden intermediate ask", kind: "comment", id: hiddenAskReply, outsider: spec, insider: accessPublicDocument},
		{name: "hidden intermediate comment", kind: "comment", id: hiddenReply, outsider: spec, insider: accessPublicDocument},
		{name: "deep hidden intermediate comment", kind: "comment", id: deepHiddenReply, outsider: spec, insider: accessPublicDocument},
		{name: "author-only intermediate ask", kind: "comment", id: authorOnlyAskReply, outsider: spec, insider: accessPublicDocument, every: true},
		{name: "author-only ask comment block holder", kind: "comment_block", id: "comment/" + authorOnlyAskReply + "#b1", outsider: spec, insider: accessPublicDocument, parent: true, every: true},
		{name: "author-only ask reply parent", kind: "comment", id: authorOnlyAskParentReply, outsider: spec, insider: accessPublicDocument, parent: true, every: true},
		{name: "author-only ask quoted block parent", kind: "comment", id: authorOnlyAskBlockReply, outsider: spec, insider: accessPublicDocument, parent: true, every: true},
		{name: "direct document before author-only ask", kind: "comment", id: directBeforeReservedAsk, outsider: directDocument, insider: directDocument, every: true},
		{name: "combined intermediate ask", kind: "comment", id: combinedAskReply, outsider: spec, insider: accessPublicDocument},
		{name: "author-only intermediate comment", kind: "comment", id: authorOnlyReply, insider: accessPublicDocument},
		{name: "combined intermediate comment", kind: "comment", id: combinedReply, insider: accessPublicDocument},
		{name: "hidden ask with reserved document", kind: "comment", id: hiddenReservedAskReply, insider: reserved},
		{name: "hidden comment with reserved document", kind: "comment", id: hiddenReservedCommentReply, insider: reserved},
		{name: "hidden ask with combined document", kind: "comment", id: hiddenCombinedDocumentAskReply, insider: combined},
		{name: "reserved comment anchor before author-only ask", kind: "comment", id: reservedAnchorBeforeAsk, insider: reserved, every: true},
		{name: "hidden comment anchor before author-only ask", kind: "comment", id: hiddenAnchorBeforeAsk, insider: accessPrivateDocument},
		{name: "reserved comment owner before author-only ask", kind: "comment", id: reservedOwnerBeforeAsk, insider: reserved, every: true},
		{name: "author-only ask before a hidden issue spec", kind: "comment", id: hiddenSpecAfterAsk, insider: accessPublicDocument},
		{name: "comment cycle", kind: "comment", id: cycleComment},
		{name: "reply parent", kind: "comment", id: parentReply, insider: accessPrivateDocument, parent: true},
		{name: "ask parent", kind: "comment", id: parentAskReply, insider: accessPrivateDocument, parent: true},
		{name: "reply block parent", kind: "comment", id: parentBlockReply, insider: accessPrivateDocument, parent: true},
		{name: "ask block holder", kind: "ask_block", id: "ask/" + hiddenAsk + "#b1", insider: accessPrivateDocument, parent: true},
		{name: "comment block holder", kind: "comment_block", id: "comment/" + hiddenComment + "#b1", insider: accessPrivateDocument, parent: true},
		{name: "removed ask block holder", kind: "ask", id: "ask/" + hiddenAsk + "#b2", insider: accessPrivateDocument, parent: true, removed: true},
		{name: "removed comment block holder", kind: "comment", id: "comment/" + hiddenComment + "#b2", insider: accessPrivateDocument, parent: true, removed: true},
		{name: "message with no readable document", kind: "message", id: message, insider: hiddenSpec},
		{name: "message parent", kind: "message", id: messageReply, insider: hiddenSpec, parent: true},
		{name: "message reply block parent", kind: "message", id: messageBlockReply, insider: hiddenSpec, parent: true},
		{name: "message block holder", kind: "message_block", id: "message/" + message + "#b1", insider: hiddenSpec, parent: true},
	}
	for _, ask := range []struct {
		name, id, document string
		reserved           bool
	}{
		{"author-only ask on a block", publicReservedBlockAsk, accessPublicDocument, true},
		{"author-only ask of a document", insertScopeAsk(t, tx, nil, "artifact_id", accessPublicDocument), accessPublicDocument, true},
		{"author-only ask of another issue", insertScopeAsk(t, tx, "PUB-2", "", nil), hiddenSpec, true},
		{"hidden ask on a block", insertScopeBlockAsk(t, tx, "PRIV-1", accessPublicDocument, "q3"), accessPublicDocument, false},
		{"hidden ask of a document", insertScopeAsk(t, tx, nil, "artifact_id", accessPrivateDocument), accessPrivateDocument, false},
		{"hidden ask of another issue", insertScopeAsk(t, tx, "PRIV-2", "", nil), hiddenOtherSpec, false},
	} {
		if ask.reserved {
			reserveForAuthor(t, tx, "ask", ask.id)
		}
		cases = append(cases,
			scopeCase{name: ask.name, kind: "comment", id: insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", askID: ask.id}),
				outsider: spec, insider: ask.document, every: ask.reserved},
			scopeCase{name: ask.name + " in a readable thread", kind: "comment", id: insertScopeComment(t, tx, scopeComment{issueKey: "PUB-1", askID: ask.id, replyTo: directThread}),
				outsider: directDocument, insider: ask.document, every: ask.reserved})
	}
	for _, one := range cases {
		t.Run(one.name, func(t *testing.T) {
			readers := []struct {
				who  model.Actor
				want string
			}{{accessOutsider, one.outsider}, {accessInsider, one.insider}}
			if one.every {
				readers = append(readers, readers[0], readers[1])
				readers[2].who, readers[3].who = openOutsider, openInsider
			}
			for _, reader := range readers {
				var node model.GraphNode
				var found bool
				var err error
				if one.removed {
					node, found, err = RemovedItemBlockNode(ctx, tx, reader.who, ItemKind(one.kind), one.id, 2)
				} else {
					node, found, err = Node(ctx, tx, reader.who, one.kind, one.id, false)
				}
				if err != nil || !found {
					t.Fatalf("%s reads %s: found %t, error %v", reader.who.ID, one.id, found, err)
				}
				got := node.QuestionDocument
				if one.parent {
					if node.Parent == nil {
						t.Fatalf("%s reads %s without its readable parent", reader.who.ID, one.id)
					}
					got = node.Parent.QuestionDocument
				}
				if want := (model.TextScope{Named: true, Document: reader.want}); got != want {
					t.Errorf("%s reads %s scope %#v, want %#v (every-project=%t)", reader.who.ID, one.id, got, want, access.SeesEveryRow(*reader.who.Viewer))
				}
			}
		})
	}
	t.Run("every-row reader retains the original document", func(t *testing.T) {
		node, found, err := Node(ctx, tx, openOutsider, "comment", hiddenComment, false)
		if err != nil || !found {
			t.Fatalf("read anchored comment: found %t, error %v", found, err)
		}
		if want := (model.TextScope{Named: true, Document: accessPrivateDocument}); node.QuestionDocument != want {
			t.Errorf("every-row reader scope %#v, want %#v", node.QuestionDocument, want)
		}
	})
	t.Run("names-only read omits scope", func(t *testing.T) {
		nodes, err := resolveNodes(ctx, tx, accessOutsider, false, noScopes, []edgeRow{
			{otherKind: "comment", otherID: hiddenComment},
			{otherKind: "comment_block", otherID: "comment/" + hiddenComment + "#b1"},
		})
		if err != nil {
			t.Fatalf("read names only: %v", err)
		}
		if len(nodes) != 2 {
			t.Fatalf("names-only read returned %d nodes, want 2", len(nodes))
		}
		for key, node := range nodes {
			if node.QuestionDocument.Named {
				t.Errorf("names-only %v names scope %#v", key, node.QuestionDocument)
			}
			if node.Parent != nil && node.Parent.Kind == "comment" && node.Parent.QuestionDocument.Named {
				t.Errorf("names-only %v names holder scope %#v", key, node.Parent.QuestionDocument)
			}
		}
	})
}
