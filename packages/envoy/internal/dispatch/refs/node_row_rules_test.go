//go:build testhooks

package refs

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type nodeRowReader struct {
	name   string
	who    model.Actor
	closed []string
}

var nodeRowReaders = []nodeRowReader{
	{name: "alice, who sees both projects", who: accessInsider},
	{name: "bob, who sees one project", who: accessOutsider},
	{name: "erin, a limited member who sees both projects", who: restrictedInsider, closed: []string{
		"interaction " + accessUnownedInteraction, "page role/" + accessPrivateRole, "page role/" + accessPublicRole, "person carol", "person dave",
	}},
	{name: "frank, a limited member who sees one project", who: restrictedOutsider, closed: []string{
		"interaction " + accessUnownedInteraction, "page role/" + accessPublicRole, "person dave",
	}},
	{name: "an agent that sees both projects", who: model.Actor{Kind: "session", ID: accessPrivateSession, Proven: true,
		Viewer: &model.Viewer{Session: accessPrivateSession, Open: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}}},
	{name: "an agent that sees one project", who: model.Actor{Kind: "session", ID: accessPublicSession, Proven: true,
		Viewer: &model.Viewer{Session: accessPublicSession, Open: true, AnyPrivate: true, Sees: []string{"PUB"}}}},
}

// TestWhoReadsAnItemReadsItsNode holds the row policy of graph_nodes to the access rule of each kind: whoever reads an item reads
// the row of its node. A check of a node's own state and visibility takes a node without a row as live and open, so a row that its
// reader doesn't get would be read as that. A limited member misses the rows of another person, of a role's page and of a run without a
// project: these belong to no project, so they are for full members and for their own party. The end of the test narrows one row and
// finds it missing, for the readers who see its item.
func TestWhoReadsAnItemReadsItsNode(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(t.Context())
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	StateNodesThroughTheBackfill(t, ctx, database)
	if err := database.FillKeys(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("give the rows that are older than the keys their keys: %v", err)
	}
	request := storetest.Request(t, database)

	compared := map[string]bool{}
	for _, reader := range nodeRowReaders {
		if missing := nodesMissingFor(t, ctx, database, request, reader, compared); !slices.Equal(missing, reader.closed) {
			t.Errorf("%s reads these items and not the rows of their nodes: %q, want %q", reader.name, missing, reader.closed)
		}
	}
	without := slices.DeleteFunc(slices.Clone(nodeKinds), func(kind string) bool { return compared[kind] })
	if want := []string{"ask_block", "comment_block", "component", "message", "message_block", "result"}; !slices.Equal(without, want) {
		t.Errorf("no node of the kinds %q was compared, want %q alone, which the store holds no node of", without, want)
	}

	if _, err := database.Pool.Exec(ctx, `update graph_nodes n set project_key = case n.subject_project when 'PRIV' then 'PUB' else 'PRIV' end
		where n.kind in ('artifact', 'ask', 'comment', 'issue') and n.subject_project is not null`); err != nil {
		t.Fatalf("let the nodes name another project than their items: %v", err)
	}
	for _, reader := range nodeRowReaders {
		if missing := nodesMissingFor(t, ctx, database, request, reader, compared); !slices.Equal(missing, reader.closed) {
			t.Errorf("with nodes that name another project than their items, %s misses the nodes %q, want %q", reader.name, missing, reader.closed)
		}
	}

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update graph_nodes set subject_project = 'PRIV' where kind = 'comment' and id = $1`, accessPublicComment)
		return err
	}); err != nil {
		t.Fatalf("narrow the node of a comment: %v", err)
	}
	for _, reader := range nodeRowReaders {
		want := slices.Clone(reader.closed)
		if !slices.Contains(reader.who.Viewer.Sees, "PRIV") {
			want = append([]string{"comment " + accessPublicComment}, want...)
		}
		if missing := nodesMissingFor(t, ctx, database, request, reader, compared); !slices.Equal(missing, want) {
			t.Errorf("with the node of a comment of PUB kept for PRIV, %s misses the nodes %q, want %q", reader.name, missing, want)
		}
	}
}

func nodesMissingFor(t *testing.T, ctx context.Context, database, request *store.Store, reader nodeRowReader, compared map[string]bool) []string {
	t.Helper()
	viewer := reader.who.Viewer
	asReader := store.WithViewer(ctx, store.Viewer{Person: viewer.Person, Session: viewer.Session, Sees: viewer.Sees, Open: viewer.Open})
	var missing []string
	for _, kindCase := range nodeAccessCases() {
		if kindCase.kind == graphstore.KindArtifact && !kindCase.byRefKey {
			continue
		}
		items := edgeRowsAt(kindCase.kind, slices.Concat(kindCase.hidden, kindCase.readable))
		read, err := resolveNodes(ctx, database.Pool, reader.who, kindCase.byRefKey, allScopes, items)
		if err != nil {
			t.Fatalf("resolve the %s nodes for %s: %v", kindCase.kind, reader.name, err)
		}
		var addresses []string
		for _, item := range items {
			if _, found := read[[2]string{item.otherKind, item.otherID}]; found {
				addresses = append(addresses, storedAddress(kindCase.kind, item.otherID))
			}
		}
		stored := StoredKindOf(kindCase.kind)
		given := nodeRowsAt(t, asReader, request.Pool, stored, addresses)
		for _, address := range nodeRowsAt(t, ctx, database.Pool, stored, addresses) {
			compared[kindCase.kind] = true
			if !slices.Contains(given, address) {
				missing = append(missing, stored+" "+address)
			}
		}
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}

func storedAddress(kind, id string) string {
	if kind == ItemMessage.BlockKind() {
		return strings.Replace(id, string(ItemMessage)+"/", string(ItemComment)+"/", 1)
	}
	return id
}

func nodeRowsAt(t *testing.T, ctx context.Context, q store.Queryer, kind string, ids []string) []string {
	t.Helper()
	var held []string
	if err := q.QueryRow(ctx, `select array(select id from graph_nodes where kind = $1 and id = any($2::text[]) order by id)`, kind, ids).Scan(&held); err != nil {
		t.Fatalf("read the rows of the %s nodes: %v", kind, err)
	}
	return held
}
