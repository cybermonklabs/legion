package refs

import (
	"context"
	"fmt"
	"log/slog"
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
	{"from", "ask_block", []string{"part_of ask"}},
	{"from", "comment_block", []string{"part_of comment"}},
	{"from", "artifact", []string{"attached_to issue"}},
	{"from", "component", []string{"part_of component", "depends_on component"}},
	{"to", "artifact", []string{"anchored_to ask", "anchored_to comment"}},
	{"to", "ask", []string{"replies_to comment", "part_of ask_block"}},
	{"to", "comment", []string{"replies_to comment", "answers comment", "part_of comment_block"}},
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

const ownedStoredComment = "00000000-0000-4000-8000-00000000c0de"

const nodeEdgesColumns = `g.from_kind, g.from_id, g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, g.dependency_kind`

func (r nodeEdgesRead) keyed() string {
	return `select ` + nodeEdgesColumns + ` from ` + nodeEdges(r.end, r.kind, "$1")
}

func (r nodeEdgesRead) viewed() string {
	ends := `g.from_kind = '` + r.kind + `' and g.from_id = $1`
	if r.end == "to" {
		ends = movedPostEnds("g", r.kind, "$1")
	}
	return `select ` + nodeEdgesColumns + ` from graph_ties g where ` + ends
}

func (r nodeEdgesRead) kinds() []string {
	if r.end == "from" {
		return []string{r.kind}
	}
	kinds, _ := EndsAt(r.kind, "")
	return kinds
}

// TestNodeEdgesReadsTheLinksThatTheViewHolds holds nodeEdges to graph_ties: for each kind of node that it reads
// by key, and each end, it answers the view's rows, each as often. It compares them over links written in bulk, over
// links that the store's own writers made, and over links of rows that name their node, one of them retracted, as the
// tables' owner and as a request, while everything is public and for a reader who misses one of two projects.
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
	stated := newBacklinkFixture(t).database
	for _, statement := range []string{
		`insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages on conflict (id) do nothing`,
		`insert into comments (issue_key, author, body, reply_to) select issue_key, author, 'a reply', id from messages where in_reply_to is null`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('comment', '` + ownedStoredComment + `', 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`,
		`insert into comments (id, issue_key, author, body, node_kind, node_address)
			values ('` + ownedStoredComment + `', 'CORE-1', '{"kind":"user","id":"alice"}', 'owned', 'comment', '` + ownedStoredComment + `')`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select distinct on (t.kind) 'comment', '` + ownedStoredComment + `', t.kind, t.to_kind, t.to_id, now(), t.who, 0, true
			from graph_tuples t where t.from_kind = 'comment' and t.kind in ('anchored_to', 'owned_by')`,
	} {
		if _, err := stated.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("write %s: %v", statement, err)
		}
	}
	if standing := texts(t, context.Background(), stated.Pool, `
		select g.from_kind || ' ' || g.kind from graph_ties g join graph_tuples t on t.from_kind = g.from_kind and t.from_id = g.from_id and t.kind = g.kind
		where g.from_kind in ('ask', 'comment') and g.kind in ('anchored_to', 'owned_by', 'followed_by') group by 1 order by 1`); !slices.Equal(standing,
		[]string{"ask anchored_to", "ask followed_by", "ask owned_by", "comment anchored_to", "comment owned_by"}) {
		t.Errorf("the rows that name their node state the links %v; want each of the five that nodeEdges reads for such a row", standing)
	}
	for _, world := range []struct {
		name     string
		database *store.Store
	}{{"links written in bulk", bulk}, {"links of the store's writers", written}, {"links of rows that name their node", stated}} {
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

	if err := bulk.FillKeys(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("give the copied rows the keys that a policy reads: %v", err)
	}
	if _, err := bulk.Pool.Exec(context.Background(), `
		update ask_blocks set project_key = project_key;
		update comment_blocks set project_key = project_key`); err != nil {
		t.Fatalf("give the copied parts of the older tables, which the key fill passes by, their keys: %v", err)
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
			select g.%[1]s_id as id, row_number() over (partition by g.kind, g.%[1]s_kind, g.%[2]s_kind order by count(*) desc, g.%[1]s_id) as place
			from graph_ties g where g.%[1]s_kind = any($1) group by g.%[1]s_id, g.%[1]s_kind, g.kind, g.%[2]s_kind
		) ranked where ranked.place <= 3 order by 1`, read.end, read.other()), read.kinds())
}

func nodeEdgesRelations(t *testing.T, owner *store.Pool, read nodeEdgesRead) []string {
	t.Helper()
	return texts(t, context.Background(), owner, fmt.Sprintf(
		`select distinct g.kind || ' ' || g.%[1]s_kind || case g.%[2]s_kind when $2 then '' else ' at its message' end
		from graph_ties g where g.%[2]s_kind = any($1)`, read.other(), read.end), read.kinds(), read.kind)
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
