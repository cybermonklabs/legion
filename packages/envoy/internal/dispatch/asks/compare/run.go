package compare

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/credentialtext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// New is a question that Who is about to ask. ID is a UUID that they made for the comparison. The
// question would stand on the issue, or else on the document. AskedOf is whom it names, and Parent the
// parent of its issue. The time of the comparison runs from Started. Viewer is what Who may see then.
// ViewerNow reads afresh what they may see at its call, and gives the refusal of the question where
// their credential has ended or they no longer see its issue or document.
type New struct {
	ID, Project                  string
	Started                      time.Time
	Who                          model.Actor
	IssueKey, ArtifactID, Parent *string
	Question                     string
	Options                      []model.AskOption
	AskedOf                      *string
	Viewer                       model.Viewer
	ViewerNow                    func(ctx context.Context) (now model.Viewer, refusal, err error)
}

// Compare compares q with the questions that a person already answered, writes its row and gives the
// verdict. It reads the questions that the Judge names again, since the Judge can take seconds: one that
// is open again, or that Who may no longer see, settles nothing. A verdict stands only once its row is
// written. It writes none where ViewerNow refuses the question, which is then the error, none where ctx
// ends, and none where lifetime does, which is the server's: the error is then ErrStopped.
func (c *Comparisons) Compare(ctx, lifetime context.Context, q New) (Verdict, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(lifetime, func() { cancel(ErrStopped) })()
	found, err := c.find(ctx, q)
	verdict := Verdict{ID: q.ID, Outcome: found.outcome, Reason: found.reason, Waited: found.detail.Waited}
	if err != nil {
		return verdict, err
	}
	if ctx.Err() != nil {
		return verdict, fmt.Errorf("compare a new ask: %w", context.Cause(ctx))
	}
	saving, stop := c.Clock.WithTimeout(ctx, saveLimit)
	defer stop()
	r := row{id: q.ID, who: q.Who, project: q.Project, issue: q.IssueKey, ending: found.ending, detail: found.detail}
	r.detail.Artifact, r.detail.AskedOf = q.ArtifactID, q.AskedOf
	written, err := c.insert(saving, c.Pool, r)
	if err == nil && !written {
		err = errors.New("the id is in use")
	}
	if err != nil {
		c.Log.WarnContext(ctx, "dispatch: could not write the row of an ask comparison", "id", q.ID, "error", err)
		verdict.Outcome, verdict.Reason = outcomeNotMade, reasonUnrecorded
		return verdict, nil
	}
	c.log(ctx, r)
	if found.outcome == outcomeRefused {
		verdict.WouldGoTo, verdict.Matches = found.goesTo, found.matches
	}
	return verdict, nil
}

type finding struct {
	ending
	detail  detail
	goesTo  string
	matches []Match
}

const mayCompare = `
	select exists (select from projects where key = $1 and visibility = 'public'),
		exists (select from projects p cross join lateral (
			select from near_copy_checks
			where project_key = p.key and kind = 'ask' and created_at >= $2 and detail ? 'model_ms' offset 0) compared
		offset $3)`

func (c *Comparisons) find(ctx context.Context, q New) (finding, error) {
	var public, spent bool
	day := c.Clock.Now().UTC().Truncate(24 * time.Hour)
	if err := c.Pool.QueryRow(ctx, mayCompare, q.Project, day, mostInADay-1).Scan(&public, &spent); err != nil {
		return finding{}, fmt.Errorf("read whether a new ask may be compared: %w", err)
	}
	switch {
	case !public:
		return finding{ending: notMade(reasonPrivate)}, nil
	case c.Judge == nil:
		return finding{ending: notMade(reasonOff)}, nil
	case spent:
		return finding{ending: notMade(reasonDay)}, nil
	case !c.Turns.TryAcquire(1):
		return finding{ending: notMade(reasonTime)}, nil
	}
	defer c.Turns.Release(1)
	deadline := q.Started.Add(contracts.AskComparisonLimit)
	ctx, cancel := c.Clock.WithDeadline(ctx, deadline)
	defer cancel()
	found, refusal := c.compare(ctx, q)
	if !c.Clock.Now().Before(deadline) {
		found.ending, found.detail.Question = notMade(reasonTime), nil
	}
	return found, refusal
}

