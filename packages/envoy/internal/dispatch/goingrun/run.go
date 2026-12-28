// Package goingrun owns command-bar runs in Dispatch's database.
package goingrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// Shape is the highest persisted run shape this package can claim.
	Shape         = 1
	RunsChannel   = "dispatch_going_runs"
	EventsChannel = "dispatch_going_run_events"
	FrameBatch    = 256

	kept            = 7 * 24 * time.Hour
	queuedPerPerson = 20
	personLock      = `select pg_advisory_xact_lock(hashtextextended('going_runs:' || $1, 0))`
	tryPersonLock   = `select pg_try_advisory_xact_lock(hashtextextended('going_runs:' || $1, 0))`

	// Read paths use the same window as the sweep, based on the newest run of the conversation.
	visibleRun = `r.id = $1::uuid and r.author_login = $2 and r.state is not null and
		greatest(r.created_at, (select max(c.created_at) from going_runs c where c.conversation_id = r.conversation_id))
		> now() - make_interval(secs => $3)`
)

var (
	ErrQueueFull = errors.New("this person's queue of runs is full")
	ErrNotLatest = errors.New("continue the conversation from its newest run")
	ErrNotEnded  = errors.New("the run has not ended")
)

func lockPersonRuns(ctx context.Context, tx pgx.Tx, login string) error {
	return store.ExecLockWait(ctx, tx, personLock, login)
}

// Context is the page and optional item named on the command bar when the person asked.
type Context struct {
	Path    string `json:"path"`
	Project string `json:"project"`
	Issue   string `json:"issue"`
	Block   string `json:"block"`
}

// Used is the run's budget consumption and its queue, model, pacer and tool timings.
type Used struct {
	Calls     int   `json:"calls"`
	WorkingMS int64 `json:"working_ms"`
	Tokens    int   `json:"tokens"`
	ModelMS   int64 `json:"model_ms,omitempty"`
	PaceMS    int64 `json:"pace_ms,omitempty"`
	ToolMS    int64 `json:"tool_ms,omitempty"`
	QueuedMS  int64 `json:"queued_ms,omitempty"`
}

// Run is the owner's projection of one turn of a conversation.
type Run struct {
	ID           string     `json:"id"`
	Conversation string     `json:"conversation"`
	Continues    *string    `json:"continues"`
	Words        string     `json:"words"`
	Level        string     `json:"level" enum:"fast,standard,deep"`
	Mode         string     `json:"mode" enum:"ask,auto_review"`
	Line         *string    `json:"line" enum:"ask,do,file"`
	State        string     `json:"state" enum:"queued,working,waiting,done,stopped,failed"`
	StopReason   *string    `json:"stop_reason"`
	Issues       []string   `json:"issues"`
	Used         Used       `json:"used"`
	CreatedAt    time.Time  `json:"created_at"`
	FirstStepAt  *time.Time `json:"first_step_at"`
	FirstTextAt  *time.Time `json:"first_text_at"`
	FinishedAt   *time.Time `json:"finished_at"`
}

// NewRun names the validated request. Create derives its conversation from Continues.
type NewRun struct {
	ID, Login, Words        string
	Context                 *Context
	Kind, Level, Mode, Line string
	Origin                  searchorigin.Origin
	Continues               *string
}

// Grant is the credential reference that authorized the run. Token is a row ID, not a secret.
type Grant struct {
	Kind, Login string
	Generation  *int64
	Expires     *time.Time
	Token       *string
}

func hasQueueSpace(ctx context.Context, tx pgx.Tx, login string) (bool, error) {
	var queued int
	if err := tx.QueryRow(ctx, `select count(*) from going_runs where author_login = $1 and state = 'queued'`, login).Scan(&queued); err != nil {
		return false, fmt.Errorf("count the person's queued runs: %w", err)
	}
	return queued < queuedPerPerson, nil
}

