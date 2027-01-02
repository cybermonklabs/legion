package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
)

// FilePiecesOwedChannel is the channel that the trigger file_text_pieces_owe notifies when a file owes its pieces. A text
// that the file text extractor writes appends no event, so no wake of the event log is sure to follow it.
const FilePiecesOwedChannel = "dispatch_file_pieces_owed"

const (
	filePiecesClaimHold = `interval '1 minute'`
	filePiecesClaimable = `(claimed_at is null or claimed_at < now() - ` + filePiecesClaimHold + `)`

	filePiecesWriteTimeout = 50 * time.Second
)

const freshFilePiecesDueQuery = `
	select extract(epoch from min(coalesce(claimed_at + ` + filePiecesClaimHold + `, now())) - now())::float8
	  from file_text_pieces_owed where not stored_before`

// FreshFilePiecesDue answers how long it is until a file whose text was written since migration 20270102041116 can have
// its pieces written, 0 or less where one can now, and false where none owes them.
func (s *Store) FreshFilePiecesDue(ctx context.Context) (time.Duration, bool, error) {
	var seconds *float64
	if err := s.Pool.QueryRow(ctx, freshFilePiecesDueQuery).Scan(&seconds); err != nil {
		return 0, false, fmt.Errorf("read when the next file owes its pieces: %w", err)
	}
	if seconds == nil {
		return 0, false, nil
	}
	return secondsOf(*seconds), true, nil
}

func secondsOf(seconds float64) time.Duration { return time.Duration(seconds * float64(time.Second)) }

// WriteFreshFilePieces writes the pieces of the newest file that owes them since migration 20270102041116, and answers
// whether there was one. Any number of processes can run it at once.
func (s *Store) WriteFreshFilePieces(ctx context.Context) (bool, error) {
	return s.writeNewestFilePieces(ctx, false)
}

const claimFilePiecesQuery = `
	update file_text_pieces_owed set claimed_at = now()
	 where artifact_id = (
	       select artifact_id from file_text_pieces_owed
	        where stored_before = $1 and ` + filePiecesClaimable + `
	        order by owed_at desc, artifact_id
	        limit 1
	          for update skip locked)
	returning artifact_id::text, owed_at`

const filePiecesFailedQuery = `
	update file_text_pieces_owed
	   set failures = failures + 1,
	       claimed_at = now() + least(interval '1 minute' * power(2, least(failures, 11)), interval '1 day') - ` + filePiecesClaimHold + `
	 where artifact_id = $1 and owed_at = $2
	returning failures`

type filePiecesClaim struct {
	artifactID string
	owedAt     time.Time
}

func (s *Store) claimFilePieces(ctx context.Context, storedBefore bool) (claim filePiecesClaim, claimed bool, err error) {
	switch err := s.Pool.QueryRow(ctx, claimFilePiecesQuery, storedBefore).Scan(&claim.artifactID, &claim.owedAt); {
	case errors.Is(err, pgx.ErrNoRows):
		return filePiecesClaim{}, false, nil
	case err != nil:
		return filePiecesClaim{}, false, fmt.Errorf("claim a file that owes its pieces: %w", err)
	}
	return claim, true, nil
}

func (s *Store) writeNewestFilePieces(ctx context.Context, storedBefore bool) (claimed bool, err error) {
	claim, claimed, err := s.claimFilePieces(ctx, storedBefore)
	if err != nil || !claimed {
		return false, err
	}
	writeErr := s.writeFilePieces(ctx, claim)
	if writeErr == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	var failures int
	switch err := s.Pool.QueryRow(ctx, filePiecesFailedQuery, claim.artifactID, claim.owedAt).Scan(&failures); {
	case errors.Is(err, pgx.ErrNoRows):
		return true, nil
	case err != nil:
		return true, errors.Join(writeErr, fmt.Errorf("record that the pieces of %s were not written: %w", claim.artifactID, err))
	}
	log := slog.Warn
	if failures == 1 {
		log = slog.Error
	}
	log("dispatch: the pieces of a long file could not be written; they stay owed and are written again after a backoff",
		"artifact", claim.artifactID, "failures", failures, "error", writeErr)
	return true, nil
}

