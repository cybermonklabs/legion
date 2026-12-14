package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// capture_bootstrap.go holds the statements of the capture bootstrap's walker (docs'
// RunCaptureBootstrap and VisitCaptureInputs): the claims of its singleton progress row
// (capture_bootstrap_state, migration 20261214101615), the Keeps a document still owes an input,
// the over-bound attempts of the units no transaction could record within its bound
// (capture_over_bound_attempts), and the deletes of the capture rows whose owners are gone.

// TxBeginner is what a claim of the walker's progress row opens its transaction on: the pool.
type TxBeginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// CaptureBound is the bound that cut an over-bound unit: the read-only snapshot its input was
// read in outside the owner lock, or the transaction that records it under the lock.
type CaptureBound string

const (
	CaptureBoundUnlockedRead CaptureBound = "unlocked_read"
	CaptureBoundRecording    CaptureBound = "recording"
)

// CaptureBounds are the bounds capture_over_bound_attempts stores.
var CaptureBounds = []CaptureBound{CaptureBoundUnlockedRead, CaptureBoundRecording}

// OwedKeep is a Keep whose decision_keeps row holds no current input (decision_keep_inputs): the
// row's fields an input binds to, and its last over-bound attempt where it has one.
type OwedKeep struct {
	ArtifactID     string
	BlockID        string
	TextSHA256     string
	ChangedVersion int
	KeptBy         string
	KeptAt         time.Time
	OverBoundAt    *time.Time
}

const owedKeepColumns = `k.block_id, k.text_sha256, k.changed_version, k.kept_by, k.kept_at, o.attempted_at
	from decision_keeps k
	left join capture_over_bound_attempts o
		on o.artifact_id = k.artifact_id and o.unit_kind = 'keep' and o.unit_key = k.block_id
	where k.artifact_id = $1::uuid
		and not exists (select 1 from decision_keep_inputs i where i.artifact_id = k.artifact_id and i.block_id = k.block_id)`

func scanOwedKeep(row pgx.Row, artifactID string) (OwedKeep, error) {
	keep := OwedKeep{ArtifactID: artifactID}
	err := row.Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt, &keep.OverBoundAt)
	keep.KeptAt = keep.KeptAt.UTC()
	return keep, err
}

