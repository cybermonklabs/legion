package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestVersionSourceCarryWitnessGroup runs the carry_witness group of
// TestVersionSourceRetentionAndLegacy (versionSourceGroupCarryWitness) on its own.
func TestVersionSourceCarryWitnessGroup(t *testing.T) {
	t.Parallel()
	versionSourceGroupCarryWitness(t)
}

// carryCaptureOf fails t unless the carried review reviewID's capture records mechanism, cases
// and compared, and holds a witness exactly where the mechanism is structural; it answers that
// witness, the zero witness for a same-text restore.
func carryCaptureOf(t *testing.T, database *store.Store, reviewID string, mechanism store.CarryMechanism, cases []store.CarryCase, compared int) store.CarryWitness {
	t.Helper()
	ctx := context.Background()
	capture, captured, err := store.ReadReviewCapture(ctx, database.Pool, reviewID)
	if err != nil || !captured {
		t.Fatalf("read the capture of review %s: found %v, %v", reviewID, captured, err)
	}
	if capture.Mechanism != mechanism || !slices.Equal(capture.StructuralCases, cases) || capture.ComparedVersion != compared {
		t.Fatalf("review %s's capture records %s %v comparing version %d, want %s %v comparing version %d",
			reviewID, capture.Mechanism, capture.StructuralCases, capture.ComparedVersion, mechanism, cases, compared)
	}
	witness, witnessed, err := store.ReadCarryWitness(ctx, database.Pool, reviewID)
	if err != nil {
		t.Fatalf("read the witness of review %s: %v", reviewID, err)
	}
	if witnessed != (mechanism == store.CarryStructural) {
		t.Fatalf("review %s, carried by %s, holds a witness %v", reviewID, mechanism, witnessed)
	}
	return witness
}

// carryWitnessScope is the scope witness reproduces (docs.CarryWitnessScope), failing t where it
// reads none.
func carryWitnessScope(t *testing.T, witness store.CarryWitness) docs.CarryScope {
	t.Helper()
	scope, err := docs.CarryWitnessScope(witness)
	if err != nil {
		t.Fatalf("reproduce the scope of review %s's witness: %v", witness.ReviewID, err)
	}
	return scope
}

