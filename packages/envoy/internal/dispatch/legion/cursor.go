package legion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const holdAtLeast = time.Second

const stateMaxHolds = 10

type owedRead struct {
	setting         Settings
	reason          string
	joined          []string
	clears          []string
	store           string
	triggerSequence int64
}

func owe(ctx context.Context, db Execer, project string, answer readAnswer, seq int64) error {
	if answer.owe == "" && answer.back == 0 && !answer.release {
		return nil
	}
	reasons := []string{}
	if answer.owe != "" {
		reasons = append(reasons, answer.owe)
	}
	var holder *int64
	if answer.hold {
		holder = &seq
	}
	var holds *int
	if answer.back > 0 {
		holds = &answer.holds
	}
	if _, err := db.Exec(ctx, `
		update legion_event_cursors
		set read_reasons = read_reasons || $2::text[],
			read_holder = case when $4::boolean then null else coalesce($3, read_holder) end,
			read_holds = case when $4::boolean then 0 else coalesce($5, read_holds) end
		where project = $1
	`, project, reasons, holder, answer.release, holds); err != nil {
		return fmt.Errorf("record the whole read %s owes: %w", project, err)
	}
	return nil
}

type cursor struct {
	exists            bool
	stateURL          string
	run               *string
	lastSeq           *int64
	readReasons       []string
	lastReadStartedAt *time.Time
	readHolder        *int64
	readHolds         int
	skippedStateIDs   []string
	skippedSeqs       []int64
	stateID           *string
	schemaVersion     *int64
	previousStateID   *string
	previousStateURL  *string
	foreignStateIDs   []string
	releasedHolders   []int64
	discoveredAt      *time.Time
	replayPosition    *stateStreamPosition
	replayFloor       *stateStreamPosition
}

const maxForeignStores = 8

const maxReleasedHolders = 8

const maxSkippedStores = maxForeignStores

func (c cursor) readOwed() bool {
	return len(c.readReasons) > 0
}

func (c cursor) readDueIn(now time.Time) time.Duration {
	if c.lastReadStartedAt == nil {
		return 0
	}
	return dueAfter(*c.lastReadStartedAt, now)
}

func dueAfter(started, now time.Time) time.Duration {
	return max(started.Add(ReadRetryAfter).Sub(now), 0)
}

type readInFlight struct {
	started time.Time
	pastCap int64
}

type readAnswer struct {
	read    bool
	reason  string
	joined  []string
	clears  []string
	store   string
	owe     string
	back    time.Duration
	hold    bool
	release bool
	holds   int
	later   time.Duration
}

func (a readAnswer) of(setting Settings) owedRead {
	return owedRead{setting: setting, reason: a.reason, joined: a.joined, clears: a.clears, store: a.store}
}

func (c cursor) readFor(reason string, now time.Time, seq int64, made bool, flight *readInFlight) readAnswer {
	dueIn := c.readDueIn(now)
	if flight != nil {
		dueIn = dueAfter(flight.started, now)
	}
	reads := dueIn == 0 && !made && (seq != 0 || c.readHolder == nil)
	switch {
	case reason == ReadReasonStart && reads:
		return readAnswer{read: true, reason: ReadReasonStart, joined: []string{ReadReasonStart}, clears: c.readReasons}
	case reason == "" && !c.readOwed():
		return readAnswer{}
	case reads:
		answer := readAnswer{read: true, reason: reason, joined: []string{reason}, clears: c.readReasons}
		if c.readOwed() {
			answer.reason, answer.joined = c.readReasons[0], c.readReasons
			if reason != "" && !slices.Contains(c.readReasons, reason) {
				answer.joined = append(slices.Clone(c.readReasons), reason)
			}
		}
		return answer
	}
	var answer readAnswer
	if reason != "" && !slices.Contains(c.readReasons, reason) {
		answer.owe = reason
	}
	back := min(max(dueIn, holdAtLeast), ReadRetryAfter)
	switch {
	case seq == 0:
		if reason == ReadReasonStart && c.readHolder == nil {
			answer.later = dueIn
		}
	case flight != nil && flight.pastCap == seq && !c.heldBy(seq):
		answer.back = back
		answer.hold, answer.holds = true, 1
	case c.readHolder != nil && *c.readHolder != seq:
	case c.readHolder != nil && c.readHolds >= stateMaxHolds:
		answer.release, answer.holds = true, c.readHolds
	default:
		answer.back = back
		answer.hold, answer.holds = c.readHolder == nil, c.readHolds+1
	}
	return answer
}

func (c cursor) follows(stateURL string) bool {
	return c.exists && c.stateURL == stateURL && (stateURL != "" || c.stateID != nil)
}

