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

// FileSearch says which files have their file text in the search table. It decides nothing about
// file_text, which holds every file's text at each value.
type FileSearch int

const (
	// FileSearchOff writes no file's search item, and deletes the item of a file whose queue row
	// the search items worker takes: the worker takes a file's queue row as that of an item that is
	// gone, so no path to search_items needs a test of its own. A search leaves out the files whose
	// items are still there.
	FileSearchOff FileSearch = iota
	// FileSearchUploads writes the item of a file whose queue row the search items worker takes, as
	// the write of a file's text queues it, and owes no item of the files stored before.
	FileSearchUploads
	// FileSearchAll also owes the item of each text file that the search table lacks
	// (OweFileSearchItemsMissing).
	FileSearchAll
)

// WriteFileText writes the text test's result for version $2 of file $1: state $3, text or
// not_text, and the file text $4 in state text, null otherwise (FileTextColumns). It writes only a
// row that still owes that version, so a result read from an older version's bytes, written after
// the trigger moved the row to a newer one, writes nothing. An upload queues it after its
// version's insert, in the version's transaction (core's storeArtifact), and the extractor runs it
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

// SearchedFileText is the SQL of the part of a file text that a search reads, in brackets: its first
// filetext.SearchLimit bytes, cut back to the end of the last whole character, and a text of no more
// bytes whole. text is the SQL of the stored text, such as f.text, which the answer names several
// times. The file's search item, the snippet of its hit and the test for an exact number all read the
// text through it, so a hit shows nothing that the search did not read.
func SearchedFileText(text string) string {
	return fmt.Sprintf(`(case when octet_length(%[1]s) <= %[2]d then %[1]s
	      else (select convert_from(substring(head.bytes for %[2]d - case
	              when get_byte(head.bytes, %[2]d) & 192 <> 128 then 0
	              when get_byte(head.bytes, %[2]d - 1) & 192 <> 128 then 1
	              when get_byte(head.bytes, %[2]d - 2) & 192 <> 128 then 2
	              else 3 end), 'UTF8')
	         from (select convert_to(left(%[1]s, %[2]d + 1), 'UTF8') as bytes offset 0) head) end)`, text, filetext.SearchLimit)
}

// FileTextIsCut is the SQL of whether a search reads only the first part of a file text, so that an
// ask there can be open at its end.
func FileTextIsCut(text string) string {
	return fmt.Sprintf("octet_length(%s) > %d", text, filetext.SearchLimit)
}

// FileObjectOpener opens the object a file store holds under the hash sha: its body, which the
// caller closes, and the length the store declares for it. documents.RunFileTextExtractor makes one
// of the deployment's files.Store, or passes nil where none is configured. It is a function here
// rather than that store, so this package, which packages/envoy/infra builds as a module of its
// own, links none of the S3 and Cloud Storage clients that the file store's package does.
type FileObjectOpener func(ctx context.Context, sha string) (io.ReadCloser, int64, error)

const (
	fileTextBatch        = 16
	fileTextBacklogBatch = 1
)

// FileTextLane is the owed rows of file_text one lane of the extractor claims, by when each became
// owed (owed_at, the database's now() of the version's insert): the rows owed at or after Since
// (the fresh lane), or, with Backlog, the rows owed before it (the backlog lane).
// documents.RunFileTextExtractor runs both lanes at once, Since the moment its extractor started on the
// database's clock (FileTextLaneStart). So a version owed while it runs - one the release before
// this one inserted during a roll - is claimed and read by the fresh lane, and never waits behind
// the backlog lane's batches over the files stored before migration 20261224024627, each a read of
// the file store. The zero lane claims every owed row.
type FileTextLane struct {
	Since   time.Time
	Backlog bool
}

