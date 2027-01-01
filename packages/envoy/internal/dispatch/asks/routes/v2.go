package routes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// AsksV2Query is what GET /asks takes in all its cases.
type AsksV2Query struct {
	AskFiltersV2Query
	ParticipantV2Query
	AskOrderV2Query
	State    string   `query:"state" closedset:"ask_state_or_all"`
	Issue    string   `query:"issue"`
	Artifact string   `query:"artifact"`
	Include  []string `query:"include,comma" enum:"thread,mark,issue_open" renders:"thread"`
}

// AskListV2Query asks for asks across the projects that the caller reads.
type AskListV2Query struct {
	AskFiltersV2Query
	AskOrderV2Query
	State   string   `query:"state" closedset:"ask_state_or_all"`
	Include []string `query:"include,comma" enum:"thread,mark" renders:"thread"`
}

// AskFiltersV2Query are the filters that only asks across projects take.
type AskFiltersV2Query struct {
	Project   []string                    `query:"project"`
	WaitingOn routing.QueryFilter[string] `query:"waiting_on"`
	Agent     string                      `query:"agent"`
	Kind      string                      `query:"kind" enum:"question,approval"`
	IDs       []string                    `query:"ids,comma"`
	Source    string                      `query:"source"`
	From      *time.Time                  `query:"from"`
	To        *time.Time                  `query:"to"`
}

// AskOrderV2Query is the order of a list of asks, a page of it, and the time that it is read at.
type AskOrderV2Query struct {
	routing.AsOfQuery
	routing.PageQuery
	Sort routing.QuerySort `query:"sort" enum:"created_at,priority,last_activity_at" default:"created_at"`
}

// ParticipantV2Query narrows the asks on an issue to those in whose threads somebody wrote.
type ParticipantV2Query struct {
	Participant *string `query:"participant"`
}

// AsksOnIssueV2Query asks GET /asks for the asks on an issue.
type AsksOnIssueV2Query struct {
	AskOrderV2Query
	ParticipantV2Query
	State   string   `query:"state" closedset:"all_or_ask_state" default:"all"`
	Include []string `query:"include,comma" enum:"thread,mark" renders:"thread"`
}

// AsksAboutDocumentV2Query asks GET /asks for the asks about a document.
type AsksAboutDocumentV2Query struct {
	AskOrderV2Query
	State   string   `query:"state" closedset:"all_or_ask_state" default:"all"`
	Include []string `query:"include,comma" enum:"thread,mark,issue_open" renders:"thread"`
}

// AskListV2 is a page of asks, with how many wait on whom.
type AskListV2 struct {
	dispatchwire.Page[displaymodel.AskV2]
	WaitingOnHuman int     `json:"waiting_on_human"`
	WaitingOnAgent int     `json:"waiting_on_agent"`
	AsOf           string  `json:"as_of"`
	Document       *string `json:"document,omitempty"`
}

// AskReadV2Query says what the read of an ask holds beside it.
type AskReadV2Query struct {
	routing.AsOfQuery
	Include []string `query:"include,comma" enum:"thread,mark"`
}

// IssueAsksV2Query asks for the asks on an issue or a document.
type IssueAsksV2Query struct {
	routing.PageQuery
	State   string   `query:"state" closedset:"all_or_ask_state" default:"all"`
	Include []string `query:"include,comma" enum:"thread,mark" renders:"thread"`
}

type including struct {
	threads bool
	marks   string
	trees   bool
	at      func(index int) string
}

var inPage = asof.ElementsOf("/items")

func alone(int) string { return "" }

func (h *Routes) including(w http.ResponseWriter, r *http.Request, include []string, at func(index int) string) (including, bool) {
	read := including{threads: slices.Contains(include, "thread"), trees: texttrees.Wanted(r), at: at}
	if slices.Contains(include, marked) {
		person, ok := h.personWithCredential(w, r)
		if !ok {
			return including{}, false
		}
		read.marks = person.ID
	}
	return read, true
}

const (
	marked         = "mark"
	withIssueOpen  = "issue_open"
	lastActivityAt = "last_activity_at"
)

func (i including) reader(who model.Actor) asks.Reader {
	return asks.Reader{Who: who, Snoozes: i.marks}
}

func (i including) showing() asking.Showing {
	return asking.Showing{
		Threads: i.threads, Answers: true, Trees: i.trees,
		AskAt: i.at, ThreadAt: func(index int) string { return i.at(index) + "/thread" },
	}
}

