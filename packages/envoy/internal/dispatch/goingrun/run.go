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

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// The persisted shapes of a run. A build claims the runs whose shape is at most its Shape.
const (
	// AskShape is the shape of a run in Ask: each row of its plans waits for the person and calls
	// the dispatch tool. A server before the dispatch tool claims runs up to
	// store.GoingRunShapeWithSources and fails such a row, so this shape is above it. The run row
	// notes the projects of what the run is given (NoteSources), as from that shape on.
	AskShape = store.GoingRunShapeWithSources + 1
	// AutoReviewShape is the shape of a run in Auto-review: a plan of it can hold rows Auto-review
	// approved beside rows that wait for the person, which a build that claims only AskShape runs
	// would end as done, so only a build that knows Auto-review claims it. Its run row notes its
	// sources as an AskShape run's does.
	AutoReviewShape = AskShape + 1
)

const (
	// Shape is the highest persisted run shape this package can claim.
	Shape         = AutoReviewShape
	RunsChannel   = "dispatch_going_runs"
	EventsChannel = "dispatch_going_run_events"
	FrameBatch    = 256

	kept            = 7 * 24 * time.Hour
	queuedPerPerson = 20

	keptWindow = `greatest(r.created_at, r.finished_at, (select max(greatest(c.created_at, c.finished_at)) from going_runs c
		  where c.conversation_id = r.conversation_id))
		> now() - make_interval(secs => `
	keptRun = `r.id = $1::uuid and r.author_login = $2 and r.state is not null and
		` + keptWindow + `$3)`
)

// visibleRun holds every read and lock of a run for a caller, whose parameters readBy binds. A run answers with all that
// the credential which started it may read, whichever project it was asked in. So once a project is private, and always
// for a limited member, the run goes only to its person at their own sign-in and to the agent or the personal token that
// asked it, and only while they see each project that it, or a run that it continues, names or was given something of
// (NoteSources), and some project that has each repository it read as its default repository. An agent or a token also
// loses a run while its own list names a project that it doesn't see. A run of an earlier shape than
// store.GoingRunShapeWithSources can lack projects of what it was given, since a server of that shape notes none, so on
// the same conditions nobody gets such a run or one that continues it.
var visibleRun = keptRun + ` and (
	with recursive reading as materialized (
		select ` + access.ResolveArgumentSQL("$4") + ` as viewer
	), ` + conversationContexts + `
	select ` + runSeenBy("reading.viewer", "$5", "$6") + `
	from reading)`

const conversationContexts = `conversation as (
		select r.continues, r.context, r.copied_project_keys, r.copied_repositories, r.shape, true as stored
		union all
		select earlier.continues, earlier.context, earlier.copied_project_keys, earlier.copied_repositories, earlier.shape, earlier.id is not null
		from conversation left join going_runs earlier on earlier.id = conversation.continues
		where conversation.continues is not null
	)`

func runSeenBy(viewer, atOwnSignIn, writer string) string {
	return access.SeesEveryRowClause(viewer) + ` or ((` + atOwnSignIn + `::boolean
			or (r.asked_by = ` + writer + `::text and not ` + access.MissesListedProjectClause(viewer) + `)) and not exists (
		select 1 from conversation where not conversation.stored
			or (conversation.shape >= ` + strconv.Itoa(store.GoingRunShapeWithSources) + `) is not true
			or ` + access.ProjectKeyHiddenClause("conversation.context->>'project'", viewer) + `
			or ` + access.IssueKeyHiddenClause("conversation.context->>'issue'", viewer) + `
			or exists (select 1 from unnest(conversation.copied_project_keys) as noted(key)
				where noted.key is not null and not ` + access.ProjectClause("noted.key", viewer) + `)
			or exists (select 1 from unnest(conversation.copied_repositories) as noted_repository(key)
				where ` + access.RepositoryHiddenClause("noted_repository.key", viewer) + `)))`
}

func seenRun(viewer, atOwnSignIn, writer string) string {
	return `(with recursive ` + conversationContexts + `
	select ` + runSeenBy(viewer, atOwnSignIn, writer) + `)`
}

func readBy(id string, caller model.Actor, more ...any) ([]any, error) {
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return nil, err
	}
	return append([]any{id, model.CanonicalLogin(caller.ID), kept.Seconds(),
		credential, access.AtOwnSignIn(caller), access.WriterMark(caller)}, more...), nil
}