func (c cursor) forgets(stateID string) bool {
	if c.holdsStore(stateID) {
		return false
	}
	return c.isPrevious(stateID) || c.marks(stateID)
}

func (c cursor) drops(message stateMessage, stateURL string) bool {
	if stateURL == "" && c.stateID == nil {
		return false
	}
	return c.forgets(message.StateID) && !(message.boots() && c.follows(stateURL) && c.stateID != nil)
}

func (c cursor) finishesUnapplied(message stateMessage, stateURL string, seq int64) (finishes, dropped bool) {
	dropped = c.drops(message, stateURL)
	return dropped && !c.heldBy(seq), dropped
}

func (c cursor) marks(stateID string) bool {
	return slices.Contains(c.foreignStateIDs, stateID)
}

func (c cursor) holdsStore(stateID string) bool {
	return c.stateID != nil && *c.stateID == stateID
}

func (c cursor) isPrevious(stateID string) bool {
	return c.previousStateID != nil && *c.previousStateID == stateID
}

func (c cursor) marking(stateID string) []string {
	if c.holdsStore(stateID) || c.isPrevious(stateID) {
		return without(c.foreignStateIDs, stateID)
	}
	return marked(c.foreignStateIDs, stateID, maxForeignStores)
}

func (c cursor) releases(seq int64) bool {
	return seq != 0 && slices.Contains(c.releasedHolders, seq)
}

func (c cursor) heldBy(seq int64) bool {
	return seq != 0 && c.readHolder != nil && *c.readHolder == seq
}

func (c cursor) skippedAbove(stateID string, seq int64) bool {
	i := slices.Index(c.skippedStateIDs, stateID)
	return i >= 0 && c.skippedSeqs[i] > seq
}

func (c cursor) skippedElsewhere(left cursor) bool {
	return slices.ContainsFunc(c.skippedStateIDs, func(stateID string) bool {
		return !left.holdsStore(stateID) && !left.forgets(stateID)
	})
}

func with(reasons []string, more ...string) []string {
	out := slices.Clone(reasons)
	for _, reason := range more {
		if !slices.Contains(out, reason) {
			out = append(out, reason)
		}
	}
	return out
}

func (c cursor) skips(stateID string, seq int64) (stateIDs []string, seqs []int64) {
	stateIDs, seqs = make([]string, 0, len(c.skippedStateIDs)+1), make([]int64, 0, len(c.skippedSeqs)+1)
	for i, one := range c.skippedStateIDs {
		if one == stateID {
			seq = max(seq, c.skippedSeqs[i])
			continue
		}
		stateIDs, seqs = append(stateIDs, one), append(seqs, c.skippedSeqs[i])
	}
	stateIDs, seqs = append(stateIDs, stateID), append(seqs, seq)
	if n := len(stateIDs); n > maxSkippedStores {
		stateIDs, seqs = stateIDs[n-maxSkippedStores:], seqs[n-maxSkippedStores:]
	}
	return stateIDs, seqs
}

func marked[T comparable](values []T, value T, limit int) []T {
	kept := without(values, value)
	kept = append(kept, value)
	if n := len(kept); n > limit {
		kept = kept[n-limit:]
	}
	return kept
}

func without[T comparable](values []T, value T) []T {
	kept := make([]T, 0, len(values)+1)
	for _, one := range values {
		if one != value {
			kept = append(kept, one)
		}
	}
	return kept
}

func owedSince(reasons, clears []string) []string {
	left := slices.Clone(clears)
	since := []string{}
	for _, reason := range reasons {
		if index := slices.Index(left, reason); index >= 0 {
			left = slices.Delete(left, index, index+1)
			continue
		}
		since = append(since, reason)
	}
	return since
}

func emptyCursor() cursor {
	return cursor{readReasons: []string{}, foreignStateIDs: []string{}, releasedHolders: []int64{}, skippedStateIDs: []string{}, skippedSeqs: []int64{}}
}

const cursorColumns = `state_url, run, last_seq, read_reasons, last_read_started_at, read_holder, read_holds, state_id,
	schema_version, previous_state_id, previous_state_url, foreign_state_ids, released_holders, skipped_state_ids, skipped_seqs,
	discovered_at, replay_position, replay_floor`

const cursorQuery = "select " + cursorColumns + " from legion_event_cursors where project = $1"

const lockedCursorQuery = cursorQuery + " for update"

func scanCursor(row pgx.Row) (cursor, error) {
	current := cursor{exists: true}
	err := row.Scan(&current.stateURL, &current.run, &current.lastSeq, &current.readReasons, &current.lastReadStartedAt,
		&current.readHolder, &current.readHolds, &current.stateID, &current.schemaVersion, &current.previousStateID,
		&current.previousStateURL, &current.foreignStateIDs, &current.releasedHolders, &current.skippedStateIDs, &current.skippedSeqs,
		&current.discoveredAt, &current.replayPosition, &current.replayFloor)
	if errors.Is(err, pgx.ErrNoRows) {
		return emptyCursor(), nil
	}
	return current, err
}

