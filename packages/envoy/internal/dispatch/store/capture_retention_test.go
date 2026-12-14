package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// versionSourceOf is the written source of version number of document holding markdown, as a
// capture-capable writer records it beside the version it writes.
func versionSourceOf(document string, number int, markdown string) VersionSource {
	return VersionSource{
		ArtifactID: document, VersionNumber: number, MarkdownSHA256: sha256.Sum256([]byte(markdown)), CodecRevision: 1,
		SourceBytes: []byte("proof-source\x00\x01" + markdown), ContentDigest: sha256.Sum256([]byte("the content of " + markdown)),
		ContentRevisionP: 1, ContentRevisionS: 1, Basis: SourceWritten, RecordingBuild: "retention-test",
	}
}

// seedSourcedVersion stores version number of document holding markdown at cursor, with its
// written source on the same batch, as a capture-capable writer stores a version.
func seedSourcedVersion(t *testing.T, store *Store, document string, number int, markdown string, cursor int64) {
	t.Helper()
	if _, err := sendInOneTransaction(t, context.Background(), store, func(b *WriteBatch) {
		b.Queue("seed the version", `
			insert into artifact_versions (artifact_id, number, markdown, doc_update_version) values ($1::uuid, $2, $3, $4)
		`, document, number, markdown, cursor)
		QueueVersionSource(b, versionSourceOf(document, number, markdown), nil)
	}); err != nil {
		t.Fatalf("seed version %d of %s with its source: %v", number, document, err)
	}
}

// recordRecoveredSource stores the source the bootstrap recovers for version number of document,
// which holds markdown: a tree rebuilt through the version's cursor (auth_direct_cut).
func recordRecoveredSource(t *testing.T, store *Store, document string, number int, markdown string) {
	t.Helper()
	src := versionSourceOf(document, number, markdown)
	src.Basis = SourceAuthDirectCut
	src.QualificationEvidence = json.RawMessage(`{"route":"auth_direct_cut","cursor":4}`)
	if _, err := sendInOneTransaction(t, context.Background(), store, func(b *WriteBatch) { QueueVersionSource(b, src, nil) }); err != nil {
		t.Fatalf("record the recovered source of version %d of %s: %v", number, document, err)
	}
}

// recordClassification stores the terminal classification the bootstrap gives version number of
// document, which holds markdown, once every recovery route failed.
func recordClassification(t *testing.T, store *Store, document string, number int, markdown string) {
	t.Helper()
	mustExecCapture(t, context.Background(), store, fmt.Sprintf("classify version %d of %s", number, document), `
		insert into version_source_classifications (artifact_id, version_number, markdown_sha256, bucket, cut_state,
			attempts, display_binding_status, classifying_build, display_mode, observer_context)
		values ($1, $2, $3, 'pre_migration', 'no retained cut', '[{"route":"auth_direct_cut","failure":"no retained cut"}]',
			'bound', 'retention-test', 'version', '{}')
	`, document, number, sumOf(markdown))
}

// The statements the history writers of package docs rewrite and remove doc_updates and
// doc_snapshots rows with, as they send them.
const (
	// writeCompaction's fold: the fold point's row takes the folded state and class.
	compactionFold = `update doc_updates set update = $3, content_changed = $4 where artifact_id = $1 and version = $2`
	// writeCompaction's delete of the rows below the fold point.
	compactionDelete = `delete from doc_updates where artifact_id = $1 and version < $2`
	// finishPruneStatement: the delete of the rows above a prune's ceiling, which PruneAfter's
	// second transaction, recoverPruneTx, appendRoomTx's own recovery and, through
	// appendUpdatesTx's recoverPruneTx, backfillBlockIDs' immediate appends each send.
	pruneDelete = `delete from doc_updates where artifact_id = $1 and version > $2`
	// CaptureSnapshot's write of a named snapshot, which overwrites a snapshot of the same name.
	snapshotCapture = `
		insert into doc_snapshots (artifact_id, name, version, state)
		values ($1, $2, $3, $4)
		on conflict (artifact_id, name)
		do update set version = excluded.version, state = excluded.state, created_at = now()`
	// The deletes of a document's whole history: RebuildTx's and PgVersioned.Delete's.
	snapshotsDelete = `delete from doc_snapshots where artifact_id = $1`
	updatesDelete   = `delete from doc_updates where artifact_id = $1`
)