// OwedKeeps reads every Keep of artifactID that holds no current input, by block id.
func OwedKeeps(ctx context.Context, q Queryer, artifactID string) ([]OwedKeep, error) {
	rows, err := q.Query(ctx, `select `+owedKeepColumns+` order by k.block_id`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the Keeps of %s that owe an input: %w", artifactID, err)
	}
	defer rows.Close()
	var owed []OwedKeep
	for rows.Next() {
		keep, err := scanOwedKeep(rows, artifactID)
		if err != nil {
			return nil, fmt.Errorf("read a Keep of %s that owes an input: %w", artifactID, err)
		}
		owed = append(owed, keep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the Keeps of %s that owe an input: %w", artifactID, err)
	}
	return owed, nil
}

// ReadOwedKeep reads the Keep of blockID of artifactID while it holds no current input: false
// where it holds one or the Keep is gone.
func ReadOwedKeep(ctx context.Context, q Queryer, artifactID, blockID string) (OwedKeep, bool, error) {
	keep, err := scanOwedKeep(q.QueryRow(ctx, `select `+owedKeepColumns+` and k.block_id = $2`, artifactID, blockID), artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return OwedKeep{}, false, nil
	}
	if err != nil {
		return OwedKeep{}, false, fmt.Errorf("read the Keep of block %s of %s: %w", blockID, artifactID, err)
	}
	return keep, true, nil
}

// KeepStillOwed reports whether keep's decision_keeps row stands as keep read it and still holds
// no current input: the check a recording makes under the document's owner lock, after the read
// it prepared the input in.
func KeepStillOwed(ctx context.Context, q Queryer, keep OwedKeep) (bool, error) {
	var owed bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from decision_keeps k
				where k.artifact_id = $1::uuid and k.block_id = $2 and k.text_sha256 = $3 and k.changed_version = $4
					and k.kept_by = $5 and k.kept_at = $6)
			and not exists (select 1 from decision_keep_inputs i where i.artifact_id = $1::uuid and i.block_id = $2)`,
		keep.ArtifactID, keep.BlockID, keep.TextSHA256, keep.ChangedVersion, keep.KeptBy, keep.KeptAt).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether the Keep of block %s of %s still owes its input: %w", keep.BlockID, keep.ArtifactID, err)
	}
	return owed, nil
}

// RecordKeepOverBound records, in q, the over-bound attempt of the Keep of blockID of artifactID
// at at: one row for the unit, replaced in place, and only while the Keep stands and owes its
// input. It reports whether it wrote. Its caller holds the document's owner lock, so the write
// serialises with the transaction that records the unit.
func RecordKeepOverBound(ctx context.Context, q Queryer, artifactID, blockID string, bound CaptureBound, build string, at time.Time) (bool, error) {
	var written bool
	err := q.QueryRow(ctx, `
		insert into capture_over_bound_attempts (artifact_id, unit_kind, unit_key, bound, recording_build, attempted_at)
		select $1::uuid, 'keep', $2, $3, $4, $5
		where exists (select 1 from decision_keeps k where k.artifact_id = $1::uuid and k.block_id = $2)
			and not exists (select 1 from decision_keep_inputs i where i.artifact_id = $1::uuid and i.block_id = $2)
		on conflict (artifact_id, unit_kind, unit_key) do update
			set bound = excluded.bound, recording_build = excluded.recording_build, attempted_at = excluded.attempted_at
		returning true`, artifactID, blockID, string(bound), build, at).Scan(&written)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("record the over-bound attempt of the Keep of block %s of %s: %w", blockID, artifactID, err)
	}
	return written, nil
}

// RetakeKeepOverBound moves the over-bound attempt of the Keep of blockID of artifactID to at
// where the attempt it holds is at or before due, and reports whether it moved it: of the
// processes that read one attempt as due, the one whose update moves it attempts the unit again.
func RetakeKeepOverBound(ctx context.Context, q Queryer, artifactID, blockID string, at, due time.Time) (bool, error) {
	var moved bool
	err := q.QueryRow(ctx, `
		update capture_over_bound_attempts set attempted_at = $3
		where artifact_id = $1::uuid and unit_kind = 'keep' and unit_key = $2 and attempted_at <= $4
		returning true`, artifactID, blockID, at, due).Scan(&moved)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("retake the over-bound attempt of the Keep of block %s of %s: %w", blockID, artifactID, err)
	}
	return moved, nil
}

// DeleteKeepOverBound deletes the over-bound attempt of the Keep of blockID of artifactID, in the
// transaction that records the unit.
func DeleteKeepOverBound(ctx context.Context, q KeepInputWriter, artifactID, blockID string) error {
	if _, err := q.Exec(ctx, `
		delete from capture_over_bound_attempts where artifact_id = $1::uuid and unit_kind = 'keep' and unit_key = $2`,
		artifactID, blockID); err != nil {
		return fmt.Errorf("delete the over-bound attempt of the Keep of block %s of %s: %w", blockID, artifactID, err)
	}
	return nil
}

// CapturePage is one page of the walk a claim took: the documents it visits, in id order, and
// the walk's cycle.
type CapturePage struct {
	Cycle     int64
	Documents []string
}

// nilUUID stands below every document id the server mints, so a cursor of null reads as it.
const nilUUID = "00000000-0000-0000-0000-000000000000"

// ClaimCapturePage claims the next page of the walk, in a transaction of its own: it takes
// capture_bootstrap_state for update skip locked, reads up to limit owed documents past the page
// cursor, moves the cursor to the last of them, and commits. A document is owed while one of its
// Keeps holds no current input and no over-bound attempt after fresh. A claim that finds no owed
// document past a cursor ends the cycle: the cursor goes back to null and the cycle counts one
// more. false is a row another process holds, which claims nothing.
func ClaimCapturePage(ctx context.Context, db TxBeginner, limit int, fresh time.Time) (CapturePage, bool, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return CapturePage{}, false, fmt.Errorf("begin the claim of the capture walk's page: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var page CapturePage
	var cursor *string
	err = tx.QueryRow(ctx, `select cycle, page_cursor::text from capture_bootstrap_state for update skip locked`).Scan(&page.Cycle, &cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return CapturePage{}, false, nil
	}
	if err != nil {
		return CapturePage{}, false, fmt.Errorf("claim the capture walk's progress row: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select k.artifact_id::text from decision_keeps k
		where k.artifact_id > coalesce($1::uuid, $2::uuid)
			and not exists (select 1 from decision_keep_inputs i where i.artifact_id = k.artifact_id and i.block_id = k.block_id)
			and not exists (select 1 from capture_over_bound_attempts o
				where o.artifact_id = k.artifact_id and o.unit_kind = 'keep' and o.unit_key = k.block_id and o.attempted_at > $3)
		group by k.artifact_id
		order by k.artifact_id
		limit $4`, cursor, nilUUID, fresh, limit)
	if err != nil {
		return CapturePage{}, false, fmt.Errorf("read the capture walk's page: %w", err)
	}
	page.Documents, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return CapturePage{}, false, fmt.Errorf("read the capture walk's page: %w", err)
	}
	switch {
	case len(page.Documents) > 0:
		_, err = tx.Exec(ctx, `update capture_bootstrap_state set page_cursor = $1::uuid`, page.Documents[len(page.Documents)-1])
	case cursor != nil:
		page.Cycle++
		_, err = tx.Exec(ctx, `update capture_bootstrap_state set page_cursor = null, cycle = $1`, page.Cycle)
	}
	if err != nil {
		return CapturePage{}, false, fmt.Errorf("move the capture walk's cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CapturePage{}, false, fmt.Errorf("commit the claim of the capture walk's page: %w", err)
	}
	return page, true, nil
}

