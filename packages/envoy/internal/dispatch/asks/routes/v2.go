package routes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	askops "github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// AskListV2 is a page of asks, with how many wait on whom.
//
//go:fix inline
type AskListV2 = askops.AskListV2

// IssueAsksV2Query asks for the asks on an issue or a document.
type IssueAsksV2Query struct {
	routing.AsOfQuery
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

func (h *Routes) including(r *http.Request, include []string, at func(index int) string) (including, error) {
	read := including{threads: slices.Contains(include, "thread"), trees: texttrees.Wanted(r), at: at}
	if slices.Contains(include, marked) {
		person, err := h.Kit.Person(r)
		if err != nil {
			return including{}, err
		}
		read.marks = person.ID
	}
	return read, nil
}

const marked = "mark"

func (i including) reader(who model.Actor) asks.Reader {
	return asks.Reader{Who: who, Snoozes: i.marks}
}

func (i including) showing() asking.Showing {
	return asking.Showing{
		Threads: i.threads, Answers: true, Trees: i.trees,
		AskAt: i.at, ThreadAt: func(index int) string { return i.at(index) + "/thread" },
	}
}

func (h *Routes) heldAsk(r *http.Request) (string, error) {
	id := r.PathValue("id")
	return id, h.holds(r, id, NoAsk(id))
}

func (h *Routes) holds(r *http.Request, id string, missing error) error {
	held, err := h.Asks.Reads.Held(r.Context(), id)
	switch {
	case err != nil:
		return fmt.Errorf("read whether the ask exists: %w", err)
	case !held:
		return missing
	}
	return nil
}

func (h *Routes) readableAsk(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if err := h.Kit.RequireRead(r, NoAsk(id)); err != nil {
		return "", err
	}
	if _, err := uuid.Parse(id); err != nil {
		return "", NoAsk(id)
	}
	return id, nil
}

// NoAsk refuses an ask that is not there on /api/v2.
//
//go:fix inline
func NoAsk(id string) *apicode.Refused { return askops.NoAsk(id) }

// ListV2 lists the asks that the caller may open, on /api/v2.
func (h *Routes) ListV2(r *http.Request, in *askops.ListInput) (AskListV2, error) {
	if err := cmp.Or(refuseNamed(in), refuseUnordered(in)); err != nil {
		return AskListV2{}, err
	}
	if err := refuseListAtCut(r.Context(), in); err != nil {
		return AskListV2{}, err
	}
	caller, err := h.Kit.Caller(r)
	if err != nil {
		return AskListV2{}, err
	}
	include, err := h.including(r, in.Include, inPage)
	if err != nil {
		return AskListV2{}, err
	}
	sort, descending := strings.CutPrefix(in.Sort, "-")
	if namesAsks(in) && !in.Address().Query().Has("sort") {
		sort = "created_at"
	}
	list := asking.List{Page: asks.Page(in.Query()), Snoozes: include.marks, Show: include.showing(), Filter: asks.Filter{
		Issue: in.Issue, Artifact: in.Artifact, Kind: in.Kind, State: in.State, Projects: in.Project, Session: in.AuthorSession, From: given(in.From), To: given(in.To),
		Created: sort == "created_at", Active: byActivity(in), Author: in.Author, Descending: descending,
	}}
	if namesAsks(in) {
		list.Filter.State, list.Filter.OwnState = cmp.Or(list.Filter.State, asks.StateAll), true
	}
	if namesIDs(in) {
		list.Filter.IDs = []string{}
		for _, id := range in.IDs {
			if canonical, whole := access.CanonicalID(id); whole {
				list.Filter.IDs = append(list.Filter.IDs, canonical)
			}
		}
	}
	if in.Issue != "" || in.Artifact != "" {
		place, err := h.Kit.RequirePlace(r, in.Issue, in.Artifact)
		if err != nil {
			return AskListV2{}, err
		}
		if place.Issue != nil {
			if err := apiform.RefuseFormAtCut(r.Context(), true, "artifact",
				"the asks of one document of an issue are read at the present only, and the list of the issue at a past time names the document of each"); err != nil {
				return AskListV2{}, err
			}
			list.Filter.Issue, list.Filter.Artifact, list.Filter.Document = *place.Issue, "", in.Artifact
		}
		list.Show.Held = place.Held
	}
	paged, err := pageBehind(r.Context(), in, list.Filter)
	if err != nil {
		return AskListV2{}, err
	}
	if paged != nil {
		list.Filter.Behind = paged.Behind
	}
	if in.Source != "" {
		source, err := h.source(r.Context(), caller, in.Source)
		if err != nil {
			return AskListV2{}, err
		}
		list.Source, list.Filter.State = &source, cmp.Or(list.Filter.State, asks.StateAll)
	}
	list.Filter.State = cmp.Or(list.Filter.State, asks.StateOpen)
	switch waitingOn := in.WaitingOn; {
	case waitingOn.None:
		list.Filter.WaitsOnNobody = true
	case waitingOn.Value == "":
	case waitingOn.Value == "me":
		person, err := h.Kit.Person(r)
		if err != nil {
			return AskListV2{}, err
		}
		list.Filter.WaitsOn = &person.ID
	default:
		login, err := h.Kit.SignedIn(r.Context(), waitingOn.Value)
		if err != nil {
			return AskListV2{}, err
		}
		list.Filter.WaitsOn = &login
	}
	listed, err := h.Asks.List(r.Context(), caller.Actor, list)
	if err != nil {
		return AskListV2{}, err
	}
	reader := h.Kit.Trees(r.Context(), texttrees.Wanted(r))
	rows, err := h.finishedV2(r.Context(), caller.Actor, listed.Shown, include, reader)
	if err != nil {
		return AskListV2{}, err
	}
	answer := AskListV2{Count: listed.Total, WaitingOnHuman: listed.OnHuman, WaitingOnAgent: listed.OnAgent, AsOf: apiform.Timestamp(listed.AsOf)}
	if list.Source == nil {
		answer.Page = routing.NewPage(rows, listed.Total, in.Query())
		if paged != nil {
			answer.Next, err = nextPage(*paged, in.Offset, listed)
		}
	} else {
		fillQuestions(&answer, rows, listed)
		answer.Page = routing.PageOf(answer.Items, in.Query())
		answer.Count = answer.Total
	}
	return answer, err
}

func pageBehind(ctx context.Context, in *askops.ListInput, filter asks.Filter) (*resource.PlacePage, error) {
	if !filter.Created && !filter.Active || in.Source != "" {
		if in.PageToken.Set {
			return nil, apicode.Refuse(apicode.InvalidQuery, "page_token: only a list in the order of created_at or of last_activity_at goes on behind a place; send sort=created_at, or page by offset")
		}
		return nil, nil
	}
	order := asks.ByCreation
	if filter.Active {
		order = asks.ByActivity
	}
	if filter.Descending {
		order = order.Reversed()
	}
	request, given := routing.RequestOf(ctx)
	if !given {
		return nil, errors.New("the list of asks has no request to open its page for")
	}
	opened, err := request.OpenPage(nil, order, in.Limit)
	if err != nil {
		return nil, err
	}
	return &resource.PlacePage{Page: *opened, Order: order}, nil
}

func nextPage(page resource.PlacePage, offset int, listed asking.Listed) (*askops.NextPage, error) {
	places := make([]keyset.Place, 0, len(listed.Asks)+1)
	for _, ask := range listed.Asks {
		id, err := uuid.Parse(ask.ID)
		if err != nil {
			return nil, fmt.Errorf("read the place of ask %s: %w", ask.ID, err)
		}
		at := ask.CreatedAt
		if ask.LastActivity != nil {
			at = *ask.LastActivity
		}
		places = append(places, keyset.Place{keyset.IntegerValue(at.UnixMicro()), keyset.UUIDValue(id)})
	}
	if listed.Rest > offset+len(listed.Asks) {
		places = append(places, nil)
	}
	_, next := keyset.Cut(page.Page, places, func(place keyset.Place) keyset.Place { return place })
	return &askops.NextPage{Address: next}, nil
}

const mostIDs = 100

func namesIDs(in *askops.ListInput) bool { return in.Address().Query().Has("ids") }

func namesAsks(in *askops.ListInput) bool { return in.Issue != "" || in.Artifact != "" || namesIDs(in) }

func refuseNamed(in *askops.ListInput) error {
	switch {
	case !namesAsks(in):
		return nil
	case len(in.IDs) > mostIDs:
		return apicode.RefuseInput("ids", apicode.InvalidInput, "ids names %d asks; it names at most %d whole ids", len(in.IDs), mostIDs)
	case in.Issue != "" && in.Artifact != "":
		return apicode.Refuse(apicode.InvalidQuery, "issue, artifact: a list is of one issue or of one document; send one of them")
	case in.Source != "":
		return apicode.Refuse(apicode.InvalidQuery, "source: the questions of a document are read without issue, artifact and ids; send source alone")
	case in.Address().Query().Has("sort") && strings.TrimPrefix(in.Sort, "-") == "priority":
		return apicode.Refuse(apicode.InvalidQuery, "sort: the asks of an issue or a document, and those that ids names, are in the order of created_at; send sort=created_at, sort=-created_at or no sort")
	}
	return nil
}

func byActivity(in *askops.ListInput) bool {
	return strings.TrimPrefix(in.Sort, "-") == asks.ByActivity.Name
}

func refuseUnordered(in *askops.ListInput) error {
	switch author := in.Address().Query().Has("author"); {
	case byActivity(in) && in.Issue == "" && in.Artifact == "":
		return apicode.RefuseInput("sort", apicode.InvalidInput, "sort: last_activity_at is an order of the asks of one issue or of one document; send issue or artifact with it")
	case author && !byActivity(in):
		return apicode.RefuseInput("author", apicode.InvalidInput, "author: it narrows the order of last_activity_at alone; send sort=last_activity_at or sort=-last_activity_at with it")
	case author && in.Author == "":
		return apicode.RefuseInput("author", apicode.InvalidInput, "author: send one login or one session ID")
	}
	return nil
}

func given[T any](sent routing.Optional[T]) *T {
	if !sent.Set {
		return nil
	}
	return &sent.Value
}

func fillQuestions(a *AskListV2, rows []displaymodel.AskV2, listed asking.Listed) {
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
	person, _ := refs.DirectPostReader(caller.Actor)
	source.ID, err = h.Asks.Reads.SourceID(ctx, kind, id, caller.Actor.Recorded(), refs.Viewer{
		Human: person, Origins: h.Asks.Origins, Projects: viewer,
	})
	return source, err
}

// GetV2 reads an ask on /api/v2. The answer names the document the ask is on only where namesDocument
// is set.
func (h *Routes) GetV2(r *http.Request, in *askops.ReadInput, namesDocument bool) (displaymodel.AskV2, error) {
	caller, err := h.Kit.Caller(r)
	if err != nil {
		return displaymodel.AskV2{}, err
	}
	if slices.Contains(in.Include, marked) {
		if _, err := h.heldAsk(r); err != nil {
			return displaymodel.AskV2{}, err
		}
	}
	include, err := h.including(r, in.Include, alone)
	if err != nil {
		return displaymodel.AskV2{}, err
	}
	found, err := h.one(r.Context(), include.reader(caller.Actor), in.ID, asks.One(in.ID).Resolved(), include.showing())
	if err != nil {
		return displaymodel.AskV2{}, err
	}
	if !namesDocument {
		found.Asks[0].Document = nil
	}
	rows, err := h.finishedV2(r.Context(), caller.Actor, found, include, h.Kit.Trees(r.Context(), texttrees.Wanted(r)))
	if err == nil {
		err = h.anchor(r.Context(), rows, found.UndatedBlocks)
	}
	if err != nil {
		return displaymodel.AskV2{}, err
	}
	return rows[0], nil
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
	include, err := h.including(r, query.Include, inPage)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	show := include.showing()
	show.Held = held
	listed, err := h.Asks.Show(r.Context(), nil, include.reader(caller.Actor),
		asks.OfOwner(owner.IssueKey, owner.ArtifactID, query.State, new(asks.Page(query.PageQuery))).Resolved(), show)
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
		if read.LastActivity != nil {
			row.LastActivityAt = read.LastActivity.UTC().Format(threadpage.ActivityTime)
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
