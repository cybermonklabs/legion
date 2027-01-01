package graphstore

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	blockValuesCause = int64(9600001)
	blockValuesUUID  = "11111111-1111-4111-8111-111111111111"
)

var (
	blockValuesAt  = time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	blockValuesWho = model.Actor{Kind: "user", ID: "alice"}
)

type blockValuesWriter struct {
	name    string
	project string
	write   func(ctx context.Context, tx pgx.Tx, nodes []Node) error
}

func blockValuesWriters() []blockValuesWriter {
	uncaused := func(ctx context.Context, tx pgx.Tx, nodes []Node) error {
		write := PlanUncaused(nodes, nil)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			QueueNodes(b, write)
			return nil
		}); err != nil {
			return err
		}
		return Caused(ctx, tx, write, blockValuesCause)
	}
	return []blockValuesWriter{
		{"Write", "BVA", func(ctx context.Context, tx pgx.Tx, nodes []Node) error { return Write(ctx, tx, nodes, nil) }},
		{"Write that keeps each node's cause", "BVB", func(ctx context.Context, tx pgx.Tx, nodes []Node) error {
			for index := range nodes {
				nodes[index].KeepsCause = true
			}
			return Write(ctx, tx, nodes, nil)
		}},
		{"QueueNodes and Caused", "BVC", uncaused},
	}
}

func blockValuesNode(id, project string, parties ...string) Node {
	return Node{
		Kind: blockKind, ID: id, Supertag: blockKind, Visibility: VisibilityProject, State: StateLive,
		Project: project, Parties: parties, MadeAt: blockValuesAt, MadeBy: blockValuesWho, SourceEvent: blockValuesCause,
	}
}

func TestABlockStatesNoValueThatItsDocumentStates(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const visibility, state = AttributeVisibility + "=" + VisibilityProject, AttributeState + "=" + StateLive
	for _, writer := range blockValuesWriters() {
		t.Run(writer.name, func(t *testing.T) {
			project, issue, session := writer.project, writer.project+"-1", "session-"+writer.project
			own, party := AttributeProject+"="+project, PartySession(session)
			for _, document := range []Node{
				ArtifactNode(issue+"/spec", project, "", blockValuesWho, blockValuesAt),
				ArtifactNode(ArtifactRefKey("", "", session, "notes-md"), "", session, blockValuesWho, blockValuesAt),
				ArtifactNode(issue+"/no-project", "", session, blockValuesWho, blockValuesAt),
			} {
				writeNode(t, ctx, database, document)
			}
			rows := []struct {
				what string
				node Node
				want []string
			}{
				{"a block of the document", blockValuesNode(issue+"/spec#b1", project), []string{state}},
				{"another block of the document", blockValuesNode(issue+"/spec#b2", project), []string{state}},
				{"a block of a document that the same write makes", blockValuesNode(issue+"/made#b1", project), []string{own, state, visibility}},
				{"a block of a session's document", blockValuesNode("agent/"+session+"/notes-md#b1", "", party),
					[]string{AttributeParties + "=" + party, state}},
				{"a block whose project differs from its document's", blockValuesNode(issue+"/spec#other", "BVZ"),
					[]string{AttributeProject + "=BVZ", state}},
				{"a block whose document names no project", blockValuesNode(issue+"/no-project#b1", project), []string{own, state}},
				{"a block whose address begins with a document's", blockValuesNode(issue+"/spec-2#b1", project),
					[]string{own, state, visibility}},
				{"a block whose address is the start of a document's", blockValuesNode(issue+"/spe#b1", project),
					[]string{own, state, visibility}},
				{"a block at an address with no block id", blockValuesNode(issue+"/spec", project), []string{own, state, visibility}},
				{"a criterion", blockValuesNode(issue+"/tree#c1", project), []string{own, state, visibility}},
				{"a finding", blockValuesNode(FindingID(blockValuesUUID, project), project), []string{own, state, visibility}},
				{"a block of a comment", blockValuesNode("comment/"+blockValuesUUID+"#"+project, project), []string{own, state, visibility}},
				{"a block of a message", blockValuesNode("message/"+blockValuesUUID+"#"+project, project), []string{own, state, visibility}},
				{"a block of a question", blockValuesNode("ask/"+blockValuesUUID+"#"+project, project), []string{own, state, visibility}},
			}
			nodes := []Node{ArtifactNode(issue+"/made", project, "", blockValuesWho, blockValuesAt)}
			nodes[0].SourceEvent = blockValuesCause
			for _, row := range rows {
				nodes = append(nodes, row.node)
			}
			runInOneTransaction(t, database, writer.name, func(ctx context.Context, tx pgx.Tx) error {
				return writer.write(ctx, tx, nodes)
			})
			for _, row := range rows {
				if stated := baseValuesStated(t, ctx, database, row.node.ID); !slices.Equal(stated, row.want) {
					t.Errorf("%s, %s, states %v, want %v", row.what, row.node.ID, stated, row.want)
				}
				held, found, err := ReadAnyNode(ctx, database.Pool, blockKind, row.node.ID)
				if err != nil || !found || held.Visibility != VisibilityProject || held.Project != row.node.Project || held.State != StateLive {
					t.Errorf("the row of %s, %s, reads %+v (found %t, %v), want its visibility, its state and the project %q",
						row.what, row.node.ID, held, found, err, row.node.Project)
				}
			}
		})
	}
}

