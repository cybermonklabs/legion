package compare

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/credentialtext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Reading is what a session reads of its comparison. State is running, clear, not_made or repeat.
// Reason stands only with not_made, and WouldGoTo and Matches only with repeat.
type Reading struct {
	ID        string  `json:"id"`
	State     string  `json:"state" enum:"running,clear,not_made,repeat"`
	Reason    string  `json:"reason,omitempty" closedset:"ask_comparison_reason"`
	WouldGoTo string  `json:"would_go_to,omitempty"`
	Matches   []Match `json:"matches,omitempty"`
}

// Match is an earlier question that settles the new one, with its answer. Its texts are masked and
// whole. OtherPerson is true where the new question would go to another person than the one who
// answered.
type Match struct {
	Ask         string    `json:"ask"`
	IssueKey    *string   `json:"issue_key"`
	Href        string    `json:"href"`
	Question    string    `json:"question"`
	Chosen      []string  `json:"chosen"`
	Written     *string   `json:"written"`
	AnsweredAt  time.Time `json:"answered_at"`
	AnsweredBy  Answerer  `json:"answered_by"`
	OtherPerson bool      `json:"other_person"`
}

// Answerer is the person whose answer it is, and the agent that gave it for them, if one did.
type Answerer struct {
	User string          `json:"user"`
	Act  *model.ActorAct `json:"act,omitempty"`
}

// Read says how the session's comparison stands. It loads each named question again as viewer sees
// it now, and leaves out one that is gone, open again, or in a project that is private. The
// person's own answers stand first. For the id of another session, and for a comparison whose own
// issue or document viewer no longer sees, it fails with ErrNotFound.
func (c *Comparisons) Read(ctx context.Context, id, session string, viewer model.Viewer) (Reading, error) {
	id, valid := access.CanonicalID(id)
	if !valid {
		return Reading{}, ErrNotFound
	}
	held, err := readHeld(ctx, c.Pool, seenRow, id, session, access.VisibilityArgument(viewer))
	if err != nil {
		return Reading{}, err
	}
	switch held.outcome {
	case "":
		if c.Clock.Now().Before(held.created.Add(contracts.AskComparisonLimit)) {
			return Reading{ID: id, State: stateRunning}, nil
		}
		return Reading{ID: id, State: outcomeNotMade, Reason: reasonTime}, nil
	case outcomeNotMade:
		return Reading{ID: id, State: outcomeNotMade, Reason: held.reason}, nil
	case outcomeRefused:
		return c.repeat(ctx, id, held, viewer)
	}
	return Reading{ID: id, State: stateClear}, nil
}

var seenRow = heldRow + ` and ` + access.ItemOwnerClause("ask_comparisons.issue_key", "ask_comparisons.artifact_id", "$3")

