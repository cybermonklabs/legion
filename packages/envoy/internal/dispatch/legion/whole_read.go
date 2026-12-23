package legion

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/redact"
)

// ReadRetryAfter is how long a project's whole read waits after the one before it began, for
// every reason, the starting read included (read-rule-cases v11). The cursor keeps the start of the
// project's newest whole read (last_read_started_at), and a write of the setting does not reset
// it. What a call for a read inside the minute does, and which message holds the read until it is
// due, is the read rule's (cursor.readFor). No recurring timer makes a read. A project with no
// read yet has no read to wait after.
const ReadRetryAfter = time.Minute

// The reasons a whole read is made, which legion_reads.reason records and the whole read's log
// line names. There are no others: no recurring timer reads a daemon. A reason that calls for a
// read while one is owed joins the owed read (cursor.readReasons), and the read is recorded under
// the first reason it was owed for and logged with every one it joined (owedRead).
const (
	// ReadReasonStart is a project with a setting and no starting point: no cursor, or one that
	// follows another daemon than the setting names, or none at all, as a write of the setting
	// leaves it (settingWritten). It is read at the intake's take-over (which covers the durable's
	// first creation), on a settings change, and at the project's next message that calls for it
	// (judge) if neither has read it yet, at none of them while startBlocked blocks it. Where a
	// message holds it, the redelivery of that message makes it, and neither a take-over nor a
	// settings change does (cursor.readFor). It is due ReadRetryAfter after the project's newest
	// whole read began, as every read is.
	ReadReasonStart = "start"
	// ReadReasonBoot is a boot event that does not follow the cursor: its sequence is not the next
	// one, or it is at or below the cursor under another run (a daemon whose counter went back).
	// It also rechecks an earlier run's generation observations on a new boot with the same schema.
	ReadReasonBoot = "boot"
	// ReadReasonSchema is a boot event above the cursor whose schemaVersion is not the one the
	// cursor holds: the boot moved the store's schema, and a migration may have rewritten what
	// Dispatch observes outside the writes that publish events.
	ReadReasonSchema = "schema"
	// ReadReasonGap is a message whose first sequence is past the next one: events the stream no
	// longer holds. A message that does not continue the parts of a split transaction the intake
	// holds (part) is one too, since the transaction cannot be completed.
	ReadReasonGap = "gap"
	// ReadReasonRetry is a read owed since the last one failed.
	ReadReasonRetry = "retry"
	// ReadReasonStore is a message whose stateId is not the cursor's: it is counted in another
	// store than the one the starting point read, so its sequences say nothing of the cursor's.
	// The read finds the store the daemon the setting names counts in now.
	ReadReasonStore = "store"
	// ReadReasonRefused is a message the database refused for good (refusedForGood): it is not
	// applied, and the read puts the project's observations at the daemon's state. The message is
	// acknowledged, or goes back to the stream where it holds the owed read (cursor.readFor).
	ReadReasonRefused = "refused"
)

// Why a whole read the daemon answered is a failed read all the same. Each leaves the read owed;
// all but the first record the read's observations, since the state is the project's own.
var (
	// ErrStateOfAnotherProject is a state whose daemon.project is not the setting's project.
	ErrStateOfAnotherProject = errors.New("the daemon serves another project's state")
	// ErrNoStateSeq is a state with no daemon.stateSeq: a daemon without state events.
	ErrNoStateSeq = errors.New("the daemon serves no daemon.stateSeq, so it publishes no state events")
	// ErrStateSeqZero is a state whose daemon.stateSeq is 0: a daemon that has committed no state
	// event, which a daemon with a workflow never serves, since its boot event commits first.
	ErrStateSeqZero = errors.New("the daemon serves daemon.stateSeq 0: it has published no state event")
	// ErrNoDispatchURL is a state whose settings carry no dispatch_url: a daemon that runs no
	// workflow now, so it publishes no state events, whatever it published before. A daemon that
	// never ran one serves daemon.stateSeq 0 too, and this is the reason its read names.
	ErrNoDispatchURL = errors.New("the daemon's settings carry no dispatch_url: it runs no workflow, so it publishes no state events")
	// ErrNoStateID is a state with a daemon.stateSeq and no daemon.stateId: no message can be
	// matched to the store that sequence is counted in.
	ErrNoStateID = errors.New("the daemon serves no daemon.stateId, so its state messages cannot be matched to its store")
)

const wholeReadLine = "legion intake: whole read"

func (in *Intake) makeRead(ctx context.Context, attempt *messageAttempt, read owedRead) (outcome, error) {
	in.inProgress(attempt.msg)
	recorded, err := in.readWhole(ctx, read, &attempt.pending)
	if err != nil {
		return outcomeDone, err
	}
	if recorded != nil {
		attempt.readMade, attempt.readGood = true, recorded.failure == nil
	}
	return outcomeAgain, nil
}

