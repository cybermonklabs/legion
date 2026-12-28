package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/filetext"
)

// file_text (migrations 20261224024523 and 20261224024627) holds the file text of the latest
// version of each file an issue or a project owns: owed (pending) from the version's insert, by
// the trigger on artifact_versions, until an upload of this build or the extractor writes it, in
// state text or not_text. Every write of a result goes through WriteFileText, so a result is
// written only for the version the row still owes.

// WriteFileText writes the text test's result for version $2 of file $1: state $3, text or
// not_text, and the file text $4 in state text, null otherwise (FileTextColumns). It writes only a
// row that still owes that version, so a result read from an older version's bytes, written after
// the trigger moved the row to a newer one, writes nothing. An upload queues it after its
// version's insert, in the version's transaction (api's storeArtifact), and the extractor runs it
// after it has read a claimed version's bytes (ExtractFileTexts).
const WriteFileText = `
	update file_text set state = $3, text = $4, claimed_at = null
	 where artifact_id = $1 and number = $2 and state = 'pending'`

// FileTextColumns is WriteFileText's state and text for a file's bytes: text and its file text
// where they are a text file (filetext.Text), and not_text and no text where they are not.
func FileTextColumns(content []byte) (state string, text *string) {
	if text, isText := filetext.Text(content); isText {
		return "text", &text
	}
	return "not_text", nil
}

// FileObjectOpener opens the object a file store holds under the hash sha: its body, which the
// caller closes, and the length the store declares for it. api's RunFileTextExtractor makes one
// of the deployment's files.Store, or passes nil where none is configured. It is a function here
// rather than that store, so this package, which packages/envoy/infra builds as a module of its
// own, links none of the S3 and Cloud Storage clients that the file store's package does.
type FileObjectOpener func(ctx context.Context, sha string) (io.ReadCloser, int64, error)

// FileTextBatch is how many owed rows one batch of the fresh lane claims. A pass of the lane runs
// one batch after another until none of its rows is due (api's RunFileTextExtractor), so the size
// bounds a batch and not the rate. Each row is a read of its version's bytes, up to 25 MiB
// (files.MaxObjectSize), from the row or from the file store, one at a time, so 16 rows keep a
// batch to seconds and well inside the claim's minute even for files near that size.
const FileTextBatch = 16

// FileTextBacklogBatch is how many owed rows one batch of the backlog lane claims: one, since api's
// RunFileTextExtractor waits for the worker to write the item of the file it read and pauses by the
// size of its text before the next. A file's item costs the search items worker in proportion to
// its text, under the lock every search write waits for, and the files stored before migration
// 20261224024627 are thousands at once.
const FileTextBacklogBatch = 1

// FileTextLane is the owed rows of file_text one lane of the extractor claims, by when each became
// owed (owed_at, the database's now() of the version's insert): the rows owed at or after Since
// (the fresh lane), or, with Backlog, the rows owed before it (the backlog lane). api's
// RunFileTextExtractor runs both lanes at once, Since the moment its extractor started on the
// database's clock (FileTextLaneStart). So a version owed while it runs - one the release before
// this one inserted during a roll - is claimed and read by the fresh lane, and never waits behind
// the backlog lane's batches over the files stored before migration 20261224024627, each a read of
// the file store. The zero lane claims every owed row.
type FileTextLane struct {
	Since   time.Time
	Backlog bool
}

const fileTextClaimable = `state = 'pending' and (claimed_at is null or claimed_at < now() - interval '1 minute')`

const (
	claimFileTextsHead = `
	update file_text set claimed_at = now()
	 where artifact_id in (
	       select artifact_id from file_text
	        where ` + fileTextClaimable + `
	          and owed_at `
	claimFileTextsTail = ` $2
	        order by owed_at desc, artifact_id
	        limit $1
	          for update skip locked)
	returning artifact_id::text, number`
	claimFreshFileTextsQuery   = claimFileTextsHead + `>=` + claimFileTextsTail
	claimBacklogFileTextsQuery = claimFileTextsHead + `<` + claimFileTextsTail
)

const freshFileTextsDueQuery = `
	select extract(epoch from min(coalesce(claimed_at + interval '1 minute', now())) - now())::float8
	  from file_text where state = 'pending' and owed_at >= $1`