// retentionFixture is a database at the newest schema holding three documents of one issue, each
// with doc_updates rows 1 to 6 and one snapshot, "named":
//
//   - needy: version 1 holds Markdown at cursor 4 and has no capture record, so it needs rows 1 to
//     4 and the snapshot. Version 2 (cursor 6) has a source row, version 3 (cursor 6) a
//     classification row, and version 4 is a file version with no Markdown at cursor 0: none of
//     them needs anything.
//   - whole: version 1 holds Markdown at cursor 0, which names no cursor, so it needs every row.
//   - captured: versions 1 and 2 hold Markdown at cursor 6, the first with a source row and the
//     second with a classification row, and version 3 is a file version, so it needs nothing.
type retentionFixture struct {
	store                  *Store
	needy, whole, captured string
}

func (fx retentionFixture) documents() map[string]string {
	return map[string]string{"needy": fx.needy, "whole": fx.whole, "captured": fx.captured}
}

func seedRetentionFixture(t *testing.T) retentionFixture {
	t.Helper()
	return seedRetentionFixtureOn(t, openTestStore(t))
}

func seedRetentionFixtureOn(t *testing.T, store *Store) retentionFixture {
	t.Helper()
	fx := retentionFixture{
		store:    store,
		needy:    seedSearchDocument(t, context.Background(), store),
		whole:    seedRetentionDocument(t, store, "whole"),
		captured: seedRetentionDocument(t, store, "captured"),
	}
	for _, document := range fx.documents() {
		seedHistory(t, store, document)
		seedSnapshot(t, store, document)
	}
	seedVersion(t, store, fx.needy, 1, "# Needy", 4)
	seedSourcedVersion(t, store, fx.needy, 2, "# Sourced", 6)
	seedVersion(t, store, fx.needy, 3, "# Classified", 6)
	recordClassification(t, store, fx.needy, 3, "# Classified")
	seedFileVersion(t, store, fx.needy, 4)
	seedVersion(t, store, fx.whole, 1, "# Whole", 0)
	seedSourcedVersion(t, store, fx.captured, 1, "# Sourced", 6)
	seedVersion(t, store, fx.captured, 2, "# Classified", 6)
	recordClassification(t, store, fx.captured, 2, "# Classified")
	seedFileVersion(t, store, fx.captured, 3)
	return fx
}

// seedRetentionDocument stores another document on the issue seedSearchDocument stored.
func seedRetentionDocument(t *testing.T, store *Store, slug string) string {
	t.Helper()
	var id string
	if err := store.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, slug).Scan(&id); err != nil {
		t.Fatalf("seed document %s: %v", slug, err)
	}
	return id
}

// seedHistory stores doc_updates rows 1 to 6 of document, each with bytes, a class and a
// created_at of its own, so a copy shows which row it copied.
func seedHistory(t *testing.T, store *Store, document string) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into doc_updates (artifact_id, version, update, content_changed, created_at)
		select $1::uuid, v, convert_to('row ' || v || ' of ' || $1::uuid::text, 'UTF8'), v % 2 = 0,
		       timestamptz '2026-01-02 03:04:05.123456+00' + v * interval '1 minute'
		from generate_series(1, 6) v
	`, document); err != nil {
		t.Fatalf("seed the history of %s: %v", document, err)
	}
}

func seedSnapshot(t *testing.T, store *Store, document string) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into doc_snapshots (artifact_id, name, version, state, created_at)
		values ($1::uuid, 'named', 4, convert_to('snapshot of ' || $1::uuid::text, 'UTF8'), timestamptz '2026-01-02 04:00:00.654321+00')
	`, document); err != nil {
		t.Fatalf("seed the snapshot of %s: %v", document, err)
	}
}

