// Package goingrun owns command-bar runs in Dispatch's database.
package goingrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

const (
	// Shape is the highest persisted run shape this package can claim.
	Shape         = 2
	RunsChannel   = "dispatch_going_runs"
	EventsChannel = "dispatch_going_run_events"
	FrameBatch    = 256

	kept            = 7 * 24 * time.Hour
	queuedPerPerson = 20

	// keptRun holds a run to its person and to the sweep's window, which counts from the conversation's newest run.
	keptRun = `r.id = $1::uuid and r.author_login = $2 and r.state is not null and
		greatest(r.created_at, (select max(c.created_at) from going_runs c where c.conversation_id = r.conversation_id))
		> now() - make_interval(secs => $3)`
)

// visibleRun holds every read and lock of a run for a caller, whose parameters readBy binds. A run answers with all that
// the credential which started it may read, whichever project it was asked in. So once a project is private, and always
// for a limited member, the run goes only to its person at their own sign-in and to the agent or the personal token that
// asked it, and only while they see each project that it, or a run that it continues, names or was given something of
// (NoteSources). An agent or a token also loses a run while its own list names a project
// that it doesn't see. A run of an earlier shape than store.GoingRunShapeWithSources can lack projects of what it was
// given, since a server of that shape notes none. What it names and notes still holds it for a full member, and a limited
// member gets neither such a run nor one that continues it.
var visibleRun = keptRun + ` and (
	with recursive reading as materialized (
		select ` + access.ResolveArgumentSQL("$4") + ` as viewer
	), conversation as (
		select r.continues, r.context, r.copied_project_keys, r.shape, true as stored
		union all
		select earlier.continues, earlier.context, earlier.copied_project_keys, earlier.shape, earlier.id is not null
		from conversation left join going_runs earlier on earlier.id = conversation.continues
		where conversation.continues is not null
	)
	select ` + access.SeesEveryRowClause("reading.viewer") + ` or (($5::boolean
			or (r.asked_by = $6::text and not ` + access.MissesListedProjectClause("reading.viewer") + `)) and not exists (
		select 1 from conversation where not conversation.stored
			or (not ` + access.OpenClause("reading.viewer") + `
				and (conversation.shape >= ` + strconv.Itoa(store.GoingRunShapeWithSources) + `) is not true)
			or ` + access.ProjectKeyHiddenClause("conversation.context->>'project'", "reading.viewer") + `
			or ` + access.IssueKeyHiddenClause("conversation.context->>'issue'", "reading.viewer") + `
			or exists (select 1 from unnest(conversation.copied_project_keys) as noted(key)
				where noted.key is not null and not ` + access.ProjectClause("noted.key", "reading.viewer") + `)))
	from reading)`

func readBy(id string, caller model.Actor, more ...any) ([]any, error) {
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return nil, err
	}
	return append([]any{id, model.CanonicalLogin(caller.ID), kept.Seconds(),
		credential, access.AtOwnSignIn(caller), access.WriterMark(caller)}, more...), nil
}

var (
	ErrQueueFull = errors.New("this person's queue of runs is full")
	ErrNotLatest = errors.New("continue the conversation from its newest run")
	ErrNotEnded  = errors.New("the run has not ended")

	ErrProjectUnseen = errors.New("the asker sees no project of that name")
	ErrIssueUnseen   = errors.New("the asker sees no issue of that name")
)

// requireSeen holds what a run is about, each empty where it names none, to what its asker sees, once a project is
// private, and always for a limited member. A name that nobody made counts as unseen: a run about a hidden project isn't
// there for its own asker, and one about a project that nobody made would be, so an asker of both could tell which of them
// exists.
func requireSeen(ctx context.Context, q store.Queryer, viewer model.Viewer, project, issue string) error {
	switch {
	case access.SeesEveryRow(viewer):
		return nil
	case project != "" && !viewer.Reads(project):
		return ErrProjectUnseen
	case issue == "":
		return nil
	}
	var seen bool
	if err := q.QueryRow(ctx, `select `+access.IssueProjectClause("$1::text", "$2"), issue, access.VisibilityArgument(viewer)).Scan(&seen); err != nil {
		return fmt.Errorf("read whether the asker sees %s: %w", issue, err)
	}
	if !seen {
		return ErrIssueUnseen
	}
	return nil
}

