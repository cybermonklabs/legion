package routes

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

const MaxOptions = 8

// Owner is the issue or the document that a route opens an ask on, or lists the asks of.
type Owner struct {
	asking.Owner
	// Missing refuses an owner that is not there before the write begins. It may be nil.
	Missing func(ctx context.Context) error
	// Held refuses an owner that is not there or that the caller may not see, for a list that reads the
	// asks in the same round trip.
	Held asking.Held
}

// CreateAskInput is a new ask, and what its writer says of the comparison before it.
type CreateAskInput struct {
	Question   string             `json:"question" required:"true" description:"The question, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	Kind       string             `json:"kind"`
	Options    []model.AskOption  `json:"options"`
	Multiple   *bool              `json:"multiple"`
	Urgency    string             `json:"urgency" closedset:"urgency"`
	Anchor     *model.AnchorInput `json:"anchor"`
	AskedOf    *string            `json:"asked_of" description:"A signed-in person's email; it stays selected even if the issue's assignee changes. When absent the issue assignee or project default receives the ask."`
	Under      *string            `json:"under" description:"The dispatch:// address of the node of the issue's conversation tree the ask is written under: the issue itself, which writes it at the top of the tree, or an ask, a comment, a requirement or a check of the issue, a rejected requirement or check included."`
	After      *string            `json:"after" description:"With under, the dispatch:// address of the node right above the ask's place among the nodes that stand right under under, or under's own address for the first place. The ask stays at that place whatever is written later. A rejected or withdrawn node stays on the page, so after may name it. Without after, the ask stands after every node under under made before it."`
	RespondsTo *string            `json:"responds_to" description:"The dispatch:// address of an earlier ask or comment of the issue that stands right under the same node of the issue's conversation tree as this ask, dispatch://KEY/ask/<id> or dispatch://KEY/comment/<id>: the row this ask responds to. Without under the ask is written under that same node, and without after it stands after that row and the rows that respond to it."`
	Actor      *model.Actor       `json:"actor"`
	Comparison string             `json:"comparison" description:"The id of the comparison of this question: a UUID that the writer makes, sends with dry_run=true and then names again. With force it is the refusal that the writer was told of: the id, or its first eight hex digits. No value refuses the ask."`
	Force      bool               `json:"force" description:"Open the ask past the refusal that comparison names, or past none. It is recorded and counted."`
	Unread     bool               `json:"unread" description:"The writer heard no result of comparison, so the ask counts as not compared."`
}

// CreateAskQuery says whether a create on /api/v2 only compares its ask.
type CreateAskQuery struct {
	DryRun bool `query:"dry_run" description:"Compare the question with those that a person already answered, answer what came of it, and open nothing."`
}

// CreatedAsk is the answer to a create on /api/v1. Comparison is how the create left the comparison
// of the question, and nil where it wrote none.
type CreatedAsk struct {
	displaymodel.AskMentionResponse
	Comparison *compare.Tied `json:"comparison,omitempty"`
}

// CreatedAskV2 is CreatedAsk on /api/v2.
type CreatedAskV2 struct {
	displaymodel.AskCreatedV2
	Comparison *compare.Tied `json:"comparison,omitempty"`
}

// Create opens an ask on /api/v1.
func (h *Routes) Create(w http.ResponseWriter, r *http.Request, owner Owner, keep asking.KeepOpened) {
	var input CreateAskInput
	if !h.decode(w, r, &input) {
		return
	}
	var waitsOn string
	shown := func(opened asking.Written, suggestions *displaymodel.Suggestions) any {
		opened.Ask.WaitingOnPerson = waitsOn
		return h.created(r, opened, suggestions)
	}
	opened, suggestions, ok := h.open(w, r, owner, input, false, func(ctx context.Context, tx pgx.Tx, _ *asks.Reads, opened asking.Written) (err error) {
		if waitsOn, err = asks.WaitsOn(ctx, tx, opened.Ask); err != nil {
			return err
		}
		return h.handOverCreated(w, r, tx, shown(opened, h.Kit.NotOffered()), opened)
	}, keep)
	if ok {
		h.Kit.Answer(w, http.StatusCreated, shown(opened, suggestions))
	}
}

func (h *Routes) handOverCreated(w http.ResponseWriter, r *http.Request, tx pgx.Tx, answer any, opened asking.Written) error {
	return h.Kit.HandOver(w, r, tx, http.StatusCreated, answer, opened.Events, "advice.suggestions")
}

// ReplayCreated answers a repeat of Create whose first answer was lost: the ask as it reads now,
// with what opened kept of the first answer.
func (h *Routes) ReplayCreated(w http.ResponseWriter, r *http.Request, opened asking.Written, suggestions *displaymodel.Suggestions) {
	if !h.mayRepeat(w, r, opened.Sent) {
		return
	}
	caller, err := h.Kit.Caller(r)
	var found asks.Answer
	if err == nil {
		found, err = h.Asks.Reads.Read(r.Context(), asks.Reader{Who: caller.Actor}, asks.Written(opened.Ask.ID))
	}
	if err == nil && len(found.Asks) == 0 {
		err = NoAsk(opened.Ask.ID)
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	opened.Ask = found.Asks[0].Ask
	h.Kit.Answer(w, http.StatusCreated, h.created(r, opened, suggestions))
}

func (h *Routes) created(r *http.Request, opened asking.Written, suggestions *displaymodel.Suggestions) any {
	return displaymodel.WithSuggestions(CreatedAsk{
		AskMentionResponse: displaymodel.AskMentionResponse{ShapedAsk: h.shaped(r, opened.Ask), People: opened.People, Under: opened.Under},
		Comparison:         opened.Comparison,
	}, opened.Advice, suggestions)
}

// CreateV2 opens an ask on /api/v2, or with dry_run only compares it with the answered ones.
func (h *Routes) CreateV2(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput, query CreateAskQuery, keep asking.KeepOpened) {
	if query.DryRun {
		h.compare(w, r, owner, input)
		return
	}
	var row displaymodel.AskWriteV2
	opened, suggestions, ok := h.open(w, r, owner, input, true, func(ctx context.Context, tx pgx.Tx, reads *asks.Reads, opened asking.Written) (err error) {
		if row, err = h.WrittenV2(ctx, r, reads, opened); err != nil {
			return err
		}
		return h.handOverCreated(w, r, tx, createdV2(row, opened, h.Kit.NotOffered()), opened)
	}, keep)
	if ok {
		h.Kit.Answer(w, http.StatusCreated, createdV2(row, opened, suggestions))
	}
}

// ReplayCreatedV2 is ReplayCreated for CreateV2.
func (h *Routes) ReplayCreatedV2(w http.ResponseWriter, r *http.Request, opened asking.Written, suggestions *displaymodel.Suggestions) {
	if !h.mayRepeat(w, r, opened.Sent) {
		return
	}
	row, err := h.writtenV2(r.Context(), r, h.Asks.Reads, opened, func(rows []displaymodel.AskV2) error { return h.anchor(r.Context(), rows) })
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusCreated, createdV2(row, opened, suggestions))
}

// mayRepeat is whether the caller of a repeat may write as sent, the actor that the first request
// named, as newAsk decides it with Writer, which charges nothing: the key charges the repeat. It
// refuses another caller as newAsk does, not as a replay. sent comes from the kept answer, since a
// repeat that waited for the first request has no body left to read.
func (h *Routes) mayRepeat(w http.ResponseWriter, r *http.Request, sent *model.Actor) bool {
	_, _, err := h.Kit.Writer(r, sent)
	if err != nil {
		w.Header().Del(contracts.IdempotencyReplayedHeader)
		h.Kit.Refuse(w, r, err)
	}
	return err == nil
}

func createdV2(row displaymodel.AskWriteV2, opened asking.Written, suggestions *displaymodel.Suggestions) any {
	return displaymodel.WithSuggestions(CreatedAskV2{
		AskCreatedV2: displaymodel.AskCreatedV2{AskWriteV2: row, Under: opened.Under}, Comparison: opened.Comparison,
	}, opened.Advice, suggestions)
}

func (h *Routes) open(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput, located bool, last asking.LastStep, keep asking.KeepOpened) (asking.Written, *displaymodel.Suggestions, bool) {
	refused := func(err error) (asking.Written, *displaymodel.Suggestions, bool) {
		h.Kit.Refuse(w, r, err)
		return asking.Written{}, nil, false
	}
	ask, actor, err := h.newAsk(r, owner, input)
	if err != nil {
		return refused(err)
	}
	ask.Located = located
	ask.Compared = asking.Compared{ID: input.Comparison, Force: input.Force, Unread: input.Unread}
	offered, endOffer := h.Kit.Offer(r, ask.Question)
	defer endOffer()
	if owner.Missing != nil {
		if err := owner.Missing(r.Context()); err != nil {
			return refused(err)
		}
	}
	opened, err := h.Asks.Open(r.Context(), ask, actor, last, keep)
	if err != nil {
		return refused(h.unreadRefused(r.Context(), input.AskedOf, err))
	}
	committed := h.Clock.Now()
	h.Kit.Wrote(r.Context(), opened.Ask.ID, texttrees.AskWrittenTexts(nil, opened.Ask.Question, opened.Ask.Options), opened.CommittedAt, opened.Events...)
	return opened, offered(opened.Ask, committed), true
}

func (h *Routes) newAsk(r *http.Request, owner Owner, input CreateAskInput) (asking.NewAsk, model.Actor, error) {
	actor, session, err := h.Kit.Writer(r, input.Actor)
	if err != nil {
		return asking.NewAsk{}, model.Actor{}, err
	}
	if err := h.Kit.ChargeWriter(r, session, input.Actor); err != nil {
		return asking.NewAsk{}, model.Actor{}, err
	}
	ask, err := NewAskOf(input, true)
	if err != nil {
		return asking.NewAsk{}, model.Actor{}, err
	}
	ask.Owner, ask.Quote, ask.Sent = owner.Owner, input.Anchor, input.Actor
	if input.AskedOf != nil {
		login, err := h.Kit.MayBeAsked(r.Context(), *input.AskedOf, func() (string, error) {
			return h.Asks.Reads.OwnerProject(r.Context(), owner.IssueKey, owner.ArtifactID)
		})
		if err != nil {
			return asking.NewAsk{}, model.Actor{}, err
		}
		ask.AskedOf = &login
	}
	if ask.Under, err = UnderOf(owner.Owner, input); err != nil {
		return asking.NewAsk{}, model.Actor{}, err
	}
	if ask.Under != nil {
		ask.Under.Reader, err = h.Kit.UnderReader(r)
	}
	return ask, actor, err
}

// UnderOf is the place in its issue's conversation tree that a request names for its ask, without the
// reader whose sight judges it, or nil where the request names none, or why its form is refused.
func UnderOf(owner asking.Owner, input CreateAskInput) (*asking.Under, error) {
	if input.After != nil && input.Under == nil {
		return nil, apicode.Refuse(apicode.InvalidAsk, "after places the ask among the nodes under its under: send under with it")
	}
	if input.Under == nil && input.RespondsTo == nil {
		return nil, nil
	}
	if err := refuseUnderBeside(owner, input); err != nil {
		return nil, err
	}
	under := &asking.Under{After: input.After, RespondsTo: input.RespondsTo}
	if input.Under != nil {
		under.Address = *input.Under
	}
	return under, nil
}

func refuseUnderBeside(owner asking.Owner, input CreateAskInput) error {
	member := "under"
	if input.Under == nil {
		member = "responds_to"
	}
	switch {
	case owner.IssueKey == nil:
		return apicode.Refuse(apicode.InvalidAsk,
			"%[1]s places an ask in its issue's conversation tree, and an ask on a project document stands in no tree: send it without %[1]s", member)
	case input.Anchor != nil:
		return apicode.Refuse(apicode.InvalidAsk, "%s and anchor each say where the ask stands: send one of them", member)
	}
	return nil
}

// NewAskOf is the ask that a request opens, or why its form is refused. questionSent is false for a
// check of a request that is still to say its question: an empty one is not refused then.
func NewAskOf(input CreateAskInput, questionSent bool) (asking.NewAsk, error) {
	ask := asking.NewAsk{
		Question: lineending.ToLF(input.Question), Options: linedOptions(input.Options), Multiple: input.Multiple != nil && *input.Multiple,
	}
	var err error
	if ask.Kind, err = askKind(input.Kind); err != nil {
		return asking.NewAsk{}, err
	}
	if err := asking.RefuseOverlong(input.Question, "question"); err != nil {
		return asking.NewAsk{}, err
	}
	if questionSent {
		if err := asking.RefuseEmptyQuestion(ask.Question); err != nil {
			return asking.NewAsk{}, err
		}
	}
	if err := refuseOptions(ask.Options); err != nil {
		return asking.NewAsk{}, err
	}
	if err := asking.RefuseLongWording(ask.Question, ask.Options); err != nil {
		return asking.NewAsk{}, err
	}
	if ask.Urgency, err = askUrgency(input.Urgency); err != nil {
		return asking.NewAsk{}, err
	}
	return ask, nil
}

func linedOptions(options []model.AskOption) []model.AskOption {
	lined := make([]model.AskOption, len(options))
	for index, option := range options {
		option.Label, option.Description = pmdoc.LineFeeds(option.Label), pmdoc.LineFeeds(option.Description)
		lined[index] = option
	}
	return lined
}

func refuseOptions(options []model.AskOption) error {
	if len(options) > MaxOptions {
		return apiform.CountExceeded(apicode.CapExceeded, "options", len(options), MaxOptions)
	}
	seen := make(map[string]struct{}, len(options))
	for index := range options {
		label := strings.TrimSpace(options[index].Label)
		if label == "" {
			return apicode.Refuse(apicode.InvalidAsk, "ask option labels are required")
		}
		if _, duplicate := seen[label]; duplicate {
			return apicode.Refuse(apicode.InvalidAsk, "ask option labels must be unique")
		}
		seen[label] = struct{}{}
		options[index].Label = label
		options[index].ID = ""
	}
	return nil
}

func askUrgency(value string) (string, error) {
	switch urgency := strings.TrimSpace(value); {
	case urgency == "":
		return "med", nil
	case slices.Contains(pmdoc.AskUrgencyChoices, urgency):
		return urgency, nil
	}
	return "", apicode.Refuse(apicode.InvalidAsk, "ask urgency must be low, med, high, or blocking")
}

func askKind(value string) (string, error) {
	switch strings.TrimSpace(value) {
	case "", "question":
		return "question", nil
	case "approval":
		return "", apicode.Refuse(apicode.AskKindInput, "approval asks are server-created only")
	case "action":
		return "", apicode.Refuse(apicode.AskKindInput, "the action ask kind was removed; open a question with the options you want, such as Done / Can't")
	}
	return "", apicode.Refuse(apicode.AskKindInput, "ask kind must be question")
}
