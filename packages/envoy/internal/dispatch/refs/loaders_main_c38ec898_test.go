package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mainsLoaderText struct {
	store.Queryer
	statement recordedStatement
	issues    string
	sent      bool
}

func (q *mainsLoaderText) Query(ctx context.Context, _ string, args ...any) (pgx.Rows, error) {
	if q.sent {
		return q.Queryer.Query(ctx, q.issues, args...)
	}
	q.sent = true
	return q.Queryer.Query(ctx, q.statement.sql, q.statement.args...)
}

func mainC38ec898Registry(t *testing.T) map[string]nodeKind {
	t.Helper()
	frozen := refstest.MainC38ec898Loaders(t)
	registry := maps.Clone(nodeRegistry)
	for _, kind := range []string{"issue", "artifact", "comment", "ask", "message"} {
		entry := registry[kind]
		load := entry.load
		entry.load = func(ctx context.Context, q store.Queryer, who model.Actor, kind string, byRefKey bool, scopes nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
			statement := mainC38ec898Statement(frozen, who, kind, byRefKey, ids)
			statement.sql = withMainsScopes(t, withParentSeen(t, statement.sql, kind), kind, scopes)
			sending := &mainsLoaderText{
				Queryer:   q,
				statement: withMainsAccess(t, statement, who, kind, byRefKey),
				issues:    withMainsAccess(t, recordedStatement{frozen.Issue, []any{ids, VisibilityArg(who)}}, who, "issue", false).sql,
			}
			return load(ctx, sending, who, kind, byRefKey, scopes, ids, nodes)
		}
		registry[kind] = entry
	}
	return registry
}

var mainsCommentScopes = []func() string{
	sync.OnceValue(func() string { return ScopeColumn("comment", "c.id", "$2") }),
	sync.OnceValue(func() string {
		return `case
		         when c.replies_to_block is not null then ` + ReplyBlockScopeColumn("c.replies_to_block", "$2") + `
		         when c.reply_to is not null then ` + ScopeColumn("comment", "c.reply_to", "$2") + `
		         when c.ask_id is not null then ` + ScopeColumn("ask", "c.ask_id", "$2") + `
		       end`
	}),
}

// parentSeenColumns is the column that says whether the reader may see a node's parent, for each kind whose loader also
// reads it. Main's statements select none: main named every parent.
var parentSeenColumns = map[string]struct {
	from   string
	column func() string
}{
	"artifact": {"artifacts a", func() string {
		return `a.issue_key is not null or a.session_id is null or ` + visibleSessionParent("a.session_id", "$2")
	}},
	"comment": {"comments c", func() string {
		return `case
		         when c.replies_to_block is not null then ` + replyBlockVisible("c.replies_to_block", "$2") + `
		         when c.reply_to is not null then ` + VisibleKind("comment", "c.reply_to::text", "$2") + `
		         when c.ask_id is not null then ` + VisibleKind("ask", "c.ask_id::text", "$2") + `
		         else true end`
	}},
	"message": {"messages m", func() string {
		return `case
		         when m.replies_to_block is not null then ` + replyBlockVisible("m.replies_to_block", "$2") + `
		         when m.in_reply_to is not null then ` + VisibleKind("message", "m.in_reply_to::text", "$2") + `
		         else true end`
	}},
}

func withParentSeen(t *testing.T, sql, kind string) string {
	t.Helper()
	parent, read := parentSeenColumns[kind]
	if !read {
		return sql
	}
	from := "\n\t\tfrom " + parent.from + "\n"
	if strings.Count(sql, from) != 1 {
		t.Fatalf("main's %s loader reads from %q %d times, not once", kind, parent.from, strings.Count(sql, from))
	}
	return strings.Replace(sql, from, ",\n\t\t       "+parent.column()+from, 1)
}

func withMainsScopes(t *testing.T, sql, kind string, scopes nodeScopes) string {
	t.Helper()
	columns := map[string][]func() string{
		"ask":     {askNodeScope},
		"comment": mainsCommentScopes,
		"message": {messageNodeScope, messageParentScope},
	}[kind]
	parts := strings.Split(sql, "null::text")
	if len(parts) != len(columns)+1 {
		t.Fatalf("main's %s loader selects %d columns of a text's document, not %d", kind, len(parts)-1, len(columns))
	}
	var scoped strings.Builder
	for at, column := range columns {
		scoped.WriteString(parts[at] + scopes.column(column))
	}
	return scoped.String() + parts[len(columns)]
}

