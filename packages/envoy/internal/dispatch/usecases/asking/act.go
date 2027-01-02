package asking

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What a person can decide.
const (
	Answered         = "answered"
	Declined         = "declined"
	Approved         = "approved"
	ChangesRequested = "changes_requested"
)

// Act is a decision of a person on an ask, or their review of one document that nobody asked them to review.
type Act struct {
	Outcome string
	// AskID is the ask that the act decides, or "" for a review without a request.
	AskID string
	// Selected are the chosen options of an answer, and Text its words. Text is the reason of every other act.
	Selected []string
	Text     *string
	// EditedAt is when the ask that the person read was edited, or nil for one never edited.
	EditedAt *string
	// WaitingOn is the person whom the ask has to wait on still, or nil where the act does not say.
	WaitingOn *string
	// Versions are the documents that the person read, each with the version read. The correction of an approval takes those
	// of the request that it answered.
	Versions map[string]int
	// Replaces is the id of the act of the same person that this one corrects, or "".
	Replaces string
	// ApproveOnly says that the person's credential answers approval requests alone.
	ApproveOnly bool
}

// Acted is the act that stands now, by its id, with what it decides belongs to. Repeated says that the person had given the same
// one before, so that nothing was written.
type Acted struct {
	ID          string
	Owner       Owner
	Repeated    bool
	Events      []model.Event
	CommittedAt time.Time
}

// ReadAct reads the act in the transaction that wrote it or found that it stands already, before the commit.
type ReadAct func(ctx context.Context, tx store.Tx, acted Acted) error

// Act records a decision of who, whom the caller lets make it and who sees what it names. It settles the documents first: a
// refusal then names the version that an edit made, and an edit that was put back refuses nothing.
func (a *Asks) Act(ctx context.Context, act Act, who model.Actor, read ReadAct) (Acted, error) {
	documents := act.Versions
	decide := a.decideDocument
	if act.AskID != "" {
		ask, err := a.Reads.AskUnchecked(ctx, act.AskID)
		if err != nil {
			return Acted{}, err
		}
		documents, decide = versionsOf(ask), a.decideAsk
	}
	for _, id := range slices.Sorted(maps.Keys(documents)) {
		if err := a.Docs.SettleDocument(store.AsideFromRequest(ctx), id); err != nil {
			slog.Warn("dispatch: decide on a document that did not settle first", "artifact", id, "error", docs.LoggedError(err))
		}
	}
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Acted, error) { return decide(ctx, act, who, read) })
}

// decision is what a request came to. It has no events where the act stands already, and otherwise its id is known once they are stored.
type decision struct {
	id       func() string
	owner    Owner
	events   []*model.Event
	repeated bool
}

func standing(id string, owner Owner) decision {
	return decision{id: func() string { return id }, owner: owner, repeated: true}
}

type deciding func(ctx context.Context, tx store.Tx, ledger *docs.Ledger, dismissed *Dismissal) (decision, error)

func (a *Asks) record(ctx context.Context, hold func(context.Context, store.Tx) error, read ReadAct, decide deciding) (Acted, error) {
	var acted Acted
	var made decision
	var dismissed Dismissal
	committed, err := a.withDocuments(ctx, hold, func(ctx context.Context, tx store.Tx) error {
		acted.ID, acted.Owner, acted.Repeated = made.id(), made.owner, made.repeated
		return read(ctx, tx, acted)
	}, func(joined context.Context, tx store.Tx, ledger *docs.Ledger) (err error) {
		made, err = decide(joined, tx, ledger, &dismissed)
		return err
	})
	if err != nil {
		return Acted{}, err
	}
	dismissed.Note(ctx)
	acted.Events, acted.CommittedAt = stored(made.events), committed
	return acted, nil
}

