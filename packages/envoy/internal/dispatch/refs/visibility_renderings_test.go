package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The registry renders the one visibility rule twice: visibleWhere, the scalar read of the node's
// row that every read but the references reads binds, and visibleReservedWhere, the probe of the
// reserved nodes alone that the closure's out and in statements and readEdgeRows' statement bind
// (visibility.go). The two must answer alike for every node and every reader, or a references
// read would answer a node another read hides, or hide one it shows.
//
// Each case writes the store's row of one document and one comment as the case says, or none, and
// where the case says, a row of a message under each of their ids too (sharedKind): a node of
// another kind that shares the id, which a probe keyed on the id alone would find in place of the
// node's own. It then asks both renderings of each form a read binds - the kind form (VisibleKind,
// VisibleKindReserved) and the edge-end form, whose kind is a column (VisibleEnd,
// VisibleEndReserved), on the to side by the document's ref_key and on the from side by its uuid
// through the artifact's address rewrite - in one select, for the case's reader. A case where the
// two answer apart fails, named with the form, and so does one where they agree on an answer the
// rule does not give, which is a fixture that wrote what the case does not say.
//
// Negative control: with `reserved_node.kind = ` and its kind taken out of visibleReservedWhere,
// the probe of the reserved nodes alone answers false in every form of the case whose node shares
// its id with another author's reserved node of another kind, where visibleWhere answers true, so
// the test fails naming that case.
func TestBothRenderingsOfTheVisibilityRuleAnswerAlike(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	reader := model.Actor{Kind: "user", ID: "alice"}
	other := model.Actor{Kind: "user", ID: "bob"}
	cases := []struct {
		name string
		// visibility is the visibility of the row the store holds for each node of the case, by
		// author; "" is no row at all. shared is the visibility of the row it holds, by author, for
		// a node of sharedKind under each node's id; "" is none.
		visibility string
		shared     string
		author     model.Actor
		who        model.Actor
		visible    bool
	}{
		{name: "no row in graph_nodes", who: reader, visible: true},
		{name: "a project node", visibility: graphstore.VisibilityProject, author: other, who: reader, visible: true},
		{name: "the reader's own reserved node", visibility: graphstore.VisibilityAuthor, author: reader, who: reader, visible: true},
		{name: "another author's reserved node", visibility: graphstore.VisibilityAuthor, author: other, who: reader, visible: false},
		{name: "no reader", visibility: graphstore.VisibilityAuthor, author: reader, who: model.Actor{}, visible: false},
		{name: "a project node whose id another author's reserved node of another kind shares",
			visibility: graphstore.VisibilityProject, shared: graphstore.VisibilityAuthor, author: other, who: reader, visible: true},
	}
	// sharedKind is the kind of the node that shares each node's id in the case that writes one.
	const sharedKind = "message"
	// Each form over the columns of e, the row of one case's nodes the select reads, with the
	// acting credential at $4.
	const columns = `(values ('artifact'::text, $1::text, $2::text, 'comment'::text, $3::text))
		e (artifact_kind, ref_key, artifact_id, comment_kind, comment_id)`
	forms := []struct{ name, scalar, reserved string }{
		{"the kind form of a document, by ref_key",
			VisibleKind("artifact", "e.ref_key", "$4"), VisibleKindReserved("artifact", "e.ref_key", "$4")},
		{"the kind form of a comment",
			VisibleKind("comment", "e.comment_id", "$4"), VisibleKindReserved("comment", "e.comment_id", "$4")},
		{"the edge-end form of a document on the to side, by ref_key",
			VisibleEnd("e.artifact_kind", "e.ref_key", true, "$4"), VisibleEndReserved("e.artifact_kind", "e.ref_key", true, "$4")},
		{"the edge-end form of a document on the from side, by uuid through the address rewrite",
			VisibleEnd("e.artifact_kind", "e.artifact_id", false, "$4"), VisibleEndReserved("e.artifact_kind", "e.artifact_id", false, "$4")},
		{"the edge-end form of a comment on the from side",
			VisibleEnd("e.comment_kind", "e.comment_id", false, "$4"), VisibleEndReserved("e.comment_kind", "e.comment_id", false, "$4")},
	}
	selected := make([]string, 0, 2*len(forms))
	for _, form := range forms {
		selected = append(selected, form.scalar, form.reserved)
	}
	query := `select ` + strings.Join(selected, `,
		`) + `
		from ` + columns

	for index, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			documentID, documentKey := createReferenceArtifact(t, tx, "", "CORE", fmt.Sprintf("rendering-%d", index))
			commentID := createReferenceComment(t, tx, "CORE-1")
			// write writes a row of the requested visibility, by the case's author, for a node of
			// documentKind under the document's ref_key and one of commentKind under the comment's id,
			// and nothing for "".
			write := func(requested, documentKind, commentKind string) {
				if requested == "" {
					return
				}
				visibility, err := graphstoretest.VisibilityFor(requested, graphstore.ProvesAuthor(c.author))
				if err != nil {
					t.Fatalf("%s: the visibility of its nodes: %v", c.name, err)
				}
				node := func(kind, id string) graphstore.Node {
					return graphstore.Node{
						Kind: kind, ID: id, Supertag: kind, Visibility: visibility, State: graphstore.StateLive,
						MadeAt: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), MadeBy: c.author, SourceEvent: graphstore.NoEvent,
					}
				}
				if err := graphstore.Write(ctx, tx, []graphstore.Node{node(documentKind, documentKey), node(commentKind, commentID)}, nil); err != nil {
					t.Fatalf("%s: write its nodes of kinds %s and %s: %v", c.name, documentKind, commentKind, err)
				}
			}
			write(c.visibility, "artifact", "comment")
			write(c.shared, sharedKind, sharedKind)
			// Each row the store holds under either id, as "<kind> <whose id> <visibility>", sorted.
			var held []string
			rows, err := tx.Query(ctx, `
				select kind || ' ' || case when id = $1 then 'document' else 'comment' end || ' ' || visibility
				from graph_nodes where id in ($1, $2)`, documentKey, commentID)
			if err != nil {
				t.Fatalf("%s: read the rows the store holds under its nodes' ids: %v", c.name, err)
			}
			for rows.Next() {
				var row string
				if err := rows.Scan(&row); err != nil {
					rows.Close()
					t.Fatalf("%s: scan a row under its nodes' ids: %v", c.name, err)
				}
				held = append(held, row)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("%s: read the rows the store holds under its nodes' ids: %v", c.name, err)
			}
			want := []string{}
			if c.visibility != "" {
				want = append(want, "artifact document "+c.visibility, "comment comment "+c.visibility)
			}
			if c.shared != "" {
				want = append(want, sharedKind+" comment "+c.shared, sharedKind+" document "+c.shared)
			}
			slices.Sort(held)
			slices.Sort(want)
			if strings.Join(held, ", ") != strings.Join(want, ", ") {
				t.Fatalf("%s: the store holds %q under its nodes' ids, want %q", c.name, held, want)
			}

			answers := make([]bool, len(selected))
			targets := make([]any, len(answers))
			for i := range answers {
				targets[i] = &answers[i]
			}
			if err := tx.QueryRow(ctx, query, documentKey, documentID, commentID, VisibilityArg(c.who)).Scan(targets...); err != nil {
				t.Fatalf("%s: ask both renderings: %v\n%s", c.name, err, query)
			}
			for i, form := range forms {
				scalar, reserved := answers[2*i], answers[2*i+1]
				switch {
				case scalar != reserved:
					t.Errorf("%s: %s answers %t in visibleWhere's rendering and %t as the probe of the reserved nodes alone",
						c.name, form.name, scalar, reserved)
				case scalar != c.visible:
					t.Errorf("%s: %s answers %t in both renderings, where the rule answers %t", c.name, form.name, scalar, c.visible)
				}
			}
		})
	}
}
