package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestTheIndexPassRetractsThePointersOfABlockItMarksGone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	writer := model.Actor{Kind: "user", ID: "alice"}
	document := newParentDocument(t, database, "GONE", "gone-md")
	const (
		risk       = "9a5e0000-0000-4000-8000-000000000001"
		constraint = "9a5e0000-0000-4000-8000-000000000002"
	)

	version := func(blocks ...[2]string) blockDoc {
		var doc blockDoc
		var markdown strings.Builder
		for _, block := range blocks {
			line := block[0] + " " + block[1] + ".\n"
			doc.blocks = append(doc.blocks, pmdoc.BlockOffset{ID: block[0], Type: block[1], From: markdown.Len(), To: markdown.Len() + len(line)})
			markdown.WriteString(line)
		}
		doc.markdown = markdown.String()
		return doc
	}
	kept := [][2]string{{"r-kept", "requirement"}, {"c-kept", "check"}, {"p", "paragraph"}}
	first := version(append([][2]string{{"r-dropped", "requirement"}, {"c-dropped", "check"}}, kept...)...)
	record := document.writeVersion(t, 1, first.markdown, writer)
	if won, _ := document.indexVersion(t, 1, first, record); !won {
		t.Fatal("version 1 did not become the version the document's blocks stand at")
	}

	at := record.at
	pointer := func(fromKind, fromID, kind, toKind, toID string) graphstore.Tuple {
		return graphstore.Tuple{
			FromKind: fromKind, FromID: fromID, Kind: kind, ToKind: toKind, ToID: toID,
			At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
		}
	}
	node := func(kind, id string) graphstore.Node {
		return graphstore.Node{
			Kind: kind, ID: id, Supertag: kind, Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			MadeAt: at, MadeBy: writer, SourceEvent: graphstore.NoEvent,
		}
	}
	pointers := []graphstore.Tuple{
		pointer(graphstore.KindRisk, risk, graphstore.TuplePreventedBy, BlockNodeKind, document.address("c-dropped")),
		pointer(graphstore.KindRisk, risk, graphstore.TuplePreventedBy, BlockNodeKind, document.address("c-kept")),
		pointer(BlockNodeKind, document.address("r-dropped"), graphstore.TupleConstrainedBy, graphstore.KindConstraint, constraint),
		pointer(BlockNodeKind, document.address("r-kept"), graphstore.TupleConstrainedBy, graphstore.KindConstraint, constraint),
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{node(graphstore.KindRisk, risk), node(graphstore.KindConstraint, constraint)}, pointers)
	}); err != nil {
		t.Fatalf("write the risk, the constraint and their pointers: %v", err)
	}

	second := version(kept...)
	record = document.writeVersion(t, 2, second.markdown, writer)
	won, stated := document.indexVersion(t, 2, second, record)
	if !won {
		t.Fatal("version 2 did not become the version the document's blocks stand at")
	}
	requireBlockState(t, document, "c-dropped", graphstore.StateGone, graphstore.VisibilityProject, []string{graphstore.StateLive, graphstore.StateGone})
	requireBlockState(t, document, "r-dropped", graphstore.StateGone, graphstore.VisibilityProject, []string{graphstore.StateLive, graphstore.StateGone})

	var retracted []string
	for _, tuple := range stated {
		if tuple.Asserted {
			continue
		}
		retracted = append(retracted, tuple.FromKind+" "+tuple.FromID+" -"+tuple.Kind+"-> "+tuple.ToKind+" "+tuple.ToID)
		if !tuple.At.Equal(record.at) || !tuple.Who.SameCredential(record.writer) || tuple.SourceEvent != record.event {
			t.Errorf("the retraction %s %s -%s-> %s is dated %s by %+v under event %d, want %s by %+v under %d",
				tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToID, tuple.At, tuple.Who, tuple.SourceEvent,
				record.at, record.writer, record.event)
		}
	}
	slices.Sort(retracted)
	want := []string{
		BlockNodeKind + " " + document.address("r-dropped") + " -" + graphstore.TupleConstrainedBy + "-> " + graphstore.KindConstraint + " " + constraint,
		graphstore.KindRisk + " " + risk + " -" + graphstore.TuplePreventedBy + "-> " + BlockNodeKind + " " + document.address("c-dropped"),
	}
	if !slices.Equal(retracted, want) {
		t.Errorf("the pass over version 2 retracted %v, want exactly %v", retracted, want)
	}

	farEnds := func(kind, id, tupleKind string) []string {
		t.Helper()
		held, err := graphstore.CurrentOut(ctx, database.Pool, kind, id, []string{tupleKind})
		if err != nil {
			t.Fatalf("read the %s of %s %s: %v", tupleKind, kind, id, err)
		}
		ends := make([]string, len(held))
		for index, tuple := range held {
			ends[index] = tuple.ToID
		}
		return ends
	}
	if ends := farEnds(graphstore.KindRisk, risk, graphstore.TuplePreventedBy); !slices.Equal(ends, []string{document.address("c-kept")}) {
		t.Errorf("the risk is prevented by %v now, want the kept check alone", ends)
	}
	if ends := farEnds(BlockNodeKind, document.address("r-dropped"), graphstore.TupleConstrainedBy); len(ends) != 0 {
		t.Errorf("the dropped requirement is held to %v now, want nothing", ends)
	}
	if ends := farEnds(BlockNodeKind, document.address("r-kept"), graphstore.TupleConstrainedBy); !slices.Equal(ends, []string{constraint}) {
		t.Errorf("the kept requirement is held to %v now, want the constraint", ends)
	}
	checked, err := graphstore.CurrentIn(ctx, database.Pool, BlockNodeKind, document.address("c-dropped"), []string{graphstore.TuplePreventedBy})
	if err != nil {
		t.Fatalf("read what the dropped check prevents: %v", err)
	}
	if len(checked) != 0 {
		t.Errorf("the dropped check still prevents %+v, want nothing", checked)
	}
}