// CaptureRest is what a walker that claimed no page to visit reads to choose its next pass.
type CaptureRest struct {
	// OwedKeeps is whether some Keep holds no current input, Attemptable whether one of those
	// holds no over-bound attempt after the moment the reader passed.
	OwedKeeps, Attemptable bool
	// OwedVersions is whether some Markdown version holds neither a source nor a classification.
	OwedVersions bool
}

// ReadCaptureRest reads what remains owed, an over-bound attempt after fresh counting as not yet
// due again.
func ReadCaptureRest(ctx context.Context, q Queryer, fresh time.Time) (CaptureRest, error) {
	var rest CaptureRest
	if err := q.QueryRow(ctx, `
		select exists (select 1 from decision_keeps k
				where not exists (select 1 from decision_keep_inputs i where i.artifact_id = k.artifact_id and i.block_id = k.block_id)),
			exists (select 1 from decision_keeps k
				where not exists (select 1 from decision_keep_inputs i where i.artifact_id = k.artifact_id and i.block_id = k.block_id)
					and not exists (select 1 from capture_over_bound_attempts o
						where o.artifact_id = k.artifact_id and o.unit_kind = 'keep' and o.unit_key = k.block_id and o.attempted_at > $1)),
			exists (select 1 from artifact_versions v
				where v.markdown is not null
					and not exists (select 1 from artifact_version_sources s where s.artifact_id = v.artifact_id and s.version_number = v.number)
					and not exists (select 1 from version_source_classifications c where c.artifact_id = v.artifact_id and c.version_number = v.number))`,
		fresh).Scan(&rest.OwedKeeps, &rest.Attemptable, &rest.OwedVersions); err != nil {
		return CaptureRest{}, fmt.Errorf("read what the capture walk still owes: %w", err)
	}
	return rest, nil
}