func (h *Routes) heldAsk(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	held, err := h.Asks.Reads.Held(r.Context(), id)
	switch {
	case err != nil:
		h.Kit.Refuse(w, r, fmt.Errorf("read whether the ask exists: %w", err))
	case !held:
		h.Kit.Refuse(w, r, NoAsk(id))
	}
	return id, held
}

func (h *Routes) readableAsk(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !h.Kit.RequireRead(w, r, NoAsk(id)) {
		return "", false
	}
	if _, err := uuid.Parse(id); err != nil {
		h.Kit.Refuse(w, r, NoAsk(id))
		return "", false
	}
	return id, true
}

// NoAsk refuses an ask that is not there on /api/v2.
func NoAsk(id string) *apicode.Refused {
	return apicode.Refuse(apicode.AskNotFound, "no ask has the id %s", id)
}

// ListV2 lists the asks that the caller may open, on /api/v2.
func (h *Routes) ListV2(w http.ResponseWriter, r *http.Request, query AskListV2Query) {
	if query.Sort.Field == lastActivityAt {
		h.Kit.Refuse(w, r, apicode.Refuse(apicode.InvalidQuery, "sort: last_activity_at orders the asks on one issue or about one document; send issue or artifact with it"))
		return
	}
	if err := refuseListAtCut(r.Context(), query); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	if query.IDs != nil && query.Source != "" {
		h.Kit.Refuse(w, r, apicode.Refuse(apicode.InvalidQuery, "ids, source: each names the asks of the list; send one of them"))
		return
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	include, ok := h.including(w, r, query.Include, inPage)
	if !ok {
		return
	}
	list := query.list(asks.Filter{State: query.State, Projects: query.Project, Session: query.Agent, Kind: query.Kind, From: query.From, To: query.To}, include)
	if query.IDs != nil {
		list.Filter.IDs, list.Filter.State = wholeIDs(query.IDs), cmp.Or(list.Filter.State, asks.StateAll)
	}
	if query.Source != "" {
		source, err := h.source(r.Context(), caller, query.Source)
		if err != nil {
			h.Kit.Refuse(w, r, err)
			return
		}
		list.Source, list.Filter.State = &source, cmp.Or(list.Filter.State, asks.StateAll)
	}
	list.Filter.State = cmp.Or(list.Filter.State, asks.StateOpen)
	switch waitingOn := query.WaitingOn; {
	case waitingOn.None:
		list.Filter.WaitsOnNobody = true
	case waitingOn.Value == "":
	case waitingOn.Value == "me":
		person, ok := h.personWithCredential(w, r)
		if !ok {
			return
		}
		list.Filter.WaitsOn, list.Filter.AwakeAt = &person.ID, new(h.Asks.Reads.Now())
	default:
		login, err := h.Kit.SignedIn(r.Context(), waitingOn.Value)
		if err != nil {
			h.Kit.Refuse(w, r, err)
			return
		}
		list.Filter.WaitsOn = &login
	}
	h.answerList(w, r, caller, list, include)
}

// ListOnIssueV2 lists the asks on the issue with the key as ListV2 does. held refuses an issue that is not
// there or that the caller may not see.
func (h *Routes) ListOnIssueV2(w http.ResponseWriter, r *http.Request, key string, held asking.Held, query AsksOnIssueV2Query) {
	if err := cmp.Or(
		apiform.RefuseFormAtCut(r.Context(), query.Participant != nil, "participant", "who wrote in the thread of an ask is listed at the present only"),
		refuseOrderAtCut(r.Context(), query.Sort),
	); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	filter := asks.Filter{State: query.State, Place: &asks.Place{Issue: key}}
	if query.Participant != nil {
		if *query.Participant == "" {
			h.Kit.Refuse(w, r, apicode.Refuse(apicode.InvalidInput, "participant must be one non-empty login or session ID"))
			return
		}
		filter.Participant = *query.Participant
	}
	h.listPlaced(w, r, held, query.AskOrderV2Query, query.Include, filter)
}

// ListAboutDocumentV2 lists the asks on a project's document, or those about an issue's, as ListV2 does.
// held refuses a document that is not there or that the caller may not see, and judge one that no ask can
// stand on.
func (h *Routes) ListAboutDocumentV2(w http.ResponseWriter, r *http.Request, id string, held asking.Held, judge func(asks.Placed) error, query AsksAboutDocumentV2Query) {
	if err := cmp.Or(
		apiform.RefuseFormAtCut(r.Context(), slices.Contains(query.Include, marked), "include=mark",
			"a person's mark on an ask is kept for the present only, so a list at a past time gives none"),
		refuseOrderAtCut(r.Context(), query.Sort),
	); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.listPlaced(w, r, held, query.AskOrderV2Query, query.Include, asks.Filter{State: query.State, Place: &asks.Place{
		Document: id, WithOpen: slices.Contains(query.Include, withIssueOpen), Judge: func(placed asks.Placed) error {
			if err := judge(placed); err != nil || placed.Issue == nil {
				return err
			}
			return apiform.RefuseFormAtCut(r.Context(), true, "artifact", fmt.Sprintf(
				"the asks about an issue's document are listed at the present only; GET /api/v2/asks?issue=%s&as_of=<time> lists every ask of the issue at that time, "+
					"and each names its document in block_artifact.id, else in anchor.artifact_id", *placed.Issue))
		},
	}})
}

func (h *Routes) listPlaced(w http.ResponseWriter, r *http.Request, held asking.Held, query AskOrderV2Query, members []string, filter asks.Filter) {
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	include, ok := h.including(w, r, members, inPage)
	if !ok {
		return
	}
	list := query.list(filter, include)
	list.Show.Held = held
	h.answerList(w, r, caller, list, include)
}

func (q AskOrderV2Query) list(filter asks.Filter, include including) asking.List {
	filter.Descending = q.Sort.Descending
	switch q.Sort.Field {
	case "priority":
		filter.Order = asks.Urgent
	case lastActivityAt:
		filter.Order = asks.Active
	}
	return asking.List{Filter: filter, Page: asks.Page(q.PageQuery), Snoozes: include.marks, Show: include.showing()}
}

func wholeIDs(named []string) []string {
	ids := make([]string, 0, len(named))
	for _, id := range named {
		if canonical, whole := access.CanonicalID(id); whole {
			ids = append(ids, canonical)
		}
	}
	return ids
}

func (h *Routes) answerList(w http.ResponseWriter, r *http.Request, caller Caller, list asking.List, include including) {
	listed, err := h.Asks.List(r.Context(), caller.Actor, list)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	reader := h.Kit.Trees(r.Context(), texttrees.Wanted(r))
	rows, err := h.finishedV2(r.Context(), caller.Actor, listed.Shown, include, reader)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	for index := range rows {
		if at := listed.Asks[index].LastActivity; at != nil {
			rows[index].LastActivityAt = at.UTC().Format(threadpage.ActivityTime)
		}
	}
	answer, page := AskListV2{WaitingOnHuman: listed.OnHuman, WaitingOnAgent: listed.OnAgent, AsOf: apiform.Timestamp(listed.AsOf)}, routing.PageQuery(list.Page)
	if list.Source == nil {
		answer.Page = routing.NewPage(rows, listed.Total, page)
	} else {
		answer.questions(rows, listed)
		answer.Page = routing.PageOf(answer.Items, page)
	}
	w.Header().Set(contracts.DispatchAsOfHeader, answer.AsOf)
	h.Kit.AnswerTagged(w, r, answer)
}

func (a *AskListV2) questions(rows []displaymodel.AskV2, listed asking.Listed) {
	blocks := map[string][]string{}
	for _, question := range listed.Questions {
		blocks[question.Ask] = append(blocks[question.Ask], question.BlockID)
	}
	a.Items, a.Document = []displaymodel.AskV2{}, &listed.Document
	for _, row := range rows {
		for _, block := range blocks[row.ID] {
			row.QuestionBlockID = block
			a.Items = append(a.Items, row)
			if row.State != asks.StateOpen {
				continue
			}
			switch row.WaitingOn {
			case "human":
				a.WaitingOnHuman++
			case "agent":
				a.WaitingOnAgent++
			}
		}
	}
}

func (h *Routes) source(ctx context.Context, caller Caller, named string) (asking.Source, error) {
	kind, id, found := strings.Cut(named, ":")
	id = strings.TrimSpace(id)
	_, notUUID := uuid.Parse(id)
	isPrefix := mentions.IsIDPrefix(id)
	if !found || !slices.Contains(refs.QuestionSourceKinds, kind) || (notUUID != nil && !isPrefix) {
		return asking.Source{}, apicode.Refuse(apicode.InvalidQuery,
			"source is <kind>:<id>, the kind one of %s and the id a whole uuid or a prefix of one", strings.Join(refs.QuestionSourceKinds, ", "))
	}
	source := asking.Source{Kind: kind, ID: id}
	if !isPrefix {
		return source, nil
	}
	viewer, err := h.Kit.Viewer(ctx, caller.Actor)
	if err != nil {
		return asking.Source{}, err
	}
	source.ID, err = h.Asks.Reads.SourceID(ctx, kind, id, caller.Actor.Recorded(), refs.Viewer{
		Human: caller.Human, Origins: h.Asks.Origins, Projects: viewer,
	})
	return source, err
}

// GetV2 reads an ask on /api/v2. The answer names the document the ask is on only where namesDocument
// is set.
func (h *Routes) GetV2(w http.ResponseWriter, r *http.Request, query AskReadV2Query, namesDocument bool) {
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	if slices.Contains(query.Include, marked) {
		if _, held := h.heldAsk(w, r); !held {
			return
		}
	}
	include, ok := h.including(w, r, query.Include, alone)
	if !ok {
		return
	}
	id := r.PathValue("id")
	found, err := h.one(r.Context(), include.reader(caller.Actor), id, asks.One(id).Resolved(), include.showing())
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	if !namesDocument {
		found.Asks[0].Document = nil
	}
	rows, err := h.finishedV2(r.Context(), caller.Actor, found, include, h.Kit.Trees(r.Context(), texttrees.Wanted(r)))
	if err == nil {
		err = h.anchor(r.Context(), rows, found.UndatedBlocks)
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, rows[0])
}

func (h *Routes) one(ctx context.Context, reader asks.Reader, id string, ask asks.Case, showing asking.Showing) (asking.Shown, error) {
	if _, err := uuid.Parse(id); err != nil {
		return asking.Shown{}, NoAsk(id)
	}
	found, err := h.Asks.Show(ctx, nil, reader, ask, showing)
	if errors.Is(err, asks.ErrNone) {
		err = NoAsk(id)
	}
	return found, err
}

// ListOfOwnerV2 lists the asks on an issue or a document on /api/v2.
func (h *Routes) ListOfOwnerV2(w http.ResponseWriter, r *http.Request, owner Owner, query IssueAsksV2Query) {
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	held := owner.Held
	if slices.Contains(query.Include, marked) {
		if err := h.Asks.Check(r.Context(), held); err != nil {
			h.Kit.Refuse(w, r, err)
			return
		}
	}
	include, ok := h.including(w, r, query.Include, inPage)
	if !ok {
		return
	}
	show := include.showing()
	show.Held = held
	listed, err := h.Asks.Show(r.Context(), nil, include.reader(caller.Actor),
		asks.OfOwner(owner.IssueKey, owner.ArtifactID, query.State, new(asks.Page(query.PageQuery))), show)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	rows, err := h.finishedV2(r.Context(), caller.Actor, listed, include, h.Kit.Trees(r.Context(), texttrees.Wanted(r)))
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, routing.NewPage(rows, listed.Total, query.PageQuery))
}

