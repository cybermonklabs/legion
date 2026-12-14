package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// keep_inputs.go holds the input each current decision Keep consumed (decision_keep_inputs,
// migration 20261214090207). A Keep write of this build writes its decision_keeps row first and
// its input after it, in the same transaction: the Keep invalidation triggers (migration
// 20261214090400) owe a Keep that another transaction writes, and the input's insert settles what
// this transaction owed.

// KeepInputBasis is what a Keep input's bytes are.
type KeepInputBasis string

const (
	// KeepInputNative is the input the Keep itself consumed: a node Keep's selected block, a
	// heading Keep's locked section, a conversion's converted input.
	KeepInputNative KeepInputBasis = "native"
	// KeepInputRecordedText is historical text whose bytes matched the Keep's sum under their
	// selection and serialization: byte provenance, never native input.
	KeepInputRecordedText KeepInputBasis = "recorded_text"
	// KeepInputUnconfirmedShownChanged is terminal: no input and no digest.
	KeepInputUnconfirmedShownChanged KeepInputBasis = "unconfirmed_shown_changed"
)

// KeepInputBases are the bases decision_keep_inputs stores.
var KeepInputBases = []KeepInputBasis{KeepInputNative, KeepInputRecordedText, KeepInputUnconfirmedShownChanged}

// KeepTransferOutcome is whether a conversion's original Keep matched the input it was carried
// to. An unconfirmed transfer can hold a real input and digest.
type KeepTransferOutcome string

const (
	KeepTransferMatched     KeepTransferOutcome = "matched"
	KeepTransferUnconfirmed KeepTransferOutcome = "unconfirmed"
)

// KeepTransferOutcomes are the outcomes decision_keep_inputs stores.
var KeepTransferOutcomes = []KeepTransferOutcome{KeepTransferMatched, KeepTransferUnconfirmed}

// KeepOrigin is the original Keep a conversion carries: its own block and Keep fields, and the
// decision.kept event that proves its keeper, where one does, with that event's actor as the event
// stores it.
type KeepOrigin struct {
	ArtifactID     string
	BlockID        string
	ChangedVersion int
	KeptBy         string
	KeptAt         time.Time
	TextSHA256     string
	EventID        int64           // 0 where no decision.kept event proves the keeper
	Actor          json.RawMessage // nil with EventID 0
}

// KeepInput is the current input of one Keep, bound to the decision_keeps row it was written with
// (ChangedVersion, KeptBy, KeptAt, TextSHA256) and to its writer transaction.
type KeepInput struct {
	ArtifactID          string
	BlockID             string
	ChangedVersion      int
	KeptBy              string
	KeptAt              time.Time
	TextSHA256          string
	WriterTxID          uint64 // read back; the insert takes pg_current_xact_id()
	Basis               KeepInputBasis
	ConsumedBytes       []byte
	ReaderIdentity      string
	RendererIdentity    string
	SourceCodecRevision int    // 0 with no SourceBytes
	SourceBytes         []byte // the encoded unprojected source, nil where none is available
	Selector            json.RawMessage
	ContentDigest       *[32]byte // the DecisionContentDigest at (ContentRevisionP, ContentRevisionS)
	ContentRevisionP    int
	ContentRevisionS    int
	Original            *KeepOrigin         // a conversion's original Keep, nil for any other Keep
	TransferOutcome     KeepTransferOutcome // "" with no Original
}

// KeepInputWriter is what InsertKeepInput writes on: the transaction of a Keep route that writes
// with plain SQL.
type KeepInputWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

const keepInputInsert = `
	insert into decision_keep_inputs (artifact_id, block_id, changed_version, kept_by, kept_at, text_sha256, basis,
		consumed_bytes, reader_identity, renderer_identity, source_codec_revision, source_bytes, selector,
		content_digest, content_revision_p, content_revision_s, original_artifact_id, original_block_id,
		original_changed_version, original_kept_by, original_kept_at, original_text_sha256, original_event_id,
		original_actor, transfer_outcome)
	values ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17::uuid, $18, $19, $20,
		$21, $22, $23, $24, $25)`