// ReserveResume checks the same admission limit as Create. The plan already
// holds the run row, so it must not wait for a sweep that took the person first.
func ReserveResume(ctx context.Context, tx pgx.Tx, login string) (bool, error) {
	var locked bool
	if err := tx.QueryRow(ctx, tryPersonLock, login).Scan(&locked); err != nil || !locked {
		return false, err
	}
	return hasQueueSpace(ctx, tx, login)
}

// Create admits a queued run, records its interaction and grant, and announces it on commit.
// The caller owns tx and has already resolved the grant and validated the request vocabulary.
func Create(ctx context.Context, tx pgx.Tx, run NewRun, grant Grant) (Run, error) {
	if grant.Login != run.Login {
		return Run{}, errors.New("run and grant name different people")
	}
	if err := lockPersonRuns(ctx, tx, run.Login); err != nil {
		return Run{}, fmt.Errorf("lock the person's runs: %w", err)
	}
	available, err := hasQueueSpace(ctx, tx, run.Login)
	if err != nil {
		return Run{}, err
	}
	if !available {
		return Run{}, ErrQueueFull
	}

	conversation := run.ID
	if run.Continues != nil {
		var state string
		var latest bool
		// The first child is enough to disqualify its parent. Unlike a timestamp comparison,
		// this also holds if two start transactions began in a different order than they locked.
		err := tx.QueryRow(ctx, `
			select coalesce(r.conversation_id, r.id)::text, r.state,
			  not exists (select 1 from going_runs n where n.continues = r.id)
			from going_runs r where `+visibleRun,
			*run.Continues, run.Login, kept.Seconds()).Scan(&conversation, &state, &latest)
		if err != nil {
			return Run{}, err
		}
		if !latest {
			return Run{}, ErrNotLatest
		}
		if !Ended(state) {
			return Run{}, ErrNotEnded
		}
	}

	var chip any
	project := ""
	if run.Context != nil {
		encoded, err := json.Marshal(run.Context)
		if err != nil {
			return Run{}, err
		}
		chip = encoded
		project = run.Context.Project
	}
	written, err := scanRun(tx.QueryRow(ctx, `
		insert into going_runs as r (id, author_login, words, context, conversation_id, continues, kind, level, mode,
		  line, state, shape, client, caller_kind, caller_id)
		values ($1::uuid, $2, $3, $4::jsonb, $5::uuid, $6::uuid, nullif($7, ''), $8, $9, nullif($10, ''),
		  'queued', $11, $12, $13, $14)
		returning `+runColumns,
		run.ID, run.Login, run.Words, chip, conversation, run.Continues, run.Kind, run.Level, run.Mode, run.Line, Shape,
		run.Origin.Client(), run.Origin.CallerKind(), run.Origin.CallerID()))
	if err != nil {
		return Run{}, fmt.Errorf("record the run: %w", err)
	}
	if err := writeGoingRunInteraction(ctx, tx, written.ID, run.Login, project, written.Conversation, written.CreatedAt); err != nil {
		return Run{}, err
	}
	if _, err := tx.Exec(ctx, `
		insert into going_run_grants (run_id, kind, login, generation, expires_at, token_id)
		values ($1::uuid, $2, $3, $4, $5, $6::uuid)
	`, written.ID, grant.Kind, grant.Login, grant.Generation, grant.Expires, grant.Token); err != nil {
		return Run{}, fmt.Errorf("record the run's grant: %w", err)
	}
	if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, RunsChannel, written.ID); err != nil {
		return Run{}, fmt.Errorf("announce queued run: %w", err)
	}
	return written, nil
}

// HistoryEntry lists a person's question, never the saved answer or a proposed change.
type HistoryEntry struct {
	ID           string    `json:"id"`
	Conversation string    `json:"conversation"`
	Words        string    `json:"words"`
	State        string    `json:"state"`
	CreatedAt    time.Time `json:"created_at"`
}

const historyWindow = `r.author_login = $1 and r.state is not null and (
	r.created_at > now() - make_interval(secs => $2)
	or exists (select from going_runs recent where recent.author_login = $1
		and recent.conversation_id = r.conversation_id
		and recent.created_at > now() - make_interval(secs => $2)))`