// seedVersion stores version number of document holding markdown at cursor.
func seedVersion(t *testing.T, store *Store, document string, number int, markdown string, cursor int64) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, doc_update_version) values ($1, $2, $3, $4)
	`, document, number, markdown, cursor); err != nil {
		t.Fatalf("seed version %d of %s: %v", number, document, err)
	}
}

// seedFileVersion stores version number of document as a file version: bytes, no Markdown, and
// the column default's cursor of 0.
func seedFileVersion(t *testing.T, store *Store, document string, number int) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
		values ($1, $2, '\x25504446'::bytea, 'application/pdf', 4, 'sha')
	`, document, number); err != nil {
		t.Fatalf("seed file version %d of %s: %v", number, document, err)
	}
}

func execOn(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, what, statement string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// historyRow is a doc_updates row, or a copy of one, as a line a failure can print.
func historyRow(version int64, update []byte, contentChanged bool, createdAt time.Time) string {
	return fmt.Sprintf("v%d %q changed=%v created=%s", version, update, contentChanged, createdAt.UTC().Format(time.RFC3339Nano))
}

// historyRows reads document's doc_updates rows by version.
func historyRows(t *testing.T, store *Store, document string) map[int64]string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `
		select version, update, content_changed, created_at from doc_updates where artifact_id = $1
	`, document)
	if err != nil {
		t.Fatalf("read the history of %s: %v", document, err)
	}
	read := map[int64]string{}
	var version int64
	var update []byte
	var changed bool
	var created time.Time
	if _, err := pgx.ForEachRow(rows, []any{&version, &update, &changed, &created}, func() error {
		read[version] = historyRow(version, update, changed, created)
		return nil
	}); err != nil {
		t.Fatalf("read the history of %s: %v", document, err)
	}
	return read
}

// retainedHistory reads q's copies of document's doc_updates rows in the order they were copied.
func retainedHistory(t *testing.T, q Queryer, document string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select version, update, content_changed, created_at from capture_retention_doc_updates
		where artifact_id = $1 order by id
	`, document)
	if err != nil {
		t.Fatalf("read the retained history of %s: %v", document, err)
	}
	copied := []string{}
	var version int64
	var update []byte
	var changed bool
	var created time.Time
	if _, err := pgx.ForEachRow(rows, []any{&version, &update, &changed, &created}, func() error {
		copied = append(copied, historyRow(version, update, changed, created))
		return nil
	}); err != nil {
		t.Fatalf("read the retained history of %s: %v", document, err)
	}
	return copied
}

// snapshotRow is a doc_snapshots row, or a copy of one, as a line a failure can print.
func snapshotRow(name string, version int64, state []byte, createdAt time.Time) string {
	return fmt.Sprintf("%s v%d %q created=%s", name, version, state, createdAt.UTC().Format(time.RFC3339Nano))
}

func snapshotRows(t *testing.T, store *Store, document string) map[string]string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `
		select name, version, state, created_at from doc_snapshots where artifact_id = $1
	`, document)
	if err != nil {
		t.Fatalf("read the snapshots of %s: %v", document, err)
	}
	read := map[string]string{}
	var name string
	var version int64
	var state []byte
	var created time.Time
	if _, err := pgx.ForEachRow(rows, []any{&name, &version, &state, &created}, func() error {
		read[name] = snapshotRow(name, version, state, created)
		return nil
	}); err != nil {
		t.Fatalf("read the snapshots of %s: %v", document, err)
	}
	return read
}

func retainedSnapshots(t *testing.T, q Queryer, document string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select name, version, state, created_at from capture_retention_doc_snapshots
		where artifact_id = $1 order by id
	`, document)
	if err != nil {
		t.Fatalf("read the retained snapshots of %s: %v", document, err)
	}
	copied := []string{}
	var name string
	var version int64
	var state []byte
	var created time.Time
	if _, err := pgx.ForEachRow(rows, []any{&name, &version, &state, &created}, func() error {
		copied = append(copied, snapshotRow(name, version, state, created))
		return nil
	}); err != nil {
		t.Fatalf("read the retained snapshots of %s: %v", document, err)
	}
	return copied
}

func requireRetained(t *testing.T, what, document string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("the %s retained of %s:\n got %q\nwant %q", what, document, got, want)
	}
}