func (c *Comparisons) compare(ctx context.Context, q New) (found finding, refusal error) {
	failed := func(ctx context.Context, reason string, err error) (finding, error) {
		found.ending = c.failed(ctx, q.ID, reason, err)
		return found, nil
	}
	earlier, err := c.nearest(ctx, q, &found.detail.Waited)
	if errors.Is(err, ErrBusy) {
		return failed(ctx, reasonTime, err)
	}
	if err != nil {
		return failed(ctx, reasonSearch, err)
	}
	if len(earlier) == 0 {
		found.outcome = outcomePassed
		return found, nil
	}
	judged := make([]Earlier, len(earlier))
	for index, a := range earlier {
		found.detail.Compared = append(found.detail.Compared, a.id)
		judged[index] = a.judged()
	}

	question := Question{
		Asked: q.Started, Place: placeOf(q.IssueKey), Text: credentialtext.Mask(q.Question), Options: maskedOptions(q.Options),
	}
	judging, cancel := c.Clock.WithTimeout(ctx, JudgeLimit)
	defer cancel()
	from := c.Clock.Now()
	judgment, err := c.Judge.Settling(judging, question, judged)
	found.detail.ModelMS, found.detail.Model, found.detail.Prompt = c.since(from), judgment.Model, judgment.Prompt
	if errors.Is(err, context.DeadlineExceeded) {
		return failed(judging, reasonTime, err)
	}
	if err != nil {
		return failed(judging, reasonModel, err)
	}

	viewer, refusal, err := q.ViewerNow(ctx)
	if err != nil {
		return failed(ctx, reasonSearch, err)
	}
	if refusal != nil {
		return found, refusal
	}
	named, goesTo, err := c.stillStanding(ctx, q, viewer, earlier, judgment.Named)
	if err != nil {
		return failed(ctx, reasonSearch, err)
	}
	found.outcome, found.goesTo = outcomePassed, goesTo
	for _, a := range named {
		found.detail.Named = append(found.detail.Named, a.id)
		found.matches = append(found.matches, a.match(goesTo))
	}
	switch {
	case len(named) == 0:
	case named[0].own:
		found.outcome, found.detail.Question = outcomeRefused, question.kept()
	default:
		found.detail.ByAgent = true
	}
	return found, nil
}

func (c *Comparisons) nearest(ctx context.Context, q New, waited *Waited) ([]answered, error) {
	sought := Sought{
		Question: q.Question, Options: q.Options, Project: q.Project, Issue: q.IssueKey, Parent: q.Parent,
		Viewer: q.Viewer, AnsweredBefore: q.Started, Limit: mostEarlier,
	}
	from := c.Clock.Now()
	vectors, err := c.Finder.Vectors(ctx, sought)
	waited.EmbedMS = c.since(from)
	if err != nil {
		return nil, err
	}
	from = c.Clock.Now()
	defer func() { waited.SearchMS = c.since(from) }()
	ids, err := c.Finder.Nearest(ctx, sought, vectors)
	if err != nil {
		return nil, err
	}
	return readAnswered(ctx, c.Pool, q.Viewer, ids)
}

func (c *Comparisons) stillStanding(ctx context.Context, q New, viewer model.Viewer, earlier []answered, indexes []int) ([]answered, string, error) {
	if len(indexes) == 0 {
		return nil, "", nil
	}
	ids := make([]string, len(indexes))
	for position, index := range indexes {
		ids[position] = earlier[index].id
	}
	named, err := readAnswered(ctx, c.Pool, viewer, ids)
	if err != nil {
		return nil, "", err
	}
	slices.SortStableFunc(named, func(a, b answered) int {
		switch {
		case a.own == b.own:
			return 0
		case a.own:
			return -1
		}
		return 1
	})
	goesTo, err := asks.WaitsOn(ctx, c.Pool, asks.Ask{AskedOf: q.AskedOf, IssueKey: q.IssueKey, ArtifactID: q.ArtifactID})
	return named[:min(len(named), mostShown)], goesTo, err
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
