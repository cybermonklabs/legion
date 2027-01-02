package routes

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

const MaxOptions = contracts.DispatchAskOptionsMax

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
	Question         string             `json:"question" required:"true" description:"Authored text, at most 1,000 UTF-16 code units. When authored_question is supplied, question carries the rendered text for older servers."`
	AuthoredQuestion *string            `json:"authored_question,omitempty" description:"Authored text, at most 1,000 UTF-16 code units, when question carries the rendered text for older servers. Dispatch adds the supplied reference and pictures to this text."`
	Ref              string             `json:"ref,omitempty" description:"A Dispatch reference to attach to the question."`
	Pictures         []AskPictureInput  `json:"pictures,omitempty" description:"Images uploaded before the ask, each named by its artifact version reference."`
	Kind             string             `json:"kind"`
	Options          []model.AskOption  `json:"options"`
	Multiple         *bool              `json:"multiple"`
	Urgency          string             `json:"urgency" closedset:"urgency"`
	Anchor           *model.AnchorInput `json:"anchor"`
	AskedOf          *string            `json:"asked_of" description:"A signed-in person's email; it stays selected even if the issue's assignee changes. When absent the issue assignee or project default receives the ask."`
	Under            *string            `json:"under" description:"The dispatch:// address of the node of the issue's conversation tree the ask is written under: the issue itself, which writes it at the top of the tree, or an ask, a comment, a message, a requirement or a check of the issue, a rejected requirement or check included."`
	After            *string            `json:"after" description:"With under, the dispatch:// address of the node right above the ask's place among the nodes that stand right under under, or under's own address for the first place. The ask stays at that place whatever is written later. A rejected or withdrawn node stays on the page, so after may name it. Without after, the ask stands after every node under under made before it."`
	RespondsTo       *string            `json:"responds_to" description:"The dispatch:// address of an earlier ask or comment of the issue that stands right under the same node of the issue's conversation tree as this ask, dispatch://KEY/ask/<id> or dispatch://KEY/comment/<id>: the row this ask responds to. Without under the ask is written under that same node, and without after it stands after that row and the rows that respond to it."`
	Actor            *model.Actor       `json:"actor"`
	Comparison       string             `json:"comparison" description:"The id of the comparison of this question: a UUID that the writer makes, sends with dry_run=true and then names again. With force it is the refusal that the writer was told of: the id, or its first eight hex digits. No value refuses the ask."`
	Force            bool               `json:"force" description:"Open the ask past the refusal that comparison names, or past none. It is recorded and counted."`
	Unread           bool               `json:"unread" description:"The writer heard no result of comparison, so the ask counts as not compared."`
}

