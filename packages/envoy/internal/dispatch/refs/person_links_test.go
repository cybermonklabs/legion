package refs

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryPlaceThatHoldsALinkToAPersonNamesThePersonAlike: the row policies of graph_tuples and block_refs, the view
// graph_edges and the read of the edges each decide whether a reader is told whom a link names. All four take the
// relations of store.PersonLinkKinds, so a relation that one of them leaves out, or takes beside the list, fails here.
func TestEveryPlaceThatHoldsALinkToAPersonNamesThePersonAlike(t *testing.T) {
	t.Parallel()
	const (
		person   = "bob"
		unlisted = "praised_by"
	)
	if slices.Contains(store.PersonLinkKinds, unlisted) {
		t.Fatalf("%s is in store.PersonLinkKinds, and this test needs a relation that is not", unlisted)
	}
	every := append(slices.Clone(store.PersonLinkKinds), unlisted)
	slices.Sort(every)
	database := storetest.Open(t)
	request := storetest.Request(t, database)
	type item struct{ project, document, block string }
	var items []item
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('person', $1, 'person', 'project', 'live', now(), '{"kind":"user","id":"bob"}', 0)`, person); err != nil {
			return err
		}
		for _, project := range []string{"SEEN", "HIDE"} {
			createReferenceProject(t, tx, project)
			createReferenceIssue(t, tx, project+"-1", project)
			document, address := createReferenceArtifact(t, tx, project+"-1", project, "choices")
			block := address + "#d1"
			for _, statement := range []struct {
				sql  string
				args []any
			}{
				{`update projects set visibility = 'private', owner = 'alice' where key = $1`, []any{project}},
				{`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
					values ($1::uuid, 'd1', $2, 'decision', 'sha', 'A decision', 1, now())`, []any{document, block}},
				{`insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
					values ('block', $1, 'decision', $2, 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, []any{block, project}},
				{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					select 'block', $1, relation, 'person', $2, now(), '{"kind":"user","id":"alice"}', 0 from unnest($3::text[]) relation`, []any{block, person, every}},
				{`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
					select $1::uuid, 'd1', $2, 'person', $3, relation, 1, 'block', $2 from unnest($4::text[]) relation`, []any{document, block, person, every}},
			} {
				if _, err := tx.Exec(t.Context(), statement.sql, statement.args...); err != nil {
					return err
				}
			}
			items = append(items, item{project: project, document: document, block: block})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, reader := range []struct {
		name        string
		viewer      store.Viewer
		want        map[string][]string
		knowsPerson bool
	}{
		{"a limited member of the project", store.Viewer{Person: "rita", Sees: []string{"SEEN"}}, map[string][]string{"SEEN": store.PersonLinkKinds}, false},
		{"a limited member of both projects", store.Viewer{Person: "rita", Sees: []string{"HIDE", "SEEN"}},
			map[string][]string{"SEEN": store.PersonLinkKinds, "HIDE": store.PersonLinkKinds}, false},
		{"a limited member of neither", store.Viewer{Person: "rita"}, nil, false},
		{"the person, limited to the project", store.Viewer{Person: person, Sees: []string{"SEEN"}}, map[string][]string{"SEEN": every}, true},
		{"a full member outside both projects", store.Viewer{Person: "dave", Open: true}, nil, true},
		{"a full member of the project", store.Viewer{Person: "dave", Sees: []string{"SEEN"}, Open: true}, map[string][]string{"SEEN": every}, true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			read, who := readingAs(t.Context(), reader.viewer)
			tx, err := request.Pool.Begin(read)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(read)
			require := func(place, project string, got []string) {
				t.Helper()
				slices.Sort(got)
				if got = slices.Compact(got); !slices.Equal(got, reader.want[project]) {
					t.Errorf("%s gives the links %q of the decision in %s, want %q", place, got, project, reader.want[project])
				}
			}
			for _, item := range items {
				for place, statement := range map[string]string{
					"graph_tuples": `select kind from graph_tuples where from_kind = 'block' and from_id = $1 and to_kind = 'person' and to_id = $2`,
					"block_refs":   `select kind from block_refs where from_node = $1 and to_kind = 'person' and to_id = $2`,
					"graph_edges":  `select kind from graph_edges where from_kind = 'block' and from_id = $1 and to_kind = 'person' and to_id = $2`,
				} {
					rows, err := tx.Query(read, statement, item.block, person)
					if err != nil {
						t.Fatalf("read %s: %v", place, err)
					}
					relations, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatalf("read %s: %v", place, err)
					}
					require(place, item.project, relations)
				}
				for _, from := range []Query{
					{Direction: "out", Kind: BlockNodeKind, ID: item.block},
					{Direction: "out", Kind: graphstore.KindArtifact, ID: item.document},
				} {
					edges, err := Edges(read, tx, who, from)
					if err != nil {
						t.Fatalf("read the edges out of the %s: %v", from.Kind, err)
					}
					var relations []string
					for _, edge := range edges {
						if edge.Node.Kind != graphstore.KindPerson || edge.Node.ID != person {
							continue
						}
						relations = append(relations, edge.Kind)
						node := edge.Node
						if bare := node.State == "" && node.Visibility == "" && node.MadeAt == nil && len(node.MadeBy) == 0; bare == reader.knowsPerson {
							t.Errorf("the %s edge out of the %s says of the person %+v, want more than the login: %t", edge.Kind, from.Kind, node, reader.knowsPerson)
						}
					}
					require("the edges out of the "+from.Kind, item.project, relations)
				}
			}
			edges, err := Edges(read, tx, who, Query{Direction: "in", Kind: graphstore.KindPerson, ID: person})
			if err != nil {
				t.Fatalf("read the edges into the person: %v", err)
			}
			for _, item := range items {
				var relations []string
				for _, edge := range edges {
					if edge.Node.ID == item.block {
						relations = append(relations, edge.Kind)
					}
				}
				slices.Sort(relations)
				want := reader.want[item.project]
				if !reader.knowsPerson {
					want = nil
				}
				if relations = slices.Compact(relations); !slices.Equal(relations, want) {
					t.Errorf("the edges into the person give the links %q of the decision in %s, want %q", relations, item.project, want)
				}
			}
		})
	}
}