// Each writer that rewrites or removes a doc_updates or a doc_snapshots row leaves a copy of
// every row it took that a Markdown version with no capture record still needs, whole, in the
// order it took them, and none of a row no such version needs (retentionFixture says which rows
// each document's versions need). The copy is made by the writer's own statement, so its
// transaction reads it before it commits: a compaction of many rows copies them in its two
// statements, deferring nothing.
func TestEachHistoryWriterLeavesACopyOfEveryRowANeedyVersionNeeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a compaction's fold and its delete of the rows below the fold point", func(t *testing.T) {
		t.Parallel()
		fx := seedRetentionFixture(t)
		want := map[string]func(first, second map[int64]string) []string{
			"needy":    func(b, f map[int64]string) []string { return []string{b[3], b[1], b[2], f[3], b[4]} },
			"whole":    func(b, f map[int64]string) []string { return []string{b[3], b[1], b[2], b[6], f[3], b[4], b[5]} },
			"captured": func(map[int64]string, map[int64]string) []string { return []string{} },
		}
		for name, document := range fx.documents() {
			before := historyRows(t, fx.store, document)
			compact := func(point int64, state string) map[int64]string {
				tx, err := fx.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				execOn(t, tx, "fold "+name, compactionFold, document, point, []byte(state), true)
				execOn(t, tx, "delete below the fold of "+name, compactionDelete, document, point)
				inside := retainedHistory(t, tx, document)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if committed := retainedHistory(t, fx.store.Pool, document); !slices.Equal(inside, committed) {
					t.Errorf("the compaction of %s read %q inside its transaction and %q once it committed", name, inside, committed)
				}
				return historyRows(t, fx.store, document)
			}
			folded := compact(3, "rows 1 to 3 folded")
			compact(6, "rows 1 to 6 folded")
			requireRetained(t, "history", name, retainedHistory(t, fx.store.Pool, document), want[name](before, folded))
		}
	})

	t.Run("a prune's delete above its ceiling, twice over a version the next append took again", func(t *testing.T) {
		t.Parallel()
		fx := seedRetentionFixture(t)
		for name, document := range fx.documents() {
			before := historyRows(t, fx.store, document)
			execOn(t, fx.store.Pool, "prune "+name, pruneDelete, document, 2)
			execOn(t, fx.store.Pool, "append to "+name, `
				insert into doc_updates (artifact_id, version, update, content_changed, created_at)
				values ($1, 3, 'appended again'::bytea, true, timestamptz '2026-01-03 00:00:00+00')
			`, document)
			again := historyRows(t, fx.store, document)
			execOn(t, fx.store.Pool, "prune "+name+" again", pruneDelete, document, 2)
			want := map[string][]string{
				"needy":    {before[3], before[4], again[3]},
				"whole":    {before[3], before[4], before[5], before[6], again[3]},
				"captured": {},
			}[name]
			requireRetained(t, "history", name, retainedHistory(t, fx.store.Pool, document), want)
		}
	})

	t.Run("a rebuild's deletes of every row and snapshot", func(t *testing.T) {
		t.Parallel()
		fx := seedRetentionFixture(t)
		for name, document := range fx.documents() {
			before, snapshots := historyRows(t, fx.store, document), snapshotRows(t, fx.store, document)
			tx, err := fx.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			execOn(t, tx, "rebuild "+name, updatesDelete, document)
			execOn(t, tx, "rebuild "+name, `delete from doc_checkpoints where artifact_id = $1`, document)
			execOn(t, tx, "rebuild "+name, snapshotsDelete, document)
			execOn(t, tx, "rebuild "+name, `delete from doc_compaction_owed where artifact_id = $1`, document)
			execOn(t, tx, "seed "+name, `
				insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 7, 'seed'::bytea, true)
			`, document)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			wantHistory := map[string][]string{
				"needy":    {before[1], before[2], before[3], before[4]},
				"whole":    {before[1], before[2], before[3], before[4], before[5], before[6]},
				"captured": {},
			}[name]
			wantSnapshots := map[string][]string{
				"needy":    {snapshots["named"]},
				"whole":    {snapshots["named"]},
				"captured": {},
			}[name]
			requireRetained(t, "history", name, retainedHistory(t, fx.store.Pool, document), wantHistory)
			requireRetained(t, "snapshots", name, retainedSnapshots(t, fx.store.Pool, document), wantSnapshots)
		}
	})

	t.Run("a named snapshot's overwrite", func(t *testing.T) {
		t.Parallel()
		fx := seedRetentionFixture(t)
		for name, document := range fx.documents() {
			snapshots := snapshotRows(t, fx.store, document)
			execOn(t, fx.store.Pool, "capture a new name on "+name, snapshotCapture, document, "fresh", 6, []byte("fresh state"))
			execOn(t, fx.store.Pool, "overwrite the snapshot of "+name, snapshotCapture, document, "named", 6, []byte("overwritten state"))
			want := map[string][]string{
				"needy":    {snapshots["named"]},
				"whole":    {snapshots["named"]},
				"captured": {},
			}[name]
			requireRetained(t, "snapshots", name, retainedSnapshots(t, fx.store.Pool, document), want)
			requireRetained(t, "history", name, retainedHistory(t, fx.store.Pool, document), []string{})
		}
	})

	t.Run("a document history's delete", func(t *testing.T) {
		t.Parallel()
		fx := seedRetentionFixture(t)
		for name, document := range fx.documents() {
			before, snapshots := historyRows(t, fx.store, document), snapshotRows(t, fx.store, document)
			tx, err := fx.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			execOn(t, tx, "delete the history of "+name, snapshotsDelete, document)
			execOn(t, tx, "delete the history of "+name, updatesDelete, document)
			execOn(t, tx, "delete the history of "+name, `delete from doc_checkpoints where artifact_id = $1`, document)
			execOn(t, tx, "delete the history of "+name, `delete from doc_compaction_owed where artifact_id = $1`, document)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			wantHistory := map[string][]string{
				"needy":    {before[1], before[2], before[3], before[4]},
				"whole":    {before[1], before[2], before[3], before[4], before[5], before[6]},
				"captured": {},
			}[name]
			wantSnapshots := map[string][]string{
				"needy":    {snapshots["named"]},
				"whole":    {snapshots["named"]},
				"captured": {},
			}[name]
			requireRetained(t, "history", name, retainedHistory(t, fx.store.Pool, document), wantHistory)
			requireRetained(t, "snapshots", name, retainedSnapshots(t, fx.store.Pool, document), wantSnapshots)
		}
	})
}