func TestAMoveOfABlocksVisibilityIsAlwaysStated(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, writer := range blockValuesWriters() {
		t.Run(writer.name, func(t *testing.T) {
			document := writer.project + "-1/spec"
			writeNode(t, ctx, database, ArtifactNode(document, writer.project, "", blockValuesWho, blockValuesAt))
			block := blockValuesNode(document+"#b1", writer.project)
			writeNode(t, ctx, database, block)
			for _, statement := range []string{
				`update graph_nodes set visibility = 'author' where kind = 'block' and id = $1`,
				`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				 values ('block', $1, 'visibility', 'value', 'author', now(), '{"kind": "user", "id": "alice"}', 9600000, true)`,
			} {
				if _, err := database.Pool.Exec(ctx, statement, block.ID); err != nil {
					t.Fatalf("reserve %s for its author: %v", block.ID, err)
				}
			}
			back := block
			back.State, back.MadeAt = StateGone, blockValuesAt.Add(time.Minute)
			runInOneTransaction(t, database, writer.name, func(ctx context.Context, tx pgx.Tx) error {
				return writer.write(ctx, tx, []Node{back})
			})
			want := []string{"state=live", "visibility=author", "state=gone", "visibility=project"}
			slices.Sort(want)
			if stated := baseValuesStated(t, ctx, database, block.ID); !slices.Equal(stated, want) {
				t.Errorf("%s states %v once its visibility moved to its document's with its state, want %v", block.ID, stated, want)
			}
			if value, held, err := graphstoretest.CurrentValue(ctx, database.Pool, blockKind, block.ID, AttributeVisibility); err != nil || !held || value != VisibilityProject {
				t.Errorf("the log's newest visibility of %s is %q (held %t, %v), want %q", block.ID, value, held, err, VisibilityProject)
			}
		})
	}
}

func TestAProjectABlockTakesLaterIsAlwaysStated(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	fill := blockValuesWriter{"FillScopes", "BVF", func(ctx context.Context, tx pgx.Tx, nodes []Node) error {
		scopes := make([]Scope, len(nodes))
		for index, node := range nodes {
			scopes[index] = Scope{Kind: node.Kind, ID: node.ID, Project: node.Project}
		}
		_, err := FillScopes(ctx, tx, scopes)
		return err
	}}
	for _, writer := range append(blockValuesWriters(), fill) {
		t.Run(writer.name, func(t *testing.T) {
			document := writer.project + "-1/spec"
			writeNode(t, ctx, database, ArtifactNode(document, writer.project, "", blockValuesWho, blockValuesAt))
			blocks := []struct {
				id, project string
				want        []string
			}{
				{document + "#b1", writer.project, []string{"project=" + writer.project, "state=live"}},
				{document + "#other", "BVZ", []string{"project=BVZ", "state=live"}},
				{document + "-2#b1", writer.project, []string{"project=" + writer.project, "state=live", "visibility=project"}},
			}
			var filled []Node
			for _, block := range blocks {
				writeNode(t, ctx, database, blockValuesNode(block.id, ""))
				node := blockValuesNode(block.id, block.project)
				node.MadeAt = blockValuesAt.Add(time.Minute)
				filled = append(filled, node)
			}
			runInOneTransaction(t, database, writer.name, func(ctx context.Context, tx pgx.Tx) error {
				return writer.write(ctx, tx, filled)
			})
			for _, block := range blocks {
				if stated := baseValuesStated(t, ctx, database, block.id); !slices.Equal(stated, block.want) {
					t.Errorf("%s states %v once it took the project %s, want %v", block.id, stated, block.project, block.want)
				}
				requireProjectRow(t, ctx, database, blockKind, block.id, block.project, nil)
			}
		})
	}
}

func baseValuesStated(t *testing.T, ctx context.Context, database *store.Store, id string) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select kind || '=' || to_id from graph_tuples
		where from_kind = $1 and from_id = $2 and to_kind = $3 and kind = any($4)
	`, blockKind, id, KindValue, baseAttributes[:])
	if err != nil {
		t.Fatalf("read the base values of %s: %v", id, err)
	}
	stated, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the base values of %s: %v", id, err)
	}
	slices.SortFunc(stated, strings.Compare)
	return stated
}