type wholeRead struct {
	stateURL      string
	stateSeq      *int64
	stateID       *string
	stateRun      *string
	schemaVersion *int64
	observations  []Observation
	observed      bool
	bytes         int64
	started       time.Time
	at            time.Time
	took          time.Duration
	failure       error
}

func fetchWhole(ctx context.Context, setting Settings, readers StateReaders, started time.Time, now func() time.Time, options ...Option) *wholeRead {
	token, err := stateToken(readers.TokenDir, setting.Project)
	if err == nil && token != "" {
		err = boundTo(readers.URLs, setting)
	}
	if err != nil {
		return &wholeRead{stateURL: setting.StateURL, started: started, at: now().UTC(), failure: err}
	}
	if token != "" {
		options = append(slices.Clone(options), WithBearer(token))
	}
	call := time.Now()
	state, bytes, err := New(setting.StateURL, options...).State(ctx)
	read := &wholeRead{stateURL: setting.StateURL, bytes: bytes, started: started, at: now().UTC(), took: time.Since(call)}
	if state.Daemon != nil {
		read.stateSeq, read.schemaVersion = state.Daemon.StateSeq, state.Daemon.SchemaVersion
		if state.Daemon.StateID != "" {
			read.stateID = &state.Daemon.StateID
		}
		if state.Daemon.StateRun != "" {
			read.stateRun = &state.Daemon.StateRun
		}
	}
	switch {
	case err != nil:
		read.failure = err
		return read
	case state.Daemon == nil || state.Daemon.Project != setting.Project:
		project := ""
		if state.Daemon != nil {
			project = state.Daemon.Project
		}
		read.failure = fmt.Errorf("%w: it serves %q, and the setting is %s's", ErrStateOfAnotherProject, project, setting.Project)
		return read
	}
	read.observations, read.observed = state.Observations(), true
	switch seq := read.stateSeq; {
	case JSONString(state.Settings["dispatch_url"]) == "":
		read.failure = ErrNoDispatchURL
	case seq == nil:
		read.failure = ErrNoStateSeq
	case *seq == 0:
		read.failure = ErrStateSeqZero
	case read.stateID == nil:
		read.failure = ErrNoStateID
	}
	return read
}

// StateTokenDirVariable names the directory that holds, for each project whose daemon Dispatch
// reads, the read-only bearer that daemon's state_token_file holds, in a file named by the
// project's key.
const StateTokenDirVariable = "DISPATCH_LEGION_STATE_TOKEN_DIR"

// StateReaders is what Dispatch's whole reads present to each project's daemon (fetchWhole).
// TokenDir is DISPATCH_LEGION_STATE_TOKEN_DIR, the directory of the read-only bearers, "" for none.
// URLs is DISPATCH_LEGION_STATE_TOKEN_URLS read (statetoken.Parse): the daemon URL each project's
// bearer is bound to, the only URL a read presents that bearer to.
type StateReaders struct {
	TokenDir string
	URLs     map[string]string
}

func boundTo(urls map[string]string, setting Settings) error {
	if bound, found := urls[setting.Project]; !found || bound != setting.StateURL {
		return &tokenNotBound{project: setting.Project, bound: bound, setting: setting.StateURL}
	}
	return nil
}

type tokenNotBound struct {
	project, bound, setting string
}

func (e *tokenNotBound) Error() string {
	if e.bound == "" {
		return fmt.Sprintf("%v: %s binds no daemon URL to %s's state reader token, so the read does not present it",
			ErrUnavailable, statetoken.URLsVariable, e.project)
	}
	return fmt.Sprintf("%v: %s binds %s's state reader token to another URL than the setting names, so the read does not present it",
		ErrUnavailable, statetoken.URLsVariable, e.project)
}

func (e *tokenNotBound) Unwrap() error { return ErrUnavailable }

func stateToken(dir, project string) (string, error) {
	if dir == "" {
		return "", nil
	}
	contents, err := os.ReadFile(filepath.Join(dir, project))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("%w: %s holds no readable state reader token for %s: %v", ErrUnavailable, StateTokenDirVariable, project, errors.Unwrap(err))
	}
	token := strings.TrimSpace(string(contents))
	if token == "" {
		return "", fmt.Errorf("%w: %s holds an empty state reader token for %s", ErrUnavailable, StateTokenDirVariable, project)
	}
	return token, nil
}