func listedBy(caller model.Actor, more ...any) ([]any, error) {
	args, err := readBy("", caller, more...)
	if err != nil {
		return nil, err
	}
	return args[1:], nil
}

var (
	ErrQueueFull = errors.New("this person's queue of runs is full")
	ErrNotLatest = errors.New("continue the conversation from its newest run")
	ErrNotEnded  = errors.New("the run has not ended")

	ErrProjectUnseen = errors.New("the asker sees no project of that name")
	ErrIssueUnseen   = errors.New("the asker sees no issue of that name")
)

// Repeated is the run of the same person, kind, words and page that was started within the last
// `within`, "" for none. It holds the person's run lock through the caller's transaction, so a
// second Enter on the same line finds the run the first Enter made.
func Repeated(ctx context.Context, tx pgx.Tx, run NewRun, within time.Duration) (string, error) {
	if run.Kind == "" {
		return "", nil
	}
	if err := lockPersonRuns(ctx, tx, model.CanonicalLogin(run.Asker.ID)); err != nil {
		return "", fmt.Errorf("lock the person's runs: %w", err)
	}
	var chip any
	if run.Context != nil {
		encoded, err := json.Marshal(run.Context)
		if err != nil {
			return "", err
		}
		chip = encoded
	}
	var id string
	err := tx.QueryRow(ctx, `select id::text from going_runs
		where author_login = $1 and kind = $2 and words = $3
		  and context is not distinct from $4::jsonb
		  and created_at > statement_timestamp() - make_interval(secs => $5)
		order by created_at desc limit 1`, model.CanonicalLogin(run.Asker.ID), run.Kind, run.Words, chip, within.Seconds()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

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

// Continued is the run that already follows run.Continues with that run's own words, where
// run asks with those words too: a second Continue of an ended run, from the same tab or
// another, is the run the first one made.
func Continued(ctx context.Context, tx pgx.Tx, run NewRun) (string, error) {
	if run.Continues == nil {
		return "", nil
	}
	login := model.CanonicalLogin(run.Asker.ID)
	if err := lockPersonRuns(ctx, tx, login); err != nil {
		return "", fmt.Errorf("lock the person's runs: %w", err)
	}
	var id string
	err := tx.QueryRow(ctx, `select r.id::text from going_runs r join going_runs c on c.id = r.continues
		where r.author_login = $1 and r.continues = $2::uuid and r.words = $3 and c.words = $3
		order by r.created_at limit 1`, login, *run.Continues, run.Words).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func lockPersonRuns(ctx context.Context, tx pgx.Tx, login string) error {
	_, err := advisorystore.LockGoingRuns(login).Exec(ctx, tx)
	return err
}

// Context is what was on screen when the person asked: the page, its project and issue, the
// blocks the selected text touches in document order with Block the first of them, the selected
// text, the issues ticked in a list, and the agent session shown on it.
type Context struct {
	Path      string   `json:"path"`
	Project   string   `json:"project"`
	Issue     string   `json:"issue"`
	Block     string   `json:"block"`
	Blocks    []string `json:"blocks,omitempty"`
	Selection string   `json:"selection,omitempty"`
	Issues    []string `json:"issues,omitempty"`
	Session   string   `json:"session,omitempty"`
}

// Page is the page of the context as the command bar's decisions read it: its path, its project
// and issue, the selected block and the agent session shown.
func (c Context) Page() going.Page {
	return going.Page{Path: c.Path, Project: c.Project, Issue: c.Issue, Block: c.Block, Session: c.Session}
}

// Used is the whole of what a run has spent: the sum over every period of work on it, served as
// the run's `used` and held in going_runs.budget_used. A period adds its figures when it ends
// the run AND when it parks the run to wait for its person, so WorkingMS counts the planning of
// a run that waits for approval. ModelMS is time inside model calls, typed decisions and prose
// both; PaceMS is time waiting for the model pacer before such a call, which only prose waits
// on today; ToolMS is time in reads and writes of Dispatch's routes; QueuedMS is the wait
// before the run was first claimed. A run has no bound on WorkingMS: what a level bounds is
// Calls.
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

// NewRun names the validated request. Create derives its conversation from Continues. An empty
// Mode takes the mode of the run it continues, else the person's saved mode (SavedMode). Asker is
// the person, with the credential that they ask with.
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
	var saved string
	var at time.Time
	// The first child is enough to disqualify its parent. Unlike a timestamp comparison,
	// this also holds if two start transactions began in a different order than they locked.
	if err := store.AsOwnerIn(ctx, tx, store.OwnerChecksGoingRunLimits, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select (select count(*) from going_runs where author_login = $1 and state = 'queued'),
			  exists (select 1 from going_runs where author_login = $1 and continues = $2::uuid), now(),
			  case when $3::boolean then `+access.ResolveArgumentSQL("$4")+` end,
			  `+savedModeSQL("$1")+`
		`, login, run.Continues, about, credential).Scan(&queued, &followed, &at, &sees, &saved)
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
	var continuedMode string
	if run.Continues != nil {
		var state string
		args, err := readBy(*run.Continues, run.Asker)
		if err != nil {
			return Run{}, err
		}
		if err := tx.QueryRow(ctx, `select coalesce(r.conversation_id, r.id)::text, r.state, coalesce(r.mode, '') from going_runs r where `+visibleRun,
			args...).Scan(&conversation, &state, &continuedMode); err != nil {
			return Run{}, err
		}
		if followed {
			return Run{}, ErrNotLatest
		}
		if !Ended(state) {
			return Run{}, ErrNotEnded
		}
	}
	if run.Mode == "" {
		run.Mode = continuedMode
	}
	if run.Mode == "" {
		run.Mode = saved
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
		run.ID, run.Words, chip, run.Continues, run.Kind, run.Level, run.Mode, run.Line, shapeOf(run.Mode),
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

// MoveGrant makes grant the credential reference the run acts with from now on, in place of the
// one that started it: the person's approval of its plan, from another sign-in of theirs, moves it.
func MoveGrant(ctx context.Context, tx pgx.Tx, id string, grant Grant) error {
	tag, err := tx.Exec(ctx, `
		update going_run_grants
		set kind = $2, login = $3, generation = $4, expires_at = $5, token_id = $6::uuid, granted_at = now()
		where run_id = $1::uuid and login = $3
	`, id, grant.Kind, grant.Login, grant.Generation, grant.Expires, grant.Token)
	if err != nil {
		return fmt.Errorf("move the run's grant: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("move the run's grant: the run holds no grant of that person")
	}
	return nil
}

// Read returns a run only to a caller who may read it (visibleRun), while its conversation is still in the retention window.
func Read(ctx context.Context, q store.Queryer, id string, caller model.Actor) (Run, error) {
	args, err := readBy(id, caller)
	if err != nil {
		return Run{}, err
	}
	return scanRun(q.QueryRow(ctx, `select `+runColumns+` from going_runs r where `+visibleRun, args...))
}

// ReadReplied is Read with the words of each reply that the run has given, the oldest first (Replies), in the same read.
func ReadReplied(ctx context.Context, q store.Queryer, id string, caller model.Actor) (Run, []string, error) {
	args, err := readBy(id, caller)
	if err != nil {
		return Run{}, nil, err
	}
	var replies []string
	run, err := scanRun(q.QueryRow(ctx, `select `+runColumns+`, coalesce((select array_agg(e.data->>'text' order by e.sequence)
		from going_run_events e where e.run_id = r.id and `+replyWords+`), '{}') from going_runs r where `+visibleRun, args...), &replies)
	if err != nil {
		return Run{}, nil, err
	}
	return run, replies, nil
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
	return DecodeContext(chip)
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

// SettleLine records the line that a working run settled on, ask or do, under its live lease. A run
// with no line takes either. A run that was asked as ask may go over to do. Any other line stays, and
// SettleLine says false.
func SettleLine(ctx context.Context, pool *store.Pool, id, token, line string) (bool, error) {
	tag, err := pool.Exec(ctx, `
		update going_runs set line = $3
		where id = $1::uuid and lease_token = $2::uuid and state = 'working' and lease_ends_at > clock_timestamp()
		  and (line is null or line = $3 or (line = 'ask' and $3 = 'do'))
	`, id, token, line)
	if err != nil {
		return false, fmt.Errorf("settle the run's line: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