func lockPersonRuns(ctx context.Context, tx pgx.Tx, login string) error {
	_, err := advisorystore.LockGoingRuns(login).Exec(ctx, tx)
	return err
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

// NewRun names the validated request. Create derives its conversation from Continues. Asker is the person, with the
// credential that they ask with.
type NewRun struct {
	ID, Words               string
	Asker                   model.Actor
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

// Create admits a queued run, records its interaction and grant, and announces it on commit.
// The caller owns tx and has already resolved the grant and validated the request vocabulary.
func Create(ctx context.Context, tx pgx.Tx, run NewRun, grant Grant) (Run, error) {
	login := model.CanonicalLogin(run.Asker.ID)
	if model.CanonicalLogin(grant.Login) != login {
		return Run{}, errors.New("run and grant name different people")
	}
	if err := lockPersonRuns(ctx, tx, login); err != nil {
		return Run{}, fmt.Errorf("lock the person's runs: %w", err)
	}
	var project, issue string
	var credential, sees []byte
	if run.Context != nil {
		project, issue = run.Context.Project, run.Context.Issue
	}
	about := project != "" || issue != ""
	if about {
		var err error
		if credential, err = access.CredentialArgument(run.Asker); err != nil {
			return Run{}, err
		}
	}
	var queued int
	var followed bool
	var at time.Time
	// The first child is enough to disqualify its parent. Unlike a timestamp comparison,
	// this also holds if two start transactions began in a different order than they locked.
	if err := store.AsOwnerIn(ctx, tx, store.OwnerChecksGoingRunLimits, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select (select count(*) from going_runs where author_login = $1 and state = 'queued'),
			  exists (select 1 from going_runs where author_login = $1 and continues = $2::uuid), now(),
			  case when $3::boolean then `+access.ResolveArgumentSQL("$4")+` end
		`, login, run.Continues, about, credential).Scan(&queued, &followed, &at, &sees)
	}); err != nil {
		return Run{}, fmt.Errorf("check the limits on the person's runs: %w", err)
	}
	if queued >= queuedPerPerson {
		return Run{}, ErrQueueFull
	}
	if about {
		viewer, err := access.ArgumentViewer(sees)
		if err != nil {
			return Run{}, err
		}
		if err := requireSeen(ctx, tx, viewer, project, issue); err != nil {
			return Run{}, err
		}
	}

	conversation := run.ID
	if run.Continues != nil {
		var state string
		args, err := readBy(*run.Continues, run.Asker)
		if err != nil {
			return Run{}, err
		}
		if err := tx.QueryRow(ctx, `select coalesce(r.conversation_id, r.id)::text, r.state from going_runs r where `+visibleRun,
			args...).Scan(&conversation, &state); err != nil {
			return Run{}, err
		}
		if followed {
			return Run{}, ErrNotLatest
		}
		if !Ended(state) {
			return Run{}, ErrNotEnded
		}
	}

	var chip any
	if run.Context != nil {
		encoded, err := json.Marshal(run.Context)
		if err != nil {
			return Run{}, err
		}
		chip = encoded
	}
	if err := writeGoingRunInteraction(ctx, tx, run.ID, login, project, conversation, at); err != nil {
		return Run{}, err
	}
	written, err := scanRun(tx.QueryRow(ctx, `
		insert into going_runs as r (id, author_login, created_at, conversation_id, words, context, continues, kind, level, mode,
		  line, state, shape, client, caller_kind, caller_id, asked_by)
		values ($1::uuid, null, null, null, $2, $3::jsonb, $4::uuid, nullif($5, ''), $6, $7, nullif($8, ''),
		  'queued', $9, $10, $11, $12, nullif($13, ''))
		returning `+runColumns,
		run.ID, run.Words, chip, run.Continues, run.Kind, run.Level, run.Mode, run.Line, Shape,
		run.Origin.Client(), run.Origin.CallerKind(), run.Origin.CallerID(), access.WriterMark(run.Asker)))
	if err != nil {
		return Run{}, fmt.Errorf("record the run: %w", err)
	}
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsGoingRunGrant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			insert into going_run_grants (run_id, kind, login, generation, expires_at, token_id)
			values ($1::uuid, $2, $3, $4, $5, $6::uuid)
		`, written.ID, grant.Kind, grant.Login, grant.Generation, grant.Expires, grant.Token)
		return err
	}); err != nil {
		return Run{}, fmt.Errorf("record the run's grant: %w", err)
	}
	if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, RunsChannel, written.ID); err != nil {
		return Run{}, fmt.Errorf("announce queued run: %w", err)
	}
	return written, nil
}

// Read returns a run only to a caller who may read it (visibleRun), while its conversation is still in the retention window.
func Read(ctx context.Context, q store.Queryer, id string, caller model.Actor) (Run, error) {
	args, err := readBy(id, caller)
	if err != nil {
		return Run{}, err
	}
	return scanRun(q.QueryRow(ctx, `select `+runColumns+` from going_runs r where `+visibleRun, args...))
}

// ReadLeased returns a run to the worker that holds its lease, never to a caller. The worker goes on with the rights
// that the run's credential has by then, also after its person has lost a project that the run names.
func ReadLeased(ctx context.Context, q store.Queryer, id, login string) (Run, error) {
	return scanRun(q.QueryRow(ctx, `select `+runColumns+` from going_runs r where `+keptRun, id, login, kept.Seconds()))
}

// ReadContext returns saved hints for the model-input resolver, not for a run response.
func ReadContext(ctx context.Context, q store.Queryer, id, login string) (*Context, error) {
	var chip []byte
	if err := q.QueryRow(ctx, `select r.context from going_runs r where `+keptRun, id, login, kept.Seconds()).Scan(&chip); err != nil {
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