// ReadWhole is the intake's whole read (Intake.readWhole) of setting's daemon for reason, made once
// and on Dispatch's wall clock, for a caller that is not on the project's runner. It is the test
// seam of the read's record: the record's tests outside this package (api/legion_board_test.go,
// api/legion_issue_capture_test.go) and this package's own tests drive the intake's own read
// through it, and the intake itself calls readWhole. Its intake is built as NewIntake builds one,
// with every map, but for the durable and with no directory of read-only bearers (newIntake), so
// its read presents no bearer: a daemon that has daemon API contract entry 20261130025255 refuses
// it with 403, which the read records as a failed read. Its record clears every reason the
// project's cursor owes as it begins, as the record of a read the read rule makes does
// (owedRead.clears). It answers readWhole's error, or the error of the cursor it could not read
// (position).
func ReadWhole(ctx context.Context, pool *store.Pool, setting Settings, reason string) error {
	in := newIntake(pool, nil, StateReaders{})
	_, current, _, err := in.position(ctx, setting.Project)
	if err != nil {
		return err
	}
	owed := readOf(setting, reason)
	owed.clears = current.readReasons
	var pending *wholeRead
	_, err = in.readWhole(ctx, owed, &pending)
	return err
}

func (in *Intake) readWhole(ctx context.Context, owed owedRead, pending **wholeRead) (*wholeRead, error) {
	read := *pending
	if read == nil || read.stateURL != owed.setting.StateURL {
		started := in.clock.Now().UTC()
		if err := writeReadStart(ctx, in.pool, owed.setting.Project, started); err != nil {
			return nil, err
		}
		in.reads(owed.setting.Project, &started)
		defer in.reads(owed.setting.Project, nil)
		read = fetchWhole(ctx, owed.setting, in.stateReaders, started, in.clock.Now, in.stateOptions...)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		*pending = read
	}
	recorded, err := in.finishWhole(ctx, owed, read)
	if err != nil {
		return nil, err
	}
	*pending = nil
	return recorded, nil
}

func (in *Intake) reads(project string, started *time.Time) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if started == nil {
		delete(in.reading, project)
		return
	}
	in.reading[project] = readInFlight{started: *started}
}

func (in *Intake) finishWhole(ctx context.Context, owed owedRead, read *wholeRead) (*wholeRead, error) {
	project := owed.setting.Project
	recorded, written, err := recordWhole(ctx, in.pool, owed, read)
	if err != nil && ctx.Err() == nil {
		in.logger().Warn("legion intake: record a whole read; recording it as a failed read", "project", project, "reason", owed.reason, "error", err)
		refused := *read
		refused.failure, refused.observed = fmt.Errorf("record: %w", err), false
		if recorded, written, err = recordWhole(ctx, in.pool, owed, &refused); err == nil {
			read = &refused
		}
	}
	if err != nil || !recorded {
		if err == nil {
			in.logger().Info("legion intake: the Legion setting changed during a whole read; it is not recorded", "project", project, "reason", owed.reason)
		}
		return nil, err
	}
	in.logger().Info(wholeReadLine, wholeReadAttributes(owed, read, written)...)
	return read, nil
}

func wholeReadAttributes(owed owedRead, read *wholeRead, written int64) []any {
	attributes := []any{"project", owed.setting.Project, "reason", owed.reason, "reasons", strings.Join(owed.joined, ","),
		"stateSeq", logValue(read.stateSeq), "stateId", logValue(read.stateID), "stateRun", logValue(read.stateRun),
		"bytes", read.bytes, "duration", read.took, "started", read.started, "ok", read.failure == nil, "rows", written}
	if read.failure != nil {
		attributes = append(attributes, "error", read.failure.Error())
	}
	if unbound := (*tokenNotBound)(nil); errors.As(read.failure, &unbound) {
		attributes = append(attributes, "stateUrl", redact.URL(unbound.setting), "boundUrl", redact.URL(unbound.bound))
	}
	return attributes
}

func recordWhole(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead) (recorded bool, written int64, err error) {
	project := owed.setting.Project
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("open the transaction of the Legion state read of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stateURL, current, found, err := lockCursor(ctx, tx, project)
	if err != nil || !found {
		return false, 0, err
	}
	if stateURL != read.stateURL {
		if _, err := tx.Exec(ctx, `
			update legion_event_cursors set last_read_started_at = greatest(last_read_started_at, $2) where project = $1
		`, project, read.started); err != nil {
			return false, 0, fmt.Errorf("record the start of a whole read of %s whose setting moved: %w", project, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return false, 0, fmt.Errorf("commit the start of a whole read of %s whose setting moved: %w", project, err)
		}
		return false, 0, nil
	}
	if written, err = recordRead(ctx, tx, project, owed.reason, read); err != nil {
		return false, 0, err
	}
	if err := writeCursor(ctx, tx, project, current.afterRead(owed, read)); err != nil {
		return false, 0, fmt.Errorf("set where the Legion events of %s stand: %w", project, err)
	}
	if read.failure == nil || !current.follows(stateURL) {
		if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
			return false, 0, fmt.Errorf("delete the held state events of %s: %w", project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, fmt.Errorf("commit the Legion state read of %s: %w", project, err)
	}
	return true, written, nil
}
