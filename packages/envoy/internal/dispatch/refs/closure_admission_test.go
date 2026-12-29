package refs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	admissionRetired            = "ad315500-0000-4000-8000-000000000001"
	admissionPrivateRetired     = "ad315500-0000-4000-8000-000000000002"
	admissionRetiredDeleted     = "ad315500-0000-4000-8000-000000000003"
	admissionRetiredRestored    = "ad315500-0000-4000-8000-000000000004"
	admissionRetiredCharter     = "ad315500-0000-4000-8000-000000000005"
	admissionDeleted            = "ad315500-0000-4000-8000-000000000006"
	admissionStaleLens          = "ad315500-0000-4000-8000-000000000007"
	admissionFreshLens          = "ad315500-0000-4000-8000-000000000008"
	admissionReservedConstraint = "ad315500-0000-4000-8000-000000000009"
	admissionUndecodedComment   = "ad315500-0000-4000-8000-000000000010"

	undecodableAuthor = `"not an actor"`
	decodableAuthor   = `{"kind":"user","id":"alice"}`
)

var admissionReaders = []struct {
	name string
	who  model.Actor
}{
	{"the outsider bob", accessOutsider},
	{"the insider alice", accessInsider},
	{"the restricted outsider frank", restrictedOutsider},
	{"the restricted insider erin", restrictedInsider},
	{"the server", model.ServerReader},
}