func withMainsAccess(t *testing.T, statement recordedStatement, who model.Actor, kind string, byRefKey bool) recordedStatement {
	t.Helper()
	args := slices.Clone(statement.args)
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		t.Fatalf("read the viewer of %q: %v", who.ID, err)
	}
	if viewer == nil {
		return statement
	}
	switch kind {
	case "issue":
		const parent = " i.parent_key,"
		if strings.Count(statement.sql, parent) != 1 {
			t.Fatalf("main's issue loader selects %q %d times, not once", parent, strings.Count(statement.sql, parent))
		}
		statement.sql = strings.Replace(statement.sql, parent, " case when "+access.IssueProjectClause("i.parent_key", viewer())+" then i.parent_key end,", 1) +
			heldAccessFor(viewer, kind, "i.key", false)
	case "artifact":
		column := "a.id::text"
		if byRefKey {
			column = "a.ref_key"
		}
		statement.sql += heldAccessFor(viewer, kind, column, byRefKey)
	default:
		statement.sql += heldAccessFor(viewer, kind, map[string]string{"ask": "k", "comment": "c", "message": "m"}[kind]+".id::text", false)
	}
	return recordedStatement{statement.sql, args}
}

func mainsArtifactsByUUID(sql string) string {
	return strings.Replace(sql, "where a.ref_key = ", "where a.id::text = ", 1)
}

func mainC38ec898Statement(frozen refstest.MainC38ec898LoaderStatements, who model.Actor, kind string, byRefKey bool, ids []string) recordedStatement {
	seen := VisibilityArg(who)
	switch kind {
	case "issue":
		return recordedStatement{frozen.Issue, []any{ids, seen}}
	case "comment":
		return recordedStatement{frozen.Comment, []any{ids, seen}}
	case "ask":
		return recordedStatement{frozen.Ask, []any{ids, seen}}
	case "message":
		return recordedStatement{frozen.Message, []any{ids, seen}}
	case "artifact":
		statement := recordedStatement{frozen.ArtifactMany, []any{ids, seen}}
		if len(ids) == 1 {
			statement = recordedStatement{frozen.ArtifactOne, []any{ids[0], seen}}
		}
		if !byRefKey {
			statement.sql = mainsArtifactsByUUID(statement.sql)
		}
		return statement
	}
	panic("no frozen statement of the kind " + kind)
}

var loaderReaders = []statementReader{
	{"a caller who proves nobody", model.Actor{Viewer: &model.Viewer{Open: true}}},
	{"alice", openInsider},
	{"bob", openOutsider},
	{"a session", model.Actor{Kind: "session", ID: "session-loader", Proven: true, Viewer: &model.Viewer{Session: "session-loader", Open: true}}},
}

func heldLoaderReaders(hidden, seen string) []statementReader {
	held := func(kind, id string, viewer model.Viewer) model.Actor {
		viewer.AnyPrivate = true
		return model.Actor{Kind: kind, ID: id, Proven: kind == "session", Viewer: &viewer}
	}
	return []statementReader{
		{"alice, held, who sees both projects", held("user", "alice", model.Viewer{Person: "alice", Open: true, Sees: []string{hidden, seen}})},
		{"bob, held, who sees one project", held("user", "bob", model.Viewer{Person: "bob", Open: true, Sees: []string{seen}})},
		{"carol, a restricted member who sees one project", held("user", "carol", model.Viewer{Person: "carol", Restricted: true, Sees: []string{seen}})},
		{"dave, a restricted member who sees no project", held("user", "dave", model.Viewer{Person: "dave", Restricted: true})},
		{"a restricted member's session that sees one project", held("session", "session-loader", model.Viewer{Session: "session-loader", Restricted: true, Sees: []string{seen}})},
	}
}

func edgeRowsAt(kind string, ids []string) []edgeRow {
	rows := make([]edgeRow, len(ids))
	for at, id := range ids {
		rows[at] = edgeRow{otherKind: kind, otherID: id}
	}
	return rows
}

func requireMainsNodes(t *testing.T, ctx context.Context, q store.Queryer, reader statementReader, byRefKey bool, scopes nodeScopes, rows []edgeRow, subject string) map[[2]string]resolvedNode {
	t.Helper()
	subject += " for " + reader.name
	got, err := resolveNodes(ctx, q, reader.who, byRefKey, scopes, rows)
	if err != nil {
		t.Fatalf("load %s: %v", subject, err)
	}
	mains, err := resolveNodesWith(ctx, q, reader.who, byRefKey, scopes, rows, mainC38ec898Registry(t))
	if err != nil {
		t.Fatalf("load %s as main c38ec898 did: %v", subject, err)
	}
	described := func(nodes map[[2]string]resolvedNode, key [2]string) string {
		node, found := nodes[key]
		if !found {
			return "no node"
		}
		encoded, err := json.Marshal(node.GraphNode)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s, text %q, sum %q, ref_key %q, document %q, status %q", encoded, node.text, node.textSum, node.refKey, node.documentName, node.status)
	}
	differ := 0
	for _, row := range rows {
		key := [2]string{row.otherKind, row.otherID}
		if reflect.DeepEqual(got[key], mains[key]) {
			continue
		}
		if differ++; differ <= 3 {
			t.Errorf("%s: %s %s is\n  %s\nand main c38ec898's\n  %s", subject, key[0], key[1], described(got, key), described(mains, key))
		}
	}
	if differ > 3 || len(got) != len(mains) {
		t.Errorf("%s: %d nodes of %d differ from main c38ec898's, which answers %d of them where this build answers %d", subject, differ, len(rows), len(mains), len(got))
	}
	return mains
}
