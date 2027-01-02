//go:build testhooks

package asks_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
// its attachments, keeps that line through a reword only while the ask holds its edge to the line's
// target: an ask with no edge, or with an edge to another record alone, drops it.
func TestALegacyFooterIsKeptOnlyWhileTheAskHoldsItsEdge(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A legacy footer")
	target := "dispatch://" + rig.otherIssue(t, "The legacy target")
	other := "dispatch://" + rig.otherIssue(t, "Another record")
	legacy := func(wording string) string {
		askID := rig.ask(t, wording+"\n\nRef: "+target)
		if row := attachedRecordOf(t, rig.database, askID); row.found {
			t.Fatalf("the ask opened with a plain question records its attachments %+v, want no record, as an older server left it", row)
		}
		if edges := mentionEdges(t, rig.database, askID, target); edges != 1 {
			t.Fatalf("the ask has %d edges to %s, want the one its question makes", edges, target)
		}
		return askID
	}
	held, dropped, elsewhere := legacy("Which way?"), legacy("Which way?"), legacy("Which way? See "+other)
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from refs where from_kind = 'ask' and from_id = $1`, dropped); err != nil {
		t.Fatalf("drop the edges of ask %s: %v", dropped, err)
	}
	if edges := mentionEdges(t, rig.database, dropped, target); edges != 0 {
		t.Fatalf("ask %s still has %d edges to %s", dropped, edges, target)
	}
	ref, _ := text.ParseRef(target, text.Origins{})
	footer, _ := refs.TargetOf(ref)
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from refs where from_kind = 'ask' and from_id = $1 and to_kind = $2 and to_id = $3`,
		elsewhere, footer.Kind, footer.ID); err != nil {
		t.Fatalf("drop the edge of ask %s to %s: %v", elsewhere, target, err)
	}
	if toTarget, toOther := mentionEdges(t, rig.database, elsewhere, target), mentionEdges(t, rig.database, elsewhere, other); toTarget != 0 || toOther != 1 {
		t.Fatalf("ask %s has %d edges to %s and %d to %s, want only the one to %s", elsewhere, toTarget, target, toOther, other, other)
	}

	for _, row := range []struct {
		name, askID, want string
	}{
		{"the ask that holds its edge", held, "Which way now?\n\nRef: " + target},
		{"the ask whose edge is gone", dropped, "Which way now?"},
		{"the ask whose one edge is to another record", elsewhere, "Which way now?"},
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

// olderServerRewords writes an ask's question as an edit by a build without the record of its
// attachments writes it, during a rolling release or after a rollback: the question alone, with the
// columns attached_* left as they were (asks/reword.go before this change).
func olderServerRewords(t *testing.T, rig pictureRig, askID, question string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update asks set question = $2, edited_at = clock_timestamp() where id = $1 and state = 'open'`, askID, question); err != nil {
		t.Fatalf("reword ask %s as an older server: %v", askID, err)
	}
}

// questionSHA256Of is what the column attached_question_sha256 of an ask holds.
func questionSHA256Of(t *testing.T, database *store.Store, askID string) *string {
	t.Helper()
	var held *string
	if err := database.Pool.QueryRow(t.Context(), `select attached_question_sha256 from asks where id = $1`, askID).Scan(&held); err != nil {
		t.Fatalf("read the question hash of ask %s: %v", askID, err)
	}
	return held
}

// An older server that rewords an ask writes the question and leaves the record of its attachments.
// The record no longer holds for the stored question, so the next edit on this server infers what the
// question attaches, as for an ask an older server wrote: a reference or pictures that the older
// edit removed do not come back.
func TestARecordAnOlderServerLeftDoesNotBringBackWhatItsEditRemoved(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A record an older server left")
	target := "dispatch://" + rig.otherIssue(t, "The attached issue")
	ridge := rig.upload(t, "ridge.png")
	paragraph := rig.paragraphOf(t, ridge)
	for _, row := range []struct {
		name, older, want string
	}{
		{"the reference and the pictures removed", "Which way, without them?", "Which way now?"},
		{"the pictures removed", "Which way?\n\nRef: " + target, "Which way now?\n\nRef: " + target},
	} {
		askID := rig.askOn(t, rig.key, map[string]any{"question": "Which way?", "ref": target, "pictures": []picture{ridge}})
		requireQuestion(t, row.name+": the new ask", rig, askID, "Which way?\n\nRef: "+target+"\n\n"+paragraph)
		if record := attachedRecordOf(t, rig.database, askID); !record.found || record.ref != target || len(record.pictures) != 1 {
			t.Fatalf("%s: the new ask recorded %+v, want %s and one picture", row.name, record, target)
		}
		olderServerRewords(t, rig, askID, row.older)
		apitest.RequireTaken(t, row.name+": reword on this server", rig.edit(t, askID, map[string]any{"question": "Which way now?"}), http.StatusOK)
		requireQuestion(t, row.name+": the reword after the older server's edit", rig, askID, row.want)
		if held := questionSHA256Of(t, rig.database, askID); held == nil || *held != questionSHA256(row.want) {
			t.Errorf("%s: the reword recorded its attachments for the question hash %v, want %s, the stored question's", row.name, held, questionSHA256(row.want))
		}
	}
}

// An older server can edit an ask's question twice and end at the question the record was written
// for. The record went at the first of those edits and does not hold again at the second: a reference
// that the older edits removed does not come back. The wording cites the reference, so no question of
// the ask carries its footer, and only the record says that the reference is attached.
func TestARecordAnOlderServerLeftStaysGoneWhenItsEditsPutTheQuestionBack(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A record an older server left, the question put back")
	target := "dispatch://" + rig.otherIssue(t, "The cited issue")
	cited := "See " + target + "."
	askID := rig.askOn(t, rig.key, map[string]any{"question": cited, "ref": target})
	requireQuestion(t, "the new ask", rig, askID, cited)
	if record := attachedRecordOf(t, rig.database, askID); !record.found || record.ref != target {
		t.Fatalf("the new ask recorded %+v, want %s attached", record, target)
	}
	olderServerRewords(t, rig, askID, "Which way, without it?")
	olderServerRewords(t, rig, askID, cited)
	apitest.RequireTaken(t, "reword on this server", rig.edit(t, askID, map[string]any{"question": "Which way now?"}), http.StatusOK)
	requireQuestion(t, "the reword after the older server's edits", rig, askID, "Which way now?")
	if held := questionSHA256Of(t, rig.database, askID); held == nil || *held != questionSHA256("Which way now?") {
		t.Errorf("the reword recorded its attachments for the question hash %v, want %s, the stored question's", held, questionSHA256("Which way now?"))
	}
}

// An older server's edit that leaves the question as it was, here a change of urgency, leaves the
// record holding for it: the next edit on this server keeps the reference and the pictures. The
// wording cites the reference, so the question has no footer, and only the record says that the
// reference is attached: an edit that inferred the attachments from the question would drop it.
func TestARecordHoldsWhileTheQuestionIsTheOneItWasWrittenFor(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A record that still holds")
	target := "dispatch://" + rig.otherIssue(t, "The attached issue")
	ridge := rig.upload(t, "ridge.png")
	paragraph := rig.paragraphOf(t, ridge)
	askID := rig.askOn(t, rig.key, map[string]any{"question": "See " + target + ".", "ref": target, "pictures": []picture{ridge}})
	stored := "See " + target + ".\n\n" + paragraph
	requireQuestion(t, "the new ask", rig, askID, stored)
	if _, err := rig.database.Pool.Exec(t.Context(), `update asks set question = $2, urgency = 'high' where id = $1`, askID, stored); err != nil {
		t.Fatalf("change the urgency of ask %s as an older server: %v", askID, err)
	}
	apitest.RequireTaken(t, "reword on this server", rig.edit(t, askID, map[string]any{"question": "Which way now?"}), http.StatusOK)
	requireQuestion(t, "the reword", rig, askID, "Which way now?\n\nRef: "+target+"\n\n"+paragraph)
	reworded := "Which way now?\n\nRef: " + target + "\n\n" + paragraph
	if held := questionSHA256Of(t, rig.database, askID); held == nil || *held != questionSHA256(reworded) {
		t.Errorf("the reword recorded its attachments for the question hash %v, want %s, the stored question's", held, questionSHA256(reworded))
	}
}

// A read at a cut gives the question of the cut, and the record of the ask's attachments only where it
// was written for that question: before an edit that cleared the reference, the ask's question ends
// with the footer, and the record that the edit wrote, with no reference, is not that question's.
func TestARecordAtACutIsTheOneWrittenForTheQuestionOfTheCut(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A record at a cut")
	target := "dispatch://" + rig.otherIssue(t, "The attached issue")
	askID := rig.askOn(t, rig.key, map[string]any{"question": "Which way?", "ref": target})
	footed := "Which way?\n\nRef: " + target
	requireQuestion(t, "the new ask", rig, askID, footed)
	cut := func() asof.Cut {
		at := apitest.DatabaseCut(t, rig.database)
		apitest.AwaitDatabasePast(t, rig.database, at.Time())
		return at
	}
	before := cut()
	apitest.RequireTaken(t, "clear the reference", rig.edit(t, askID, map[string]any{"ref": ""}), http.StatusOK)
	requireQuestion(t, "after the clear", rig, askID, "Which way?")
	after := cut()

	for _, step := range []struct {
		name          string
		at            asof.Cut
		question, ref string
		held          bool
	}{
		{"before the clear", before, footed, target, false},
		{"after the clear", after, "Which way?", "", true},
	} {
		var question string
		var ref *string
		if err := rig.database.Pool.QueryRow(asof.WithCut(t.Context(), step.at), `select question, attached_ref from asks where id = $1`, askID).Scan(&question, &ref); err != nil {
			t.Fatalf("read ask %s at a cut %s: %v", askID, step.name, err)
		}
		if question != step.question {
			t.Fatalf("at a cut %s the ask's question is %q, want %q", step.name, question, step.question)
		}
		switch {
		case ref != nil && *ref != step.ref:
			t.Errorf("at a cut %s the ask's question is %q, and its record attaches %q: a record written for another question", step.name, question, *ref)
		case ref == nil && step.held:
			t.Errorf("at a cut %s the ask has no record of its attachments, want the one written for its question", step.name)
		}
	}
}

// An edit that clears a reference the wording cites keeps the question byte for byte and writes a new
// record. A read at a cut before that edit gets no record of the edit: the record written after the cut
// is not the cut's, though the question is the same.
func TestARecordAtACutBeforeAnEditThatKeptTheQuestionIsNotTheEdits(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A record at a cut before an edit that kept the question")
	target := "dispatch://" + rig.otherIssue(t, "The cited issue")
	cited := "See " + target + "."
	askID := rig.askOn(t, rig.key, map[string]any{"question": cited, "ref": target})
	requireQuestion(t, "the new ask", rig, askID, cited)
	before := apitest.DatabaseCut(t, rig.database)
	apitest.AwaitDatabasePast(t, rig.database, before.Time())
	apitest.RequireTaken(t, "clear the reference", rig.edit(t, askID, map[string]any{"ref": ""}), http.StatusOK)
	requireQuestion(t, "after the clear", rig, askID, cited)
	if row := attachedRecordOf(t, rig.database, askID); !row.found || row.ref != "" {
		t.Fatalf("the clear recorded %+v, want no reference attached", row)
	}

	var question string
	var ref *string
	if err := rig.database.Pool.QueryRow(asof.WithCut(t.Context(), before), `select question, attached_ref from asks where id = $1`, askID).Scan(&question, &ref); err != nil {
		t.Fatalf("read ask %s at a cut before the clear: %v", askID, err)
	}
	if question != cited {
		t.Fatalf("at a cut before the clear the ask's question is %q, want %q", question, cited)
	}
	if ref != nil && *ref != target {
		t.Errorf("at a cut before the clear the ask's record attaches %q, the record that the clear wrote after the cut; want %s or no record", *ref, target)
	}
}

func questionSHA256(question string) string {
	sum := sha256.Sum256([]byte(question))
	return hex.EncodeToString(sum[:])
}