func seedAdmissionStates(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedNodeAccess(t, ctx, pool)
	const alice = `'` + decodableAuthor + `'`
	documents := `'` + strings.Join([]string{admissionRetired, admissionPrivateRetired, admissionRetiredDeleted,
		admissionRetiredRestored, admissionRetiredCharter, admissionDeleted}, `', '`) + `'`
	comment := `('comment', '` + accessPublicComment + `', `
	seedInOneTransaction(t, ctx, pool, "admission fixture", []struct{ what, statement string }{
		{"create the retired and deleted documents", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
			('` + admissionRetired + `', 'PUB-2', 'PUB', 'retired', 'retired', 'doc', ` + alice + `),
			('` + admissionPrivateRetired + `', 'PRIV-2', 'PRIV', 'retired', 'retired', 'doc', ` + alice + `),
			('` + admissionRetiredDeleted + `', 'PUB-2', 'PUB', 'retired-deleted', 'retired-deleted', 'doc', ` + alice + `),
			('` + admissionRetiredRestored + `', 'PUB-2', 'PUB', 'retired-restored', 'retired-restored', 'doc', ` + alice + `),
			('` + admissionRetiredCharter + `', null, 'PUB', 'retired-charter', 'retired-charter', 'doc', ` + alice + `),
			('` + admissionDeleted + `', 'PUB-2', 'PUB', 'deleted', 'deleted', 'doc', ` + alice + `)`},
		{"version them", `insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[` + decodableAuthor + `]' from artifacts where id in (` + documents + `)`},
		{"index a block of the document a delete marks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ('` + admissionDeleted + `', 'b1', 'PUB-2/deleted#b1', 'paragraph', 'sha', 'Block of a deleted document', 1, now())`},
		{"retire five of them", `insert into artifact_retirements (artifact_id) values
			('` + admissionRetired + `'), ('` + admissionPrivateRetired + `'), ('` + admissionRetiredDeleted + `'),
			('` + admissionRetiredRestored + `'), ('` + admissionRetiredCharter + `')`},
		{"mark two of them deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values
			('` + admissionRetiredDeleted + `', now(), ` + alice + `, 1),
			('` + admissionDeleted + `', now(), ` + alice + `, 1)`},
		{"count a delete a restore undid", `insert into artifact_deletions (artifact_id, delete_count) values ('` + admissionRetiredRestored + `', 1)`},
		{"index a block of the direct message", `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ('` + accessDirectMessage + `', 'b1', 'message/` + accessDirectMessage + `#b1', 0, 'paragraph', 'sha', 'Block of a direct message', now(), now())`},
		{"write the comment whose author a test spoils", `insert into comments (id, issue_key, author, body)
			values ('` + admissionUndecodedComment + `', 'PUB-2', ` + alice + `, 'A comment on PUB-2 that cites PUB-1')`},
		{"store the gone person, the stale and the fresh lens and the reserved constraint", `insert into graph_nodes
			(kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties) values
			('person', 'gone', 'person', 'project', 'gone', '{}', now(), ` + alice + `, 0, null, null),
			('lens', '` + admissionStaleLens + `', 'lens', 'project', 'live', '{"artifact_id": "` + admissionRetired + `"}', now(), ` + alice + `, 0, 'PUB', null),
			('lens', '` + admissionFreshLens + `', 'lens', 'project', 'live', '{"artifact_id": "` + accessPublicDocument + `"}', now(), ` + alice + `, 0, 'PUB', null),
			('constraint', '` + admissionReservedConstraint + `', 'constraint', 'author', 'live', '{}', now(), ` + alice + `, 0, 'PUB', null)`},
		{"place both lenses on PUB-1's document", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('lens', '` + admissionStaleLens + `', 'part_of', 'artifact', 'PUB-1/open', now(), ` + alice + `, 0, true),
			('lens', '` + admissionFreshLens + `', 'part_of', 'artifact', 'PUB-1/open', now(), ` + alice + `, 0, true)`},
		{"link PUB-1's own content to the nodes around it", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			` + comment + `'issue', 'PUB-2', 'mentions'),
			('ask', '` + accessPublicAsk + `', 'issue', 'PUB-2', 'blocks'),
			` + comment + `'artifact', 'PUB-2/retired', 'mentions'),
			('ask', '` + accessPublicAsk + `', 'artifact', 'PUB-2/retired-restored', 'blocks'),
			` + comment + `'artifact', 'PRIV-2/retired', 'mentions'),
			` + comment + `'issue', 'PRIV-2', 'mentions'),
			` + comment + `'artifact', 'PUB-2/retired-deleted', 'mentions'),
			` + comment + `'artifact', 'PUB-2/deleted', 'mentions'),
			` + comment + `'artifact', 'agent/` + accessPrivateSession + `/notes', 'mentions'),
			` + comment + `'artifact', 'PUB-1/missing', 'mentions'),
			` + comment + `'person', 'gone', 'mentions'),
			` + comment + `'person', 'dave', 'mentions'),
			` + comment + `'lens', '` + admissionStaleLens + `', 'mentions'),
			` + comment + `'lens', '` + admissionFreshLens + `', 'mentions'),
			` + comment + `'constraint', '` + admissionReservedConstraint + `', 'mentions'),
			` + comment + `'supertag', 'check', 'mentions'),
			` + comment + `'result', '` + accessPublicResult + `', 'mentions'),
			` + comment + `'component', 'PUB/gate', 'mentions'),
			` + comment + `'component', 'PRIV/vault', 'mentions')`},
		{"link the nodes around PUB-1 to it", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('issue', 'PUB-2', 'issue', 'PUB-1', 'mentions'),
			('artifact', '` + admissionRetired + `', 'issue', 'PUB-1', 'mentions'),
			('comment', '` + admissionUndecodedComment + `', 'issue', 'PUB-1', 'mentions'),
			('comment', '` + accessPublicDocComment + `', 'issue', 'PUB-1', 'mentions'),
			('ask', '` + accessPublicDocAsk + `', 'issue', 'PUB-1', 'mentions'),
			('ask', '` + accessPrivateAsk + `', 'issue', 'PUB-1', 'mentions')`},
	})
}

