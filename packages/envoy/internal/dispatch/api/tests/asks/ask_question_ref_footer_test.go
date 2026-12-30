//go:build testhooks

package asks_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// attachedRef is an ask's row in ask_question_refs, where it has one.
type attachedRef struct {
	found    bool
	target   string
	footerAt *int64
}

func attachedRefOf(t *testing.T, database *store.Store, askID string) attachedRef {
	t.Helper()
	var row attachedRef
	err := database.Pool.QueryRow(t.Context(), `select target, footer_at from ask_question_refs where ask_id = $1`, askID).Scan(&row.target, &row.footerAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return row
	}
	if err != nil {
		t.Fatalf("read the reference row of ask %s: %v", askID, err)
	}
	row.found = true
	return row
}

// mentionEdges counts the reference graph's edges from the ask to the record address names.
func mentionEdges(t *testing.T, database *store.Store, askID, address string) int64 {
	t.Helper()
	ref, ok := text.ParseRef(address, text.Origins{})
	if !ok {
		t.Fatalf("%s is not a reference", address)
	}
	target, ok := refs.TargetOf(ref)
	if !ok {
		t.Fatalf("%s names no record of the reference graph", address)
	}
	return apitest.CountRows(t, database, `select count(*) from refs where from_kind = 'ask' and from_id = $1 and to_kind = $2 and to_id = $3`,
		askID, target.Kind, target.ID)
}

// A new ask whose wording cites its reference stores the wording with no footer, and the attached
// reference beside it. A later reword that no longer cites the reference renders the footer, and
// the ask keeps its mention of the target.
func TestAReferenceTheWordingCitesGetsItsFooterWhenARewordDropsIt(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A reference the wording cites")
	target := "dispatch://" + rig.otherIssue(t, "The cited issue")
	cited := "See " + target + "."
	askID := rig.askOn(t, rig.key, map[string]any{"question": cited, "ref": target})

	requireQuestion(t, "the new ask", rig, askID, cited)
	if row := attachedRefOf(t, rig.database, askID); !row.found || row.target != target || row.footerAt != nil {
		t.Fatalf("the new ask's reference row = %+v, want %s attached with no footer", row, target)
	}
	if edges := mentionEdges(t, rig.database, askID, target); edges != 1 {
		t.Fatalf("the new ask has %d edges to %s, want the one its wording makes", edges, target)
	}

	apitest.RequireTaken(t, "reword the ask without the reference", rig.edit(t, askID, map[string]any{"question": "Which way now?"}), http.StatusOK)
	reworded := "Which way now?\n\nRef: " + target
	requireQuestion(t, "after the reword", rig, askID, reworded)
	row := attachedRefOf(t, rig.database, askID)
	if !row.found || row.target != target || row.footerAt == nil || *row.footerAt != int64(strings.LastIndex(reworded, "\n\nRef: ")) {
		t.Fatalf("the reworded ask's reference row = %+v, want %s with the footer it stores", row, target)
	}
	if edges := mentionEdges(t, rig.database, askID, target); edges != 1 {
		t.Fatalf("the reworded ask has %d edges to %s, want the one its footer makes", edges, target)
	}
}

// An ask an older server stored, whose question ends with a `Ref:` line and which has no reference
// row, keeps that line through a reword only while the ask holds its edge to the line's target.
func TestALegacyFooterIsKeptOnlyWhileTheAskHoldsItsEdge(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A legacy footer")
	target := "dispatch://" + rig.otherIssue(t, "The legacy target")
	legacy := func() string {
		askID := rig.ask(t, "Which way?\n\nRef: "+target)
		if row := attachedRefOf(t, rig.database, askID); row.found {
			t.Fatalf("the ask opened with a plain question holds the reference row %+v, want none, as an older server left it", row)
		}
		if edges := mentionEdges(t, rig.database, askID, target); edges != 1 {
			t.Fatalf("the ask has %d edges to %s, want the one its question makes", edges, target)
		}
		return askID
	}
	held, dropped := legacy(), legacy()
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from refs where from_kind = 'ask' and from_id = $1`, dropped); err != nil {
		t.Fatalf("drop the edges of ask %s: %v", dropped, err)
	}
	if edges := mentionEdges(t, rig.database, dropped, target); edges != 0 {
		t.Fatalf("ask %s still has %d edges to %s", dropped, edges, target)
	}

	for _, row := range []struct {
		name, askID, want string
	}{
		{"the ask that holds its edge", held, "Which way now?\n\nRef: " + target},
		{"the ask whose edge is gone", dropped, "Which way now?"},
	} {
		apitest.RequireTaken(t, "reword "+row.name, rig.edit(t, row.askID, map[string]any{"question": "Which way now?"}), http.StatusOK)
		requireQuestion(t, "after the reword of "+row.name, rig, row.askID, row.want)
	}
}
