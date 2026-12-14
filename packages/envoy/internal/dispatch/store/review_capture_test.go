package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

// A review capture and a structural carry's witness are queued on their review's batch and read
// back with every field: the ordered cases that decided, the actual compared version, the writer
// transaction and the versioned witness. A review with no capture, or no witness, reads as none.
func TestACarriedReviewsCaptureAndWitnessRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	writeCaptureProject(t, ctx, db, "RRT")
	d := writeCaptureDocument(t, ctx, db, "RRT", "reviews")
	for _, capture := range []ReviewCapture{
		{ReviewID: d.captureReview, Mechanism: CarrySameTextRestore, ComparedVersion: 1},
		{ReviewID: d.witnessReview, Mechanism: CarryStructural, StructuralCases: []CarryCase{CarryCaseReading, CarryCaseAnswer, CarryCaseConversion}, ComparedVersion: 2},
	} {
		txid, err := sendInOneTransaction(t, ctx, db, func(b *WriteBatch) { QueueReviewCapture(b, capture) })
		if err != nil {
			t.Fatalf("write the %s capture: %v", capture.Mechanism, err)
		}
		got, found, err := ReadReviewCapture(ctx, db.Pool, capture.ReviewID)
		if err != nil || !found {
			t.Fatalf("read the %s capture: found %t, %v", capture.Mechanism, found, err)
		}
		want := capture
		want.WriterTxID = txid
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the %s capture reads as\n%+v\nwant\n%+v", capture.Mechanism, got, want)
		}
	}
	witness := CarryWitness{ReviewID: d.witnessReview, WitnessRevision: 2, Witness: json.RawMessage(`{"cases":{"conversion":true,"restore":false},"scope":{"answer_ids":["a1","a2"]}}`)}
	if _, err := sendInOneTransaction(t, ctx, db, func(b *WriteBatch) { QueueCarryWitness(b, witness) }); err != nil {
		t.Fatalf("write the witness: %v", err)
	}
	got, found, err := ReadCarryWitness(ctx, db.Pool, witness.ReviewID)
	if err != nil || !found {
		t.Fatalf("read the witness: found %t, %v", found, err)
	}
	if got.ReviewID != witness.ReviewID || got.WitnessRevision != witness.WitnessRevision || !sameJSON(got.Witness, witness.Witness) {
		t.Errorf("the witness reads as %+v, want %+v", got, witness)
	}
	if _, found, err := ReadCarryWitness(ctx, db.Pool, d.captureReview); err != nil || found {
		t.Errorf("a same-text capture with no witness reads found %t, %v; want false and no error", found, err)
	}
	if _, found, err := ReadReviewCapture(ctx, db.Pool, "f8976470-e995-4eac-9654-d96d5a372219"); err != nil || found {
		t.Errorf("a missing capture reads found %t, %v; want false and no error", found, err)
	}
}

// A stored capture or witness that breaks what its mechanism or witness revision means reads as
// an error that wraps ErrMalformedCaptureRecord, never a fabricated capture or witness. The
// schema refuses each of them, so the test drops its checks first.
func TestAMalformedReviewCaptureOrWitnessIsAnError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	dropChecks(t, ctx, db, "artifact_review_capture")
	dropChecks(t, ctx, db, "artifact_review_carry_witness")
	for index, values := range []string{
		`'guess', null, 1`,
		`'same_text_restore', '{answerCase}', 1`,
		`'structural', null, 1`,
		`'structural', '{}', 1`,
		`'structural', '{guessCase}', 1`,
		`'structural', '{answerCase,readingCase,answerCase}', 1`,
		`'structural', '{answerCase}', 0`,
	} {
		id := fmt.Sprintf("d3ed483c-800e-4b75-82f5-%012d", index+1)
		mustExecCapture(t, ctx, db, "store a capture row", fmt.Sprintf(`insert into artifact_review_capture
			(review_id, mechanism, structural_cases, compared_version) values (%s, %s)`, QuoteLiteral(id), values))
		if _, found, err := ReadReviewCapture(ctx, db.Pool, id); found || !errors.Is(err, ErrMalformedCaptureRecord) {
			t.Errorf("capture (%s): found %t, %v; want an error that wraps ErrMalformedCaptureRecord", values, found, err)
		}
	}
	for index, values := range []string{`0, '{}'`, `1, '[]'`, `1, 'null'`} {
		id := fmt.Sprintf("73776875-4c3f-4f97-97d8-%012d", index+1)
		mustExecCapture(t, ctx, db, "store a witness row", fmt.Sprintf(`insert into artifact_review_carry_witness
			(review_id, witness_revision, witness) values (%s, %s)`, QuoteLiteral(id), values))
		if _, found, err := ReadCarryWitness(ctx, db.Pool, id); found || !errors.Is(err, ErrMalformedCaptureRecord) {
			t.Errorf("witness (%s): found %t, %v; want an error that wraps ErrMalformedCaptureRecord", values, found, err)
		}
	}
}
