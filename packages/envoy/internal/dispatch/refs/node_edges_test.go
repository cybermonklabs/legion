package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type nodeEdgesRead struct {
	end, kind string
	relations []string
}

var nodeEdgesReads = []nodeEdgesRead{
	{"from", "ask", []string{"anchored_to artifact", "owned_by artifact", "followed_by session"}},
	{"from", "comment", []string{"anchored_to artifact", "owned_by artifact", "replies_to comment", "replies_to ask",
		"replies_to comment_block", "replies_to ask_block", "answers comment"}},
	{"from", "message", []string{"replies_to message", "replies_to message_block"}},
	{"from", "artifact", []string{"attached_to issue"}},
	{"from", "component", []string{"part_of component", "depends_on component"}},
	{"to", "artifact", []string{"anchored_to ask", "anchored_to comment"}},
	{"to", "ask", []string{"replies_to comment", "part_of ask_block"}},
	{"to", "comment", []string{"replies_to comment", "answers comment", "part_of comment_block"}},
	{"to", "message", []string{"replies_to message", "part_of message_block"}},
	{"to", "component", []string{"part_of component", "depends_on component", "affects issue"}},
	{"from", "issue", nil},
	{"to", "issue", nil},
	{"to", graphstore.KindSession, nil},
}

func (r nodeEdgesRead) other() string {
	if r.end == "from" {
		return "to"
	}
	return "from"
}

const nodeEdgesColumns = `g.from_kind, g.from_id, g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, g.dependency_kind`

func (r nodeEdgesRead) keyed() string {
	return `select ` + nodeEdgesColumns + ` from ` + nodeEdges(r.end, r.kind, "$1")
}

func (r nodeEdgesRead) viewed() string {
	return `select ` + nodeEdgesColumns + ` from graph_edges g where g.` + r.end + `_kind = '` + r.kind + `' and g.` + r.end + `_id = $1`
}

// TestNodeEdgesReadsTheLinksThatTheViewHolds holds nodeEdges to graph_edges: for each kind of node that it reads
// by key, and each end, it answers the view's rows, each as often. It compares them over links written in bulk and
// over links that the store's own writers made, as the tables' owner and as a request, while everything is public
// and for a reader who misses one of two projects.
func TestNodeEdgesReadsTheLinksThatTheViewHolds(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	compare := func(t *testing.T, ctx context.Context, world, as string, owner, reader *store.Pool) (rows, hidden int) {
		t.Helper()
		for _, read := range nodeEdgesReads {
			for _, id := range nodeEdgesNodes(t, owner, read) {
				want := edgeTexts(t, ctx, reader, read.viewed(), id)
				got := edgeTexts(t, ctx, reader, read.keyed(), id)
				if !slices.Equal(got, want) {
					t.Errorf("%s, %s: the edges %s %s %s are\n  %s\nthe view holds\n  %s", world, as, read.end, read.kind, id,
						strings.Join(got, "\n  "), strings.Join(want, "\n  "))
				}
				rows += len(want)
				hidden += len(edgeTexts(t, context.Background(), owner, read.viewed(), id)) - len(want)
			}
			for _, relation := range nodeEdgesRelations(t, owner, read) {
				seen[read.end+" "+read.kind+": "+relation] = true
			}
		}
		return rows, hidden
	}
	bulk := newEdgesFixture(t).database
	written := storetest.Open(t)
	SeedStoreThroughItsWriters(t, context.Background(), written)
	for _, world := range []struct {
		name     string
		database *store.Store
	}{{"links written in bulk", bulk}, {"links of the store's writers", written}} {
		if rows, _ := compare(t, context.Background(), world.name, "the owner", world.database.Pool, world.database.Pool); rows == 0 {
			t.Errorf("%s: no node has a link, so nothing is compared", world.name)
		}
	}
	for _, read := range nodeEdgesReads {
		for _, relation := range read.relations {
			if !seen[read.end+" "+read.kind+": "+relation] {
				t.Errorf("no world holds the link %s %s: %s, so no row compares that part of nodeEdges", read.end, read.kind, relation)
			}
		}
	}

	request := storetest.Request(t, bulk)
	readers := func(open bool, sees ...string) context.Context {
		return store.WithViewer(context.Background(), store.Viewer{Person: "bob@example.com", Sees: sees, Open: open})
	}
	if _, hidden := compare(t, readers(true, "CORE", "OUT"), "links written in bulk", "a request while everything is public", bulk.Pool, request.Pool); hidden != 0 {
		t.Errorf("a request misses %d links while everything is public", hidden)
	}
	if _, err := bulk.Pool.Exec(context.Background(), `update projects set owner = 'alice', visibility = 'private'`); err != nil {
		t.Fatalf("make both projects private: %v", err)
	}
	for _, sees := range []string{"CORE", "OUT"} {
		rows, hidden := compare(t, readers(false, sees), "links written in bulk", "a request that sees "+sees+" alone", bulk.Pool, request.Pool)
		if rows == 0 || hidden == 0 {
			t.Errorf("a request that sees %s alone reads %d links and misses %d; want some of both", sees, rows, hidden)
		}
	}
}

func nodeEdgesNodes(t *testing.T, owner *store.Pool, read nodeEdgesRead) []string {
	t.Helper()
	return texts(t, context.Background(), owner, fmt.Sprintf(`
		select distinct ranked.id from (
			select g.%[1]s_id as id, row_number() over (partition by g.kind, g.%[2]s_kind order by count(*) desc, g.%[1]s_id) as place
			from graph_edges g where g.%[1]s_kind = $1 group by g.%[1]s_id, g.kind, g.%[2]s_kind
		) ranked where ranked.place <= 3 order by 1`, read.end, read.other()), read.kind)
}

func nodeEdgesRelations(t *testing.T, owner *store.Pool, read nodeEdgesRead) []string {
	t.Helper()
	return texts(t, context.Background(), owner, fmt.Sprintf(
		`select distinct g.kind || ' ' || g.%s_kind from graph_edges g where g.%s_kind = $1`, read.other(), read.end), read.kind)
}

func edgeTexts(t *testing.T, ctx context.Context, pool *store.Pool, statement, id string) []string {
	t.Helper()
	return texts(t, ctx, pool, `select to_jsonb(edge)::text from (`+statement+`) edge order by 1`, id)
}

func texts(t *testing.T, ctx context.Context, pool *store.Pool, statement string, arguments ...any) []string {
	t.Helper()
	rows, err := pool.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("query %s: %v", statement, err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s: %v", statement, err)
	}
	return found
}