// A document whose rows go in one statement, as the browser suite's reset deletes every table of
// its closure in one statement, has no version left by the time the statement's history rows are
// judged, so nothing of it is copied: a version row cannot outlive its artifacts row.
func TestADocumentRemovedWholeInOneStatementLeavesNoCopy(t *testing.T) {
	t.Parallel()
	fx := seedRetentionFixture(t)
	for name, document := range fx.documents() {
		execOn(t, fx.store.Pool, "remove "+name+" whole", `
			with u as (delete from doc_updates where artifact_id = $1),
			     s as (delete from doc_snapshots where artifact_id = $1),
			     v as (delete from artifact_versions where artifact_id = $1),
			     a as (delete from artifacts where id = $1)
			select 1
		`, document)
		requireRetained(t, "history", name, retainedHistory(t, fx.store.Pool, document), []string{})
		requireRetained(t, "snapshots", name, retainedSnapshots(t, fx.store.Pool, document), []string{})
	}
}

// The two deletes that expire a request key, as package api sends them.
const (
	// sweepRequestKeys: every key past its window.
	keySweepDelete = `delete from request_keys where created_at < now() - make_interval(secs => $1)`
	// claimRequestKey: the one key a repeat found past its window, before it claims it again.
	keyClaimDelete = `
		delete from request_keys
		where login = $1 and idempotency_key = $2 and created_at < now() - make_interval(secs => $3)`
)

// keyWindow is contracts.IdempotencyKeyTTL in seconds, the argument both deletes take.
const keyWindow = 24 * 60 * 60

// heldKey is a request_keys row as the keyed-request layer leaves one: committed or not, with a
// recovery point or none, with its answer stored or lost, created past its window.
type heldKey struct {
	key       string
	recovery  any
	committed bool
	answered  bool
}

