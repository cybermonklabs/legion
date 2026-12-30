package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// AskRead is an ask with what followed it.
type AskRead struct {
	Ask displaymodel.ShapedAsk `json:"ask"`
	displaymodel.AskThread
}

// Get reads an ask with what followed it, on /api/v1.
func (h *Routes) Get(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	read, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (AskRead, error) {
		return h.read(ctx, caller.Actor, id, texttrees.Wanted(r))
	})
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, read)
}

func (h *Routes) read(ctx context.Context, who model.Actor, id string, trees bool) (AskRead, error) {
	found, err := h.Asks.Show(ctx, nil, asks.Reader{Who: who}, asks.One(id).Planned(), asking.Showing{
		Threads: true, Answers: true, Trees: trees,
		AskAt: func(int) string { return "/ask" }, ThreadAt: func(int) string { return "" },
	})
	if err != nil {
		return AskRead{}, err
	}
	ask := found.Asks[0].Wire()
	if ask.AnchorPosition, err = h.Asks.PositionOf(ctx, ask.Anchor, "/ask", found.UndatedBlocks[ask.ID]); err != nil {
		return AskRead{}, err
	}
	reader := h.Kit.Trees(ctx, trees)
	read := AskRead{Ask: displaymodel.ShapedAsk{Ask: ask}, AskThread: shapedThreadOf(ctx, found.Threads, ask.ID, reader)}
	reader.ShapeAsk(&read.Ask)
	reader.Resolve()
	return read, nil
}

func shapedThreadOf(ctx context.Context, threads *asking.Threads, id string, reader *texttrees.Reader) displaymodel.AskThread {
	thread := ShapedThread(threads.Of(id), reader)
	threads.GiveReach(ctx, &thread.AskReach)
	return thread
}

// ShapedThread is what followed an ask, as an answer shows it.
func ShapedThread(thread asking.Thread, reader *texttrees.Reader) displaymodel.AskThread {
	shaped := displaymodel.AskThread{
		Replies:   texttrees.ShapedComments(thread.Replies, reader),
		Edits:     texttrees.AskEdits(thread.Edits, reader),
		Answers:   texttrees.AskAnswers(thread.Answers, reader),
		Followers: thread.Followers,
		AskReach:  displaymodel.AskReach{Claimant: thread.Claimant, Route: thread.Route},
	}
	if shaped.Answers == nil {
		shaped.Answers = []displaymodel.AskAnswerWithTree{}
	}
	return shaped
}

// AskThreadRow is an ask in a page of threads.
type AskThreadRow struct {
	displaymodel.IssueAskRow
	LastActivityAt string `json:"last_activity_at"`
}

// AskThreadPage is a page of the asks on an issue, by the last activity in their threads.
type AskThreadPage struct {
	Threads   []AskThreadRow `json:"threads"`
	Before    *string        `json:"before"`
	Remaining int            `json:"remaining"`
}

// ListOfIssue lists the asks on an issue, or a page of them by their threads, on /api/v1.
func (h *Routes) ListOfIssue(w http.ResponseWriter, r *http.Request) {
	if err := apiform.RefuseThreadPageAtCut(r); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	state, err := ListState(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	threads := r.URL.Query().Get("thread")
	if threads != "" && threads != "1" {
		h.refuse(w, r, apicode.InvalidAskThread, "thread must be 1 or absent")
		return
	}
	page, err := threadpage.Parse(r.URL.Query())
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	document := r.URL.Query()["document"]
	if len(document) > 0 && (len(document) != 1 || !apiform.CanonicalUUID(document[0]) || page != nil) {
		h.refuse(w, r, apicode.InvalidQuery, "document must be one full document ID without thread pagination")
		return
	}
	open := r.URL.Query()["include_issue_open"]
	if len(open) > 0 && (len(open) != 1 || open[0] != "1" || len(document) != 1 || state != asks.StateAll) {
		h.refuse(w, r, apicode.InvalidQuery, "include_issue_open=1 requires document and state=all")
		return
	}
	key := r.PathValue("key")
	shape := rowShape{who: caller.Actor, threads: threads == "1", trees: texttrees.Wanted(r)}
	if page != nil {
		answer, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (AskThreadPage, error) {
			return h.threadPage(ctx, key, state, *page, shape)
		})
		if err != nil {
			h.Kit.Refuse(w, r, err)
			return
		}
		h.Kit.Answer(w, http.StatusOK, answer)
		return
	}
	rows, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) ([]displaymodel.IssueAskRow, error) {
		list := asks.OfIssue(key, state, nil)
		if len(document) == 1 {
			var err error
			if list, err = h.Asks.Reads.AboutDocument(ctx, key, document[0], state, len(open) == 1); err != nil {
				return nil, err
			}
		}
		return h.rows(ctx, list, shape)
	})
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, rows)
}