// CreateAskQuery says whether a create on /api/v2 only checks and compares its ask.
type CreateAskQuery struct {
	DryRun bool `query:"dry_run" description:"Check the ask and the image uploads it plans as the create and the uploads would, then compare the question with those that a person already answered, answer what came of it, and open nothing."`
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

// AskPictureInput names an uploaded image and its caption.
type AskPictureInput struct {
	Name string `json:"name" required:"true"`
	Ref  string `json:"ref" required:"true"`
}

// CreateAskV2Input is the body of the /api/v2 ask creates: a new ask, and for a dry run the images
// that will be uploaded before it.
type CreateAskV2Input struct {
	CreateAskInput
	Uploads []AskPictureUpload `json:"uploads,omitempty" description:"Images to upload before the ask, for a dry run (the query dry_run=true): each one more picture after pictures, in order. Dispatch gives each upload the address its upload would get once the earlier ones are stored, refuses an upload where the upload itself would be refused, with the code of its case (400 INVALID_INPUT, or 400 CAP_EXCEEDED for a name past its bound), and checks the question with every picture's line. A write that names any upload here is 400 INVALID_ASK."`
}

// AskWriteQuery is the query of the /api/v2 ask edit. dry_run checks the edit, with the image
// uploads its body plans, as the edit and the uploads would check them now, and stores nothing.
type AskWriteQuery struct {
	DryRun bool `query:"dry_run"`
}

// AskPictureUpload describes a planned image upload.
type AskPictureUpload struct {
	Name   string `json:"name" required:"true" description:"The file name that the upload will send, which is also the picture's caption."`
	Size   int    `json:"size" required:"true" description:"File size in bytes."`
	MIME   string `json:"mime" required:"true" description:"Media type to declare when uploading the file."`
	Header string `json:"header" required:"true" format:"byte" description:"Base64-encoded leading bytes used to detect the image type."`
}

// refuseUploadsToWrite refuses planned uploads in a write that is no dry run: an upload is its own
// request, made before the write names its picture.
func refuseUploadsToWrite(uploads []AskPictureUpload) error {
	if len(uploads) > 0 {
		return apicode.Refuse(apicode.InvalidAsk, "uploads plans images for a dry run (the query dry_run=true); a write names its uploaded images in pictures")
	}
	return nil
}

// plannedOpening is the new ask that a dry run checks: the request's, with one more picture for
// each image upload it plans, at the address Dispatch would give the upload. It checks what the
// request itself shows before it plans the uploads.
func (h *Routes) plannedOpening(r *http.Request, owner Owner, input CreateAskV2Input) (CreateAskInput, error) {
	if _, _, err := h.Kit.Writer(r, input.Actor); err != nil {
		return CreateAskInput{}, err
	}
	opening := input.CreateAskInput
	if len(input.Uploads) == 0 {
		return opening, nil
	}
	if _, err := NewAskOf(opening, true, true); err != nil {
		return CreateAskInput{}, err
	}
	uploaded, err := h.Kit.PlanPictures(r.Context(), owner.Owner, input.Uploads)
	if err != nil {
		return CreateAskInput{}, err
	}
	opening.Pictures = append(slices.Clip(opening.Pictures), uploaded...)
	return opening, nil
}

// Create opens an ask on /api/v1.
func (h *Routes) Create(w http.ResponseWriter, r *http.Request, owner Owner, keep asking.KeepOpened) {
	var input CreateAskInput
	if !h.decode(w, r, &input) {
		return
	}
	opened, suggestions, ok := h.open(w, r, owner, input, nil, keep)
	if !ok {
		return
	}
	h.answerCreated(w, r, opened, suggestions)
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
	h.answerCreated(w, r, opened, suggestions)
}

func (h *Routes) answerCreated(w http.ResponseWriter, r *http.Request, opened asking.Written, suggestions *displaymodel.Suggestions) {
	h.Kit.Answer(w, http.StatusCreated, displaymodel.WithSuggestions(CreatedAsk{
		AskMentionResponse: displaymodel.AskMentionResponse{ShapedAsk: h.shaped(r, opened.Ask), People: opened.People, Under: opened.Under},
		Comparison:         opened.Comparison,
	}, opened.Advice, suggestions))
}

// CreateV2 opens an ask on /api/v2. With the query dry_run=true it checks the ask and the image
// uploads it plans as the write and the uploads would, then compares the question with the answered
// ones, and opens nothing.
func (h *Routes) CreateV2(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskV2Input, query CreateAskQuery, keep asking.KeepOpened) {
	if query.DryRun {
		h.compare(w, r, owner, input)
		return
	}
	if err := refuseUploadsToWrite(input.Uploads); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	written := h.NewWritten(r)
	opened, suggestions, ok := h.open(w, r, owner, input.CreateAskInput, written.ReadBack, keep)
	if !ok {
		return
	}
	h.answerCreatedV2(w, r, written, opened, suggestions)
}

// ReplayCreatedV2 is ReplayCreated for CreateV2.
func (h *Routes) ReplayCreatedV2(w http.ResponseWriter, r *http.Request, opened asking.Written, suggestions *displaymodel.Suggestions) {
	if !h.mayRepeat(w, r, opened.Sent) {
		return
	}
	written := h.NewWritten(r)
	if err := written.ReadBack(r.Context(), h.Asks.Reads, opened.Ask.ID); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.answerCreatedV2(w, r, written, opened, suggestions)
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

func (h *Routes) answerCreatedV2(w http.ResponseWriter, r *http.Request, written *Written, opened asking.Written, suggestions *displaymodel.Suggestions) {
	written.people = opened.People
	row, err := written.Row(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusCreated, displaymodel.WithSuggestions(CreatedAskV2{
		AskCreatedV2: displaymodel.AskCreatedV2{AskWriteV2: row, Under: opened.Under}, Comparison: opened.Comparison,
	}, opened.Advice, suggestions))
}

func (h *Routes) open(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput, read asking.ReadBack, keep asking.KeepOpened) (asking.Written, *displaymodel.Suggestions, bool) {
	refused := func(err error) (asking.Written, *displaymodel.Suggestions, bool) {
		h.Kit.Refuse(w, r, err)
		return asking.Written{}, nil, false
	}
	ask, actor, err := h.newAsk(r, owner, input)
	if err != nil {
		return refused(err)
	}
	ask.Compared = asking.Compared{ID: input.Comparison, Force: input.Force, Unread: input.Unread}
	offered, endOffer := h.Kit.Offer(r, ask.Question)
	defer endOffer()
	opened, err := h.Asks.Open(r.Context(), ask, actor, read, keep)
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
	ask, err := h.askOf(r, owner, input)
	return ask, actor, err
}

// askOf is the ask that a request opens on owner, or why it is refused before the write begins.
func (h *Routes) askOf(r *http.Request, owner Owner, input CreateAskInput) (asking.NewAsk, error) {
	ask, err := NewAskOf(input, true, false)
	if err != nil {
		return asking.NewAsk{}, err
	}
	ask.Owner, ask.Quote, ask.Sent = owner.Owner, input.Anchor, input.Actor
	if input.AskedOf != nil {
		login, err := h.Kit.MayBeAsked(r.Context(), *input.AskedOf, func() (string, error) {
			return h.Asks.Reads.OwnerProject(r.Context(), owner.IssueKey, owner.ArtifactID)
		})
		if err != nil {
			return asking.NewAsk{}, err
		}
		ask.AskedOf = &login
	}
	if ask.Under, err = UnderOf(owner.Owner, input); err != nil {
		return asking.NewAsk{}, err
	}
	if ask.Under != nil {
		if ask.Under.Reader, err = h.Kit.UnderReader(r); err != nil {
			return asking.NewAsk{}, err
		}
	}
	if owner.Missing != nil {
		if err := owner.Missing(r.Context()); err != nil {
			return asking.NewAsk{}, err
		}
	}
	return ask, nil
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

// NewAskOf is the ask that a request opens, or why its form is refused. When a
// capability check lacks the question or the uploaded pictures, it checks the wording it knows.
func NewAskOf(input CreateAskInput, questionSent, picturesPending bool) (asking.NewAsk, error) {
	question := input.Question
	if input.AuthoredQuestion != nil {
		question = *input.AuthoredQuestion
		questionSent = true
	}
	ask := asking.NewAsk{
		Question: lineending.ToLF(question),
		Options:  linedOptions(input.Options),
		Multiple: input.Multiple != nil && *input.Multiple,
	}
	var err error
	if ask.Kind, err = askKind(input.Kind); err != nil {
		return asking.NewAsk{}, err
	}
	if err := asking.RefuseOverlong(question, "question"); err != nil {
		return asking.NewAsk{}, err
	}
	if err := refuseAskRef(input.Ref); err != nil {
		return asking.NewAsk{}, err
	}
	var pictures []string
	if len(input.Pictures) > 0 && !picturesPending {
		if pictures, err = askPictureLines(input.Pictures); err != nil {
			return asking.NewAsk{}, err
		}
	}
	// A request that sends its authored wording, a reference or pictures apart from its question
	// comes from a client that knows the record of attachments, and its ask has one. Without any of
	// them, the question is one that an older client rendered, and an edit infers what the ask
	// attached (asking.Edit).
	if input.AuthoredQuestion != nil || input.Ref != "" || len(input.Pictures) > 0 {
		ask.Question, ask.Attachments = asking.RenderQuestion(ask.Question, input.Ref, pictures)
	}
	if questionSent && !picturesPending {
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

func parseAskRef(value string) (text.Ref, bool) {
	if !strings.HasPrefix(value, "dispatch://") || text.ReferenceAt(value, 0) != value {
		return text.Ref{}, false
	}
	ref, ok := text.ParseRef(value, text.Origins{})
	return ref, ok && text.InBound(ref)
}

func refuseAskRef(value string) error {
	if value == "" {
		return nil
	}
	if ref, ok := parseAskRef(value); !ok || ref.IsParty() || ref.Session != "" {
		return apicode.RefuseInput("ref", apicode.InvalidAsk, "ref must be a dispatch:// reference to a Dispatch record")
	}
	return nil
}

var (
	pictureCaptionEscape = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, "`", "\\`")
	pictureCaptionSpace  = regexp.MustCompile(`[\t\n\v\f\r\pZ\x{FEFF}]+`)
)

func askPictureLines(pictures []AskPictureInput) ([]string, error) {
	lines := make([]string, len(pictures))
	for index, picture := range pictures {
		ref, valid := parseAskRef(picture.Ref)
		version, pinned := text.DocumentReferenceVersion(picture.Ref)
		if !valid || ref.Kind != "artifact" || ref.Session != "" || !pinned || version == 0 {
			return nil, apicode.RefuseInput("pictures", apicode.InvalidAsk, "picture reference must name a version of a Dispatch artifact")
		}
		caption := pictureCaptionSpace.ReplaceAllString(pictureCaptionEscape.Replace(picture.Name), " ")
		lines[index] = "![" + caption + "](" + picture.Ref + ")"
	}
	return lines, nil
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
