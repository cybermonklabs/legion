//go:build testhooks

package asks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// attachedRecord is what an ask's columns attached_ref, attached_ref_at, attached_pictures and
// attached_pictures_at record of its attachments. found is false where attached_ref is null: no
// record, as an older server leaves every ask it writes.
type attachedRecord struct {
	found      bool
	ref        string
	footerAt   *int64
	pictures   []string
	picturesAt *int64
}

func attachedRecordOf(t *testing.T, database *store.Store, askID string) attachedRecord {
	t.Helper()
	var row attachedRecord
	var ref *string
	if err := database.Pool.QueryRow(t.Context(), `
		select attached_ref, attached_ref_at, attached_pictures, attached_pictures_at from asks where id = $1`, askID).
		Scan(&ref, &row.footerAt, &row.pictures, &row.picturesAt); err != nil {
		t.Fatalf("read the attachments of ask %s: %v", askID, err)
	}
	if ref == nil {
		if row.footerAt != nil || row.pictures != nil || row.picturesAt != nil {
			t.Fatalf("ask %s records no reference and yet %+v: want its four columns null together", askID, row)
		}
		return row
	}
	row.found, row.ref = true, *ref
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
	if row := attachedRecordOf(t, rig.database, askID); !row.found || row.ref != target || row.footerAt != nil {
		t.Fatalf("the new ask's record of its attachments = %+v, want %s attached with no footer", row, target)
	}
	if edges := mentionEdges(t, rig.database, askID, target); edges != 1 {
		t.Fatalf("the new ask has %d edges to %s, want the one its wording makes", edges, target)
	}

	apitest.RequireTaken(t, "reword the ask without the reference", rig.edit(t, askID, map[string]any{"question": "Which way now?"}), http.StatusOK)
	reworded := "Which way now?\n\nRef: " + target
	requireQuestion(t, "after the reword", rig, askID, reworded)
	row := attachedRecordOf(t, rig.database, askID)
	if !row.found || row.ref != target || row.footerAt == nil || *row.footerAt != int64(strings.LastIndex(reworded, "\n\nRef: ")) {
		t.Fatalf("the reworded ask's record of its attachments = %+v, want %s with the footer it stores", row, target)
	}
	if edges := mentionEdges(t, rig.database, askID, target); edges != 1 {
		t.Fatalf("the reworded ask has %d edges to %s, want the one its footer makes", edges, target)
	}
}

// An ask an older server stored, whose question ends with a `Ref:` line and which has no record of
// its attachments, keeps that line through a reword only while the ask holds its edge to the line's target.
func TestALegacyFooterIsKeptOnlyWhileTheAskHoldsItsEdge(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A legacy footer")
	target := "dispatch://" + rig.otherIssue(t, "The legacy target")
	legacy := func() string {
		askID := rig.ask(t, "Which way?\n\nRef: "+target)
		if row := attachedRecordOf(t, rig.database, askID); row.found {
			t.Fatalf("the ask opened with a plain question records its attachments %+v, want no record, as an older server left it", row)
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

// An ask an older server stored with a reference footer and a paragraph of pictures has no record
// of its attachments. Its first reword infers both, once, and records them; a later edit reads the
// record, so that clearing the pictures keeps the footer, and a new wording keeps the reference.
func TestALegacyAsksFirstRewordRecordsWhatItAttached(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A legacy ask's attachments")
	target := "dispatch://" + rig.otherIssue(t, "The legacy target")
	ridge := rig.upload(t, "ridge.png")
	paragraph := rig.paragraphOf(t, ridge)
	askID := rig.ask(t, "Which way?\n\nRef: "+target+"\n\n"+paragraph)
	requireQuestion(t, "the legacy ask", rig, askID, "Which way?\n\nRef: "+target+"\n\n"+paragraph)
	if row := attachedRecordOf(t, rig.database, askID); row.found {
		t.Fatalf("the ask opened as an older client opens it records its attachments %+v, want no record", row)
	}

	apitest.RequireTaken(t, "reword the legacy ask", rig.edit(t, askID, map[string]any{"question": "Which way now?"}), http.StatusOK)
	footed := "Which way now?\n\nRef: " + target
	requireQuestion(t, "after the first reword", rig, askID, footed+"\n\n"+paragraph)
	row := attachedRecordOf(t, rig.database, askID)
	if !row.found || row.ref != target || row.footerAt == nil || *row.footerAt != int64(len("Which way now?")) ||
		len(row.pictures) != 1 || row.pictures[0] != paragraph || row.picturesAt == nil || *row.picturesAt != int64(len(footed)) {
		t.Fatalf("the first reword recorded %+v, want %s with its footer at %d and the picture %q at %d",
			row, target, len("Which way now?"), paragraph, len(footed))
	}

	apitest.RequireTaken(t, "clear the pictures", rig.edit(t, askID, map[string]any{"pictures": []picture{}}), http.StatusOK)
	requireQuestion(t, "after the clear", rig, askID, footed)
	if row := attachedRecordOf(t, rig.database, askID); !row.found || row.ref != target || len(row.pictures) != 0 || row.picturesAt != nil {
		t.Fatalf("the clear recorded %+v, want %s with no pictures", row, target)
	}
	apitest.RequireTaken(t, "reword again", rig.edit(t, askID, map[string]any{"question": "Which way, finally?"}), http.StatusOK)
	requireQuestion(t, "after the second reword", rig, askID, "Which way, finally?\n\nRef: "+target)
}

// An ask whose author typed a `Ref:` paragraph, sent as authored wording as the conversation tree
// sends it, attaches no reference: a reword without that paragraph does not bring it back.
func TestATypedRefParagraphIsTheAuthorsWording(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A typed Ref paragraph")
	target := "dispatch://" + rig.otherIssue(t, "The typed target")
	typed := "Which way?\n\nRef: " + target
	askID := rig.askOn(t, rig.key, map[string]any{"question": typed, "authored_question": typed})
	requireQuestion(t, "the new ask", rig, askID, typed)
	if row := attachedRecordOf(t, rig.database, askID); !row.found || row.ref != "" || row.footerAt != nil {
		t.Fatalf("the new ask recorded %+v, want no reference attached", row)
	}
	if edges := mentionEdges(t, rig.database, askID, target); edges != 1 {
		t.Fatalf("the new ask has %d edges to %s, want the one its wording makes", edges, target)
	}

	apitest.RequireTaken(t, "reword the ask without the paragraph", rig.edit(t, askID, map[string]any{"question": "Which way now?"}), http.StatusOK)
	requireQuestion(t, "after the reword", rig, askID, "Which way now?")
}

// A wording that cites a longer address than the attached reference, one that begins with it, does
// not cite the reference: the ask gets the footer.
func TestAWordingThatCitesALongerAddressGetsTheFooter(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A longer address cited")
	target := "dispatch://" + rig.otherIssue(t, "The referenced issue")
	question := "See " + target + "/spec first."
	askID := rig.askOn(t, rig.key, map[string]any{"question": question, "ref": target})
	requireQuestion(t, "the new ask", rig, askID, question+"\n\nRef: "+target)
}