// versionSourceGroupCarryWitness is the carry_witness group: each carry path records, in the
// carried review's own transaction, the mechanism that decided it - a same-text restore or the
// named structural cases, in their order - and the version it actually compared, which a carry of
// a carried approval takes from the newest review it carries and not from carries_version or the
// reason; a structural carry also records its witness, which reproduces the scope the carry
// decided on after the facts it read change, and fails to reproduce one where it lacks a fact.
// The carry's outcome, reason and version stay as before the capture.
func versionSourceGroupCarryWitness(t *testing.T) {
	t.Run("a same-text restore on the edit path records the version it compared, the carry's own on a chain", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
		document := approveThenChange(t, handler, "Carried by edits, twice", "", nil)
		agentEdit(t, handler, document.artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
		first := requireReviewCarriedWith(t, handler, document.artifactID, 3, 1, restoreSentence(1), nil)
		carryCaptureOf(t, database, first.ID, store.CarrySameTextRestore, nil, 1)
		agentEdit(t, handler, document.artifactID, 4, replaceOp("behind a flag.", "behind a flag and a canary."))
		agentEdit(t, handler, document.artifactID, 5, replaceOp("behind a flag and a canary.", "behind a flag."))
		second := requireReviewCarriedWith(t, handler, document.artifactID, 5, 3, restoreCarriedSentence(1, 3), nil)
		if second.CarriesVersion == nil || *second.CarriesVersion != 1 {
			t.Fatalf("the review carried to version 5 records carries_version %v, want 1, the version alice approved", second.CarriesVersion)
		}
		carryCaptureOf(t, database, second.ID, store.CarrySameTextRestore, nil, 3)
	})

	t.Run("a same-text restore on the upload path (CarryUploadedApproval)", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
		document := approveThenChange(t, handler, "Carried by an upload", "", nil)
		uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
			"actor": sessionActor(), "name": "spec.md", "content": versionMarkdown(t, handler, document.artifactID, 1),
			"precondition": uploadBase(t, handler, document.artifactID),
		})
		if uploaded.Code != http.StatusOK && uploaded.Code != http.StatusCreated {
			t.Fatalf("upload the approved text again: status=%d body=%s", uploaded.Code, uploaded.Body.String())
		}
		waitForArtifactVersion(t, handler, document.artifactID, 3)
		review := requireReviewCarriedWith(t, handler, document.artifactID, 3, 1, restoreSentence(1), nil)
		carryCaptureOf(t, database, review.ID, store.CarrySameTextRestore, nil, 1)
	})

	// As in TestACarriedApprovalIsRecordedAsACarryOnEachCarryPath: a browser edit on the open issue
	// stales alice's approval, one while the issue is closed writes the approved text back in a
	// settlement that carries nothing, and the reopen carries her approval to that version, in a
	// transaction of its own. The capture is the carried review's, written by that transaction, not
	// the earlier one that wrote the version it carries to.
	t.Run("a same-text restore on the reopen's follow (carryStandingApproval), onto a version an earlier transaction wrote", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		handler, database, documentService, settles := newClosedSettlementHandler(t)
		issue := createInteractionIssue(t, handler, "TEST", "Carried by a reopen's follow", "Context\n")
		f := closedEditFixture{handler: handler, database: database, documents: documentService, spec: issue.PrimaryArtifactID, clocks: []*clocktest.Fake{settles}}
		settleNow(t, documentService, database, f.spec, settles)
		approved := reviewDocument(t, handler, f.spec, "alice", "approved", "")
		f.peer = connectBrowserPeer(t, documentService, f.spec)
		stored := storedUpdateCount(t, database, f.spec)
		f.peer.edit(t, replaceFirstParagraph("Context", "Context, changed while open"))
		f.peer.barrier(t)
		awaitStoredUpdates(t, database, f.spec, stored+1)
		awaitSettledVersionHolding(t, handler, database, f.spec, "changed while open", settles)
		closeArtifactIssue(t, handler, issue.Key)
		settleNow(t, documentService, database, f.spec, settles)
		closed := settleClosedEdit(t, f, replaceFirstParagraph("Context, changed while open", "Context"))
		if read := readApproval(t, handler, f.spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != closed {
			t.Fatalf("approval after the closed issue's settlement = %s, want stale at version %d", describeApproval(read), closed)
		}
		reopenAndSettle(t, f, issue.Key)
		review := requireReviewCarriedWith(t, handler, f.spec, closed, approved.Version, restoreSentence(approved.Version), nil)
		carryCaptureOf(t, database, review.ID, store.CarrySameTextRestore, nil, approved.Version)
		var reviewsTransaction, versionsTransaction bool
		if err := database.Pool.QueryRow(ctx, `
			select c.writer_txid::xid = r.xmin, c.writer_txid::xid = v.xmin
			from artifact_review_capture c
			join artifact_reviews r on r.id = c.review_id
			join artifact_versions v on v.artifact_id = r.artifact_id and v.number = r.version
			where c.review_id = $1
		`, review.ID).Scan(&reviewsTransaction, &versionsTransaction); err != nil {
			t.Fatalf("read the transactions of the capture, the review and the version: %v", err)
		}
		if !reviewsTransaction || versionsTransaction {
			t.Fatalf("the capture of the reopen's carry to version %d was written by the review's transaction %v and the version's %v, want the review's alone",
				closed, reviewsTransaction, versionsTransaction)
		}
	})

	t.Run("structural carries on the upload path and the settlement after it record their cases and the version each compared", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
		createTestProject(t, handler, "TEST")
		spec := approvedReadingSpec(t, handler, database, "A reading uploaded under a decision")
		write := readingWrites[0]
		reasons := write.carryReasons(spec.approval.Version, true)
		advice := writeReadingSpec(t, handler, database, spec, write, true, len(reasons))
		requireApprovedAtTheCurrentVersion(t, handler, spec, advice, reasons, write.name+", by an upload of the whole document")
		approved := spec.approval.Version
		reviews := documentReviews(t, handler, spec.artifactID)
		uploaded, settled := reviews[1], reviews[0]
		if uploaded.Version != approved+1 || settled.Version != approved+2 {
			t.Fatalf("the reviews are %+v, want the carries to versions %d and %d first", reviews, approved+2, approved+1)
		}
		uploadScope := carryWitnessScope(t, carryCaptureOf(t, database, uploaded.ID, store.CarryStructural,
			[]store.CarryCase{store.CarryCaseReading, store.CarryCaseAttributeRemoval}, approved))
		if len(uploadScope.ApproverAnswered) != 0 || !slices.Equal(uploadScope.Decided, []string{"a1", "a2"}) || uploadScope.Step.Restore || uploadScope.Step.Conversion {
			t.Fatalf("the upload's witness reproduces %+v, want a1 and a2 decided before the approval and no decisions step", uploadScope)
		}
		settledScope := carryWitnessScope(t, carryCaptureOf(t, database, settled.ID, store.CarryStructural,
			[]store.CarryCase{store.CarryCaseAttributeRemoval}, approved+1))
		if !slices.Equal(settledScope.Decided, []string{"a1", "a2"}) {
			t.Fatalf("the settlement's witness reproduces %+v, want a1 and a2 decided", settledScope)
		}
		if settled.CarriesVersion == nil || *settled.CarriesVersion != approved {
			t.Fatalf("the settlement's carry records carries_version %v, want %d, the version alice approved", settled.CarriesVersion, approved)
		}
	})

	// The conversion fixture's spec, which alice approved once she had answered a1; the agent adds
	// the ask wave, and her answer to it after the approval carries the approval by the answer case.
	// Then the facts that carry read change: she answers a1 again, after the approval, and the
	// decisions step converts the issue's decisions document into the spec, a write the restore's
	// and the conversion's marks name. The answer carry's witness still reproduces the scope it
	// carried under - wave alone, and no step - though a1's ask now holds her answer given after
	// the approval, and the conversion's own carry records its step. A witness lacking its asks, or
	// the act of an answer, reproduces nothing.
	t.Run("a structural carry's witness reproduces its scope after the facts it read change", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		handler, database, service := settlingCarryDocuments(t, 20*time.Millisecond)
		createTestProject(t, handler, "TEST")
		converted := approvedConversionSpec(t, handler, "A witness kept across later facts")
		approved := converted.approval.Version
		asks := insertDecisionBlocks(t, handler, converted.issueKey, converted.specID, waveAsk, approved+1, waveBlock)
		answerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
		answered := approved + 2
		waitForArtifactVersion(t, handler, converted.specID, answered)
		awaitSettled(t, database, converted.specID)
		review := documentReviews(t, handler, converted.specID)[0]
		reason := fmt.Sprintf("Carried forward from the approval of version %d: the approver's answers to its ask blocks, given after the approval, were the whole change since it.", approved)
		if review.Version != answered || review.Reason == nil || *review.Reason != reason {
			t.Fatalf("the newest review is %+v, want the carry to version %d reading %q", review, answered, reason)
		}
		answerCases := []store.CarryCase{store.CarryCaseAnswer}
		witness := carryCaptureOf(t, database, review.ID, store.CarryStructural, answerCases, approved)
		t.Logf("the answer carry's witness, revision %d: %s", witness.WitnessRevision, witness.Witness)
		original := carryWitnessScope(t, witness)
		if !slices.Equal(original.ApproverAnswered, []string{"wave"}) || !slices.Equal(original.Decided, []string{"a1", "wave"}) ||
			original.Step.Restore || original.Step.Conversion {
			t.Fatalf("the answer carry's witness reproduces %+v, want alice's answer to wave alone, a1 and wave decided and no decisions step", original)
		}

		before := readBlockAsk(t, handler, converted.askID)
		if before.Answer == nil {
			t.Fatalf("a1 reads %+v, want alice's answer", before)
		}
		answerDecisionBlock(t, handler, converted.askID, "alice", []string{"Files"}, "Files, after all.", &before.Answer.At)
		waitForArtifactVersion(t, handler, converted.specID, answered+1)
		awaitSettled(t, database, converted.specID)
		if now := readBlockAsk(t, handler, converted.askID); now.State != "answered" || now.Answer == nil || now.Answer.User != "alice" ||
			!now.Answer.At.After(converted.approval.CreatedAt) {
			t.Fatalf("a1 reads %+v, want alice's answer given after her approval at %s", now, converted.approval.CreatedAt)
		}
		seedDecisionsDocument(t, database, service, converted.issueKey, "# Decisions\n\n"+
			"## Which store holds the corpus\n\nThe person chose files after all, which we read as a directory we back up. "+
			"This shapes dispatch://"+converted.issueKey+"/spec#b-r1. Decided in dispatch://"+converted.issueKey+"/ask/"+converted.askID+".\n\n"+
			"## The census runs first\n\nThe census reads the corpus before any view of it.\n")
		step := docs.NewDecisionStep(database, "", nil)
		step.UseDocuments(service)
		pass, err := step.RestoreAndConvert(ctx, "TEST", true, false)
		if err != nil || len(pass.Failed) > 0 || len(pass.Done) != 1 || pass.Done[0].SpecVersion <= answered+1 {
			t.Fatalf("the conversion answered %+v, %+v, %v, want one version of the spec past %d", pass.Done, pass.Failed, err, answered+1)
		}
		conversion := documentReviews(t, handler, converted.specID)[0]
		if conversion.Version != pass.Done[0].SpecVersion {
			t.Fatalf("the newest review is %+v, want the carry to the conversion's version %d", conversion, pass.Done[0].SpecVersion)
		}
		converting := carryWitnessScope(t, carryCaptureOf(t, database, conversion.ID, store.CarryStructural,
			[]store.CarryCase{store.CarryCaseReading, store.CarryCaseConversion}, answered+1))
		if !converting.Step.Restore || !converting.Step.Conversion || len(converting.Step.Decisions) != 1 {
			t.Fatalf("the conversion's witness reproduces %+v, want its write's restore and conversion with one decision", converting)
		}

		kept := carryWitnessScope(t, carryCaptureOf(t, database, review.ID, store.CarryStructural, answerCases, approved))
		if !slices.Equal(kept.ApproverAnswered, original.ApproverAnswered) || !slices.Equal(kept.Decided, original.Decided) ||
			!slices.Equal(kept.Answered, original.Answered) || kept.Step.Restore || kept.Step.Conversion || len(kept.Step.Shaped) != 0 {
			t.Fatalf("once the facts changed, the answer carry's witness reproduces %+v, want the scope it carried under, %+v", kept, original)
		}

		var members map[string]json.RawMessage
		if err := json.Unmarshal(witness.Witness, &members); err != nil {
			t.Fatal(err)
		}
		delete(members, "asks")
		lacking, err := json.Marshal(members)
		if err != nil {
			t.Fatal(err)
		}
		if scope, err := docs.CarryWitnessScope(store.CarryWitness{ReviewID: review.ID, WitnessRevision: witness.WitnessRevision, Witness: lacking}); !errors.Is(err, docs.ErrCarryWitness) {
			t.Fatalf("the answer carry's witness without its asks reproduces %+v (%v), want it refused", scope, err)
		}
	})
}
