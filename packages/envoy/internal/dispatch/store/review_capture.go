package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// review_capture.go holds the capture of each carried review: the mechanism that carried it and
// the version it compared (artifact_review_capture), and a structural carry's witness
// (artifact_review_carry_witness), a record of its own so that a structural capture with no
// witness can be found. Migration 20261214090207 says what each column holds.

// CarryMechanism is how a carried review's approval was carried.
type CarryMechanism string

const (
	// CarrySameTextRestore carries an approval to a version whose text is the approved text.
	CarrySameTextRestore CarryMechanism = "same_text_restore"
	// CarryStructural carries it by the named structural cases that decided the carry.
	CarryStructural CarryMechanism = "structural"
)

// CarryMechanisms are the mechanisms artifact_review_capture stores.
var CarryMechanisms = []CarryMechanism{CarrySameTextRestore, CarryStructural}

// CarryCase names a structural carry case by its name in docs' approval_carry_cases.go.
type CarryCase string

const (
	CarryCaseConversion       CarryCase = "conversionCase"
	CarryCaseRestore          CarryCase = "restoreCase"
	CarryCaseAnswer           CarryCase = "answerCase"
	CarryCaseCheckMarks       CarryCase = "checkMarksCase"
	CarryCaseReading          CarryCase = "readingCase"
	CarryCaseAttributeRemoval CarryCase = "attributeRemovalCase"
)

// CarryCases are the structural cases artifact_review_capture stores.
var CarryCases = []CarryCase{
	CarryCaseConversion, CarryCaseRestore, CarryCaseAnswer, CarryCaseCheckMarks, CarryCaseReading, CarryCaseAttributeRemoval,
}

// ReviewCapture is how one carried review (ReviewID, its artifact_reviews.id) was carried.
type ReviewCapture struct {
	ReviewID        string
	Mechanism       CarryMechanism
	StructuralCases []CarryCase // CarryStructural's cases, each once, in the order the carry decided them
	ComparedVersion int         // the version the carry compared, as production compared it
	WriterTxID      uint64      // read back; the insert takes pg_current_xact_id()
}

// CarryWitness is a structural carry's versioned witness: the data from which its original
// permission scope is reproduced. Its presence attests nothing.
type CarryWitness struct {
	ReviewID        string
	WitnessRevision int
	Witness         json.RawMessage
}

// QueueReviewCapture queues the capture's insert on b, the batch that inserts its review under the
// review's id.
func QueueReviewCapture(b *WriteBatch, capture ReviewCapture) {
	var cases []string
	if capture.StructuralCases != nil {
		cases = make([]string, len(capture.StructuralCases))
		for i, c := range capture.StructuralCases {
			cases[i] = string(c)
		}
	}
	b.Queue("record the carry's mechanism", `
		insert into artifact_review_capture (review_id, mechanism, structural_cases, compared_version)
		values ($1::uuid, $2, $3, $4)`,
		capture.ReviewID, string(capture.Mechanism), cases, capture.ComparedVersion)
}

// QueueCarryWitness queues the witness's insert on b, the batch that inserts its review.
func QueueCarryWitness(b *WriteBatch, witness CarryWitness) {
	b.Queue("record the carry's witness", `
		insert into artifact_review_carry_witness (review_id, witness_revision, witness) values ($1::uuid, $2, $3)`,
		witness.ReviewID, witness.WitnessRevision, witness.Witness)
}

// ReadReviewCapture reads the capture of reviewID: false means no row; a malformed row is an
// error, never a fabricated capture.
func ReadReviewCapture(ctx context.Context, q Queryer, reviewID string) (ReviewCapture, bool, error) {
	capture := ReviewCapture{ReviewID: reviewID}
	var mechanism string
	var cases []string
	err := q.QueryRow(ctx, `
		select mechanism, structural_cases, compared_version, writer_txid
		from artifact_review_capture where review_id = $1::uuid`, reviewID).
		Scan(&mechanism, &cases, &capture.ComparedVersion, &capture.WriterTxID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReviewCapture{}, false, nil
	}
	if err != nil {
		return ReviewCapture{}, false, fmt.Errorf("read the capture of review %s: %w", reviewID, err)
	}
	record := "the capture of review " + reviewID
	capture.Mechanism = CarryMechanism(mechanism)
	if cases != nil {
		capture.StructuralCases = make([]CarryCase, len(cases))
		for i, c := range cases {
			capture.StructuralCases[i] = CarryCase(c)
		}
	}
	switch capture.Mechanism {
	case CarrySameTextRestore:
		if cases != nil {
			return ReviewCapture{}, false, malformed(record, "a same-text restore names the cases %v", cases)
		}
	case CarryStructural:
		if len(cases) == 0 {
			return ReviewCapture{}, false, malformed(record, "a structural carry names no case")
		}
		for i, c := range capture.StructuralCases {
			if !slices.Contains(CarryCases, c) || slices.Contains(capture.StructuralCases[:i], c) {
				return ReviewCapture{}, false, malformed(record, "its cases %v name %q, which is no case or is named twice", cases, c)
			}
		}
	default:
		return ReviewCapture{}, false, malformed(record, "mechanism %q", mechanism)
	}
	if capture.ComparedVersion < 1 {
		return ReviewCapture{}, false, malformed(record, "compared version %d", capture.ComparedVersion)
	}
	return capture, true, nil
}

// ReadCarryWitness reads the witness of reviewID: false means no row; a malformed row is an error,
// never a fabricated witness.
func ReadCarryWitness(ctx context.Context, q Queryer, reviewID string) (CarryWitness, bool, error) {
	witness := CarryWitness{ReviewID: reviewID}
	var raw []byte
	err := q.QueryRow(ctx, `select witness_revision, witness from artifact_review_carry_witness where review_id = $1::uuid`, reviewID).
		Scan(&witness.WitnessRevision, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return CarryWitness{}, false, nil
	}
	if err != nil {
		return CarryWitness{}, false, fmt.Errorf("read the carry witness of review %s: %w", reviewID, err)
	}
	record := "the carry witness of review " + reviewID
	if witness.WitnessRevision < 1 {
		return CarryWitness{}, false, malformed(record, "witness revision %d", witness.WitnessRevision)
	}
	if !isJSONObject(raw) {
		return CarryWitness{}, false, malformed(record, "its witness is no JSON object")
	}
	witness.Witness = json.RawMessage(raw)
	return witness, true, nil
}