var insertFilePiecesQuery = `
	with piece as materialized (
	     select p.*, ` + FilePieceWordsSQL(`p.text`) + ` as words
	       from unnest($3::integer[], $4::integer[], $5::boolean[], $6::text[])
	            with ordinality p (first_character, characters, in_first_part, text, place)
	), file as materialized (select ` + fmt.Sprintf(`nextval('file_text_pieces_files') / %d`, filePieceSegmentFiles) + ` as segment
	), part as materialized (
	     select p.in_first_part, min(p.place) as place, array_agg(distinct ` + FilePartWordSQL(`file.segment`, `w.word`) + `) as words
	       from file cross join piece p cross join unnest(p.words) as w(word) group by p.in_first_part
	)
	insert into file_text_pieces (artifact_id, number, piece, first_character, characters, in_first_part, words, part_words)
	select $1, $2, piece.place, piece.first_character, piece.characters, piece.in_first_part, piece.words, part.words
	  from piece left join part on part.place = piece.place`

var errNewerFileText = errors.New("the file has a newer text")

func (s *Store) writeFilePieces(ctx context.Context, claim filePiecesClaim) error {
	ctx, cancel := context.WithTimeout(ctx, filePiecesWriteTimeout)
	defer cancel()
	var number int
	var text *string
	if err := s.Pool.QueryRow(ctx, `select number, text from file_text where artifact_id = $1`, claim.artifactID).Scan(&number, &text); err != nil {
		return fmt.Errorf("read the file text: %w", err)
	}
	var first, characters []int32
	var inFirstPart []bool
	var texts []string
	if text != nil {
		for _, piece := range filetext.Pieces(*text) {
			first, characters = append(first, int32(piece.First)), append(characters, int32(piece.Characters))
			inFirstPart, texts = append(inFirstPart, piece.InFirstPart), append(texts, piece.Text)
		}
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from file_text_pieces where artifact_id = $1`, claim.artifactID); err != nil {
			return fmt.Errorf("delete the older pieces: %w", err)
		}
		if len(texts) > 0 {
			if _, err := tx.Exec(ctx, insertFilePiecesQuery, claim.artifactID, number, first, characters, inFirstPart, texts); err != nil {
				return fmt.Errorf("insert the pieces: %w", err)
			}
		}
		ended, err := tx.Exec(ctx, `delete from file_text_pieces_owed where artifact_id = $1 and owed_at = $2`, claim.artifactID, claim.owedAt)
		if err != nil {
			return fmt.Errorf("end the owing of the pieces: %w", err)
		}
		if ended.RowsAffected() == 0 {
			return errNewerFileText
		}
		return nil
	})
	if errors.Is(err, errNewerFileText) {
		return nil
	}
	return err
}

const oweFilePiecesOfStoredFilesQuery = `
	with looked as (update file_text_pieces_fill set stored_files_owed = true where not stored_files_owed)
	insert into file_text_pieces_owed (artifact_id, owed_at, stored_before)
	select f.artifact_id, f.owed_at, true from file_text f
	 where f.state = 'text' and octet_length(f.text) > $1
	   and not exists (select from file_text_pieces p where p.artifact_id = f.artifact_id and p.number = f.number)
	on conflict (artifact_id) do nothing`

// OweFilePiecesOfStoredFiles owes the fill the pieces of each long file that has none of its newest text, and answers how
// many it owed. Those are the files whose text was written before migration 20270102041116 made the trigger that owes
// every later one. Until it has run once, nothing says which files those are, so the list of long files counts as filling.
func (s *Store) OweFilePiecesOfStoredFiles(ctx context.Context) (int64, error) {
	owed, err := s.Pool.Exec(ctx, oweFilePiecesOfStoredFilesQuery, filetext.FirstPart)
	if err != nil {
		return 0, fmt.Errorf("owe the pieces of the long files stored before: %w", err)
	}
	return owed.RowsAffected(), nil
}

// StoredFilePiecesLeft counts the files whose pieces the fill still has to write.
func (s *Store) StoredFilePiecesLeft(ctx context.Context) (int64, error) {
	var left int64
	if err := s.Pool.QueryRow(ctx, `select count(*) from file_text_pieces_owed where stored_before`).Scan(&left); err != nil {
		return 0, fmt.Errorf("count the files that the fill of the pieces has left: %w", err)
	}
	return left, nil
}

// FilePiecesFill is where the fill of the long files stored before stands. Owes says whether a file is left, Paused
// whether an operator holds the fill, WaitsFor what the last turn waited for, if anything, and Due how long it is until
// the next turn of any process.
type FilePiecesFill struct {
	Owes, Paused bool
	WaitsFor     string
	Due          time.Duration
}

const filePiecesFillQuery = `
	select fill.paused, coalesce(fill.waits_for, ''), extract(epoch from greatest(fill.next_at, owed.at) - now())::float8
	  from file_text_pieces_fill fill
	 cross join lateral (
	       select case when exists (select from file_text_pieces_owed where stored_before and ` + filePiecesClaimable + `)
	                   then now()
	                   else (select min(claimed_at) + ` + filePiecesClaimHold + ` from file_text_pieces_owed where stored_before)
	              end as at) owed
	 where owed.at is not null`

// ReadFilePiecesFill reads where the fill stands. It writes nothing.
func (s *Store) ReadFilePiecesFill(ctx context.Context) (FilePiecesFill, error) {
	fill := FilePiecesFill{Owes: true}
	var due float64
	switch err := s.Pool.QueryRow(ctx, filePiecesFillQuery).Scan(&fill.Paused, &fill.WaitsFor, &due); {
	case errors.Is(err, pgx.ErrNoRows):
		return FilePiecesFill{}, nil
	case err != nil:
		return FilePiecesFill{}, fmt.Errorf("read where the fill of the long files' pieces stands: %w", err)
	}
	fill.Due = secondsOf(due)
	return fill, nil
}

const (
	filePiecesTurnHold    = 2 * time.Minute
	filePiecesTurnEndWait = 5 * time.Second
	filePiecesIdleTurn    = time.Second
	filePiecesWaitLook    = 10 * time.Second
)

const takeFilePiecesTurnQuery = `
	update file_text_pieces_fill set next_at = now() + make_interval(secs => $1)
	 where not paused and next_at <= now()
	returning next_at, duty, wal_bytes_per_second, pg_current_wal_insert_lsn()::text,
	          case when (select max(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)) from pg_replication_slots
	                      where slot_type = 'physical' and restart_lsn is not null) > replica_behind_bytes
	               then 'a read replica that is more than ' || pg_size_pretty(replica_behind_bytes) || ' behind'
	               when $2 and exists (select from file_text_search_owed)
	               then 'the fill of the search results, which still has stored files to take in' end`

// RunFilePiecesFillTurn writes the pieces of the newest file that the fill owes, in the turn that all processes share
// (file_text_pieces_fill.next_at): it does nothing while another process has the turn, the last turn's rest has not passed
// or the fill is paused. It reads the operator's settings at each turn, and rests after it as duty.FillPacing says for the
// file's time and the write-ahead log that the whole cluster wrote meanwhile. While a physical replication slot is further
// behind than replica_behind_bytes, or the server takes the files stored before into the search results
// (OweFileSearchItemsMissing), it writes no file, and says so in waits_for. Only a server with FileSearchAll takes them in,
// so with every other value it does not wait for those that are still owed.
//
// The turn is held for longer than one file can take, so a process that stops in its turn keeps the others out for two
// minutes at most.
func (s *Store) RunFilePiecesFillTurn(ctx context.Context) error {
	var heldUntil time.Time
	var pace duty.FillPacing
	var walStart string
	var waitsFor *string
	switch err := s.Pool.QueryRow(ctx, takeFilePiecesTurnQuery, filePiecesTurnHold.Seconds(), s.FileSearch == FileSearchAll).
		Scan(&heldUntil, &pace.Duty, &pace.WALBytesPerSecond, &walStart, &waitsFor); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("take the turn of the fill of the long files' pieces: %w", err)
	}
	rest := filePiecesWaitLook
	var err error
	if waitsFor == nil {
		rest, err = s.fillFilePieces(ctx, pace, walStart)
	}
	endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), filePiecesTurnEndWait)
	defer cancel()
	if _, endErr := s.Pool.Exec(endCtx, `
		update file_text_pieces_fill set next_at = now() + make_interval(secs => $1), waits_for = $2
		 where next_at = $3`, rest.Seconds(), waitsFor, heldUntil); endErr != nil {
		err = errors.Join(err, fmt.Errorf("end the turn of the fill of the long files' pieces: %w", endErr))
	}
	return err
}

func (s *Store) fillFilePieces(ctx context.Context, pace duty.FillPacing, walStart string) (rest time.Duration, err error) {
	began := s.clk().Now()
	claimed, err := s.writeNewestFilePieces(ctx, true)
	if err != nil || !claimed {
		return filePiecesIdleTurn, err
	}
	elapsed := s.clk().Now().Sub(began)
	var walBytes int64
	if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, walStart).Scan(&walBytes); err != nil {
		return filePiecesIdleTurn, fmt.Errorf("read the write-ahead log after the pieces of a file: %w", err)
	}
	return pace.Pause(elapsed, walBytes), nil
}