func (a *Asks) decideAsk(ctx context.Context, act Act, who model.Actor, read ReadAct) (Acted, error) {
	var lock store.OwnerLock
	return a.record(ctx, a.holding(act.AskID, ToChange, &lock), read, func(
		ctx context.Context, tx store.Tx, ledger *docs.Ledger, dismissed *Dismissal,
	) (decision, error) {
		current, err := a.heldAsk(ctx, ledger, lock, act.AskID)
		if err != nil {
			return decision{}, err
		}
		ask, act := current.Ask, act
		owner := Owner{IssueKey: ask.IssueKey}
		if owner.IssueKey == nil {
			owner.ArtifactID = ask.ArtifactID
		}
		if act.Replaces != "" {
			act.Versions = versionsOf(ask)
		}
		if err := act.refuseKind(ask, who); err != nil {
			return decision{}, err
		}
		decisions, err := asks.DecisionsUnchecked(ctx, tx, ask.ID)
		if err != nil {
			return decision{}, err
		}
		switch given, err := act.standsIn(ctx, tx, ask, decisions, who); {
		case err != nil:
			return decision{}, err
		case given != nil:
			return standing(given.ID(), owner), nil
		}
		replaced, err := act.replacedIn(ctx, tx, ask, decisions, who)
		if err != nil {
			return decision{}, err
		}
		if err := a.refuseAct(ctx, tx, ledger, lock, act, ask, replaced); err != nil {
			return decision{}, err
		}
		if act.Outcome == Declined {
			now, err := ledger.Now(ctx)
			if err != nil {
				return decision{}, err
			}
			_, event, err := a.end(ctx, ledger, lock, ask, asks.Resolution(model.AskResolutionDeclined, act.words(), who, now), who, dismissed)
			return decision{id: idOf(event), owner: owner, events: []*model.Event{event}}, err
		}
		answer := act.answer()
		if replaced != nil {
			answer.Replaces = new(replaced.At())
		}
		_, appended, err := a.give(ctx, tx, ledger, lock, ask, answer, who, dismissed, new([]string))
		if err != nil {
			return decision{}, err
		}
		return decision{id: idOf(appended[0]), owner: owner, events: appended}, nil
	})
}

func idOf(event *model.Event) func() string {
	return func() string { return asks.Decided{Event: event.ID}.ID() }
}

func versionsOf(ask asks.Ask) map[string]int {
	if ask.Approval == nil {
		return nil
	}
	versions := make(map[string]int, len(ask.Approval.Documents))
	for _, document := range ask.Approval.Documents {
		versions[document.ArtifactID] = document.Version
	}
	return versions
}

func (act Act) reviews() bool { return act.Outcome == Approved || act.Outcome == ChangesRequested }

func (act Act) words() string {
	if act.Text == nil {
		return ""
	}
	return *act.Text
}

func (act Act) answer() Answer {
	answer := Answer{Selected: act.Selected, Text: act.Text, EditedAt: act.EditedAt, ApproveOnly: act.ApproveOnly}
	switch act.Outcome {
	case Approved:
		answer.Selected = []string{docs.ApprovalOptionApprove}
	case ChangesRequested:
		answer.Selected = []string{docs.ApprovalOptionRequestChanges}
	}
	return answer
}

func (act Act) refuseKind(ask asks.Ask, who model.Actor) error {
	approval := ask.Kind == "approval"
	switch {
	case approval && act.Outcome == Declined:
		return errNotDeclinable()
	case approval && act.Outcome == Answered:
		return apicode.RefuseInput("outcome", apicode.InvalidInput, "outcome must be %s or %s: the ask is an approval request", Approved, ChangesRequested)
	case act.Outcome == Declined && act.Replaces != "":
		return apicode.RefuseInput("replaces", apicode.InvalidInput, "replaces does not go with outcome %s: a decline corrects nothing", Declined)
	case !approval && act.reviews():
		return apicode.RefuseInput("outcome", apicode.InvalidInput, "outcome must be %s or %s: the ask is no approval request", Answered, Declined)
	}
	return RefuseAnswerer(ask.Kind, who, act.ApproveOnly)
}