// RowsV2 reads the asks of a list as /api/v2 shows them, without their threads, and names those that
// the list leaves out since a stored value of each cannot be read.
func (h *Routes) RowsV2(ctx context.Context, who model.Actor, list asks.Case, trees bool) ([]displaymodel.AskV2, []*asks.UndecodableError, error) {
	listed, err := h.Asks.Show(ctx, nil, asks.Reader{Who: who}, list.Resolved(), asking.Showing{})
	if err != nil {
		return nil, nil, err
	}
	rows, err := h.finishedV2(ctx, who, listed, including{}, h.Kit.Trees(ctx, trees))
	return rows, listed.Undecoded, err
}

func (h *Routes) finishedV2(ctx context.Context, who model.Actor, shown asking.Shown, include including, reader *texttrees.Reader) ([]displaymodel.AskV2, error) {
	if len(shown.Asks) > 0 && !shown.Resolved {
		return nil, errors.New("an /api/v2 read of asks did not resolve the priority of their issues, which every ask row carries")
	}
	rows := rowsV2(shown.Asks, include.marks != "")
	if err := h.hidePrioritySources(ctx, who, shown.Viewer, rows); err != nil {
		return nil, err
	}
	if include.marks != "" {
		for index := range rows {
			asof.LeaveOut(ctx, include.at(index)+"/mark/snoozed_until")
		}
	}
	if include.threads {
		for index := range rows {
			rows[index].Thread = new(shapedThreadOf(ctx, shown.Threads, rows[index].ID, reader))
		}
	}
	return rows, finishV2(rows, reader)
}