func HistoryIDs(ctx context.Context, tx pgx.Tx, login string) ([]string, error) {
	rows, err := tx.Query(ctx, `select r.id::text from going_runs r where `+historyWindow, login, kept.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// History pages only visible turns. A withdrawn turn must not change the total
// or displace a readable turn at the requested offset.
func History(ctx context.Context, tx pgx.Tx, login string, limit, offset int, readable func(string) (bool, error)) ([]HistoryEntry, int, error) {
	var after *HistoryEntry
	items := make([]HistoryEntry, 0, limit)
	total := 0
	const batch = 128
	for {
		var cursorTime, cursorID any
		if after != nil {
			cursorTime, cursorID = after.CreatedAt, after.ID
		}
		rows, err := tx.Query(ctx, `
			select r.id::text, coalesce(r.conversation_id, r.id)::text, left(r.words,200), r.state, r.created_at
			from going_runs r where `+historyWindow+`
				and ($3::timestamptz is null or (r.created_at,r.id) < ($3,$4::uuid))
			order by r.created_at desc, r.id desc limit $5`, login, kept.Seconds(), cursorTime, cursorID, batch)
		if err != nil {
			return nil, 0, err
		}
		page, err := pgx.CollectRows(rows, pgx.RowToStructByPos[HistoryEntry])
		if err != nil {
			return nil, 0, err
		}
		for _, c := range page {
			ok, err := readable(c.ID)
			if err != nil {
				return nil, 0, err
			}
			if !ok {
				continue
			}
			if total >= offset && len(items) < limit {
				items = append(items, c)
			}
			total++
		}
		if len(page) < batch {
			return items, total, nil
		}
		after = &page[len(page)-1]
	}
}

// Read returns a run only to its owner, while its conversation is still in the retention window.
func Read(ctx context.Context, q store.Queryer, id, login string) (Run, error) {
	return scanRun(q.QueryRow(ctx, `select `+runColumns+` from going_runs r where `+visibleRun, id, login, kept.Seconds()))
}

func HoldForRead(ctx context.Context, tx pgx.Tx, id, login string) error {
	var one int
	return tx.QueryRow(ctx, `select 1 from going_runs r where `+visibleRun+` for share`, id, login, kept.Seconds()).Scan(&one)
}

// ReadContext returns saved hints for the model-input resolver, not for a run response.
func ReadContext(ctx context.Context, q store.Queryer, id, login string) (*Context, error) {
	var chip []byte
	if err := q.QueryRow(ctx, `select r.context from going_runs r where `+visibleRun, id, login, kept.Seconds()).Scan(&chip); err != nil {
		return nil, err
	}
	var hints *Context
	if chip != nil {
		if err := json.Unmarshal(chip, &hints); err != nil {
			return nil, fmt.Errorf("decode run context: %w", err)
		}
	}
	return hints, nil
}

const runColumns = `r.id::text, coalesce(r.conversation_id, r.id)::text, r.continues::text, r.words,
	coalesce(r.level, 'standard'), coalesce(r.mode, 'ask'), r.line, r.state, r.stop_reason,
	r.issues, r.budget_used, r.created_at, r.first_step_at, r.first_text_at, r.finished_at`

func scanRun(row pgx.Row, extra ...any) (Run, error) {
	var run Run
	var used []byte
	if err := row.Scan(append([]any{&run.ID, &run.Conversation, &run.Continues, &run.Words, &run.Level, &run.Mode,
		&run.Line, &run.State, &run.StopReason, &run.Issues, &used, &run.CreatedAt, &run.FirstStepAt, &run.FirstTextAt,
		&run.FinishedAt}, extra...)...); err != nil {
		return Run{}, err
	}
	if err := json.Unmarshal(used, &run.Used); err != nil {
		return Run{}, fmt.Errorf("decode what the run spent: %w", err)
	}
	if run.Issues == nil {
		run.Issues = []string{}
	}
	return run, nil
}

// Ended reports whether state can no longer change.
func Ended(state string) bool {
	return state == "done" || state == "stopped" || state == "failed"
}