func (act Act) standsIn(ctx context.Context, tx store.Tx, ask asks.Ask, decisions []asks.Decided, who model.Actor) (*asks.Decided, error) {
	var at time.Time
	switch {
	case !sameText(act.EditedAt, ask.EditedAt) || !maps.Equal(act.Versions, versionsOf(ask)):
		return nil, nil
	case act.Outcome == Declined:
		if ask.Resolution == nil || ask.Resolution.Kind != model.AskResolutionDeclined || ask.Resolution.Reason != act.words() {
			return nil, nil
		}
		at = ask.Resolution.At
	case ask.State == asks.StateAnswered && ask.Answer != nil:
		if answer := act.answer(); !sameOptions(answer.Selected, ask.Answer.Selected) || !sameText(answer.Text, ask.Answer.Text) {
			return nil, nil
		}
		at = ask.Answer.At
	default:
		return nil, nil
	}
	given := slices.IndexFunc(decisions, func(decision asks.Decided) bool { return decision.At().Equal(at) && isLogin(decision.By(), who) })
	if given < 0 {
		return nil, nil
	}
	if stands, err := act.reviewsStand(ctx, tx, ask, decisions[given]); err != nil || !stands {
		return nil, err
	}
	return &decisions[given], nil
}

func sameOptions(one, other []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(one)), slices.Sorted(slices.Values(other)))
}

func isLogin(login string, who model.Actor) bool {
	return model.CanonicalLogin(login) == model.CanonicalLogin(who.ID)
}

// NoAct refuses to correct the act that id names, where the ask or the document has no such act or the caller does not see it.
func NoAct(id string) error {
	return apicode.Refuse(apicode.AnswerNotFound, "replaces names no act on this ask or document: %s", id)
}

func errAnotherPersonsAct() error {
	return apicode.Refuse(apicode.NotAnswerer, "only the person who gave the act that replaces names may correct it")
}

func (act Act) replacedIn(ctx context.Context, tx store.Tx, ask asks.Ask, decisions []asks.Decided, who model.Actor) (*asks.Decided, error) {
	if act.Replaces == "" {
		return nil, nil
	}
	at := slices.IndexFunc(decisions, func(decision asks.Decided) bool { return decision.ID() == act.Replaces })
	if at < 0 {
		review, err := docs.ReviewUnchecked(ctx, tx, act.Replaces)
		switch {
		case err != nil:
			return nil, err
		case review == nil || review.CarriesVersion == nil || !sameText(review.AskID, &ask.ID):
			return nil, NoAct(act.Replaces)
		case !isLogin(review.Actor.ID, who):
			return nil, errAnotherPersonsAct()
		}
		return nil, refuseCarried(ctx, tx, *review)
	}
	if !isLogin(decisions[at].By(), who) {
		return nil, errAnotherPersonsAct()
	}
	return &decisions[at], nil
}

func (a *Asks) refuseAct(
	ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, act Act, ask asks.Ask, replaced *asks.Decided,
) error {
	var replaces *time.Time
	if replaced != nil {
		replaces = new(replaced.At())
	}
	if err := refuseAnswered(ask, replaces); err != nil {
		return err
	}
	if replaced != nil && !ask.Answer.At.Equal(*replaces) {
		return errAnswerChanged()
	}
	// A new version of a document also turns its request away from the person and edits it, so the version comes first.
	if ask.Approval != nil {
		if err := refuseMovedRequest(ctx, tx, ledger, lock, act, ask, replaced); err != nil {
			return err
		}
	}
	if err := refuseMovedWaitingPerson(ctx, tx, ask, act.WaitingOn); err != nil {
		return err
	}
	if !sameText(act.EditedAt, ask.EditedAt) {
		return errAskEdited("decision")
	}
	if act.Outcome != Answered {
		return nil
	}
	switch {
	case !ask.Multiple && len(act.Selected) > 1:
		return apicode.RefuseInput("selected", apicode.InvalidInput, "selected holds %d options, and the ask takes one", len(act.Selected))
	case !areOptions(ask.Options, act.Selected):
		return apicode.RefuseInput("selected", apicode.InvalidInput, "selected must hold labels of the ask's options, each once")
	}
	return nil
}

func refuseMovedWaitingPerson(ctx context.Context, tx store.Tx, ask asks.Ask, expected *string) error {
	if expected == nil {
		return nil
	}
	facts, err := asks.FactsUnchecked(ctx, tx, ask.ID)
	if err != nil {
		return err
	}
	person, err := asks.WaitsOn(ctx, tx, ask)
	if err != nil {
		return err
	}
	if facts.Turn != "human" || person == "" || model.CanonicalLogin(person) != model.CanonicalLogin(*expected) {
		return apicode.Refuse(apicode.AskWaitingPersonChanged, "the ask no longer waits for the expected person")
	}
	return nil
}
