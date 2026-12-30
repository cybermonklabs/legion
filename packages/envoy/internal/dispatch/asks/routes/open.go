package routes

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

const MaxOptions = 8

// Urgencies are the urgencies of an ask.
var Urgencies = []string{"low", "med", "high", "blocking"}

// Owner is the issue or the document that a route opens an ask on, or lists the asks of.
type Owner struct {
	asking.Owner
	// Missing refuses an owner that is not there before the write begins. It may be nil.
	Missing func(ctx context.Context) error
	// Held refuses an owner that is not there or that the caller may not see, for a list that reads the
	// asks in the same round trip.
	Held asking.Held
}

// AskInput is the ask that a create opens and that a comparison compares first.
type AskInput struct {
	Question string             `json:"question" required:"true" description:"The question, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	Kind     string             `json:"kind"`
	Options  []model.AskOption  `json:"options"`
	Multiple *bool              `json:"multiple"`
	Urgency  string             `json:"urgency"`
	Anchor   *model.AnchorInput `json:"anchor"`
	AskedOf  *string            `json:"asked_of" description:"A signed-in person's email; it stays selected even if the issue's assignee changes. When absent the issue assignee or project default receives the ask."`
	Actor    *model.Actor       `json:"actor"`
}

// CreateAskInput is a new ask, and what its writer says of the comparison before it.
type CreateAskInput struct {
	AskInput
	Comparison string `json:"comparison" description:"The id of the comparison that the session started for this question (POST /api/v2/issues/{key}/ask-comparisons), or with force the refusal that it was told of: the id, or its first eight hex digits. No value refuses the ask."`
	Force      bool   `json:"force" description:"Open the ask past the refusal that comparison names, or past none. It is recorded and counted."`
	Unread     bool   `json:"unread" description:"The session could not read the result of comparison, so the ask counts as not compared."`
}

// CreatedAsk is the answer to a create on /api/v1. Comparison is how the create left the comparison
// of the question, and nil where it wrote none.
type CreatedAsk struct {
	displaymodel.AskMentionResponse
	Comparison *compare.Tied `json:"comparison,omitempty"`
}

// CreatedAskV2 is CreatedAsk on /api/v2.
type CreatedAskV2 struct {
	displaymodel.AskWriteV2
	Comparison *compare.Tied `json:"comparison,omitempty"`
}

// Create opens an ask on /api/v1.
func (h *Routes) Create(w http.ResponseWriter, r *http.Request, owner Owner) {
	var input CreateAskInput
	if !h.decode(w, r, &input) {
		return
	}
	opened, suggestions, ok := h.open(w, r, owner, input, nil)
	if !ok {
		return
	}
	h.Kit.Answer(w, http.StatusCreated, displaymodel.WithSuggestions(CreatedAsk{
		AskMentionResponse: displaymodel.AskMentionResponse{ShapedAsk: h.shaped(r, opened.Ask), People: opened.People},
		Comparison:         opened.Comparison,
	}, opened.Advice, suggestions))
}

// CreateV2 opens an ask on /api/v2.
func (h *Routes) CreateV2(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput) {
	written := h.NewWritten(r)
	opened, suggestions, ok := h.open(w, r, owner, input, written.ReadBack)
	if !ok {
		return
	}
	written.people = opened.People
	row, err := written.Row(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusCreated, displaymodel.WithSuggestions(CreatedAskV2{AskWriteV2: row, Comparison: opened.Comparison}, opened.Advice, suggestions))
}

func (h *Routes) open(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput, read asking.ReadBack) (asking.Written, *displaymodel.Suggestions, bool) {
	refused := func(err error) (asking.Written, *displaymodel.Suggestions, bool) {
		h.Kit.Refuse(w, r, err)
		return asking.Written{}, nil, false
	}
	ask, actor, err := h.newAsk(r, owner, input.AskInput)
	if err != nil {
		return refused(err)
	}
	if ask.Compared, err = h.compared(r, input); err != nil {
		return refused(err)
	}
	offered, endOffer := h.Kit.Offer(r, ask.Question)
	defer endOffer()
	if owner.Missing != nil {
		if err := owner.Missing(r.Context()); err != nil {
			return refused(err)
		}
	}
	opened, err := h.Asks.Open(r.Context(), ask, actor, read)
	if err != nil {
		return refused(err)
	}
	committed := h.Clock.Now()
	h.Kit.Wrote(r.Context(), opened.Ask.ID, texttrees.AskWrittenTexts(nil, opened.Ask.Question, opened.Ask.Options), opened.Events...)
	return opened, offered(opened.Ask, committed), true
}

func (h *Routes) newAsk(r *http.Request, owner Owner, input AskInput) (asking.NewAsk, model.Actor, error) {
	actor, session, err := h.Kit.Writer(r, input.Actor)
	if err != nil {
		return asking.NewAsk{}, model.Actor{}, err
	}
	h.Kit.ChargeWriter(r, session, input.Actor)
	ask, err := NewAskOf(input, true)
	if err != nil {
		return asking.NewAsk{}, model.Actor{}, err
	}
	ask.Owner, ask.Quote = owner.Owner, input.Anchor
	if input.AskedOf == nil {
		return ask, actor, nil
	}
	login, err := h.Kit.MayBeAsked(r.Context(), *input.AskedOf, func() (string, error) {
		return h.Asks.Reads.OwnerProject(r.Context(), owner.IssueKey, owner.ArtifactID)
	})
	ask.AskedOf = &login
	return ask, actor, err
}

// NewAskOf is the ask that a request opens, or why its form is refused. questionSent is false for a
// check of a request that is still to say its question: an empty one is not refused then.
func NewAskOf(input AskInput, questionSent bool) (asking.NewAsk, error) {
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
	case slices.Contains(Urgencies, urgency):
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
