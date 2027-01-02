package asking

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// NewRun is a person's request that a model rewords an ask.
type NewRun struct {
	AskID, Instructions string
	// Viewer is what the person may see: the model is shown no more than that.
	Viewer model.Viewer
	// HasModel says that the deployment has a model for it.
	HasModel bool
}

// Run is a run of a model on an ask.
type Run struct {
	asks.Rewriting
	Started      time.Time
	By           model.Actor
	Viewer       model.Viewer
	Instructions string
	// Waiting is the question that an earlier run sent to the session that asked and that it can
	// still answer, or nil.
	Waiting *asks.SideQuestion
}

// RunRequested is what a request for a run came to. Found says that the ask is there, and Project is
// the project that it stands in, also where the request was refused.
type RunRequested struct {
	Found   bool
	Project string
	// Rewrite is the state of the ask's newest run: of Run, or of the one that goes on where Run is
	// nil.
	Rewrite     model.TextRewrite
	Run         *Run
	Events      []model.Event
	CommittedAt time.Time
}

// StartRun starts a run on an open question, unless one goes on. last is the last step of the transaction that starts
// it, with what StartRun returns but for the time of its commit.
func (a *Asks) StartRun(ctx context.Context, asked NewRun, who model.Actor, last func(reads *asks.Reads, requested RunRequested) error) (RunRequested, error) {
	var requested RunRequested
	var facts asks.Facts
	var lock store.OwnerLock
	tx, err := a.Server.BeginInTurn(ctx, func(ctx context.Context, tx store.Tx) (err error) {
		requested = RunRequested{}
		if facts, err = asks.FactsUnchecked(ctx, tx, asked.AskID); err != nil {
			return err
		}
		requested.Found = true
		if facts.Project != nil {
			requested.Project = *facts.Project
		}
		lock, err = a.Server.HoldAsk(ctx, tx, facts.ID, ToStartRun)
		return err
	})
	if err != nil {
		return requested, err
	}
	defer tx.Rollback(ctx)
	unsent := asks.NewUnsent(writequeue.New(tx, writequeue.Hooks{}), a.Origins)
	stored, err := a.heldStored(ctx, unsent, lock, facts.ID)
	if err != nil {
		return requested, err
	}
	ask := stored.Ask
	if err := a.Server.RefuseDeletedScope(ctx, tx, ask); err != nil {
		return requested, err
	}
	switch {
	case !asked.HasModel:
		return requested, apicode.Refuse(apicode.RewriteNoModel,
			"this deployment sets no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*)")
	case ask.Kind == "approval":
		return requested, apicode.Refuse(apicode.AskKindFixed,
			"an approval request is not rewritten: its question is Dispatch's own, and the document under approval is what its reader reads")
	case ask.State != asks.StateOpen:
		return requested, apicode.Refuse(apicode.AskNotOpen, "only an open question is rewritten")
	}
	run := Run{Rewriting: asks.Rewriting{AskID: ask.ID, Run: uuid.NewString()}, By: who, Viewer: asked.Viewer, Instructions: asked.Instructions}
	// The lookup comes after the row's lock, so it reads a side question whose store holds the row
	// once that store has committed (asks.LockRewrite).
	if err := asks.LockRewrite(ctx, tx, ask.ID); err != nil {
		return requested, err
	}
	if run.Waiting, err = a.Reads.In(tx).WaitingQuestionUnchecked(ctx, ask.ID); err != nil {
		return requested, err
	}
	rewrite := model.TextRewrite{
		State: model.RewriteRewriting, By: model.RewriteByPerson, Original: asks.WordingOf(ask), Instructions: asked.Instructions,
	}
	start := asks.NewRewriting{AskedBy: who, Original: rewrite.Original, Instructions: asked.Instructions, Bound: a.Reads.RewriteBound}
	if run.Waiting != nil {
		start.Question = &run.Waiting.Post
	}
	run.Started, err = run.Start(ctx, tx, start)
	if errors.Is(err, asks.ErrNone) {
		requested.Rewrite, err = asks.RunningUnchecked(ctx, tx, ask.ID)
		return requested, err
	}
	if err != nil {
		return requested, err
	}
	rewrite.At = run.Started.UTC()
	event, err := a.Events.Append(ctx, tx, runEvent(model.AskRewriting, who, ask.ID, Owner{ask.IssueKey, ask.ArtifactID}, rewrite, stored.Scope))
	if err != nil {
		return requested, err
	}
	started := requested
	started.Rewrite, started.Run, started.Events = rewrite, &run, []model.Event{event}
	if err := last(a.Reads.OfWrite(tx), started); err != nil {
		return requested, err
	}
	if err := tx.Commit(ctx); err != nil {
		return requested, err
	}
	started.CommittedAt = a.Events.CommitReturned()
	return started, nil
}

// FailRun ends a run that rewords nothing, for a reason that its person reads. It changes nothing
// where another run took its place.
func (a *Asks) FailRun(ctx context.Context, run Run, reason string, who model.Actor) ([]model.Event, time.Time, error) {
	tx, err := a.Server.BeginInTurn(ctx, func(ctx context.Context, tx store.Tx) error {
		_, err := a.Server.HoldAsk(ctx, tx, run.AskID, ToFollow)
		return err
	})
	if err != nil {
		return nil, time.Time{}, err
	}
	defer tx.Rollback(ctx)
	facts, err := asks.FactsUnchecked(ctx, tx, run.AskID)
	if err != nil {
		return nil, time.Time{}, err
	}
	original, finishedAt, err := run.Fail(ctx, tx, reason)
	if errors.Is(err, asks.ErrNone) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	scope := ""
	if facts.Scope != nil {
		scope = *facts.Scope
	}
	event, err := a.Events.Append(ctx, tx, runEvent(model.AskRewriteFailed, who, run.AskID, Owner{facts.IssueKey, facts.ArtifactID}, model.TextRewrite{
		State: model.RewriteFailed, By: model.RewriteByPerson, At: finishedAt.UTC(), Original: original, Reason: reason, Instructions: run.Instructions,
	}, scope))
	if err != nil {
		return nil, time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, time.Time{}, err
	}
	return []model.Event{event}, a.Events.CommitReturned(), nil
}

func runEvent(
	kind model.EventPayload[model.AskRewriteEventPayload], who model.Actor, askID string, owner Owner, rewrite model.TextRewrite, scope string,
) model.Event {
	return kind.New(model.Event{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, who, model.AskRewriteEventPayload{
		ID: askID, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Rewrite: rewrite, ScopeArtifactID: scope,
	})
}
