//go:build testhooks

package roundtrips_test

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var nodeLoadsBySelect = []struct{ kind, holds string }{
	{graphstore.KindLens, "select held.id, held.made_by, held.made_at"},
	{graphstore.KindArtifact, "select a.id::text, a.ref_key, a.issue_key"},
	{graphstore.KindAsk, "select k.id::text, k.issue_key"},
	{refs.BlockNodeKind, "select d.node_id, d.block_id, d.excerpt"},
	{graphstore.KindComment, "select c.id::text, c.issue_key"},
	{refs.ItemComment.BlockKind(), "from comment_blocks b\n\t\tjoin comments t"},
	{refs.ItemAsk.BlockKind(), "from ask_blocks b\n\t\tjoin asks t"},
	{graphstore.KindIssue, "select " + refs.IssueNodesTag},
	{string(refs.ItemMessage), "select m.id::text, m.issue_key"},
	{refs.ItemMessage.BlockKind(), "from message_blocks b\n\t\tjoin messages m"},
}

func nodeLoadKind(sql string) string {
	for _, load := range nodeLoadsBySelect {
		if strings.Contains(sql, load.holds) {
			return load.kind
		}
	}
	return ""
}

func nodeLoadTrips(trips []storetest.RoundTrip) [][]string {
	var loads [][]string
	for _, trip := range trips {
		var kinds []string
		for _, statement := range trip.Statements {
			if kind := nodeLoadKind(statement.SQL); kind != "" {
				kinds = append(kinds, kind)
			}
		}
		if kinds != nil {
			slices.Sort(kinds)
			loads = append(loads, kinds)
		}
	}
	return loads
}

func afterTheEdges(t *testing.T, trips []storetest.RoundTrip) []storetest.RoundTrip {
	t.Helper()
	at := slices.IndexFunc(trips, func(trip storetest.RoundTrip) bool {
		return slices.ContainsFunc(trip.Statements, func(statement storetest.SentStatement) bool { return strings.Contains(statement.SQL, refs.EdgesTag) })
	})
	if at < 0 {
		t.Fatal("the read sent no edge statement")
	}
	return trips[at+1:]
}

func seedReferenceSources(t *testing.T, database *store.Store, project string, n int) {
	t.Helper()
	statement := strings.ReplaceAll(`
		with alice as (select '{"kind":"user","id":"alice"}'::jsonb as actor), cs as (
			insert into comments (issue_key, author, body) select 'PROJECT-1', actor, 'A comment' from alice, generate_series(1, $1::int) returning id
		), cbs as (
			insert into comments (issue_key, author, body) select 'PROJECT-1', actor, 'A comment in blocks' from alice, generate_series(1, $1::int) returning id
		), ms as (
			insert into messages (issue_key, author, body) select 'PROJECT-1', actor, 'A message' from alice, generate_series(1, $1::int) returning id
		), mbs as (
			insert into messages (issue_key, author, body) select 'PROJECT-1', actor, 'A message in blocks' from alice, generate_series(1, $1::int) returning id
		), ks as (
			insert into asks (issue_key, author, question) select 'PROJECT-1', actor, 'A question?' from alice, generate_series(1, $1::int) returning id
		), cb as (
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select id, 'b1', 'comment/' || id || '#b1', 0, 'paragraph', 'sum', 'A comment block', 1, now() from cbs
		), mb as (
			insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			select id, 'b1', 'message/' || id || '#b1', 0, 'paragraph', 'sum', 'A message block', now(), now() from mbs
		), doc as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'PROJECT', 'source-' || i, 'Source', 'doc', actor from alice, generate_series(1, $1::int) i returning id
		), docb as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'PROJECT', 'source-in-blocks-' || i, 'Source', 'doc', actor from alice, generate_series(1, $1::int) i returning id, ref_key
		), b as (
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b1', ref_key || '#b1', 'paragraph', 'sum', 'A document block', 1, now() from docb
		), src as (
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'PROJECT-' || (i + 1), 'PROJECT', i + 1, 'Source issue', actor, 'W' from alice, generate_series(1, $1::int) i returning key
		), lens as (
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
			select 'lens', gen_random_uuid()::text, 'lens', 'project', 'live', now(), actor, 0, 'PROJECT' from alice, generate_series(1, $1::int) returning id
		), placed as (
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'lens', id, 'part_of', 'issue', 'RLOAD-1', now(), actor, 0, true from alice, lens
		), blocking as (
			insert into issue_links (issue_key, kind, target_key) select key, 'blocked_by', 'RLOAD-1' from src
		)
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		select kind, id, block, 'mentions', 'issue', 'RLOAD-1', now() from (
			select 'artifact' as kind, id, '' as block from doc union all select 'artifact', id, 'b1' from docb
			union all select 'comment', id, '' from cs union all select 'comment', id, 'b1' from cbs
			union all select 'message', id, '' from ms union all select 'message', id, 'b1' from mbs
			union all select 'ask', id, '' from ks
		) source`, "PROJECT", project)
	if _, err := database.Pool.Exec(t.Context(), statement, n); err != nil {
		t.Fatalf("seed %d sources of each kind in %s: %v", n, project, err)
	}
}