const backlogFileTextsDueQuery = `
	select extract(epoch from greatest(work.at, turn.next_at) - now())::float8
	  from file_text_backlog_turn turn
	 cross join lateral (
	       select case when exists (select from file_text_search_owed)
	                     or exists (select from file_text where ` + fileTextClaimable + ` and owed_at < $1)
	                   then now()
	                   else (select min(claimed_at) + interval '1 minute' from file_text where state = 'pending' and owed_at < $1)
	              end as at) work
	 where work.at is not null`

// FileTextDue answers how long it is until lane has a batch to run, 0 or less where it has one now,
// and false where it owes nothing: until the next claim on its rows ends, a stopped process's or a
// failed read's backoff, and for the backlog lane until its turn too. It writes nothing.
func (s *Store) FileTextDue(ctx context.Context, lane FileTextLane) (time.Duration, bool, error) {
	query := freshFileTextsDueQuery
	if lane.Backlog {
		query = backlogFileTextsDueQuery
	}
	var seconds *float64
	switch err := s.Pool.QueryRow(ctx, query, lane.Since).Scan(&seconds); {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("read when the owed file texts are due: %w", err)
	case seconds == nil:
		return 0, false, nil
	}
	return time.Duration(*seconds * float64(time.Second)), true, nil
}

// FileTextLaneStart reads the database's clock, which a lane's Since is measured by: owed_at is the
// database's now(), so a skew between this process's clock and the database's moves no row from
// one lane to the other.
func (s *Store) FileTextLaneStart(ctx context.Context) (time.Time, error) {
	var now time.Time
	if err := s.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("read the database's clock for the file text extractor's lanes: %w", err)
	}
	return now, nil
}

// fileVersionBytesQuery reads what serving a version reads of its bytes (api's serveFileVersion):
// the bytes the row holds, or the hash a file store holds them under and their size.
const fileVersionBytesQuery = `select content, sha256, size from artifact_versions where artifact_id = $1 and number = $2`

const fileTextFailedQuery = `
	update file_text
	   set failures = failures + 1,
	       claimed_at = now() + least(interval '1 minute' * power(2, least(failures, 11)), interval '1 day') - interval '1 minute'
	 where artifact_id = $1 and number = $2 and state = 'pending'
	returning failures`

const fileReadTimeout = 50 * time.Second

// fileTextClaim is one row a batch claimed: a file and the version it owes.
type fileTextClaim struct {
	artifactID string
	number     int
}

// FileTextBatchResult is what one batch of the extractor did (ExtractFileTexts).
type FileTextBatchResult struct {
	Claimed   int
	Wrote     []string
	Texts     []string
	TextBytes int64
}

