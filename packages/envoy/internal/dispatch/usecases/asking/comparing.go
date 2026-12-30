package asking

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Compared is what the writer of a new ask says of the comparison before it. ID is as
// compare.Tie's Comparison, and Viewer is what the writer may see, where Named is true.
type Compared struct {
	ID            string
	Force, Unread bool
	Viewer        model.Viewer
}

// Named says whether the create leaves a record of the comparison. One that names none and forces
// none is of a client that knows no comparison, or that could not start one.
func (c Compared) Named() bool { return c.Force || c.ID != "" }

// Compare starts the comparison, under id, of an ask that a session is about to open. who is the session.
func (a *Asks) Compare(
	ctx context.Context, id string, ask NewAsk, who model.Actor, viewer model.Viewer, background func(run func(lifetime context.Context)),
) (compare.Started, error) {
	project, err := a.Reads.OwnerProject(ctx, ask.Owner.IssueKey, ask.Owner.ArtifactID)
	if err != nil {
		return compare.Started{}, err
	}
	comparisons := a.Server.Comparisons(id)
	var parent *string
	if key := ask.Owner.IssueKey; key != nil {
		ancestors, err := refs.IssueAncestors(ctx, comparisons.Pool, *key)
		if err != nil {
			return compare.Started{}, err
		}
		if len(ancestors) > 0 {
			parent = &ancestors[0]
		}
	}
	return comparisons.Start(ctx, compare.New{
		ID: id, Session: who.ID, Project: project, IssueKey: ask.Owner.IssueKey, ArtifactID: ask.Owner.ArtifactID, Parent: parent,
		Question: ask.Question, Options: ask.Options, AskedOf: ask.AskedOf, Viewer: viewer,
	}, background)
}

// Comparison says how the session's comparison with the id stands.
func (a *Asks) Comparison(ctx context.Context, id, session string, viewer model.Viewer) (compare.Reading, error) {
	return a.Server.Comparisons(id).Read(ctx, id, session, viewer)
}

// tieComparison records in tx what the create of the ask made of its comparison. A failure is logged and
// takes back its own writes alone, since no comparison may cost a question.
func (a *Asks) tieComparison(ctx context.Context, tx store.Tx, ask NewAsk, askID string, who model.Actor) *compare.Tied {
	if !ask.Compared.Named() {
		return nil
	}
	comparisons := a.Server.Comparisons(ask.Compared.ID)
	tied, err := a.tieOnSavepoint(ctx, tx, comparisons, ask, askID, who)
	if err != nil {
		comparisons.Log.WarnContext(ctx, "dispatch: could not tie an ask comparison to its question", "ask", askID, "error", err)
		return nil
	}
	return tied
}

func (a *Asks) tieOnSavepoint(
	ctx context.Context, tx store.Tx, comparisons *compare.Comparisons, ask NewAsk, askID string, who model.Actor,
) (*compare.Tied, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	project, err := a.Reads.In(savepoint).OwnerProject(ctx, ask.Owner.IssueKey, ask.Owner.ArtifactID)
	if err != nil {
		return nil, err
	}
	var session string
	if who.Kind == "session" {
		session = who.ID
	}
	tied, err := comparisons.TieToAsk(ctx, savepoint, compare.Tie{
		Comparison: ask.Compared.ID, Force: ask.Compared.Force, Unread: ask.Compared.Unread, Ask: askID, Session: session, Project: project,
		IssueKey: ask.Owner.IssueKey, ArtifactID: ask.Owner.ArtifactID, AskedOf: ask.AskedOf, Viewer: ask.Compared.Viewer,
	})
	if err != nil {
		return nil, err
	}
	return tied, savepoint.Commit(ctx)
}