// keepInputArgs are in's columns in keepInputInsert's order, an absent field as null, so that the
// schema's checks judge the fields it holds and not a stand-in for one it lacks.
func keepInputArgs(in KeepInput) []any {
	var digest, original []any
	if in.ContentDigest != nil {
		digest = []any{in.ContentDigest[:], in.ContentRevisionP, in.ContentRevisionS}
	} else {
		digest = []any{nil, nullInt(in.ContentRevisionP), nullInt(in.ContentRevisionS)}
	}
	if o := in.Original; o != nil {
		var event any
		if o.EventID != 0 {
			event = o.EventID
		}
		original = []any{o.ArtifactID, o.BlockID, o.ChangedVersion, o.KeptBy, o.KeptAt, o.TextSHA256, event, o.Actor}
	} else {
		original = make([]any, 8)
	}
	args := []any{
		in.ArtifactID, in.BlockID, in.ChangedVersion, in.KeptBy, in.KeptAt, in.TextSHA256, string(in.Basis),
		in.ConsumedBytes, nullText(in.ReaderIdentity), nullText(in.RendererIdentity), nullInt(in.SourceCodecRevision),
		in.SourceBytes, in.Selector,
	}
	args = append(args, digest...)
	args = append(args, original...)
	return append(args, nullText(string(in.TransferOutcome)))
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// QueueKeepInput queues the Keep's input insert on b, after the batch's decision_keeps write, so
// both commit together and the input settles the Keep that write owed.
func QueueKeepInput(b *WriteBatch, in KeepInput) {
	b.Queue("record the Keep's input", keepInputInsert, keepInputArgs(in)...)
}

// InsertKeepInput writes the Keep's input in q, the transaction of a Keep route that writes its
// decision_keeps row with plain SQL, after that write.
func InsertKeepInput(ctx context.Context, q KeepInputWriter, in KeepInput) error {
	if _, err := q.Exec(ctx, keepInputInsert, keepInputArgs(in)...); err != nil {
		return fmt.Errorf("record the input of the Keep of block %s of %s: %w", in.BlockID, in.ArtifactID, err)
	}
	return nil
}

// ReadKeepInput reads the current input of the Keep of blockID of artifactID: false means no row;
// a malformed row is an error, never a fabricated input.
func ReadKeepInput(ctx context.Context, q Queryer, artifactID, blockID string) (KeepInput, bool, error) {
	in := KeepInput{ArtifactID: artifactID, BlockID: blockID}
	var (
		basis                                     string
		reader, renderer, transfer                *string
		codec, revisionP, revisionS               *int
		digest, selector                          []byte
		originArtifact, originBlock, originKeeper *string
		originSum                                 *string
		originVersion                             *int
		originAt                                  *time.Time
		originEvent                               *int64
		originActor                               []byte
	)
	err := q.QueryRow(ctx, `
		select changed_version, kept_by, kept_at, text_sha256, writer_txid, basis, consumed_bytes, reader_identity,
			renderer_identity, source_codec_revision, source_bytes, selector, content_digest, content_revision_p,
			content_revision_s, original_artifact_id::text, original_block_id, original_changed_version, original_kept_by,
			original_kept_at, original_text_sha256, original_event_id, original_actor, transfer_outcome
		from decision_keep_inputs where artifact_id = $1::uuid and block_id = $2`, artifactID, blockID).
		Scan(&in.ChangedVersion, &in.KeptBy, &in.KeptAt, &in.TextSHA256, &in.WriterTxID, &basis, &in.ConsumedBytes, &reader,
			&renderer, &codec, &in.SourceBytes, &selector, &digest, &revisionP,
			&revisionS, &originArtifact, &originBlock, &originVersion, &originKeeper,
			&originAt, &originSum, &originEvent, &originActor, &transfer)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeepInput{}, false, nil
	}
	if err != nil {
		return KeepInput{}, false, fmt.Errorf("read the input of the Keep of block %s of %s: %w", blockID, artifactID, err)
	}
	record := fmt.Sprintf("the input of the Keep of block %s of %s", blockID, artifactID)
	in.KeptAt = in.KeptAt.UTC()
	in.Basis = KeepInputBasis(basis)
	in.ReaderIdentity, in.RendererIdentity = deref(reader), deref(renderer)
	in.SourceCodecRevision, in.ContentRevisionP, in.ContentRevisionS = deref(codec), deref(revisionP), deref(revisionS)
	if selector != nil {
		in.Selector = json.RawMessage(selector)
	}
	if digest != nil {
		sum, ok := sum32(digest)
		if !ok {
			return KeepInput{}, false, malformed(record, "its digest holds %d bytes", len(digest))
		}
		in.ContentDigest = &sum
	}
	in.TransferOutcome = KeepTransferOutcome(deref(transfer))
	if originArtifact != nil || originBlock != nil || originVersion != nil || originKeeper != nil || originAt != nil ||
		originSum != nil || originEvent != nil || originActor != nil {
		if originArtifact == nil || originBlock == nil || originVersion == nil || originKeeper == nil || originAt == nil || originSum == nil {
			return KeepInput{}, false, malformed(record, "its original Keep lacks a field")
		}
		in.Original = &KeepOrigin{
			ArtifactID: *originArtifact, BlockID: *originBlock, ChangedVersion: *originVersion, KeptBy: *originKeeper,
			KeptAt: originAt.UTC(), TextSHA256: *originSum, EventID: deref(originEvent),
		}
		if originActor != nil {
			in.Original.Actor = json.RawMessage(originActor)
		}
	}
	if fault := in.fault(); fault != "" {
		return KeepInput{}, false, malformed(record, "%s", fault)
	}
	return in, true, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// fault is what in breaks of what its basis and its conversion mean, or "" for a well-formed
// input.
func (in KeepInput) fault() string {
	held := in.ConsumedBytes != nil && in.ReaderIdentity != "" && in.RendererIdentity != "" && in.Selector != nil &&
		in.ContentDigest != nil
	none := in.ConsumedBytes == nil && in.ReaderIdentity == "" && in.RendererIdentity == "" && in.Selector == nil &&
		in.ContentDigest == nil && in.SourceBytes == nil
	switch in.Basis {
	case KeepInputNative:
		if !held {
			return "a native input lacks its bytes, an identity, its selector or its digest"
		}
	case KeepInputRecordedText:
		if !held || in.SourceBytes != nil {
			return "recorded text lacks its bytes, an identity, its selector or its digest, or holds a native source"
		}
	case KeepInputUnconfirmedShownChanged:
		if !none {
			return "a terminal unconfirmed Keep holds an input"
		}
	default:
		return fmt.Sprintf("basis %q", in.Basis)
	}
	switch {
	case (in.ContentDigest == nil) != (in.ContentRevisionP == 0) || (in.ContentDigest == nil) != (in.ContentRevisionS == 0) ||
		in.ContentRevisionP < 0 || in.ContentRevisionS < 0:
		return fmt.Sprintf("its digest stands at revision (%d, %d)", in.ContentRevisionP, in.ContentRevisionS)
	case (in.SourceBytes == nil) != (in.SourceCodecRevision == 0) || in.SourceCodecRevision < 0:
		return fmt.Sprintf("its source stands at codec revision %d", in.SourceCodecRevision)
	case in.Selector != nil && !isJSONObject(in.Selector):
		return "its selector is no JSON object"
	case (in.Original == nil) != (in.TransferOutcome == ""):
		return "a transfer outcome without an original Keep, or an original Keep without one"
	case in.TransferOutcome != "" && !slices.Contains(KeepTransferOutcomes, in.TransferOutcome):
		return fmt.Sprintf("transfer outcome %q", in.TransferOutcome)
	case in.TransferOutcome == KeepTransferMatched && in.Basis == KeepInputUnconfirmedShownChanged:
		return "a matched transfer holds no input"
	}
	if o := in.Original; o != nil && ((o.EventID == 0) != (o.Actor == nil) || (o.Actor != nil && !isJSONObject(o.Actor))) {
		return "its original Keep's event and actor do not stand together"
	}
	return ""
}