func setCommentAuthor(t *testing.T, ctx context.Context, pool *store.Pool, comment, author string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update comments set author = $1::jsonb where id = $2`, author, comment); err != nil {
		t.Fatalf("store the author %s on the comment %s: %v", author, comment, err)
	}
}

func admissionCharterRef(t *testing.T, ctx context.Context, q store.Queryer) string {
	t.Helper()
	var refKey string
	if err := q.QueryRow(ctx, `select ref_key from artifacts where id = $1`, admissionRetiredCharter).Scan(&refKey); err != nil {
		t.Fatalf("read the address of the retired project document: %v", err)
	}
	return refKey
}

func admissionCensusRows(t *testing.T, ctx context.Context, q store.Queryer) []linkRow {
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
	add(graphstore.KindArtifact, "PRIV-2/retired", "PUB-2/retired-deleted", admissionCharterRef(t, ctx, q), "PUB-2/deleted", "PUB-1/missing")
	add(BlockNodeKind, "PUB-2/deleted#b1", "PUB-1/open#missing")
	add(ItemComment.BlockKind(), "comment/"+accessPublicComment+"#b2")
	add(ItemMessage.BlockKind(), "message/"+accessDirectMessage+"#b1")
	add(string(ItemComment), admissionUndecodedComment, strings.ToUpper(accessPublicComment))
	add(graphstore.KindPerson, "gone", "nobody")
	add(graphstore.KindLens, admissionStaleLens, admissionFreshLens)
	add(graphstore.KindLensBlock, "PUB-1/open#b1")
	add(graphstore.KindConstraint, admissionReservedConstraint)
	add(graphstore.KindIssue, "PUB-404")
	add("supertag", "check")
	add("attribute", "check/branches")
	add("future_kind", "anything")
	return rows
}

type admissionCase struct {
	row, node [2]string
}

func admissionCases(charter string, insider bool) []admissionCase {
	issue := func(key string) [2]string { return [2]string{graphstore.KindIssue, key} }
	document := func(id string) [2]string { return [2]string{graphstore.KindArtifact, id} }
	block := func(id string) [2]string { return [2]string{BlockNodeKind, id} }
	itemBlock := func(item ItemKind, id string) [2]string { return [2]string{item.BlockKind(), id} }
	comment := func(id string) [2]string { return [2]string{string(ItemComment), id} }
	stored := func(kind, id string) [2]string { return [2]string{kind, id} }
	var nothing, privateRetired, reserved, conversation [2]string
	if insider {
		privateRetired, reserved, conversation = issue("PRIV-2"), stored(graphstore.KindConstraint, admissionReservedConstraint), document(accessConversationFile)
	}
	commentBlock, askBlock, messageBlock := "comment/"+accessPublicComment+"#b1", "ask/"+accessPublicAsk+"#b1", "message/"+accessPublicMessage+"#b1"
	return []admissionCase{
		{document("PUB-2/retired"), issue("PUB-2")},
		{document("PUB-2/retired-restored"), issue("PUB-2")},
		{document("PRIV-2/retired"), privateRetired},
		{document("PUB-2/retired-deleted"), document(admissionRetiredDeleted)},
		{document(charter), document(admissionRetiredCharter)},
		{document("PUB-2/deleted"), document(admissionDeleted)},
		{document("agent/" + accessPrivateSession + "/notes"), conversation},
		{block("PUB-1/open#b1"), block("PUB-1/open#b1")},
		{block("PUB-2/deleted#b1"), nothing},
		{itemBlock(ItemComment, commentBlock), block(commentBlock)},
		{itemBlock(ItemComment, "comment/"+accessPublicComment+"#b2"), nothing},
		{itemBlock(ItemAsk, askBlock), block(askBlock)},
		{itemBlock(ItemMessage, messageBlock), block(messageBlock)},
		{itemBlock(ItemMessage, "message/"+accessDirectMessage+"#b1"), nothing},
		{comment(admissionUndecodedComment), comment(admissionUndecodedComment)},
		{comment(strings.ToUpper(accessPublicComment)), nothing},
		{stored(graphstore.KindPerson, "gone"), nothing},
		{stored(graphstore.KindPerson, "dave"), stored(graphstore.KindPerson, "dave")},
		{stored(graphstore.KindLens, admissionStaleLens), nothing},
		{stored(graphstore.KindLens, admissionFreshLens), stored(graphstore.KindLens, admissionFreshLens)},
		{stored(graphstore.KindConstraint, admissionReservedConstraint), reserved},
		{stored(ResultNodeKind, accessPublicResult), nothing},
		{stored("supertag", "check"), nothing},
		{stored("attribute", "check/branches"), nothing},
		{stored("future_kind", "anything"), nothing},
	}
}

func admittedIdentities(links []admittedLink) map[[2]string]admittedIdentity {
	identities := map[[2]string]admittedIdentity{}
	for _, link := range links {
		for _, row := range link.rows {
			identities[[2]string{row.kind, row.id}] = admittedIdentity{kind: link.kind, id: link.id, project: link.project}
		}
	}
	return identities
}

func loadedIdentities(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, rows []linkRow) (map[[2]string]admittedIdentity, map[[2]string]resolvedNode) {
	t.Helper()
	lookups := make([]edgeRow, len(rows))
	for index, row := range rows {
		lookups[index] = edgeRow{otherKind: row.kind, otherID: row.id}
	}
	nodes, err := resolveNodes(ctx, q, who, true, allScopes, lookups)
	if err != nil {
		t.Fatalf("load the census's nodes for %s: %v", who.ID, err)
	}
	identities := map[[2]string]admittedIdentity{}
	for _, row := range rows {
		if node, found := nodes[[2]string{row.kind, row.id}]; found {
			identities[[2]string{row.kind, row.id}] = admittedIdentity{kind: node.Kind, id: node.ID, project: node.Project}
		}
	}
	return identities, nodes
}

func compareNodeKeys(left, right [2]string) int {
	return cmp.Or(strings.Compare(left[0], right[0]), strings.Compare(left[1], right[1]))
}

func describeIdentity(node admittedIdentity, held bool) string {
	if !held {
		return "nothing"
	}
	return node.kind + " " + node.id + " of the project " + strconv.Quote(node.project)
}

func describeKey(node [2]string, held bool) string {
	if !held {
		return "nothing"
	}
	return node[0] + " " + node[1]
}

func identityDifferences(admitted, loaded map[[2]string]admittedIdentity) []string {
	rows := slices.Collect(maps.Keys(admitted))
	for row := range loaded {
		if _, held := admitted[row]; !held {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, compareNodeKeys)
	var differences []string
	for _, row := range rows {
		got, admits := admitted[row]
		want, loads := loaded[row]
		if admits != loads || got != want {
			differences = append(differences, fmt.Sprintf("the candidate %s %s is admitted as %s and loads as %s",
				row[0], row[1], describeIdentity(got, admits), describeIdentity(want, loads)))
		}
	}
	return differences
}

func admittedList(links []admittedLink) []string {
	list := make([]string, len(links))
	for index, link := range links {
		list[index] = fmt.Sprintf("%s %s %v via %s %s", link.kind, link.id, link.kinds, link.via.Kind, link.via.ID)
	}
	return list
}

func referenceList(links []model.ReferenceLink) []string {
	list := make([]string, len(links))
	for index, link := range links {
		list[index] = fmt.Sprintf("%s %s %v via %s %s", link.Node.Kind, link.Node.ID, link.Kinds, link.Via.Kind, link.Via.ID)
	}
	return list
}

func TestTheAdmissionAnswersEachCandidateAsTheLoadersResolveIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedAdmissionStates(t, ctx, database.Pool)
	rows := admissionCensusRows(t, ctx, database.Pool)
	charter := admissionCharterRef(t, ctx, database.Pool)
	undecoded := [2]string{string(ItemComment), admissionUndecodedComment}

	setCommentAuthor(t, ctx, database.Pool, admissionUndecodedComment, undecodableAuthor)
	if _, err := resolveNodes(ctx, database.Pool, accessOutsider, true, allScopes, []edgeRow{{otherKind: undecoded[0], otherID: undecoded[1]}}); err == nil {
		t.Fatalf("the comment %s loads though its author does not decode, so the census holds no node whose loader fails", admissionUndecodedComment)
	}
	admitted := make([][]admittedLink, len(admissionReaders))
	for index, reader := range admissionReaders {
		links, err := admitLinks(ctx, database.Pool, reader.who, rows)
		if err != nil {
			t.Fatalf("admit the census for %s while a comment's author does not decode: %v", reader.name, err)
		}
		admitted[index] = links
	}
	setCommentAuthor(t, ctx, database.Pool, admissionUndecodedComment, decodableAuthor)

	loadedKinds := map[string]bool{}
	identities := make([]map[[2]string]admittedIdentity, len(admissionReaders))
	for index, reader := range admissionReaders {
		loaded, nodes := loadedIdentities(t, ctx, database.Pool, reader.who, rows)
		identities[index] = loaded
		for row := range loaded {
			loadedKinds[row[0]] = true
		}
		for _, difference := range identityDifferences(admittedIdentities(admitted[index]), loaded) {
			t.Errorf("%s: %s", reader.name, difference)
		}
		got, want := admittedList(admitted[index]), referenceList(related(rows, nodes, text.Origins{}, nil))
		if !slices.Equal(got, want) {
			t.Errorf("%s: the admission lists\n%s\nwhere the loaders and related list\n%s", reader.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	for _, kind := range ResolvableKinds() {
		if kind != ResultNodeKind && !loadedKinds[kind] {
			t.Errorf("the census loads no node of the kind %s for any reader, so it holds no admission of that kind to its loader", kind)
		}
	}

	for index, insider := range []bool{false, true} {
		reader := admissionReaders[index]
		got := admittedIdentities(admitted[index])
		for _, state := range admissionCases(charter, insider) {
			want, wanted := state.node, state.node != [2]string{}
			loaded, loads := identities[index][state.row]
			if loads != wanted || [2]string{loaded.kind, loaded.id} != want {
				t.Errorf("%s: the fixture's %s %s loads as %s, want %s", reader.name, state.row[0], state.row[1], describeIdentity(loaded, loads), describeKey(want, wanted))
			}
			node, admits := got[state.row]
			if admits != wanted || [2]string{node.kind, node.id} != want {
				t.Errorf("%s: the %s %s is admitted as %s, want %s", reader.name, state.row[0], state.row[1], describeIdentity(node, admits), describeKey(want, wanted))
			}
		}
	}

	merged := slices.IndexFunc(admitted[0], func(link admittedLink) bool { return link.kind == graphstore.KindIssue && link.id == "PUB-2" })
	if merged < 0 {
		t.Fatalf("the outsider is admitted no issue PUB-2")
	}
	link := admitted[0][merged]
	wantVia := model.ReferenceVia{Kind: string(ItemAsk), ID: accessPublicAsk}
	if !slices.Equal(link.kinds, []string{"blocks", "implements", "mentions"}) || link.via != wantVia || len(link.rows) != 3 {
		t.Errorf("the issue PUB-2 and its two retired documents merge into the kinds %v via %v from %d rows, want [blocks implements mentions] via %v from 3",
			link.kinds, link.via, len(link.rows), wantVia)
	}
	if len(identityDifferences(admittedIdentities(admitted[0]), identities[1])) == 0 {
		t.Errorf("the outsider's admission answers what the insider's loaders answer, so the census cannot tell a row the outsider may not read")
	}
}

func TestEveryKindTheReferencesReadLoadsHasAnAdmission(t *testing.T) {
	t.Parallel()
	for _, kind := range ResolvableKinds() {
		if _, covered := closureAdmissions[kind]; covered != (kind != ResultNodeKind) {
			t.Errorf("the kind %s has an admission %t, want %t: a loaded kind needs one, and no references read loads a result", kind, covered, kind != ResultNodeKind)
		}
	}
	for kind := range closureAdmissions {
		if !ResolvesNodeKind(kind) {
			t.Errorf("the admission covers the kind %s, which no loader resolves", kind)
		}
	}
	if _, err := admitLinks(context.Background(), nil, model.Actor{Kind: "user", ID: "alice"}, nil); !errors.Is(err, ErrNoViewer) {
		t.Errorf("an actor with no viewer is admitted with the error %v, want ErrNoViewer", err)
	}
}

func TestTheAdmissionReadsNoRelationThatOnlyALoaderReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedAdmissionStates(t, ctx, database.Pool)
	rows := admissionCensusRows(t, ctx, database.Pool)
	lookups := make([]edgeRow, len(rows))
	for index, row := range rows {
		lookups[index] = edgeRow{otherKind: row.kind, otherID: row.id}
	}
	admitting := &statementRecorder{Queryer: database.Pool}
	if _, err := admitLinks(ctx, admitting, model.ServerReader, rows); err != nil {
		t.Fatalf("admit the census: %v", err)
	}
	loading := &statementRecorder{Queryer: database.Pool}
	if _, err := resolveNodes(ctx, loading, model.ServerReader, true, allScopes, lookups); err != nil {
		t.Fatalf("load the census: %v", err)
	}
	read := func(statements []recordedStatement) map[string]bool {
		relations := map[string]bool{}
		for _, statement := range statements {
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: statement.sql, Args: statement.args}, "force_generic_plan", "json")
			for _, scan := range explaintest.Scans(t, plan) {
				relations[scan.Relation] = true
			}
		}
		return relations
	}
	admitted, loaded := read(admitting.statements), read(loading.statements)
	for _, relation := range []string{"artifact_versions", "component_facts", "events"} {
		if !loaded[relation] {
			t.Errorf("the loaders read no %s, so this test cannot tell a loader's read from the admission's", relation)
		}
		if admitted[relation] {
			t.Errorf("the admission reads %s, which only a loader reads for what it answers of a node", relation)
		}
	}
}