func (c *Comparisons) repeat(ctx context.Context, id string, held held, viewer model.Viewer) (Reading, error) {
	named, err := readAnswered(ctx, c.Pool, viewer, held.named)
	if err != nil {
		return Reading{}, err
	}
	if !holdsOwn(named) {
		return Reading{ID: id, State: stateClear}, nil
	}
	person, err := asks.WaitsOn(ctx, c.Pool, asks.Ask{AskedOf: held.askedOf, IssueKey: held.issue, ArtifactID: held.artifact})
	if err != nil {
		return Reading{}, err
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
	reading := Reading{ID: id, State: stateRepeat, WouldGoTo: person}
	for _, a := range named[:min(len(named), mostShown)] {
		reading.Matches = append(reading.Matches, a.match(person))
	}
	return reading, nil
}

type answered struct {
	id       string
	asked    time.Time
	issue    *string
	address  string
	question string
	options  []model.AskOption
	answer   model.AskAnswer
	own      bool
}

var answeredByID = `
	select a.id::text, a.created_at, a.issue_key, a.project_key, coalesce(a.document_slug, ''), a.question, a.options,
		a.row_state, a.row_answer, a.node_answer
	from ` + rows.Seen(`$2`, rows.ID, rows.CreatedAt, rows.IssueKey, rows.ProjectKey, rows.DocumentSlug, rows.Question, rows.Options,
	rows.RowState, rows.RowAnswer, rows.NodeAnswer) + ` a
	join projects p on p.key = a.project_key and p.visibility = 'public'
	where a.id = any($1::uuid[])`

func readAnswered(ctx context.Context, q store.Queryer, viewer model.Viewer, ids []string) ([]answered, error) {
	found, err := q.Query(ctx, answeredByID, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read answered asks: %w", err)
	}
	held := make(map[string]answered, len(ids))
	var a answered
	var project, slug, state string
	var rowAnswer, nodeAnswer []byte
	if _, err := pgx.ForEachRow(found, []any{&a.id, &a.asked, &a.issue, &project, &slug, &a.question, &a.options, &state, &rowAnswer, &nodeAnswer}, func() error {
		ask, err := asks.ReadAnswer(a.id, state, rowAnswer, nodeAnswer)
		if err != nil || ask.State != asks.StateAnswered {
			return err
		}
		if a.own, err = asks.PersonsOwn(a.id, state, rowAnswer, nodeAnswer); err != nil {
			return err
		}
		ref := text.Ref{ID: a.id, Project: project, Document: slug}
		if a.issue != nil {
			ref.IssueKey = *a.issue
		}
		a.address, a.answer = refs.AskRef(ref), *ask.Answer
		held[a.id] = a
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read answered asks: %w", err)
	}
	var ordered []answered
	for _, id := range ids {
		if a, ok := held[id]; ok {
			ordered = append(ordered, a)
		}
	}
	return ordered, nil
}

func holdsOwn(named []answered) bool {
	return slices.ContainsFunc(named, func(a answered) bool { return a.own })
}

func (a answered) match(wouldGoTo string) Match {
	match := Match{
		Ask: a.id, IssueKey: a.issue, Href: a.address, Question: credentialtext.Mask(a.question).String(), Chosen: []string{},
		AnsweredAt: a.answer.At, AnsweredBy: Answerer{User: a.answer.User, Act: a.answer.Act},
		OtherPerson: wouldGoTo != "" && model.CanonicalLogin(wouldGoTo) != model.CanonicalLogin(a.answer.User),
	}
	for _, label := range a.answer.Selected {
		match.Chosen = append(match.Chosen, credentialtext.Mask(label).String())
	}
	if written := a.written().String(); written != "" {
		match.Written = &written
	}
	return match
}

func (a answered) judged() Earlier {
	descriptions := make(map[string]string, len(a.options))
	for _, option := range a.options {
		descriptions[option.Label] = option.Description
	}
	chosen := make([]string, len(a.answer.Selected))
	for index, label := range a.answer.Selected {
		chosen[index] = label
		if description := descriptions[label]; description != "" {
			chosen[index] += " (" + description + ")"
		}
	}
	options := make([]string, len(a.options))
	for index, option := range a.options {
		options[index] = optionText(option)
	}
	return Earlier{
		Ask: a.id, Own: a.own, Asked: a.asked, Answered: a.answer.At, Place: placeOf(a.issue),
		Question: credentialtext.Mask(a.question),
		Options:  credentialtext.Mask(strings.Join(options, "; ")),
		Answer: credentialtext.Join(" | ",
			credentialtext.Mask(strings.Join(chosen, "; ")).Labelled("Chose: "), a.written().Labelled("Wrote: ")),
	}
}

func (a answered) written() credentialtext.Masked {
	if a.answer.Text == nil {
		return credentialtext.Masked{}
	}
	words := strings.TrimSpace(*a.answer.Text)
	if credentialtext.AboutLoginCode(a.question) {
		return credentialtext.MaskWithCodes(words)
	}
	return credentialtext.Mask(words)
}

func placeOf(issue *string) string {
	if issue == nil {
		return "a project document"
	}
	return *issue
}

func optionText(option model.AskOption) string {
	if option.Description == "" {
		return option.Label
	}
	return option.Label + " — " + option.Description
}

func maskedOptions(options []model.AskOption) []credentialtext.Masked {
	masked := make([]credentialtext.Masked, len(options))
	for index, option := range options {
		masked[index] = credentialtext.Mask(optionText(option))
	}
	return masked
}