// ListState reads which asks of an issue its list names: all of them where the query says none.
func ListState(r *http.Request) (string, error) {
	switch state := r.URL.Query().Get("state"); state {
	case "":
		return asks.StateAll, nil
	case asks.StateAll, asks.StateOpen, asks.StateAnswered:
		return state, nil
	}
	return "", apicode.Refuse(apicode.InvalidAskState, "state must be all, open, or answered")
}

type rowShape struct {
	who            model.Actor
	threads, trees bool
}

func (h *Routes) rows(ctx context.Context, list asks.Case, shape rowShape) ([]displaymodel.IssueAskRow, error) {
	at := asof.ElementsOf("")
	listed, err := h.Asks.Show(ctx, nil, asks.Reader{Who: shape.who}, list, asking.Showing{
		Threads: shape.threads, Answers: true, Trees: shape.trees,
		AskAt: at, ThreadAt: func(index int) string { return at(index) + "/thread" },
	})
	if err != nil {
		return nil, err
	}
	reader := h.Kit.Trees(ctx, shape.trees)
	rows := make([]displaymodel.IssueAskRow, len(listed.Asks))
	for index, read := range listed.Asks {
		rows[index].ShapedAsk.Ask, rows[index].LastReply = read.Wire(), read.LastReply
		reader.ShapeAsk(&rows[index].ShapedAsk)
		if shape.threads {
			rows[index].Thread = new(shapedThreadOf(ctx, listed.Threads, read.ID, reader))
		}
	}
	reader.Resolve()
	return rows, nil
}

func (h *Routes) threadPage(ctx context.Context, key, state string, page threadpage.Page, shape rowShape) (AskThreadPage, error) {
	selected, err := h.Asks.Reads.ThreadPageUnchecked(ctx, key, state, page)
	if err != nil {
		return AskThreadPage{}, err
	}
	answer := AskThreadPage{Threads: make([]AskThreadRow, 0, len(selected.Positions)), Before: selected.Before, Remaining: selected.Remaining}
	if len(selected.Positions) == 0 {
		return answer, nil
	}
	rows, err := h.rows(ctx, asks.Picked(selected.IDs()), shape)
	if err != nil {
		return AskThreadPage{}, err
	}
	for index, row := range rows {
		answer.Threads = append(answer.Threads, AskThreadRow{IssueAskRow: row, LastActivityAt: selected.Positions[index].Activity()})
	}
	return answer, nil
}

// ListOfOwner lists the asks of an issue or a document on /api/v1, as the read of a document's asks
// shows them.
func (h *Routes) ListOfOwner(w http.ResponseWriter, r *http.Request, owner Owner) {
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	state, err := ListState(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	rows, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) ([]displaymodel.IssueAskRow, error) {
		return h.rows(ctx, asks.OfOwner(owner.IssueKey, owner.ArtifactID, state, nil), rowShape{who: caller.Actor, trees: texttrees.Wanted(r)})
	})
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	shaped := make([]displaymodel.ShapedAsk, len(rows))
	for index := range rows {
		shaped[index] = rows[index].ShapedAsk
	}
	h.Kit.Answer(w, http.StatusOK, shaped)
}

// OpenAskOwner is the issue or the document that an open ask stands on.
type OpenAskOwner struct {
	Issue    *displaymodel.InboxIssue    `json:"issue,omitempty"`
	Document *displaymodel.InboxDocument `json:"document,omitempty"`
}

