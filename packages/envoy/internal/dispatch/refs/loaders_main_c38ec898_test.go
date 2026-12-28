package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const mainsKeptBlocks = 100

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
	for _, kind := range []string{"issue", "artifact", "comment", "ask", "message", BlockNodeKind} {
		entry := registry[kind]
		load := entry.load
		entry.load = func(ctx context.Context, q store.Queryer, who model.Actor, kind string, byRefKey bool, scopes nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
			statement := mainC38ec898Statement(frozen, who, kind, byRefKey, ids)
			statement.sql = withMainsScopes(t, statement.sql, kind, scopes)
			sending := &mainsLoaderText{Queryer: q, statement: statement, issues: frozen.Issue}
			return load(ctx, sending, who, kind, byRefKey, scopes, ids, nodes)
		}
		registry[kind] = entry
	}
	return registry
}

func withMainsScopes(t *testing.T, sql, kind string, scopes nodeScopes) string {
	t.Helper()
	columns := map[string][]func() string{
		"ask":     {askNodeScope},
		"comment": {commentNodeScope, commentParentScope},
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
	switch {
	case len(ids) == 1:
		return recordedStatement{frozen.BlockOne, []any{ids[0], seen}}
	case len(ids) <= mainsKeptBlocks:
		return recordedStatement{frozen.BlockKept, []any{ids, seen, blockDocuments(ids)}}
	}
	return recordedStatement{frozen.BlockDescribed, []any{pgx.QueryExecModeDescribeExec, ids, seen, blockDocuments(ids)}}
}

var loaderReaders = []model.Actor{
	{},
	{Kind: "user", ID: "alice"},
	{Kind: "user", ID: "bob"},
	{Kind: "session", ID: "session-loader", Proven: true},
}

func edgeRowsAt(kind string, ids []string) []edgeRow {
	rows := make([]edgeRow, len(ids))
	for at, id := range ids {
		rows[at] = edgeRow{otherKind: kind, otherID: id}
	}
	return rows
}

func requireMainsNodes(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, scopes nodeScopes, rows []edgeRow, subject string) map[[2]string]resolvedNode {
	t.Helper()
	subject += " for " + cmp.Or(who.ID, "a caller who proves nobody")
	got, err := resolveNodes(ctx, q, who, byRefKey, scopes, rows)
	if err != nil {
		t.Fatalf("load %s: %v", subject, err)
	}
	mains, err := resolveNodesWith(ctx, q, who, byRefKey, scopes, rows, mainC38ec898Registry(t))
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