func writeCursor(ctx context.Context, tx pgx.Tx, project string, c cursor) error {
	_, err := tx.Exec(ctx, `
		insert into legion_event_cursors (project, state_url, run, last_seq, read_reasons, last_read_started_at, read_holder,
			read_holds, state_id, schema_version, previous_state_id, previous_state_url, foreign_state_ids, released_holders,
			skipped_state_ids, skipped_seqs, discovered_at, replay_position, replay_floor)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
		on conflict (project) do update set
			state_url = excluded.state_url, run = excluded.run, last_seq = excluded.last_seq,
			read_reasons = excluded.read_reasons,
			last_read_started_at = greatest(legion_event_cursors.last_read_started_at, excluded.last_read_started_at),
			read_holder = excluded.read_holder, read_holds = excluded.read_holds, state_id = excluded.state_id,
			schema_version = excluded.schema_version, previous_state_id = excluded.previous_state_id,
			previous_state_url = excluded.previous_state_url, foreign_state_ids = excluded.foreign_state_ids,
			released_holders = excluded.released_holders, skipped_state_ids = excluded.skipped_state_ids,
			skipped_seqs = excluded.skipped_seqs, discovered_at = excluded.discovered_at,
			replay_position = excluded.replay_position, replay_floor = excluded.replay_floor
	`, project, c.stateURL, c.run, c.lastSeq, c.readReasons, c.lastReadStartedAt, c.readHolder, c.readHolds, c.stateID,
		c.schemaVersion, c.previousStateID, c.previousStateURL, c.foreignStateIDs, c.releasedHolders, c.skippedStateIDs,
		c.skippedSeqs, c.discoveredAt, c.replayPosition, c.replayFloor)
	return err
}

func endHold(ctx context.Context, tx pgx.Tx, project string, current cursor, seq int64, stateID string) (outcome, error) {
	if _, err := tx.Exec(ctx, `
		update legion_event_cursors set released_holders = $2, foreign_state_ids = $3 where project = $1
	`, project, without(current.releasedHolders, seq), current.marking(stateID)); err != nil {
		return outcomeDone, fmt.Errorf("end the hold of a state message of %s: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return outcomeDone, fmt.Errorf("commit the end of the hold of a state message of %s: %w", project, err)
	}
	return outcomeReleased, nil
}

func writeSkipped(ctx context.Context, tx pgx.Tx, project string, stateIDs []string, seqs []int64) error {
	if _, err := tx.Exec(ctx, `
		update legion_event_cursors set skipped_state_ids = $2, skipped_seqs = $3 where project = $1
	`, project, stateIDs, seqs); err != nil {
		return fmt.Errorf("record the state message of %s skipped past the cap: %w", project, err)
	}
	return nil
}

func writeReadStart(ctx context.Context, db duty.Writer, project string, started time.Time) error {
	if _, err := duty.ExecFenced(ctx, db, `
		insert into legion_event_cursors (project, state_url, last_read_started_at)
		select $1, '', $2
		where exists (select 1 from legion_settings where project = $1)
			or exists (select 1 from legion_event_cursors where project = $1)
		on conflict (project) do update set
			last_read_started_at = greatest(legion_event_cursors.last_read_started_at,
				excluded.last_read_started_at),
			skipped_state_ids = '{}', skipped_seqs = '{}'
	`, project, started); err != nil {
		return fmt.Errorf("record the start of a whole read of %s and empty the state messages it skipped past the cap: %w", project, err)
	}
	return nil
}

const deleteEventPartsQuery = `delete from legion_event_parts where project = $1`

func resetCursor(ctx context.Context, tx pgx.Tx, project, before, stateURL string) error {
	current, err := scanCursor(tx.QueryRow(ctx, lockedCursorQuery, project))
	if err != nil || !current.exists {
		return err
	}
	if before == stateURL || current.discoveredAt != nil {
		if before != stateURL {
			current.stateURL = stateURL
		}
		if !current.readOwed() && current.readHolder == nil {
			current.readReasons = with(current.readReasons, ReadReasonStart)
		}
		return writeCursor(ctx, tx, project, current)
	}
	if err := writeCursor(ctx, tx, project, current.reset(stateURL)); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, deleteEventPartsQuery, project)
	return err
}

