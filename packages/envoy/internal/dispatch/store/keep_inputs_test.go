package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// compareKeepInput fails t unless got is want, its JSON compared by value.
func compareKeepInput(t *testing.T, got, want KeepInput) {
	t.Helper()
	if !sameJSON(got.Selector, want.Selector) {
		t.Errorf("the selector reads as %s, want %s", got.Selector, want.Selector)
	}
	got.Selector, want.Selector = nil, nil
	if got.Original != nil && want.Original != nil {
		if !sameJSON(got.Original.Actor, want.Original.Actor) {
			t.Errorf("the original actor reads as %s, want %s", got.Original.Actor, want.Original.Actor)
		}
		x, y := *got.Original, *want.Original
		x.Actor, y.Actor = nil, nil
		got.Original, want.Original = &x, &y
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the input reads as\n%+v\nwant\n%+v", got, want)
	}
}

// A Keep input of each basis is written after its Keep's decision_keeps write in the same
// transaction, by QueueKeepInput on the Keep's batch or by InsertKeepInput in a transaction a
// Keep route runs, and read back by ReadKeepInput with every field: its binding to the Keep row,
// its writer transaction, its bytes, identities, selector, source and digest, and a conversion's
// original Keep and transfer outcome. A Keep with no input reads as none.
func TestAKeepInputRoundTripsThroughQueuedAndDirectInserts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	writeCaptureProject(t, ctx, db, "KRT")
	d := writeCaptureDocument(t, ctx, db, "KRT", "inputs")
	at := time.Date(2026, 12, 1, 2, 3, 4, 123456000, time.UTC)
	digest := sha256.Sum256([]byte("decision"))
	origin := KeepOrigin{
		ArtifactID: d.artifact, BlockID: "heading-1", ChangedVersion: 1, KeptBy: "alice@example.com",
		KeptAt: at.Add(-time.Hour), TextSHA256: hexSumOf("the original section"), EventID: 7,
		Actor: json.RawMessage(`{"kind":"user","id":"alice@example.com","proven":true,"act":{"id":"session-1"}}`),
	}
	native := KeepInput{
		ArtifactID: d.artifact, BlockID: d.block, ChangedVersion: 2, KeptBy: "bob@example.com", KeptAt: at,
		TextSHA256: hexSumOf("The decision."), Basis: KeepInputNative, ConsumedBytes: []byte("The decision.\n"),
		ReaderIdentity: "decisionread-v1", RendererIdentity: "pmdoc-v3", SourceCodecRevision: 1,
		SourceBytes: []byte("proof-source\x00\x01decision"), Selector: json.RawMessage(`{"blocks":["decision-1"],"context":{"footnotes":["n1"]}}`),
		ContentDigest: &digest, ContentRevisionP: 1, ContentRevisionS: 1,
		Original: &origin, TransferOutcome: KeepTransferMatched,
	}
	recorded := native
	recorded.BlockID, recorded.Basis = "decision-2", KeepInputRecordedText
	recorded.SourceBytes, recorded.SourceCodecRevision, recorded.Original, recorded.TransferOutcome = nil, 0, nil, ""
	terminal := KeepInput{
		ArtifactID: d.artifact, BlockID: "decision-3", ChangedVersion: 2, KeptBy: "bob@example.com", KeptAt: at,
		TextSHA256: "", Basis: KeepInputUnconfirmedShownChanged, Original: &origin, TransferOutcome: KeepTransferUnconfirmed,
	}
	const keepWrite = `insert into decision_keeps (artifact_id, block_id, changed_version, kept_by, kept_at, text_sha256)
		values ($1::uuid, $2, $3, $4, $5, $6) on conflict (artifact_id, block_id) do update
		set changed_version = excluded.changed_version, kept_by = excluded.kept_by, kept_at = excluded.kept_at,
			text_sha256 = excluded.text_sha256`
	for index, input := range []KeepInput{native, recorded, terminal} {
		keep := []any{input.ArtifactID, input.BlockID, input.ChangedVersion, input.KeptBy, input.KeptAt, input.TextSHA256}
		var txid uint64
		var err error
		if index != 1 {
			txid, err = sendInOneTransaction(t, ctx, db, func(b *WriteBatch) {
				b.Queue("", keepWrite, keep...)
				QueueKeepInput(b, input)
			})
		} else {
			tx, beginErr := db.Pool.Begin(ctx)
			if beginErr != nil {
				t.Fatal(beginErr)
			}
			if err := tx.QueryRow(ctx, `select pg_current_xact_id()`).Scan(&txid); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(ctx, keepWrite, keep...); err == nil {
				err = InsertKeepInput(ctx, tx, input)
			}
			if err == nil {
				err = tx.Commit(ctx)
			}
			_ = tx.Rollback(context.Background())
		}
		if err != nil {
			t.Fatalf("write the %s input: %v", input.Basis, err)
		}
		got, found, err := ReadKeepInput(ctx, db.Pool, input.ArtifactID, input.BlockID)
		if err != nil || !found {
			t.Fatalf("read the %s input: found %t, %v", input.Basis, found, err)
		}
		want := input
		want.WriterTxID = txid
		compareKeepInput(t, got, want)
	}
	if _, found, err := ReadKeepInput(ctx, db.Pool, d.artifact, "no-input"); err != nil || found {
		t.Errorf("a missing input reads found %t, %v; want false and no error", found, err)
	}
}

// A stored input row that breaks what its basis or its conversion means reads as an error that
// wraps ErrMalformedCaptureRecord, never as an input. The schema refuses each of them, so the
// test drops its checks first.
func TestAMalformedKeepInputIsAnErrorNotAnInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	dropChecks(t, ctx, db, "decision_keep_inputs")
	const artifact = "69ac0f1b-2d3e-4a5b-8c6d-7e8f901a2b3c"
	var base captureRow
	for _, c := range captureCheckCases() {
		if c.table == "decision_keep_inputs" && c.name == "a native input" {
			base = c.row
			break
		}
	}
	if base == nil {
		t.Fatal("no native input fixture")
	}
	for index, changes := range []captureRow{
		{"basis": "written"},
		{"consumed_bytes": nil},
		{"content_digest": nil, "content_revision_p": nil, "content_revision_s": nil},
		{"basis": "unconfirmed_shown_changed"},
		{"selector": json.RawMessage(`[]`)},
		{"content_digest": []byte("short")},
		{"content_revision_p": nil},
		{"source_bytes": []byte("x")},
		{"transfer_outcome": "matched"},
		{"original_event_id": int64(7)},
	} {
		block := fmt.Sprintf("bad-%d", index)
		row := base.with(changes).with(captureRow{"artifact_id": artifact, "block_id": block})
		if err := execCaptureRow(ctx, db.Pool, "decision_keep_inputs", row); err != nil {
			t.Fatalf("store malformed input %v: %v", changes, err)
		}
		if _, found, err := ReadKeepInput(ctx, db.Pool, artifact, block); found || !errors.Is(err, ErrMalformedCaptureRecord) {
			t.Errorf("input changed by %v: found %t, %v; want an error that wraps ErrMalformedCaptureRecord", changes, found, err)
		}
	}
}