func storeHeldKey(t *testing.T, store *Store, held heldKey, attempt int) {
	t.Helper()
	var recovery []byte
	if held.recovery != nil {
		encoded, err := json.Marshal(held.recovery)
		if err != nil {
			t.Fatal(err)
		}
		recovery = encoded
	}
	if _, err := store.Pool.Exec(context.Background(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path, attempt, leased_at,
		                          status, headers, response, recovery, committed_at, created_at)
		values ('alice', $1, 'digest of ' || $1 || ' ' || $2::integer, 'POST', '/api/v1/issues/CORE-1/artifacts', $2, null,
		        case when $3 then 201 end,
		        case when $3 then '{"Content-Type":["application/json"]}'::jsonb end,
		        case when $3 then convert_to('{"answer":"' || $1 || '"}', 'UTF8') end,
		        $4::jsonb,
		        case when $5 then now() - interval '25 hours' end,
		        now() - interval '25 hours' - $2 * interval '1 second')
	`, held.key, attempt, held.answered, recovery, held.committed); err != nil {
		t.Fatalf("store key %s: %v", held.key, err)
	}
}

// keyRow is a request_keys row, or a copy of one, as a line a failure can print: the copy's
// document and version, then the row's own columns.
func keyRow(artifact string, version int, login, key, digest, method, path string, attempt int,
	committed, created time.Time, status *int, headers *string, response []byte, recovery string) string {
	answer := "no answer"
	if status != nil {
		answer = fmt.Sprintf("status=%d headers=%v response=%q", *status, *headers, response)
	}
	return fmt.Sprintf("%s v%d | %s %s %q %s %s attempt=%d committed=%s created=%s %s recovery=%s",
		artifact, version, login, key, digest, method, path, attempt,
		committed.UTC().Format(time.RFC3339Nano), created.UTC().Format(time.RFC3339Nano), answer, recovery)
}

// heldKeyCopy is the copy of login alice's key key that a retention of version version of
// artifact would make, read from the key's row before it is deleted.
func heldKeyCopy(t *testing.T, store *Store, key, artifact string, version int) string {
	t.Helper()
	var digest, method, path, recovery string
	var attempt int
	var committed, created time.Time
	var status *int
	var headers *string
	var response []byte
	if err := store.Pool.QueryRow(context.Background(), `
		select request_digest, method, path, attempt, committed_at, created_at, status, headers::text, response, recovery::text
		from request_keys where login = 'alice' and idempotency_key = $1
	`, key).Scan(&digest, &method, &path, &attempt, &committed, &created, &status, &headers, &response, &recovery); err != nil {
		t.Fatalf("read key %s: %v", key, err)
	}
	return keyRow(artifact, version, "alice", key, digest, method, path, attempt, committed, created, status, headers, response, recovery)
}

func retainedKeys(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `
		select artifact_id::text, version_number, login, idempotency_key, request_digest, method, path, attempt,
		       committed_at, created_at, status, headers::text, response, recovery::text
		from capture_retention_request_keys order by id
	`)
	if err != nil {
		t.Fatalf("read the retained keys: %v", err)
	}
	copied := []string{}
	var artifact, login, key, digest, method, path, recovery string
	var version, attempt int
	var committed, created time.Time
	var status *int
	var headers *string
	var response []byte
	if _, err := pgx.ForEachRow(rows, []any{&artifact, &version, &login, &key, &digest, &method, &path, &attempt,
		&committed, &created, &status, &headers, &response, &recovery}, func() error {
		copied = append(copied, keyRow(artifact, version, login, key, digest, method, path, attempt, committed, created, status, headers, response, recovery))
		return nil
	}); err != nil {
		t.Fatalf("read the retained keys: %v", err)
	}
	return copied
}

// A committed request key whose recovery point names an upload's {artifact_id, version} is
// copied, with its route, attempt, commit and creation times and its answer where one was stored,
// by either delete that expires it, while that version holds Markdown and has no capture record.
// No other key is copied, and none of them stops the delete: a key whose point names a version
// with a source row, with a classification row, a file version or no version, an uncommitted
// key, a key with an answer and no point, a key whose point is another route's, and one whose
// point is not an upload's pair at all. A key taken again under the same primary key after its
// first row was copied is copied as a row of its own, and the first copy stays as it was.
func TestAnExpiredUploadKeyIsCopiedOnlyWhileItsVersionNeedsHistory(t *testing.T) {
	t.Parallel()
	fx := seedRetentionFixture(t)
	upload := func(version any) map[string]any { return map[string]any{"artifact_id": fx.needy, "version": version} }
	for _, held := range []heldKey{
		{key: "lost answer", recovery: upload(1), committed: true},
		{key: "kept answer", recovery: upload(1), committed: true, answered: true},
		{key: "sourced version", recovery: upload(2), committed: true, answered: true},
		{key: "classified version", recovery: upload(3), committed: true, answered: true},
		{key: "file version", recovery: upload(4), committed: true, answered: true},
		{key: "no such version", recovery: upload(9), committed: true, answered: true},
		{key: "uncommitted", recovery: upload(1)},
		{key: "answer alone", committed: true, answered: true},
		{key: "comment", recovery: map[string]any{"comment_id": fx.needy}, committed: true, answered: true},
		{key: "unreadable document", recovery: map[string]any{"artifact_id": "not a uuid", "version": 1}, committed: true},
		{key: "unreadable version", recovery: upload("one"), committed: true},
		{key: "fractional version", recovery: upload(1.5), committed: true},
		{key: "no pair", recovery: []any{"artifact_id", "version"}, committed: true},
	} {
		storeHeldKey(t, fx.store, held, 1)
	}
	want := []string{
		heldKeyCopy(t, fx.store, "kept answer", fx.needy, 1),
		heldKeyCopy(t, fx.store, "lost answer", fx.needy, 1),
	}
	execOn(t, fx.store.Pool, "sweep the keys", keySweepDelete, keyWindow)
	var left int
	if err := fx.store.Pool.QueryRow(context.Background(), `select count(*) from request_keys`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the sweep left %d keys (%v), want every expired key deleted", left, err)
	}
	requireRetained(t, "keys", "the sweep", retainedKeys(t, fx.store), want)

	storeHeldKey(t, fx.store, heldKey{key: "lost answer", recovery: upload(1), committed: true}, 2)
	want = append(want, heldKeyCopy(t, fx.store, "lost answer", fx.needy, 1))
	execOn(t, fx.store.Pool, "expire the key a repeat found", keyClaimDelete, "alice", "lost answer", keyWindow)
	requireRetained(t, "keys", "the claim's delete", retainedKeys(t, fx.store), want)
}

// beforeCaptureRetentionTriggers is the schema just below the first retention trigger
// (20261214090336_capture_retention_doc_updates): the copy tables and the capture records stand,
// and no trigger fills the copies yet.
const beforeCaptureRetentionTriggers = 20261214090336 - 1

// A key deleted before the retention trigger existed was never copied, and the migrations that
// add the triggers make no copy of it: an expired upload key that was never copied proves no
// origin. A key deleted once they are in is copied.
func TestAnUploadKeyDeletedBeforeTheRetentionTriggersLeavesNoCopy(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, beforeCaptureRetentionTriggers)
	fx := seedRetentionFixtureOn(t, store)
	upload := map[string]any{"artifact_id": fx.needy, "version": 1}
	storeHeldKey(t, store, heldKey{key: "before", recovery: upload, committed: true, answered: true}, 1)
	execOn(t, store.Pool, "sweep the keys", keySweepDelete, keyWindow)
	migrateAbove(t, store, beforeCaptureRetentionTriggers, latestVersion)
	requireRetained(t, "keys", "the migrations", retainedKeys(t, store), []string{})

	storeHeldKey(t, store, heldKey{key: "after", recovery: upload, committed: true, answered: true}, 1)
	want := []string{heldKeyCopy(t, store, "after", fx.needy, 1)}
	execOn(t, store.Pool, "sweep the keys", keySweepDelete, keyWindow)
	requireRetained(t, "keys", "a sweep after the migrations", retainedKeys(t, store), want)
}

// retainedCounts is how many copies of each kind document has.
func retainedCounts(t *testing.T, store *Store, document string) string {
	t.Helper()
	var history, snapshots, keys int
	if err := store.Pool.QueryRow(context.Background(), `
		select (select count(*) from capture_retention_doc_updates where artifact_id = $1),
		       (select count(*) from capture_retention_doc_snapshots where artifact_id = $1),
		       (select count(*) from capture_retention_request_keys where artifact_id = $1)
	`, document).Scan(&history, &snapshots, &keys); err != nil {
		t.Fatalf("count the copies of %s: %v", document, err)
	}
	return fmt.Sprintf("history=%d snapshots=%d keys=%d", history, snapshots, keys)
}

// RetireCaptureRetention removes a document's copies once none of its versions still needs
// history, and leaves every one of them while one does, a document a delete has only marked
// included. A document whose rows are gone has no version left, so its copies go. It answers how
// many copies it removed: a call that finds none to remove removes nothing, and another document's
// copies stay. A document id that is no uuid is refused.
func TestRetireCaptureRetentionRemovesADocumentsCopiesOnceNoVersionNeedsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := seedRetentionFixture(t)
	for _, document := range []string{fx.needy, fx.whole} {
		execOn(t, fx.store.Pool, "prune", pruneDelete, document, 2)
		execOn(t, fx.store.Pool, "delete the snapshots", snapshotsDelete, document)
		upload := map[string]any{"artifact_id": document, "version": 1}
		storeHeldKey(t, fx.store, heldKey{key: "upload to " + document, recovery: upload, committed: true, answered: true}, 1)
	}
	execOn(t, fx.store.Pool, "sweep the keys", keySweepDelete, keyWindow)
	const needyCopies, wholeCopies = "history=2 snapshots=1 keys=1", "history=4 snapshots=1 keys=1"
	if needy, whole := retainedCounts(t, fx.store, fx.needy), retainedCounts(t, fx.store, fx.whole); needy != needyCopies || whole != wholeCopies {
		t.Fatalf("the copies are needy: %s, whole: %s; want needy: %s, whole: %s", needy, whole, needyCopies, wholeCopies)
	}
	retire := func(what, document string, want int64) {
		t.Helper()
		removed, err := RetireCaptureRetention(ctx, fx.store.Pool, document)
		if err != nil || removed != want {
			t.Fatalf("retire %s: removed %d (%v), want %d", what, removed, err, want)
		}
	}

	retire("a document whose version still needs history", fx.needy, 0)
	execOn(t, fx.store.Pool, "mark the document deleted", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1, now(), '{"kind":"user","id":"alice"}', 1)
	`, fx.needy)
	retire("a document a delete marked", fx.needy, 0)
	if needy := retainedCounts(t, fx.store, fx.needy); needy != needyCopies {
		t.Fatalf("the copies of the marked document are %s, want %s", needy, needyCopies)
	}
	recordRecoveredSource(t, fx.store, fx.needy, 1, "# Needy")
	retire("a document none of whose versions needs history", fx.needy, 4)
	retire("that document again", fx.needy, 0)
	retire("a document none of whose versions ever needed history", fx.captured, 0)
	if needy, whole := retainedCounts(t, fx.store, fx.needy), retainedCounts(t, fx.store, fx.whole); needy != "history=0 snapshots=0 keys=0" || whole != wholeCopies {
		t.Fatalf("after the retirement the copies are needy: %s, whole: %s; want none of needy's and whole's all: %s", needy, whole, wholeCopies)
	}

	execOn(t, fx.store.Pool, "remove the document's rows", `
		with u as (delete from doc_updates where artifact_id = $1),
		     v as (delete from artifact_versions where artifact_id = $1),
		     a as (delete from artifacts where id = $1)
		select 1
	`, fx.whole)
	retire("a document whose rows are gone", fx.whole, 6)
	if whole := retainedCounts(t, fx.store, fx.whole); whole != "history=0 snapshots=0 keys=0" {
		t.Fatalf("the copies of the removed document are %s, want none", whole)
	}
	if removed, err := RetireCaptureRetention(ctx, fx.store.Pool, "not a uuid"); err == nil {
		t.Fatalf("retire a document id that is no uuid: removed %d and no error, want a refusal", removed)
	}
}