// TestAGoneCheckTakesTheRisksThatItsWriterMayNotSee: a version drops a check that a risk of another project rests
// on, and a requirement that a constraint of that project holds. Both pointers are taken back, also where the
// version's writer may not see that project. The store refuses such a pointer today, so the test writes the rows, and
// where the build has no row policy on graph_tuples yet, it makes one that hides them.
//
// Control: read the pointers, or append their retractions, on the request's own role.
func TestAGoneCheckTakesTheRisksThatItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	const (
		risk       = "9a5e0000-0000-4000-8000-000000000011"
		constraint = "9a5e0000-0000-4000-8000-000000000012"
	)
	version := func(ids ...string) blockDoc {
		var doc blockDoc
		for _, id := range ids {
			line := id + ".\n"
			doc.blocks = append(doc.blocks, pmdoc.BlockOffset{ID: id, Type: map[byte]string{'r': "requirement", 'c': "check"}[id[0]], From: len(doc.markdown), To: len(doc.markdown) + len(line)})
			doc.markdown += line
		}
		return doc
	}
	for _, reads := range []struct {
		name string
		sees func(project string) []string
	}{
		{"a writer who misses the project", func(project string) []string { return []string{project} }},
		{"a writer who sees it", func(project string) []string { return []string{"HIDRISK", project} }},
	} {
		t.Run(reads.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			writer := model.Actor{Kind: "user", ID: "bob"}
			document := newParentDocument(t, database, "GONE", "gone-md")
			first := version("r-dropped", "c-dropped", "c-kept")
			record := document.writeVersion(t, 1, first.markdown, writer)
			document.indexVersion(t, 1, first, record)
			if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, owner, visibility) values ('HIDRISK', 'HIDRISK', 'alice', 'alice', 'private')`); err != nil {
				t.Fatal(err)
			}
			node := func(kind, id string) graphstore.Node {
				return graphstore.Node{
					Kind: kind, ID: id, Supertag: kind, Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "HIDRISK",
					MadeAt: record.at, MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
				}
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if err := graphstore.Write(t.Context(), tx, []graphstore.Node{node(graphstore.KindRisk, risk), node(graphstore.KindConstraint, constraint)}, nil); err != nil {
					return err
				}
				for _, pointer := range [][5]string{
					{graphstore.KindRisk, risk, graphstore.TuplePreventedBy, BlockNodeKind, document.address("c-dropped")},
					{graphstore.KindRisk, risk, graphstore.TuplePreventedBy, BlockNodeKind, document.address("c-kept")},
					{BlockNodeKind, document.address("r-dropped"), graphstore.TupleConstrainedBy, graphstore.KindConstraint, constraint},
				} {
					if _, err := tx.Exec(t.Context(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
						values ($1, $2, $3, $4, $5, $6, '{"kind":"user","id":"alice"}', 0, true)`, pointer[0], pointer[1], pointer[2], pointer[3], pointer[4], record.at); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			hideRows(t, database.Pool, "graph_tuples", `(from_kind <> '`+graphstore.KindRisk+`' and to_kind <> '`+graphstore.KindConstraint+`') or 'HIDRISK' = `+seenProject)
			second := version("c-kept")
			record = document.writeVersion(t, 2, second.markdown, writer)
			ctx := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: reads.sees(parentProject("GONE"))})
			if err := pgx.BeginFunc(ctx, storetest.Request(t, database).Pool, func(tx pgx.Tx) error {
				_, _, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 2, record.at, second.markdown, second.blocks, nil, nil, text.Origins{}, TypedFacts{})
				if err != nil {
					return err
				}
				return graphstore.Caused(ctx, tx, write, record.event)
			}); err != nil {
				t.Fatalf("index version 2: %v", err)
			}

			var standing []string
			rows, err := database.Pool.Query(t.Context(), `
				select held.from_id || ' ' || held.kind || ' ' || held.to_id from (
					`+graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`, `t.from_id, t.kind, t.to_id, t.asserted`,
				`t.kind in ('`+graphstore.TuplePreventedBy+`', '`+graphstore.TupleConstrainedBy+`') and t.from_id in ($1, $2)`)+`
				) held where held.asserted`, risk, document.address("r-dropped"))
			if err != nil {
				t.Fatal(err)
			}
			if standing, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				t.Fatal(err)
			}
			if want := []string{risk + " " + graphstore.TuplePreventedBy + " " + document.address("c-kept")}; !slices.Equal(standing, want) {
				t.Errorf("the pointers that stand after version 2 are %v, want %v", standing, want)
			}
		})
	}
}