const (
	fileTextClaimHold = `interval '1 minute'`
	fileTextClaimable = `state = 'pending' and (claimed_at is null or claimed_at < now() - ` + fileTextClaimHold + `)`
)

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
	select extract(epoch from min(coalesce(claimed_at + ` + fileTextClaimHold + `, now())) - now())::float8
	  from file_text where state = 'pending' and owed_at >= $1`

const backlogFileTextsDueQuery = `
	select extract(epoch from greatest(work.at, turn.next_at) - now())::float8
	  from file_text_backlog_turn turn
	 cross join lateral (
	       select case when $2 and exists (select from file_text_search_owed)
	                     or exists (select from file_text where ` + fileTextClaimable + ` and owed_at < $1)
	                   then now()
	                   else (select min(claimed_at) + ` + fileTextClaimHold + ` from file_text where state = 'pending' and owed_at < $1)
	              end as at) work
	 where work.at is not null`

// FileTextDue answers how long it is until lane has a batch to run, 0 or less where it has one now,
// and false where it owes nothing: until the next claim on its rows ends, a stopped process's or a
// failed read's backoff, and for the backlog lane until its turn too. A file owed its search item
// counts only with FileSearchAll. It writes nothing.
func (s *Store) FileTextDue(ctx context.Context, lane FileTextLane) (time.Duration, bool, error) {
	query, asked := freshFileTextsDueQuery, []any{lane.Since}
	if lane.Backlog {
		query, asked = backlogFileTextsDueQuery, append(asked, s.FileSearch == FileSearchAll)
	}
	var seconds *float64
	switch err := s.Pool.QueryRow(ctx, query, asked...).Scan(&seconds); {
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
	       claimed_at = now() + least(interval '1 minute' * power(2, least(failures, 11)), interval '1 day') - ` + fileTextClaimHold + `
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

// ExtractFileTexts runs one batch of lane of the file text extractor: it claims up to 16 owed rows of
// file_text on lane's side of its Since (FileTextLane), and one for the backlog lane, whose turn
// pauses by what a search reads of that file's text (RunFileTextBacklogTurn). It reads one file at
// a time, up to 25 MiB each (files.MaxObjectSize), so 16 keep a batch well inside the claim's
// minute. For each row it reads the version's bytes as serving the version reads them - from the
// row where the row holds them, and otherwise from objects by the row's hash - applies the text
// test (filetext.Text, filetext.ReadText) and writes the result (WriteFileText), which writes
// nothing where the row has moved to a newer version since the claim. It answers what the batch
// claimed and wrote (FileTextBatchResult).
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
			result.TextBytes += int64(min(len(*text), filetext.SearchLimit))
		}
	}
	return result, nil
}

const (
	fileTextBacklogTurnFiles = 100
	fileTextBacklogTurnBytes = 1 << 20
)

var queueOwedFileSearchItemsQuery = fmt.Sprintf(`
	with newest as materialized (
	  select o.artifact_id, f.owed_at, least(coalesce(octet_length(f.text), 0), %[1]d) as bytes
	    from file_text_search_owed o left join file_text f using (artifact_id)
	   order by f.owed_at desc nulls last, o.artifact_id
	   limit %[2]d
	     for update of o skip locked),
	summed as (
	  select *, sum(bytes) over (order by owed_at desc nulls last, artifact_id) as through from newest),
	taken as (
	  delete from file_text_search_owed o using summed s
	   where o.artifact_id = s.artifact_id and s.through <= %[3]d
	  returning s.*),
	queued as (
	  insert into search_items_queue (kind, item_id)
	  select 'document', artifact_id::text from taken order by owed_at desc nulls last, artifact_id)
	select artifact_id::text, bytes from taken order by owed_at desc nulls last, artifact_id`,
	filetext.SearchLimit, fileTextBacklogTurnFiles, fileTextBacklogTurnBytes)

func (s *Store) queueOwedFileSearchItems(ctx context.Context) (FileTextBatchResult, error) {
	var result FileTextBatchResult
	rows, err := s.Pool.Query(ctx, queueOwedFileSearchItemsQuery)
	if err != nil {
		return FileTextBatchResult{}, fmt.Errorf("queue the items of files owed their search items: %w", err)
	}
	var id string
	var size int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &size}, func() error {
		result.Wrote = append(result.Wrote, id)
		if size > 0 {
			result.Texts = append(result.Texts, id)
			result.TextBytes += size
		}
		return nil
	}); err != nil {
		return FileTextBatchResult{}, fmt.Errorf("queue the items of files owed their search items: %w", err)
	}
	return result, nil
}

// kept for one release: file-search-roll-repair
const oweFileSearchItemsMissingQuery = `
	insert into file_text_search_owed (artifact_id)
	select f.artifact_id from file_text f
	 where f.state = 'text'
	   and not exists (select from search_items s where s.kind = 'document' and s.id = f.artifact_id::text)
	on conflict (artifact_id) do nothing`

// OweFileSearchItemsMissing owes the backlog lane, with FileSearchAll alone, the item of every file
// in state text that the search table lacks, and answers how many it owed. Those are the files whose
// text was written before migration 20261229151922's trigger, the files that a process with another
// FileSearch left out, and the files whose item a release before this one deleted: its search items
// worker reads no file, so during a roll it deletes the item of a file whose queue row it takes,
// which the trigger does not queue again. documents.RunFileTextExtractor runs it at its start and after
// each change of the live processes, once none of another build serves. A file whose queue row is
// still to be written is owed too, which costs one more write of its item and nothing wrong.
// kept for one release: file-search-roll-repair
func (s *Store) OweFileSearchItemsMissing(ctx context.Context) (int64, error) {
	if s.FileSearch != FileSearchAll {
		return 0, nil
	}
	tag, err := s.Pool.Exec(ctx, oweFileSearchItemsMissingQuery)
	if err != nil {
		return 0, fmt.Errorf("owe the search items of the text files the search table lacks: %w", err)
	}
	return tag.RowsAffected(), nil
}

const (
	fileTextBacklogTurnHold       = 2 * time.Minute
	fileTextBacklogTurnEndWait    = 5 * time.Second
	fileTextBacklogBytesPerSecond = 250_000
)

// RunFileTextBacklogTurn runs one batch of the backlog lane in the turn that the backlog lanes of
// every process share (file_text_backlog_turn, migration 20261229151922): it takes the turn where its
// time has come, runs the batch, and ends the turn. It answers what the batch did, and an empty
// result where another lane holds the turn or its pause has not passed. So two app pods' lanes run
// their batches one after another, paced together, as one process's does. A lane calls it only once
// FileTextDue has answered that it has work, so a lane with nothing to do writes nothing.
//
// With FileSearchAll the batch queues the search items of files of file_text_search_owed, those whose
// latest versions are the newest (file_text.owed_at), so a file uploaded during a roll never waits
// behind the files stored before it. It takes at most 100, and no more than hold 1 MiB of text that a
// search reads (SearchedFileText). Where none is owed, and with every other FileSearch, it reads one
// file owed before since (ExtractFileTexts, which opens a file with objects). For queued items it
// answers the files in Wrote, those that still have text in Texts, the bytes of their text that a
// search reads in TextBytes, and Claimed 0.
//
// Taking the turn holds it for two minutes, longer than a batch of one file can take
// (fileReadTimeout, the claim and the write), so no other process's lane runs beside it, and a turn
// that a stopped process held comes back within minutes. Its end closes the turn for a second for each
// 250,000 bytes of TextBytes, and writes nothing where the hold has passed and another lane has taken
// the turn since. pg_textsearch takes files no faster beside other writes: at 1.4 million characters a
// second a new comment waited two minutes for its search item.
func (s *Store) RunFileTextBacklogTurn(ctx context.Context, objects FileObjectOpener, since time.Time) (FileTextBatchResult, error) {
	heldUntil, took, err := s.takeFileTextBacklogTurn(ctx)
	if err != nil || !took {
		return FileTextBatchResult{}, err
	}
	var result FileTextBatchResult
	if s.FileSearch == FileSearchAll {
		result, err = s.queueOwedFileSearchItems(ctx)
	}
	if err == nil && len(result.Wrote) == 0 {
		result, err = s.ExtractFileTexts(ctx, objects, FileTextLane{Since: since, Backlog: true})
	}
	endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fileTextBacklogTurnEndWait)
	defer cancel()
	pause := time.Duration(result.TextBytes) * time.Second / fileTextBacklogBytesPerSecond
	if endErr := s.endFileTextBacklogTurn(endCtx, heldUntil, pause); err == nil {
		err = endErr
	}
	return result, err
}

const takeFileTextBacklogTurnQuery = `
	update file_text_backlog_turn set next_at = now() + make_interval(secs => $1)
	 where next_at <= now()
	returning next_at`

func (s *Store) takeFileTextBacklogTurn(ctx context.Context) (heldUntil time.Time, took bool, err error) {
	switch err := s.Pool.QueryRow(ctx, takeFileTextBacklogTurnQuery, fileTextBacklogTurnHold.Seconds()).Scan(&heldUntil); {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, false, nil
	case err != nil:
		return time.Time{}, false, fmt.Errorf("take the file text backlog's turn: %w", err)
	}
	return heldUntil, true, nil
}

func (s *Store) endFileTextBacklogTurn(ctx context.Context, heldUntil time.Time, pause time.Duration) error {
	if _, err := s.Pool.Exec(ctx, `
		update file_text_backlog_turn set next_at = now() + make_interval(secs => $1)
		 where next_at = $2`, pause.Seconds(), heldUntil); err != nil {
		return fmt.Errorf("end the file text backlog's turn: %w", err)
	}
	return nil
}

func (s *Store) claimFileTexts(ctx context.Context, lane FileTextLane) ([]fileTextClaim, error) {
	query, limit := claimFreshFileTextsQuery, fileTextBatch
	if lane.Backlog {
		query, limit = claimBacklogFileTextsQuery, fileTextBacklogBatch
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
// is configured, or the row names no hash to read the object by (api's BytelessVersionRefusal).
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
