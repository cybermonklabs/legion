package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// dropChecks drops every check constraint of table on db, so a test can store a row the schema
// refuses, as a row written past a later check or changed by hand can stand.
func dropChecks(t *testing.T, ctx context.Context, db *Store, table string) {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `select conname from pg_constraint where conrelid = $1::regclass and contype = 'c'`, table)
	if err != nil {
		t.Fatalf("read the checks of %s: %v", table, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the checks of %s: %v", table, err)
	}
	for _, name := range names {
		mustExecCapture(t, ctx, db, "drop a check", fmt.Sprintf("alter table %s drop constraint %s", table, name))
	}
}

// sendInOneTransaction queues writes on one batch, sends it in a transaction of its own and
// commits, and answers the transaction's id.
func sendInOneTransaction(t *testing.T, ctx context.Context, db *Store, writes ...func(*WriteBatch)) (uint64, error) {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var txid uint64
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()`).Scan(&txid); err != nil {
		t.Fatal(err)
	}
	b := NewWriteBatch(ctx)
	for _, write := range writes {
		write(&b)
	}
	if err := b.Send(ctx, tx); err != nil {
		return 0, err
	}
	return txid, tx.Commit(ctx)
}

// sameJSON reports whether a and b hold the same JSON value, or are both absent: jsonb stores a
// value in a spelling of its own, so what a row gives back is compared by what it holds.
func sameJSON(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// A version source of each basis is written by QueueVersionSource on the batch that inserts its
// version and read back by ReadVersionSource with every field, the transaction that inserted it
// among them. A version with no source reads as none. A source the schema refuses fails the batch,
// and the version queued before it on that batch is rolled back with it.
func TestAVersionSourceRoundTripsThroughItsQueueAndItsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	writeCaptureProject(t, ctx, db, "SRC")
	d := writeCaptureDocument(t, ctx, db, "SRC", "sources")

	written := VersionSource{
		ArtifactID: d.artifact, VersionNumber: 3, MarkdownSHA256: sha256.Sum256([]byte("# Three")), CodecRevision: 1,
		SourceBytes: []byte("proof-source\x00\x01three"), ContentDigest: sha256.Sum256([]byte("three")),
		ContentRevisionP: 1, ContentRevisionS: 1, Basis: SourceWritten, RecordingBuild: "capture-test",
	}
	auth := written
	auth.VersionNumber, auth.Basis = 4, SourceAuthDirectCut
	auth.QualificationEvidence = json.RawMessage(`{"cursor":7,"route":"auth_direct_cut","token":"t"}`)
	upload := written
	upload.VersionNumber, upload.Basis = 5, SourceUploadPositiveOrigin
	upload.OriginalUploadBytes = []byte("# Five\n\n- [ ] item\n")
	upload.QualificationEvidence = json.RawMessage(`{"items":[{"checked":"unknown"}],"reader":"upload"}`)

	for _, source := range []VersionSource{written, auth, upload} {
		txid, err := sendInOneTransaction(t, ctx, db, func(b *WriteBatch) {
			b.Queue("", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, $2, '# v')`, source.ArtifactID, source.VersionNumber)
			QueueVersionSource(b, source, nil)
		})
		if err != nil {
			t.Fatalf("write version %d with its %s source: %v", source.VersionNumber, source.Basis, err)
		}
		got, found, err := ReadVersionSource(ctx, db.Pool, source.ArtifactID, source.VersionNumber)
		if err != nil || !found {
			t.Fatalf("read the %s source of version %d: found %t, %v", source.Basis, source.VersionNumber, found, err)
		}
		want := source
		want.InsertTxID = txid
		if !sameJSON(got.QualificationEvidence, want.QualificationEvidence) {
			t.Errorf("the %s source of version %d reads back its evidence as %s, want %s", source.Basis, source.VersionNumber, got.QualificationEvidence, want.QualificationEvidence)
		}
		got.QualificationEvidence, want.QualificationEvidence = nil, nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the %s source of version %d reads back as\n%+v\nwant\n%+v", source.Basis, source.VersionNumber, got, want)
		}
	}

	if _, found, err := ReadVersionSource(ctx, db.Pool, d.artifact, 1); err != nil || found {
		t.Errorf("a version with no source reads found %t, %v; want none and no error", found, err)
	}

	refused := written
	refused.VersionNumber, refused.Basis = 6, SourceAuthDirectCut
	if _, err := sendInOneTransaction(t, ctx, db, func(b *WriteBatch) {
		b.Queue("", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, $2, '# v')`, refused.ArtifactID, refused.VersionNumber)
		QueueVersionSource(b, refused, nil)
	}); err == nil {
		t.Fatal("an AUTH source with no evidence was written")
	}
	if n := countRows(t, ctx, db, fmt.Sprintf("select count(*) from artifact_versions where artifact_id = %s and number = 6", QuoteLiteral(d.artifact))); n != 0 {
		t.Errorf("the version queued before a refused source stands (%d rows), want it rolled back with the source", n)
	}
}

// A stored source row that breaks what a source means reads as an error that wraps
// ErrMalformedCaptureRecord, never as a source: a hash that is not 32 bytes, an unknown basis, a
// basis without the evidence it needs or with fields it never holds, evidence that is no object,
// a revision below 1 and empty source bytes. The schema refuses each of them, so the test drops
// its checks first.
func TestAMalformedVersionSourceIsAnErrorNotASource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	dropChecks(t, ctx, db, "artifact_version_sources")
	const artifact = "0b9d6a3e-58f1-4c2e-9d7a-1e2f3a4b5c6d"
	for version, values := range []string{
		`sha256('m'), 1, 'x', sha256('d'), 1, 1, 'written', 'b', null, null`,
		`substring(sha256('m') from 2), 1, 'x', sha256('d'), 1, 1, 'written', 'b', null, null`,
		`sha256('m'), 1, 'x', sha256('d') || '\x00'::bytea, 1, 1, 'written', 'b', null, null`,
		`sha256('m'), 1, 'x', sha256('d'), 1, 1, 'native', 'b', null, null`,
		`sha256('m'), 1, 'x', sha256('d'), 1, 1, 'written', 'b', null, '{}'`,
		`sha256('m'), 1, 'x', sha256('d'), 1, 1, 'auth_direct_cut', 'b', null, null`,
		`sha256('m'), 1, 'x', sha256('d'), 1, 1, 'auth_direct_cut', 'b', 'x', '{}'`,
		`sha256('m'), 1, 'x', sha256('d'), 1, 1, 'upload_positive_origin', 'b', null, '{}'`,
		`sha256('m'), 1, 'x', sha256('d'), 1, 1, 'upload_positive_origin', 'b', 'x', '[]'`,
		`sha256('m'), 0, 'x', sha256('d'), 1, 1, 'written', 'b', null, null`,
		`sha256('m'), 1, 'x', sha256('d'), 1, 0, 'written', 'b', null, null`,
		`sha256('m'), 1, '', sha256('d'), 1, 1, 'written', 'b', null, null`,
		`sha256('m'), 1, 'x', sha256('d'), 1, 1, 'written', '', null, null`,
	} {
		mustExecCapture(t, ctx, db, "store a source row", fmt.Sprintf(`
			insert into artifact_version_sources (artifact_id, version_number, markdown_sha256, codec_revision, source_bytes,
				content_digest, content_revision_p, content_revision_s, basis, recording_build, original_upload_bytes, qualification_evidence)
			values (%s, %d, %s)`, QuoteLiteral(artifact), version+1, values))
		_, found, err := ReadVersionSource(ctx, db.Pool, artifact, version+1)
		switch {
		case version == 0 && (err != nil || !found):
			t.Errorf("the well-formed row: found %t, %v", found, err)
		case version > 0 && (found || !errors.Is(err, ErrMalformedCaptureRecord)):
			t.Errorf("the row (%s): found %t, %v; want an error that wraps ErrMalformedCaptureRecord", values, found, err)
		}
	}
}

// A classification row reads back by ReadVersionClassification with every field, its observed
// stamp and the transaction that wrote it among them, and a version with none reads as none. A
// stored row that breaks what a classification means reads as an error that wraps
// ErrMalformedCaptureRecord.
func TestAVersionClassificationReadsBackEveryField(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	const artifact = "5a6b7c8d-9e0f-4a1b-8c2d-3e4f5a6b7c8d"
	var txid uint64
	if err := db.Pool.QueryRow(ctx, `
		insert into version_source_classifications (artifact_id, version_number, markdown_sha256, bucket, head_version,
			doc_update_row, document_token, renderer_version, cut_state, attempts, display_binding_status,
			classifying_build, display_mode, observer_context)
		values ($1, 1, sha256('# One'), 'b_to_bprime_window', 12, '4471', 'tok', 3, 'cut past the head',
			'[{"route":"auth_direct_cut","failure":"token differs"},{"route":"upload_positive_origin","failure":"no committed pair"}]',
			'bound', 'capture-test', 'version', '{"stamp":"renderer 3"}')
		returning classified_txid`, artifact).Scan(&txid); err != nil {
		t.Fatalf("store a classification: %v", err)
	}
	mustExecCapture(t, ctx, db, "store an unstamped classification", `
		insert into version_source_classifications (artifact_id, version_number, markdown_sha256, bucket, cut_state, attempts,
			display_binding_status, classifying_build, display_mode, observer_context)
		values ($1, 2, sha256('# Two'), 'pre_migration', 'no cursor', '[{"route":"auth_direct_cut","failure":"no stamp"}]',
			'refused', 'capture-test', 'version', '{}')`, artifact)

	head, row, token, renderer := int64(12), "4471", "tok", 3
	want := VersionClassification{
		ArtifactID: artifact, VersionNumber: 1, MarkdownSHA256: sha256.Sum256([]byte("# One")), Bucket: BucketBToBPrimeWindow,
		HeadVersion: &head, DocUpdateRow: &row, DocumentToken: &token, RendererVersion: &renderer,
		CutState: "cut past the head",
		Attempts: []ClassificationAttempt{
			{Route: "auth_direct_cut", Failure: "token differs"},
			{Route: "upload_positive_origin", Failure: "no committed pair"},
		},
		DisplayBindingStatus: "bound", ClassifyingBuild: "capture-test", DisplayMode: "version",
		ObserverContext: json.RawMessage(`{"stamp":"renderer 3"}`), ClassifiedTxID: txid,
	}
	got, found, err := ReadVersionClassification(ctx, db.Pool, artifact, 1)
	if err != nil || !found {
		t.Fatalf("read the classification: found %t, %v", found, err)
	}
	if !sameJSON(got.ObserverContext, want.ObserverContext) {
		t.Errorf("the classification reads back its observer context as %s, want %s", got.ObserverContext, want.ObserverContext)
	}
	got.ObserverContext, want.ObserverContext = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the classification reads back as\n%+v\nwant\n%+v", got, want)
	}
	unstamped, found, err := ReadVersionClassification(ctx, db.Pool, artifact, 2)
	if err != nil || !found {
		t.Fatalf("read the unstamped classification: found %t, %v", found, err)
	}
	if unstamped.HeadVersion != nil || unstamped.DocUpdateRow != nil || unstamped.DocumentToken != nil || unstamped.RendererVersion != nil {
		t.Errorf("the unstamped classification reads a stamp: %+v", unstamped)
	}
	if _, found, err := ReadVersionClassification(ctx, db.Pool, artifact, 3); err != nil || found {
		t.Errorf("a version with no classification reads found %t, %v; want none and no error", found, err)
	}

	dropChecks(t, ctx, db, "version_source_classifications")
	for version, values := range []string{
		`'pre_migration', 'c', '[{"route":"r"}]', 'bound', 'b', 'version', '{}'`,
		`'pre_migration', 'c', '[]', 'bound', 'b', 'version', '{}'`,
		`'pre_migration', 'c', '{}', 'bound', 'b', 'version', '{}'`,
		`'after_activation', 'c', '[{"route":"r","failure":"f"}]', 'bound', 'b', 'version', '{}'`,
		`'pre_migration', '', '[{"route":"r","failure":"f"}]', 'bound', 'b', 'version', '{}'`,
		`'pre_migration', 'c', '[{"route":"r","failure":"f"}]', 'bound', '', 'version', '{}'`,
		`'pre_migration', 'c', '[{"route":"r","failure":"f"}]', 'bound', 'b', 'version', '[]'`,
	} {
		mustExecCapture(t, ctx, db, "store a classification row", fmt.Sprintf(`
			insert into version_source_classifications (artifact_id, version_number, markdown_sha256, bucket, cut_state,
				attempts, display_binding_status, classifying_build, display_mode, observer_context)
			values (%s, %d, sha256('m'), %s)`, QuoteLiteral(artifact), version+10, values))
		if _, found, err := ReadVersionClassification(ctx, db.Pool, artifact, version+10); found || !errors.Is(err, ErrMalformedCaptureRecord) {
			t.Errorf("the row (%s): found %t, %v; want an error that wraps ErrMalformedCaptureRecord", values, found, err)
		}
	}
}