// CaptureRetirementDocument is a document that holds a capture row or a retention copy, as a
// retirement page reads it: whether its artifacts row is gone, whether it holds a retention copy,
// and whether it holds an over-bound attempt.
type CaptureRetirementDocument struct {
	ArtifactID string
	Gone       bool
	Copies     bool
	OverBound  bool
}

// CaptureRetirementReview is a review that holds a carry capture or a witness, and whether its
// artifact_reviews row is gone.
type CaptureRetirementReview struct {
	ReviewID string
	Gone     bool
}

// CaptureRetirementPage is one page of the retirement walk a claim took.
type CaptureRetirementPage struct {
	Documents []CaptureRetirementDocument
	Reviews   []CaptureRetirementReview
}

// captureDocumentTables are the tables whose rows a document's id keys, each read by an index
// that opens with artifact_id. decision_keep_owed is not among them: its foreign key takes its row
// with the Keep's.
var captureDocumentTables = []string{
	"artifact_version_sources", "version_source_classifications", "decision_keep_inputs", "capture_over_bound_attempts",
	"capture_retention_doc_updates", "capture_retention_doc_snapshots", "capture_retention_request_keys",
}

// captureReviewTables are the tables whose rows a review's id keys.
var captureReviewTables = []string{"artifact_review_capture", "artifact_review_carry_witness"}

// nextKeysStatement is the statement that reads up to $2 distinct values of column past $1
// among tables, in order: in each table it steps from one value to the next through the index
// that opens with column, at most $2 steps (a loose index scan), so a page reads no more than $2
// index entries of each table whatever the table holds; of the values the tables give, it keeps
// the $2 lowest. Every value of every table up to the last it answers is among them, since each
// table gave its $2 lowest. Each value is answered with the columns answer names, which read it
// as p.id.
func nextKeysStatement(column string, tables []string, answer string) string {
	var with, union []string
	for index, table := range tables {
		name := fmt.Sprintf("t%d", index)
		with = append(with, fmt.Sprintf(`%[1]s(id, n) as (
			(select %[2]s, 1 from %[3]s where %[2]s > $1::uuid order by %[2]s limit 1)
			union all
			select (select x.%[2]s from %[3]s x where x.%[2]s > %[1]s.id order by x.%[2]s limit 1), %[1]s.n + 1
			from %[1]s where %[1]s.id is not null and %[1]s.n < $2)`, name, column, table))
		union = append(union, fmt.Sprintf("select id from %s where id is not null", name))
	}
	return "with recursive " + strings.Join(with, ",\n") +
		",\n candidates(id) as (" + strings.Join(union, " union ") + ")" +
		"\n select p.id::text, " + answer + " from (select id from candidates order by id limit $2) p order by p.id"
}

var (
	retirementDocumentsStatement = nextKeysStatement("artifact_id", captureDocumentTables, `
		not exists (select 1 from artifacts a where a.id = p.id),
		exists (select 1 from capture_retention_doc_updates c where c.artifact_id = p.id)
			or exists (select 1 from capture_retention_doc_snapshots c where c.artifact_id = p.id)
			or exists (select 1 from capture_retention_request_keys c where c.artifact_id = p.id),
		exists (select 1 from capture_over_bound_attempts o where o.artifact_id = p.id)`)
	retirementReviewsStatement = nextKeysStatement("review_id", captureReviewTables,
		`not exists (select 1 from artifact_reviews r where r.id = p.id)`)
)