func (h *Routes) hidePrioritySources(ctx context.Context, who model.Actor, viewer *model.Viewer, rows []displaymodel.AskV2) error {
	for index := range rows {
		row := &rows[index]
		if row.PriorityFrom == nil {
			continue
		}
		if viewer == nil {
			resolved, err := h.Kit.Viewer(ctx, who)
			if err != nil {
				return err
			}
			viewer = &resolved
		}
		if !access.ShowsIssueKey(*viewer, *row.PriorityFrom) {
			row.PriorityFrom = nil
		}
	}
	return nil
}

func (h *Routes) anchor(ctx context.Context, rows []displaymodel.AskV2, undated map[string]bool) error {
	for index := range rows {
		position, err := h.Asks.PositionOf(ctx, rows[index].Anchor, "", undated[rows[index].ID])
		if err != nil {
			return err
		}
		rows[index].AnchorPosition = position
	}
	return nil
}

func rowsV2(shown []asks.Shown, marked bool) []displaymodel.AskV2 {
	rows := make([]displaymodel.AskV2, len(shown))
	for index, read := range shown {
		row := &rows[index]
		row.Ask, row.LastReply, row.ScopeArtifactID = read.Wire(), read.LastReply, textOf(read.ScopeDocument)
		if issue := read.Issue; issue != nil {
			row.Issue = &displaymodel.InboxIssue{Key: issue.Key, Title: issue.Title, Status: issue.Status, Assignee: issue.Assignee}
			row.Priority, row.ResolvedPriority, row.PriorityFrom = issue.Priority, issue.ResolvedPriority, issue.PriorityFrom
		}
		if read.Document != nil {
			row.Document = new(displaymodel.InboxDocument(*read.Document))
		}
		if marked {
			row.Mark = &displaymodel.AskMarkV2{Kind: "ask", ID: read.ID}
			if read.SnoozedUntil != nil {
				row.Mark.SnoozedUntil = new(apiform.Timestamp(*read.SnoozedUntil))
			}
		}
	}
	return rows
}