func seedReferenceProjects(t *testing.T, database *store.Store, private bool, n int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('RLOAD', 'Reference loads', 'alice'), ('RHID', 'Other reference loads', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('RLOAD-1', 'RLOAD', 1, 'Target', '{"kind":"user","id":"alice"}', 'U'),
		       ('RHID-1', 'RHID', 1, 'Owner', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatalf("seed the projects: %v", err)
	}
	if private {
		if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'RHID'`); err != nil {
			t.Fatalf("make RHID private: %v", err)
		}
	}
	seedReferenceSources(t, database, "RLOAD", n)
	seedReferenceSources(t, database, "RHID", n)
}

var referenceSourceKinds = slices.Sorted(slices.Values([]string{
	graphstore.KindArtifact, graphstore.KindAsk, refs.BlockNodeKind, graphstore.KindComment, refs.ItemComment.BlockKind(),
	graphstore.KindIssue, graphstore.KindLens, string(refs.ItemMessage), refs.ItemMessage.BlockKind(),
}))

func TestAReferencesReadLoadsItsFarEndsInOneRoundTrip(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		name, login string
		private     bool
		projects    int
	}{
		{"every project is open", "alice", false, 2},
		{"a reader who sees the private project", "alice", true, 2},
		{"a reader who does not see the private project", "bob", true, 1},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			warm := map[string]map[int]int{}
			for _, n := range []int{1, 50} {
				database := storetest.Open(t)
				seedReferenceProjects(t, database, reader.private, n)
				rig := testserver.NewReadWireRig(t, database, 1, testserver.TestServerOptions{})
				rig.Login = reader.login
				for _, version := range []string{"v1", "v2"} {
					for _, trees := range []bool{false, true} {
						form := fmt.Sprintf("%s, trees %t", version, trees)
						target := "/api/" + version + "/references?to=" + url.QueryEscape("dispatch://RLOAD-1")
						for _, pass := range []string{"cold", "warm"} {
							what := fmt.Sprintf("%s, n=%d, %s", form, n, pass)
							response, read := rig.Request(t, target, trees)
							apitest.RequireTaken(t, what, response, http.StatusOK)
							answer := apitest.DecodeBody[struct {
								Edges []model.GraphEdge `json:"edges"`
								Total int               `json:"total"`
							}](t, response)
							edges := len(answer.Edges)
							if version == "v2" {
								edges = answer.Total
							}
							if want := reader.projects * n * len(referenceSourceKinds); edges != want {
								t.Errorf("%s: the answer holds %d edges, want %d", what, edges, want)
							}
							if loads := nodeLoadTrips(afterTheEdges(t, read.Trips)); !reflect.DeepEqual(loads, [][]string{referenceSourceKinds}) {
								t.Errorf("%s: the read loads its far ends in %d round trips, %v, want one of %v", what, len(loads), loads, referenceSourceKinds)
							}
							if pass == "warm" {
								if warm[form] == nil {
									warm[form] = map[int]int{}
								}
								warm[form][n] = len(read.Trips)
							}
						}
					}
				}
			}
			for form, trips := range warm {
				if trips[1] != trips[50] {
					t.Errorf("%s: a warm read takes %d round trips for 1 source of each kind and %d for 50", form, trips[1], trips[50])
				}
			}
		})
	}
}

func TestTheNodeLoadsAtACutGoOutInOneRoundTrip(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedReferenceProjects(t, database, true, 2)
	sent := &storetest.SentStatements{}
	recorded := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1))
	rows, err := database.Pool.Query(t.Context(), `
		select from_kind, case when from_kind = 'artifact' then (select ref_key from artifacts where id::text = from_id) else from_id end
		from refs where to_id = 'RLOAD-1'
		union all select from_kind, from_id from graph_tuples where kind = 'part_of' and to_id = 'RLOAD-1' and from_kind = 'lens'`)
	if err != nil {
		t.Fatal(err)
	}
	var targets []refs.Target
	for rows.Next() {
		var target refs.Target
		if err := rows.Scan(&target.Kind, &target.ID); err != nil {
			t.Fatal(err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	ctx := asof.WithCut(t.Context(), asof.CutAt(time.Now()))
	for _, reader := range []struct {
		name string
		who  model.Actor
	}{
		{"the server", model.ServerReader},
		{"a reader of one project", model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"RLOAD"}}}},
	} {
		alone := map[refs.Target]model.GraphNode{}
		for _, target := range targets {
			one, err := refs.Nodes(ctx, struct{ store.Queryer }{database.Pool}, reader.who, []refs.Target{target})
			if err != nil {
				t.Fatalf("%s: load %v alone: %v", reader.name, target, err)
			}
			if node, found := one[target]; found {
				alone[target] = node
			}
		}
		if len(alone) == 0 {
			t.Fatalf("%s: no target resolves at the cut", reader.name)
		}
		before := sent.RoundTripCount()
		nodes, err := refs.Nodes(ctx, recorded.Pool, reader.who, targets)
		if err != nil {
			t.Fatalf("%s: %v", reader.name, err)
		}
		if loads := nodeLoadTrips(sent.RoundTripsSince(before)); !reflect.DeepEqual(loads, [][]string{referenceSourceKinds}) {
			t.Errorf("%s: the loads at a cut take %d round trips, %v, want one of %v", reader.name, len(loads), loads, referenceSourceKinds)
		}
		if !reflect.DeepEqual(nodes, alone) {
			t.Errorf("%s: %d nodes at the cut differ from the %d each target resolves to alone", reader.name, len(nodes), len(alone))
		}
	}
}