// ClaimCaptureRetirementPage claims the next page of the retirement walk, in a transaction of its
// own: it takes capture_bootstrap_state for update skip locked, reads up to limit documents past
// orphan_cursor that hold a capture row or a retention copy and up to limit reviews past
// orphan_review_cursor that hold a carry capture, moves each cursor to the last it read, or back
// to null where a page came back short, and commits. false is a row another process holds.
func ClaimCaptureRetirementPage(ctx context.Context, db TxBeginner, limit int) (CaptureRetirementPage, bool, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return CaptureRetirementPage{}, false, fmt.Errorf("begin the claim of the capture retirement page: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var documentCursor, reviewCursor *string
	err = tx.QueryRow(ctx, `select orphan_cursor::text, orphan_review_cursor::text from capture_bootstrap_state for update skip locked`).
		Scan(&documentCursor, &reviewCursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return CaptureRetirementPage{}, false, nil
	}
	if err != nil {
		return CaptureRetirementPage{}, false, fmt.Errorf("claim the capture walk's progress row: %w", err)
	}
	var page CaptureRetirementPage
	rows, err := tx.Query(ctx, retirementDocumentsStatement, cursorOrStart(documentCursor), limit)
	if err != nil {
		return CaptureRetirementPage{}, false, fmt.Errorf("read the documents of the capture retirement page: %w", err)
	}
	page.Documents, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (CaptureRetirementDocument, error) {
		var document CaptureRetirementDocument
		err := row.Scan(&document.ArtifactID, &document.Gone, &document.Copies, &document.OverBound)
		return document, err
	})
	if err != nil {
		return CaptureRetirementPage{}, false, fmt.Errorf("read the documents of the capture retirement page: %w", err)
	}
	rows, err = tx.Query(ctx, retirementReviewsStatement, cursorOrStart(reviewCursor), limit)
	if err != nil {
		return CaptureRetirementPage{}, false, fmt.Errorf("read the reviews of the capture retirement page: %w", err)
	}
	page.Reviews, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (CaptureRetirementReview, error) {
		var review CaptureRetirementReview
		err := row.Scan(&review.ReviewID, &review.Gone)
		return review, err
	})
	if err != nil {
		return CaptureRetirementPage{}, false, fmt.Errorf("read the reviews of the capture retirement page: %w", err)
	}
	var nextDocument, nextReview *string
	if len(page.Documents) == limit {
		nextDocument = &page.Documents[limit-1].ArtifactID
	}
	if len(page.Reviews) == limit {
		nextReview = &page.Reviews[limit-1].ReviewID
	}
	if _, err := tx.Exec(ctx, `update capture_bootstrap_state set orphan_cursor = $1::uuid, orphan_review_cursor = $2::uuid`,
		nextDocument, nextReview); err != nil {
		return CaptureRetirementPage{}, false, fmt.Errorf("move the capture retirement cursors: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CaptureRetirementPage{}, false, fmt.Errorf("commit the claim of the capture retirement page: %w", err)
	}
	return page, true, nil
}

func cursorOrStart(cursor *string) string {
	if cursor == nil {
		return nilUUID
	}
	return *cursor
}

// deleteDocumentCaptureRows deletes every capture row and retention copy of the document $1:
// its version sources and classifications, its Keeps' inputs and owed rows, the carry captures and
// witnesses of its reviews, its retention copies and its over-bound attempts. With $2 false it
// deletes them only where the document's artifacts row is gone. It answers how many rows it
// deleted. The carry captures it finds through the document's artifact_reviews rows, so in a
// removal it runs before the reviews' delete.
const deleteDocumentCaptureRows = `
	with document(id) as (
		select $1::uuid where $2 or not exists (select 1 from artifacts a where a.id = $1::uuid)
	), reviews(id) as (
		select r.id from artifact_reviews r join document d on r.artifact_id = d.id
	), sources as (
		delete from artifact_version_sources x using document d where x.artifact_id = d.id returning 1
	), classifications as (
		delete from version_source_classifications x using document d where x.artifact_id = d.id returning 1
	), inputs as (
		delete from decision_keep_inputs x using document d where x.artifact_id = d.id returning 1
	), owed as (
		delete from decision_keep_owed x using document d where x.artifact_id = d.id returning 1
	), captures as (
		delete from artifact_review_capture x using reviews r where x.review_id = r.id returning 1
	), witnesses as (
		delete from artifact_review_carry_witness x using reviews r where x.review_id = r.id returning 1
	), updates as (
		delete from capture_retention_doc_updates x using document d where x.artifact_id = d.id returning 1
	), snapshots as (
		delete from capture_retention_doc_snapshots x using document d where x.artifact_id = d.id returning 1
	), keys as (
		delete from capture_retention_request_keys x using document d where x.artifact_id = d.id returning 1
	), attempts as (
		delete from capture_over_bound_attempts x using document d where x.artifact_id = d.id returning 1
	)
	select (select count(*) from sources) + (select count(*) from classifications) + (select count(*) from inputs)
		+ (select count(*) from owed) + (select count(*) from captures) + (select count(*) from witnesses)
		+ (select count(*) from updates) + (select count(*) from snapshots) + (select count(*) from keys)
		+ (select count(*) from attempts)`