// OpenAsk is an ask that still waits.
type OpenAsk struct {
	ID               string                   `json:"id"`
	Ref              string                   `json:"ref"`
	Question         string                   `json:"question"`
	QuestionTree     displaymodel.DisplayTree `json:"question_tree,omitempty"`
	Kind             string                   `json:"kind"`
	Urgency          string                   `json:"urgency"`
	CreatedAt        time.Time                `json:"created_at"`
	AgeSeconds       int64                    `json:"age_seconds"`
	Priority         *int                     `json:"priority"`
	ResolvedPriority *int                     `json:"resolved_priority"`
	PriorityFrom     *string                  `json:"priority_from"`
	Owner            OpenAskOwner             `json:"owner"`
	HumanReplied     bool                     `json:"human_replied"`
	LastReply        *model.AskLastReply      `json:"last_reply"`
	WaitingOn        string                   `json:"waiting_on"`
	WaitingOnPerson  string                   `json:"waiting_on_person"`
}

// OpenAsksResponse are the open asks of a session or of a project.
type OpenAsksResponse struct {
	SessionID      string    `json:"session_id"`
	AsOf           string    `json:"as_of"`
	OpenedSince    bool      `json:"opened_since"`
	Count          int       `json:"count"`
	WaitingOnHuman int       `json:"waiting_on_human"`
	WaitingOnAgent int       `json:"waiting_on_agent"`
	Asks           []OpenAsk `json:"asks"`
}

// ListOpen lists the open asks of a session or of a project, on /api/v1.
func (h *Routes) ListOpen(w http.ResponseWriter, r *http.Request) {
	scope, since, err := openScope(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	answer, err := h.openAsks(r.Context(), caller.Actor, scope, since, texttrees.Wanted(r))
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, answer)
}

func openScope(r *http.Request) (asks.OpenScope, *time.Time, error) {
	query := r.URL.Query()
	scope := asks.OpenScope{Session: strings.TrimSpace(query.Get("author_session")), Project: strings.TrimSpace(query.Get("project"))}
	switch {
	case scope.Session == "" && scope.Project == "":
		return scope, nil, apicode.Refuse(apicode.AuthorSessionOrProjectRequired, "exactly one of author_session or project is required")
	case scope.Session != "" && scope.Project != "":
		return scope, nil, apicode.Refuse(apicode.AuthorSessionOrProjectConflict, "author_session and project are mutually exclusive; supply exactly one")
	}
	values, sent := query["since"]
	if !sent {
		return scope, nil, nil
	}
	if len(values) != 1 {
		return scope, nil, apicode.Refuse(apicode.InvalidSince, "since must be one RFC3339 timestamp")
	}
	since, err := time.Parse(time.RFC3339, values[0])
	if err != nil {
		return scope, nil, apicode.Refuse(apicode.InvalidSince, "since must be an RFC3339 timestamp")
	}
	return scope, &since, nil
}

func (h *Routes) openAsks(ctx context.Context, caller model.Actor, scope asks.OpenScope, since *time.Time, trees bool) (OpenAsksResponse, error) {
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return OpenAsksResponse{}, err
	}
	list, err := h.Asks.Reads.ListOpen(ctx, credential, scope, since)
	if err != nil {
		return OpenAsksResponse{}, err
	}
	answer := OpenAsksResponse{SessionID: scope.Session, AsOf: apiform.Timestamp(list.AsOf), OpenedSince: list.OpenedSince, Asks: []OpenAsk{}}
	if err := json.Unmarshal(list.Asks, &answer.Asks); err != nil {
		return OpenAsksResponse{}, fmt.Errorf("decode open asks: %w", err)
	}
	answer.Count = len(answer.Asks)
	reader, at := h.Kit.Trees(ctx, trees), asof.ElementsOf("/asks")
	_, past := asof.CutFrom(ctx)
	for index := range answer.Asks {
		ask := &answer.Asks[index]
		switch ask.WaitingOn {
		case "human":
			answer.WaitingOnHuman++
		case "agent":
			answer.WaitingOnAgent++
		default:
			return OpenAsksResponse{}, fmt.Errorf("open ask %q has invalid waiting_on %q", ask.ID, ask.WaitingOn)
		}
		if past && ask.WaitingOnPerson == "" {
			asof.LeaveOut(ctx, at(index)+"/waiting_on_person")
		}
		reader.Text(&ask.QuestionTree, ask.Question)
	}
	reader.Resolve()
	return answer, nil
}
