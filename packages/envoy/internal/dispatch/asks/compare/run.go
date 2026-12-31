package compare

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/credentialtext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const saveLimit = 5 * time.Second

// New is a question that a session asks to have compared. ID is a UUID that its command made. The
// question would stand on the issue, or else on the document. Project is "" for a document that
// belongs to an agent's conversation. AskedOf is whom the question names, and Parent the parent of
// its issue.
type New struct {
	ID, Session, Project         string
	IssueKey, ArtifactID, Parent *string
	Question                     string
	Options                      []model.AskOption
	AskedOf                      *string
	Viewer                       model.Viewer
}

// Started is the answer to a start. Reason stands only with the state not_made.
type Started struct {
	ID     string `json:"id"`
	State  string `json:"state" enum:"running,not_made"`
	Reason string `json:"reason,omitempty" closedset:"ask_comparison_reason"`
}

// Start keeps the comparison and gives its run to background, which runs it on the server's own
// time and not on the request's. An id that the session used before starts nothing again. For the
// id of another session it fails with ErrNotFound.
func (c *Comparisons) Start(ctx context.Context, q New, background func(run func(lifetime context.Context))) (Started, error) {
	var public bool
	if err := c.Pool.QueryRow(ctx, `select exists (select from projects where key = $1 and visibility = 'public')`, q.Project).Scan(&public); err != nil {
		return Started{}, fmt.Errorf("read whether the project of a new ask is public: %w", err)
	}
	var end ending
	switch {
	case !public:
		end = notMade(reasonPrivate)
	case c.Judge == nil:
		end = notMade(reasonOff)
	}
	started := c.Clock.Now()
	of := subject{session: q.Session, project: q.Project, issue: q.IssueKey, artifact: q.ArtifactID, askedOf: q.AskedOf}
	var inserted bool
	if err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) (err error) {
		inserted, err = c.insert(ctx, tx, q.ID, of, nil, started, end)
		return err
	}); err != nil {
		return Started{}, err
	}
	if !inserted {
		before, err := readHeld(ctx, c.Pool, heldRow, q.ID, q.Session)
		if err != nil {
			return Started{}, err
		}
		end = ending{outcome: before.outcome, reason: before.reason}
	}
	switch {
	case end.outcome == outcomeNotMade:
		if inserted {
			c.log(ctx, line{id: q.ID, outcome: end.outcome, reason: end.reason, project: q.Project})
		}
		return Started{ID: q.ID, State: outcomeNotMade, Reason: end.reason}, nil
	case inserted:
		background(func(lifetime context.Context) { c.run(lifetime, q, started) })
	}
	return Started{ID: q.ID, State: stateRunning}, nil
}

type finding struct {
	ending
	earlier, named    []string
	model, prompt     string
	searchMS, modelMS *int64
}

func (c *Comparisons) run(lifetime context.Context, q New, started time.Time) {
	deadline := started.Add(contracts.AskComparisonLimit)
	ctx, cancel := c.Clock.WithDeadline(lifetime, deadline)
	defer cancel()
	found := c.compare(ctx, q, started)
	if lifetime.Err() != nil {
		return
	}
	if !c.Clock.Now().Before(deadline) {
		found.ending = notMade(reasonTime)
	}
	saving, stop := c.Clock.WithTimeout(lifetime, saveLimit)
	defer stop()
	tag, err := c.Pool.Exec(saving, endByRun, q.ID, found.outcome, found.reason, found.question, c.Clock.Now(),
		found.earlier, found.named, found.model, found.prompt, found.searchMS, found.modelMS)
	if err != nil {
		c.Log.WarnContext(lifetime, "dispatch: could not save the outcome of an ask comparison", "id", q.ID, "error", err)
		return
	}
	if tag.RowsAffected() == 1 {
		c.log(lifetime, line{
			id: q.ID, outcome: found.outcome, reason: found.reason, project: q.Project, searchMS: found.searchMS, modelMS: found.modelMS,
		})
	}
}

func (c *Comparisons) compare(ctx context.Context, q New, started time.Time) finding {
	found := finding{earlier: []string{}, named: []string{}}
	from := c.Clock.Now()
	earlier, err := c.nearest(ctx, q, started)
	found.searchMS = c.since(from)
	if err != nil {
		reason := reasonSearch
		if errors.Is(err, ErrBusy) {
			reason = reasonTime
		}
		found.ending = c.failed(ctx, q.ID, reason, err)
		return found
	}
	if len(earlier) == 0 {
		found.ending = noMatch()
		return found
	}
	judged := make([]Earlier, len(earlier))
	for index, a := range earlier {
		found.earlier = append(found.earlier, a.id)
		judged[index] = a.judged()
	}

	judging, cancel := c.Clock.WithTimeout(ctx, JudgeLimit)
	defer cancel()
	question := Question{
		Asked: started, Place: placeOf(q.IssueKey), Text: credentialtext.Mask(q.Question), Options: maskedOptions(q.Options),
	}
	from = c.Clock.Now()
	judgment, err := c.Judge.Settling(judging, question, judged)
	found.modelMS, found.model, found.prompt = c.since(from), judgment.Model, judgment.Prompt
	if err != nil {
		reason := reasonModel
		if errors.Is(err, context.DeadlineExceeded) {
			reason = reasonTime
		}
		found.ending = c.failed(judging, q.ID, reason, err)
		return found
	}
	var named []answered
	for _, index := range judgment.Named {
		named = append(named, earlier[index])
	}
	found.ending = endingOf(named, refused(question))
	for _, a := range shown(named) {
		found.named = append(found.named, a.id)
	}
	return found
}

func shown(named []answered) []answered {
	slices.SortStableFunc(named, func(a, b answered) int {
		switch {
		case a.own == b.own:
			return 0
		case a.own:
			return -1
		}
		return 1
	})
	return named[:min(len(named), mostShown)]
}

func (c *Comparisons) nearest(ctx context.Context, q New, started time.Time) ([]answered, error) {
	ids, err := c.Finder.Nearest(ctx, Sought{
		Question: q.Question, Options: q.Options, Project: q.Project, Issue: q.IssueKey, Parent: q.Parent,
		Viewer: q.Viewer, AnsweredBefore: started, Limit: mostEarlier,
	})
	if err != nil {
		return nil, err
	}
	return readAnswered(ctx, c.Pool, q.Viewer, ids)
}

func endingOf(named []answered, own ending) ending {
	if len(named) == 0 {
		return noMatch()
	}
	if holdsOwn(named) {
		return own
	}
	return agentOnly()
}

func (c *Comparisons) failed(ctx context.Context, id, reason string, err error) ending {
	if ctx.Err() != nil {
		return notMade(reasonTime)
	}
	c.Log.WarnContext(ctx, "dispatch: an ask comparison failed", "id", id, "reason", reason, "error", err)
	return notMade(reason)
}

func (c *Comparisons) since(from time.Time) *int64 {
	return new(c.Clock.Now().Sub(from).Milliseconds())
}