func (c cursor) reset(stateURL string) cursor {
	next := emptyCursor()
	next.exists, next.lastReadStartedAt = true, c.lastReadStartedAt
	next.releasedHolders = c.releasedHolders
	if c.readHolder != nil {
		next.releasedHolders = marked(c.releasedHolders, *c.readHolder, maxReleasedHolders)
	}
	next.previousStateID, next.previousStateURL = c.previousStateID, c.previousStateURL
	switch {
	case c.previousStateURL != nil && *c.previousStateURL == stateURL:
		next.previousStateID, next.previousStateURL = nil, nil
	case c.stateURL != stateURL && c.stateID != nil:
		next.previousStateID, next.previousStateURL = c.stateID, &c.stateURL
	}
	return next
}

func readPosition(ctx context.Context, db store.Queryer, project string, locked, discover bool) (stateURL string, current cursor, found bool, err error) {
	settingLock, query := "", cursorQuery
	if locked {
		settingLock, query = " for share", lockedCursorQuery
	}
	hasSetting := true
	switch err := db.QueryRow(ctx, `select state_url from legion_settings where project = $1`+settingLock, project).Scan(&stateURL); {
	case errors.Is(err, pgx.ErrNoRows):
		if !discover {
			return "", cursor{}, false, nil
		}
		hasSetting = false
	case err != nil:
		return "", cursor{}, false, fmt.Errorf("read the Legion setting of %s: %w", project, err)
	}
	if !hasSetting {
		var checkedIn bool
		if err := db.QueryRow(ctx, `select exists (select 1 from legion_daemon_check_ins where project = $1)`, project).Scan(&checkedIn); err != nil {
			return "", cursor{}, false, fmt.Errorf("read the Legion check-in of %s: %w", project, err)
		}
		if !checkedIn {
			return "", cursor{}, false, nil
		}
	}
	current, err = scanCursor(db.QueryRow(ctx, query, project))
	if err != nil {
		return "", cursor{}, false, fmt.Errorf("read where the Legion events of %s stand: %w", project, err)
	}
	return stateURL, current, true, nil
}

func (in *Intake) position(ctx context.Context, project string) (setting Settings, current cursor, found bool, err error) {
	stateURL, current, found, err := readPosition(ctx, in.pool, project, false, in.discoveryBus != nil)
	if err != nil || !found {
		return Settings{}, cursor{}, false, err
	}
	return Settings{Project: project, StateURL: stateURL}, current, true, nil
}

func lockPosition(ctx context.Context, tx pgx.Tx, project string, discover bool) (stateURL string, current cursor, found bool, err error) {
	return readPosition(ctx, tx, project, true, discover)
}

func lockCursor(ctx context.Context, tx pgx.Tx, project string, discover bool) (stateURL string, current cursor, found bool, err error) {
	stateURL, current, found, err = lockPosition(ctx, tx, project, discover)
	if err != nil || current.exists || !found {
		return stateURL, current, found, err
	}
	if _, err := tx.Exec(ctx, `
		insert into legion_event_cursors (project, state_url)
		select key, '' from projects where key = $1 on conflict (project) do nothing
	`, project); err != nil {
		return "", cursor{}, false, fmt.Errorf("start where the Legion events of %s stand: %w", project, err)
	}
	current, err = scanCursor(tx.QueryRow(ctx, lockedCursorQuery, project))
	return stateURL, current, current.exists, err
}

func (c cursor) afterRead(owed owedRead, read *wholeRead) cursor {
	next := c
	next.exists, next.stateURL, next.lastReadStartedAt = true, read.stateURL, &read.started
	if !c.follows(read.stateURL) {
		next.run, next.lastSeq, next.stateID, next.schemaVersion = nil, nil, nil, nil
	}
	since := owedSince(c.readReasons, owed.clears)
	if read.failure != nil {
		next.readReasons = append([]string{ReadReasonRetry}, without(since, ReadReasonRetry)...)
		return next
	}
	next.lastSeq, next.stateID, next.schemaVersion = read.stateSeq, read.stateID, read.schemaVersion
	if read.stateRun != nil {
		next.run = read.stateRun
	}
	if c.isPrevious(*read.stateID) {
		next.previousStateID, next.previousStateURL = nil, nil
	}
	next.foreignStateIDs = without(c.foreignStateIDs, *read.stateID)
	if owed.store != "" && c.follows(read.stateURL) && c.holdsStore(*read.stateID) {
		next.foreignStateIDs = next.marking(owed.store)
	}
	var more []string
	if c.skippedAbove(*read.stateID, *read.stateSeq) {
		more = append(more, ReadReasonGap)
	}
	if c.skippedElsewhere(next) {
		more = append(more, ReadReasonStore)
	}
	next.readReasons = []string{}
	if len(more) > 0 {
		next.readReasons = with(since, more...)
	}
	if len(next.readReasons) == 0 {
		next.readHolder, next.readHolds = nil, 0
	}
	next.skippedStateIDs, next.skippedSeqs = []string{}, []int64{}
	return next
}