// DeleteDocumentCaptureRows deletes, in q, the transaction that physically removes the document
// artifactID, every capture row and retention copy it holds (deleteDocumentCaptureRows), before
// that transaction deletes the document's reviews. The lifetime guards judge the deletes at the
// commit, which passes once the same transaction has removed their owners. It answers how many
// rows it deleted.
func DeleteDocumentCaptureRows(ctx context.Context, q Queryer, artifactID string) (int64, error) {
	var deleted int64
	if err := q.QueryRow(ctx, deleteDocumentCaptureRows, artifactID, true).Scan(&deleted); err != nil {
		return 0, fmt.Errorf("delete the capture rows of document %s: %w", artifactID, err)
	}
	return deleted, nil
}

// RetireRemovedDocumentCaptureRows deletes every capture row and retention copy of the document
// artifactID where its artifacts row is gone, with the statement DeleteDocumentCaptureRows runs:
// the rows a removal by a build that runs none of this code leaves behind. The carry captures of
// its reviews, whose rows went with the document, are RetireRemovedReviewCapture's.
func RetireRemovedDocumentCaptureRows(ctx context.Context, q Queryer, artifactID string) (int64, error) {
	var deleted int64
	if err := q.QueryRow(ctx, deleteDocumentCaptureRows, artifactID, false).Scan(&deleted); err != nil {
		return 0, fmt.Errorf("retire the capture rows of removed document %s: %w", artifactID, err)
	}
	return deleted, nil
}

// RetireRemovedReviewCapture deletes the carry capture and the witness of the review reviewID
// where its artifact_reviews row is gone, and answers how many rows it deleted.
func RetireRemovedReviewCapture(ctx context.Context, q Queryer, reviewID string) (int64, error) {
	var deleted int64
	if err := q.QueryRow(ctx, `
		with gone(id) as (
			select $1::uuid where not exists (select 1 from artifact_reviews r where r.id = $1::uuid)
		), captures as (
			delete from artifact_review_capture x using gone g where x.review_id = g.id returning 1
		), witnesses as (
			delete from artifact_review_carry_witness x using gone g where x.review_id = g.id returning 1
		)
		select (select count(*) from captures) + (select count(*) from witnesses)`, reviewID).Scan(&deleted); err != nil {
		return 0, fmt.Errorf("retire the carry capture of removed review %s: %w", reviewID, err)
	}
	return deleted, nil
}

// RetireSettledKeepOverBounds deletes the over-bound attempts of the Keeps of artifactID that no
// longer owe an input: a Keep that holds one, or whose row is gone, is owed nothing. It answers how
// many it deleted.
func RetireSettledKeepOverBounds(ctx context.Context, q Queryer, artifactID string) (int64, error) {
	var deleted int64
	if err := q.QueryRow(ctx, `
		with settled as (
			delete from capture_over_bound_attempts o
			where o.artifact_id = $1::uuid and o.unit_kind = 'keep'
				and (not exists (select 1 from decision_keeps k where k.artifact_id = o.artifact_id and k.block_id = o.unit_key)
					or exists (select 1 from decision_keep_inputs i where i.artifact_id = o.artifact_id and i.block_id = o.unit_key))
			returning 1
		)
		select count(*) from settled`, artifactID).Scan(&deleted); err != nil {
		return 0, fmt.Errorf("retire the settled over-bound attempts of %s: %w", artifactID, err)
	}
	return deleted, nil
}