// ExtractFileTexts runs one batch of lane of the file text extractor: it claims up to FileTextBatch
// owed rows of file_text on lane's side of its Since (FileTextLane), FileTextBacklogBatch for the
// backlog lane, and for each one reads its version's bytes as serving the version reads them -
// from the row where the row holds them, and otherwise from objects by the row's hash - applies
// the text test (filetext.Text, filetext.ReadText) and writes the result (WriteFileText), which
// writes nothing where the row has moved to a newer version since the claim. It answers what the
// batch claimed and wrote (FileTextBatchResult).
//
// No transaction is open, and no connection held, while it reads a file: the claim is a statement
// of its own, the read of the row's bytes another, and each write a third, and the read from the
// file store, bounded by fileReadTimeout, holds none. A row whose bytes it cannot read - no bytes
// in the row and no file store (objects nil) or no hash, an object missing from the store or of
// the wrong size, a failed read - stays owed, and after its nth failed read its claim keeps every
// batch from reading it again for 2^(n-1) minutes, at most a day (fileTextFailedQuery): its first
// failure is logged as an error, and each later one as a warning. A failure of the claim or of a
// write is the batch's, answered as its error.
func (s *Store) ExtractFileTexts(ctx context.Context, objects FileObjectOpener, lane FileTextLane) (FileTextBatchResult, error) {
	var result FileTextBatchResult
	claims, err := s.claimFileTexts(ctx, lane)
	if err != nil {
		return result, err
	}
	result.Claimed = len(claims)
	for _, claim := range claims {
		state, text, err := s.readFileText(ctx, objects, claim)
		if err != nil {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			var failures int
			switch err := s.Pool.QueryRow(ctx, fileTextFailedQuery, claim.artifactID, claim.number).Scan(&failures); {
			case errors.Is(err, pgx.ErrNoRows):
				// The row owes a newer version since the claim: this read's failure is moot.
				continue
			case err != nil:
				return result, fmt.Errorf("record the failed read of version %d of %s: %w", claim.number, claim.artifactID, err)
			}
			log := slog.Warn
			if failures <= 1 {
				log = slog.Error
			}
			log("dispatch: the file text extractor could not read a file version's bytes; it stays owed and is read again after its backoff",
				"artifact", claim.artifactID, "version", claim.number, "failures", failures, "error", err)
			continue
		}
		tag, err := s.Pool.Exec(ctx, WriteFileText, claim.artifactID, claim.number, state, text)
		if err != nil {
			return result, fmt.Errorf("write the file text of version %d of %s: %w", claim.number, claim.artifactID, err)
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		result.Wrote = append(result.Wrote, claim.artifactID)
		if text != nil {
			result.Texts = append(result.Texts, claim.artifactID)
			result.TextBytes += int64(len(*text))
		}
	}
	return result, nil
}

const queueOwedFileSearchItemQuery = `
	with taken as (
	  delete from file_text_search_owed
	   where artifact_id = (
	         select o.artifact_id from file_text_search_owed o left join file_text f using (artifact_id)
	          order by f.owed_at desc nulls last, o.artifact_id
	          limit 1
	            for update of o skip locked)
	  returning artifact_id),
	queued as (
	  insert into search_items_queue (kind, item_id) select 'document', artifact_id::text from taken)
	select t.artifact_id::text, coalesce(octet_length(f.text), 0)
	  from taken t left join file_text f on f.artifact_id = t.artifact_id`

// QueueOwedFileSearchItem queues the search item of one file of file_text_search_owed
// (OweFileSearchItemsMissing), the one whose latest version is the newest (file_text.owed_at), so a
// file uploaded during a roll never waits behind the files stored before it. It answers what one
// batch of the backlog lane answers for a file it reads: a FileTextBatchResult with the file in
// Wrote, in Texts where it still has text, and the bytes of its text in TextBytes, and Claimed 0.
// With no file owed it answers an empty result.
func (s *Store) QueueOwedFileSearchItem(ctx context.Context) (FileTextBatchResult, error) {
	var id string
	var size int64
	switch err := s.Pool.QueryRow(ctx, queueOwedFileSearchItemQuery).Scan(&id, &size); {
	case errors.Is(err, pgx.ErrNoRows):
		return FileTextBatchResult{}, nil
	case err != nil:
		return FileTextBatchResult{}, fmt.Errorf("queue the search item of a file whose text was written before its trigger: %w", err)
	}
	result := FileTextBatchResult{Wrote: []string{id}, TextBytes: size}
	if size > 0 {
		result.Texts = result.Wrote
	}
	return result, nil
}

const oweFileSearchItemsMissingQuery = `
	insert into file_text_search_owed (artifact_id)
	select f.artifact_id from file_text f
	 where f.state = 'text'
	   and not exists (select from search_items s where s.kind = 'document' and s.id = f.artifact_id::text)
	on conflict (artifact_id) do nothing`

// OweFileSearchItemsMissing owes the backlog lane the item of every file in state text that the
// search table lacks, and answers how many it owed. Those are the files whose text was written
// before migration 20261227205657's trigger, and the files whose item a release before this one
// deleted: its search items worker reads no file, so during a roll it deletes the item of a file
// whose queue row it takes, which the trigger does not queue again. api's RunFileTextExtractor runs
// it at its start and after each change of the live processes, once none of another build serves. A
// file whose queue row is still to be written is owed too, which costs one more write of its item
// and nothing wrong.
func (s *Store) OweFileSearchItemsMissing(ctx context.Context) (int64, error) {
	tag, err := s.Pool.Exec(ctx, oweFileSearchItemsMissingQuery)
	if err != nil {
		return 0, fmt.Errorf("owe the search items of the text files the search table lacks: %w", err)
	}
	return tag.RowsAffected(), nil
}

// FileTextBacklogTurnHold is how far ahead TakeFileTextBacklogTurn sets the shared turn while the
// lane that took it runs its batch: longer than a batch of one file can take (fileReadTimeout, the
// claim and the write), so no other process's lane runs beside it, and short enough that a turn a
// stopped process held comes back within minutes.
const FileTextBacklogTurnHold = 2 * time.Minute

// FileTextBacklogTurn is a turn a backlog lane took (TakeFileTextBacklogTurn): the time its hold
// ends, which its end matches (EndFileTextBacklogTurn).
type FileTextBacklogTurn struct {
	heldUntil time.Time
}

const takeFileTextBacklogTurnQuery = `
	update file_text_backlog_turn set next_at = now() + make_interval(secs => $1)
	 where next_at <= now()
	returning next_at`

// TakeFileTextBacklogTurn takes the turn the backlog lanes of every process share
// (file_text_backlog_turn, migration 20261227205657) where its time has come, setting it
// FileTextBacklogTurnHold ahead, and answers the turn and whether it took it. A lane that took it
// runs one batch and then ends it (EndFileTextBacklogTurn). So two app pods' backlog lanes run their
// batches one after another, paced together, as one process's does. A lane takes the turn only once
// FileTextDue has answered that it has work, so a lane with nothing to do writes nothing.
func (s *Store) TakeFileTextBacklogTurn(ctx context.Context) (FileTextBacklogTurn, bool, error) {
	var turn FileTextBacklogTurn
	switch err := s.Pool.QueryRow(ctx, takeFileTextBacklogTurnQuery, FileTextBacklogTurnHold.Seconds()).Scan(&turn.heldUntil); {
	case errors.Is(err, pgx.ErrNoRows):
		return FileTextBacklogTurn{}, false, nil
	case err != nil:
		return FileTextBacklogTurn{}, false, fmt.Errorf("take the file text backlog's turn: %w", err)
	}
	return turn, true, nil
}

// EndFileTextBacklogTurn ends turn, so the next turn comes pause from now: the pause the batch's
// text gives (api's fileTextBacklogPausePerMiB), or none. It writes nothing where turn's hold has
// passed and another lane has taken the turn since, so it never shortens that lane's hold.
func (s *Store) EndFileTextBacklogTurn(ctx context.Context, turn FileTextBacklogTurn, pause time.Duration) error {
	if _, err := s.Pool.Exec(ctx, `
		update file_text_backlog_turn set next_at = now() + make_interval(secs => $1)
		 where next_at = $2`, pause.Seconds(), turn.heldUntil); err != nil {
		return fmt.Errorf("end the file text backlog's turn: %w", err)
	}
	return nil
}

func (s *Store) claimFileTexts(ctx context.Context, lane FileTextLane) ([]fileTextClaim, error) {
	query, limit := claimFreshFileTextsQuery, FileTextBatch
	if lane.Backlog {
		query, limit = claimBacklogFileTextsQuery, FileTextBacklogBatch
	}
	rows, err := s.Pool.Query(ctx, query, limit, lane.Since)
	if err != nil {
		return nil, fmt.Errorf("claim the owed file texts: %w", err)
	}
	defer rows.Close()
	var claims []fileTextClaim
	for rows.Next() {
		var claim fileTextClaim
		if err := rows.Scan(&claim.artifactID, &claim.number); err != nil {
			return nil, fmt.Errorf("read a claimed file text: %w", err)
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim the owed file texts: %w", err)
	}
	return claims, nil
}

// errNoFileBytes is a version whose row holds no bytes where no file store can serve them: none
// is configured, or the row names no hash to read the object by (api's bytelessVersionRefusal).
var errNoFileBytes = errors.New("the version's row holds no bytes and names no object a file store holds")

// readFileText reads claim's version's bytes and answers WriteFileText's state and text for them.
func (s *Store) readFileText(ctx context.Context, objects FileObjectOpener, claim fileTextClaim) (string, *string, error) {
	var content []byte
	var sha *string
	var size *int64
	if err := s.Pool.QueryRow(ctx, fileVersionBytesQuery, claim.artifactID, claim.number).Scan(&content, &sha, &size); err != nil {
		return "", nil, fmt.Errorf("read the version's row: %w", err)
	}
	if content != nil {
		state, text := FileTextColumns(content)
		return state, text, nil
	}
	if objects == nil || sha == nil {
		return "", nil, errNoFileBytes
	}
	readCtx, cancel := context.WithTimeout(ctx, fileReadTimeout)
	defer cancel()
	body, objectSize, err := objects(readCtx, *sha)
	if err != nil {
		return "", nil, fmt.Errorf("open the object %s: %w", *sha, err)
	}
	defer body.Close()
	// An object of another length than the row records is not the file, as serving it refuses it.
	if size != nil && objectSize != *size {
		return "", nil, fmt.Errorf("the object %s is %d bytes and the row records %d", *sha, objectSize, *size)
	}
	text, isText, err := filetext.ReadText(body, objectSize)
	if err != nil {
		return "", nil, fmt.Errorf("read the object %s: %w", *sha, err)
	}
	if !isText {
		return "not_text", nil, nil
	}
	return "text", &text, nil
}