func finishV2(rows []displaymodel.AskV2, reader *texttrees.Reader) error {
	for index := range rows {
		row := &rows[index]
		if row.Ask.OpenedEventID == nil {
			return fmt.Errorf("the /api/v2 read of ask %s found no ask.opened event id, which every ask row carries", row.ID)
		}
		row.OpenedEventID = *row.Ask.OpenedEventID
		row.Ref = refOf(*row)
		reader.ShapeAsk(&row.ShapedAsk)
	}
	reader.Resolve()
	return nil
}

func refOf(row displaymodel.AskV2) string {
	ref := text.Ref{Kind: "ask", ID: row.ID}
	switch {
	case row.IssueKey != nil:
		ref.IssueKey = *row.IssueKey
	case row.Document != nil:
		ref.Project, ref.Document = row.Document.Project, row.Document.Slug
	}
	return refs.AskRef(ref)
}

// Written is the answer to a write on /api/v2: the ask as its transaction left it.
type Written struct {
	routes *Routes
	who    model.Actor
	rows   []displaymodel.AskV2
	people []string
}

// NewWritten returns the answer to a write that r makes. Its ReadBack fills it.
func (h *Routes) NewWritten(r *http.Request) *Written {
	caller, _ := h.Kit.Caller(r)
	return &Written{routes: h, who: caller.Actor}
}

// ReadBack is an asking.ReadBack.
func (written *Written) ReadBack(ctx context.Context, reads *asks.Reads, id string) error {
	found, err := reads.Read(ctx, asks.Reader{Who: written.who}, asks.Written(id))
	if err != nil {
		return err
	}
	if len(found.Asks) == 0 {
		return NoAsk(id)
	}
	written.rows = rowsV2(found.Asks, false)
	return nil
}

// Row is the ask as /api/v2 shows it to its writer.
func (written *Written) Row(r *http.Request) (displaymodel.AskWriteV2, error) {
	if err := written.routes.anchor(r.Context(), written.rows, nil); err != nil {
		return displaymodel.AskWriteV2{}, err
	}
	if err := finishV2(written.rows, written.routes.Kit.Trees(r.Context(), texttrees.Wanted(r))); err != nil {
		return displaymodel.AskWriteV2{}, err
	}
	row := written.rows[0].AskWriteV2
	row.People = written.people
	return row, nil
}

func (h *Routes) answerWritten(w http.ResponseWriter, r *http.Request, written *Written) {
	row, err := written.Row(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, row)
}
