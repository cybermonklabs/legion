package envoy

import (
	"cmp"
	"encoding/json"
	"flag"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testcheckout"
)

var updateListenerFixtures = flag.Bool("update", false,
	"rewrite the listener's fixtures these tests write, dispatch-frames.json and dispatch-role-sends.json in packages/envoy/cmd/listener/testdata, rather than compare with them")

const listenerFramesFixture = "packages/envoy/cmd/listener/testdata/dispatch-frames.json"

type listenerFrames struct {
	Frames        map[string]string          `json:"frames"`
	Events        map[string]string          `json:"events"`
	QueuedMessage queuedMessage              `json:"queued_message"`
	Requests      map[string]listenerRequest `json:"requests"`
	Actors        map[string]string          `json:"actors"`
	PayloadTypes  map[string]string          `json:"payload_types"`
	Payloads      map[string]string          `json:"payloads"`
	Fields        map[string]map[string]any  `json:"fields"`
}

type listenerRequest struct {
	Method string `json:"method"`
	Target string `json:"target"`
	Reads  string `json:"reads,omitempty"`
	Body   string `json:"body,omitempty"`
}

const (
	requestTarget = "ses_fixture_target"
	requestRole   = "fixture-role"
)

func clientRequests(t *testing.T) map[string]listenerRequest {
	t.Helper()
	made := make(chan listenerRequest, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request to %s: %v", r.URL, err)
		}
		request := listenerRequest{Method: r.Method, Target: r.URL.RequestURI(), Reads: r.Header.Get(listenerwire.ReadsHeader), Body: string(body)}
		select {
		case made <- request:
		default:
			t.Errorf("the client made a second request for one call: %+v", request)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"session_id":"` + requestTarget + `","title":"target","machine_id":"test-machine"}`))
			return
		}
		_, _ = w.Write([]byte(`{"event_id":"e-1","recipient":"` + requestTarget + `"}`))
	}))
	t.Cleanup(listener.Close)
	tokenFile, _ := identityTokenFile(t)
	client := New(listener.URL, WithAccountTokenFile(tokenFile))
	frame := json.RawMessage(`{"delivery":{"attempt":1,"mode":"steer"},"event":{"type":"comment.created"}}`)
	requests := map[string]listenerRequest{}
	for name, call := range map[string]func() error{
		"the read of a session by its id": func() error {
			_, err := client.Session(t.Context(), requestTarget)
			return err
		},
		"a delivery's read of a session by its id": func() error {
			_, err := client.SessionIncludingStopped(t.Context(), requestTarget)
			return err
		},
		"the lookup of a role": func() error {
			_, err := client.Role(t.Context(), requestRole)
			return err
		},
		"a send": func() error {
			_, err := client.Send(t.Context(), SendInput{TargetSession: requestTarget, Message: "a send", Payload: frame, IdempotencyKey: "fixture-send:steer", ControllerDelivery: contracts.ControllerDeliveryDeliberate})
			return err
		},
		"a send for a role": func() error {
			_, err := client.Send(t.Context(), SendInput{TargetSession: requestTarget, Message: "a send for a role", Payload: frame, IdempotencyKey: "fixture-role-send:steer", Role: requestRole, ControllerDelivery: contracts.ControllerDeliveryDeliberate})
			return err
		},
		"a direct Send": func() error {
			const body = "Take this as my next turn."
			direct := frameJSON(t, struct {
				Event    model.Event `json:"event"`
				Delivery any         `json:"delivery"`
			}{frameAPIEvent("", "message.created", frameMessagePayload("", body, "session:"+requestTarget)), map[string]any{"attempt": 1, "mode": "steer"}})
			_, err := client.Send(t.Context(), SendInput{TargetSession: requestTarget, Message: body, Payload: json.RawMessage(direct),
				IdempotencyKey: frameMessage + ":steer", ExpectsReply: contracts.ExpectsReplyOptional,
				DirectSend: &listenerwire.DirectSend{MessageID: frameMessage, Attempt: 1}, ControllerDelivery: contracts.ControllerDeliveryDeliberate})
			return err
		},
		"a Search send": func() error {
			_, err := client.Send(t.Context(), searchSendInput(t, true))
			return err
		},
		"a Search send from a Dispatch whose gate is off": func() error {
			_, err := client.Send(t.Context(), searchSendInput(t, false))
			return err
		},
	} {
		if err := call(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		requests[name] = testwait.Receive(t, "the listener to receive the client's request for "+name, made)
	}
	return requests
}

const searchCapture = "A Search capture for the session"

func searchSendInput(t *testing.T, guarded bool) SendInput {
	t.Helper()
	frame := frameJSON(t, struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{frameAPIEvent("PUB-1", "message.created", frameMessagePayload("PUB-1", searchCapture, "session:"+requestTarget)), map[string]any{"attempt": 1, "mode": "aside"}})
	return SendInput{TargetSession: requestTarget, Message: searchCapture, Payload: json.RawMessage(frame),
		IdempotencyKey: frameMessage + ":search", ExpectsReply: contracts.ExpectsReplyOptional,
		ControllerDelivery: contracts.ControllerDeliverySearch, GuardAutomaticDelivery: guarded}
}

func queuedCopyFrame(t *testing.T, input SendInput) string {
	t.Helper()
	item := contracts.AgentSendEnvelope(input.TargetSession, input.IdempotencyKey, input.EnvelopeMessage())
	item.ControllerDelivery = input.ControllerDelivery
	item.EventID, item.SourceEventID, item.TraceID, item.IssuedAt = "queued-event", "queued-source-event", "queued-trace", frameCreated.UnixMilli()
	return frameJSON(t, item)
}

func queuedCopyFrames(t *testing.T) map[string]string {
	t.Helper()
	deliberate := searchSendInput(t, true)
	deliberate.Message, deliberate.IdempotencyKey, deliberate.ControllerDelivery = "A deliberately addressed message", frameMessage+":aside", contracts.ControllerDeliveryDeliberate
	return map[string]string{
		"a Search copy Dispatch queues for a session no store holds":     queuedCopyFrame(t, searchSendInput(t, true)),
		"a deliberate copy Dispatch queues for a session no store holds": queuedCopyFrame(t, deliberate),
	}
}

type queuedMessage struct {
	TargetSession  string                 `json:"target_session"`
	IdempotencyKey string                 `json:"idempotency_key"`
	Source         string                 `json:"source"`
	Text           string                 `json:"text"`
	Payload        *string                `json:"payload"`
	Urgency        string                 `json:"urgency"`
	ExpectsReply   contracts.ExpectsReply `json:"expects_reply"`
}

const (
	frameSession    = "ses_v"
	framePrivRole   = "legion-priv-priv-1-tester"
	frameMessage    = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	frameParent     = "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	frameBroadcast  = "2d1f0c0e-5b8a-4c1e-9e4b-3f2a1b0c9d8e"
	frameComment    = "6f1c2a3b-4d5e-4f60-8a1b-2c3d4e5f6a7b"
	frameDocument   = "6c1f3a52-0000-4000-8000-000000000001"
	frameDefinition = "3b8e5f2a-7c41-4d9e-a2b6-5e8f1c0d7a93"
	withheldMark    = "WITHHELD-PAYLOAD-MARK"
)

var (
	framePerson   = model.Actor{Kind: "user", ID: "alice"}
	frameReviewer = model.Actor{Kind: "system", ID: "dispatch-reviewer"}
	frameCreated  = time.Date(2026, 11, 23, 20, 0, 0, 0, time.UTC)
)

func frameJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

type publishedIssueEvent struct{ model.IssueEventPayload }

func (event publishedIssueEvent) MarshalJSON() ([]byte, error) {
	stored, err := json.Marshal(event.IssueEventPayload)
	if err != nil {
		return nil, err
	}
	return contracts.WithoutMembers(stored, contracts.StrategicPriorityFields()...)
}

func frameIssueEvent(project, typ string, payload any) model.Event {
	if issue, ok := payload.(model.IssueEventPayload); ok {
		payload = publishedIssueEvent{IssueEventPayload: issue}
	}
	key := project + "-1"
	return model.Event{ID: 41, IssueKey: &key, Project: project, Seq: 7, Type: typ, Actor: framePerson,
		Notify: true, CreatedAt: frameCreated, Payload: payload}
}

func frameDocumentEvent(project, typ string, payload any) model.Event {
	artifact := frameDocument
	return model.Event{ID: 42, ArtifactID: &artifact, Project: project, Seq: 3, Type: typ, Actor: framePerson,
		Notify: true, CreatedAt: frameCreated, Payload: payload}
}

func frameAPIEvent(issue, typ string, payload any) model.Event {
	if issue == "" {
		return model.Event{Type: typ, Actor: framePerson, Payload: payload}
	}
	return model.Event{IssueKey: &issue, Type: typ, Actor: framePerson, Payload: payload}
}

func frameMessagePayload(issue, body, target string) model.MessageEventPayload {
	stored := model.Message{ID: frameMessage, Author: framePerson, Body: body, Target: &target,
		CreatedAt: frameCreated, Deliveries: []model.MessageDelivery{}}
	if issue != "" {
		stored.IssueKey = &issue
	}
	return model.MessageEventPayload{Message: stored}
}

func frameCommentPayload(issue, body string) model.CommentEventPayload {
	stored := model.Comment{ID: frameComment, Author: framePerson, Body: body, CreatedAt: frameCreated,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{}}
	if issue != "" {
		stored.IssueKey = &issue
	} else {
		artifact := frameDocument
		stored.ArtifactID = &artifact
	}
	return model.CommentEventPayload{Comment: stored, ArtifactName: "spec"}
}

func routedFrame(t *testing.T, event model.Event, destination, dedupeKey, role string) string {
	t.Helper()
	item := contracts.Envelope{
		EventID: "dispatch-41", Source: "dispatch", SourceEventID: "41", Topic: destination,
		DedupeKey: "dispatch-41", IssuedAt: frameCreated.UnixMilli(), PayloadSummary: event.Type,
		Payload: frameJSON(t, struct {
			model.Event
			Quiet bool `json:"quiet"`
		}{Event: event}),
		TraceID: "dispatch-41",
		Role:    role,
	}
	if dedupeKey != "" {
		item.DedupeKey = dedupeKey
	}
	return frameJSON(t, item)
}

func sentFrame(t *testing.T, event model.Event, delivery map[string]any, key, role string) string {
	t.Helper()
	frame := frameJSON(t, struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{event, delivery})
	item := contracts.AgentSendEnvelope(frameSession, key, contracts.Message{Source: "dispatch", Text: "approved, go ahead", Payload: &frame})
	item.EventID, item.SourceEventID, item.TraceID, item.IssuedAt = "sent-event", "sent-source-event", "sent-trace", frameCreated.UnixMilli()
	item.Role = role
	return frameJSON(t, item)
}

const textLeftOut = ", its text left out"

var tooLongToKeep = strings.Repeat("a", model.StandInFieldBytes)

var frameLongText = strings.Repeat("é", 160)

func withTextLeftOut(t *testing.T, frame string) string {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal([]byte(frame), &item); err != nil {
		t.Fatal(err)
	}
	item.Payload = model.StandInFrame(item.Payload)
	return frameJSON(t, item)
}

func edgeVerdictFrames(t *testing.T) map[string]string {
	t.Helper()
	own := contracts.LegacyAgentSubject(frameSession)
	privLane := subjectnames.RoleTopic(framePrivRole)
	target := "session:" + frameSession
	mention := map[string]any{"attempt": 1, "mode": "steer", "comment_id": frameComment, "target": target}
	targeted := map[string]any{"attempt": 1, "mode": "steer"}
	mentionKey := contracts.AgentSendDedupeKey(frameSession, model.CommentMentionIdempotencyKey(frameComment, target, "steer", 1))
	frames := map[string]string{}
	for _, p := range []string{"PUB", "PRIV"} {
		issue := p + "-1"
		ownComment := frameIssueEvent(p, "comment.created", frameCommentPayload(issue, p+"'s comment"))
		documentMention := frameAPIEvent("", "comment.created", frameCommentPayload("", "@ses_v please look"))
		artifact := frameDocument
		documentMention.ArtifactID, documentMention.Project = &artifact, p
		issueMessage := frameAPIEvent(issue, "message.created", frameMessagePayload(issue, p+"'s message", target))
		for name, frame := range map[string]string{
			"owner route: " + p + "'s issue event": routedFrame(t, ownComment, own, "", ""),
			"claimant: " + p + "'s claimed issue's event": routedFrame(t,
				frameIssueEvent(p, "issue.updated", map[string]any{"status": "in_progress"}), own, "", ""),
			"primary document author: " + p + "'s document's comment": routedFrame(t,
				frameDocumentEvent(p, "comment.created", frameCommentPayload("", "a note")), own, "", ""),
			"previous claimant: " + p + "'s issue claimed by another": routedFrame(t, frameIssueEvent(p, "issue.claimed",
				map[string]any{"previous_claim": map[string]any{"kind": "session", "id": frameSession}}), own, "", ""),
			"mention, the outbox's copy: " + p + "'s comment": routedFrame(t, ownComment, own, mentionKey, ""),
			"role forward: " + p + "'s issue event on the token's role's lane": routedFrame(t, ownComment, privLane,
				contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: "dispatch-41"}, frameSession), ""),
			"mention, the API's send: " + p + "'s comment": sentFrame(t,
				frameAPIEvent(issue, "comment.created", frameCommentPayload(issue, p+"'s comment")), mention, mentionKey, ""),
			"targeted message: " + p + "'s issue's message":                              sentFrame(t, issueMessage, targeted, "m-1:steer", ""),
			"targeted message for a role, role-marked: " + p + "'s issue's message":      sentFrame(t, issueMessage, targeted, "m-1:steer", framePrivRole),
			"the session's own topic and the token's role mark: " + p + "'s issue event": routedFrame(t, ownComment, own, "", framePrivRole),
			"document mention, as the API sends it: " + p + "'s document":                sentFrame(t, documentMention, mention, mentionKey, ""),
			"withheld log: " + p + "'s comment":                                          routedFrame(t, frameIssueEvent(p, "comment.created", frameCommentPayload(issue, withheldMark+" "+p+"'s comment")), own, "", ""),
		} {
			frames[name] = frame
		}
	}

	frames["a targeted message of the token's project carrying a comment's delivery line"] = sentFrame(t,
		frameAPIEvent("PRIV-1", "message.created", frameMessagePayload("PRIV-1", "PRIV's message", target)), mention, "m-1:steer", "")
	frames["control: the token's project's document event on the document's topic"] = routedFrame(t,
		frameDocumentEvent("PRIV", "artifact.updated", map[string]any{"version": 2}), "notifications.dispatch.document.PRIV.spec.artifact.updated", "", "")
	frames["owner route: INFRA's issue event"] = routedFrame(t,
		frameIssueEvent("INFRA", "comment.created", frameCommentPayload("INFRA-1", "INFRA's comment")), own, "", "")
	contradictory := frameIssueEvent("PRIV", "comment.created", frameCommentPayload("PRIV-1", "private"))
	infraKey := "INFRA-1"
	contradictory.IssueKey = &infraKey
	frames["a Dispatch event of PRIV whose issue key is INFRA's"] = routedFrame(t, contradictory, own, "", "")
	frames["a Dispatch event naming neither a project nor an issue"] = routedFrame(t,
		frameAPIEvent("", "comment.created", frameCommentPayload("", "no project")), own, "", "")
	for _, kind := range contracts.DispatchChildEventTypes() {
		for _, c := range []struct{ project, child string }{{"PRIV", "OTHER-2"}, {"PRIV", "PRIV-2"}, {"ALPHA", "PRIV-2"}} {
			payload := map[string]any{contracts.DispatchChildKeyField: c.child}
			if kind == contracts.DispatchChildStatus {
				payload["from"], payload["to"] = "todo", "in_progress"
			}
			parent := c.project + "-1"
			frames[kind+" on "+parent+", naming the child "+c.child] = routedFrame(t,
				frameIssueEvent(c.project, kind, payload), contracts.DispatchIssueSubject(c.project, parent, kind), "", "")
		}
	}
	alpha := func(kind string) string { return contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", kind) }
	priority := 1
	related := model.IssueEventPayload{
		Issue: model.Issue{
			Key: "ALPHA-1", Title: "The reader's issue", Status: "todo",
			Parent: new("PRIV-2"), BlockedBy: []string{"PRIV-2", "ALPHA-2"}, Needs: []string{"PRIV-2", "ALPHA-2"},
			PriorityFrom: new("PRIV-2"), ResolvedPriority: &priority,
		},
		Ancestors: []string{"PRIV-2", "ALPHA-2"},
		ReferenceChangesPayload: model.ReferenceChangesPayload{ReferencesChanged: []model.ChangedReference{
			{Kind: "issue", ID: "PRIV-2"}, {Kind: "issue", ID: "ALPHA-2"},
		}},
		Forced: &model.ForcedCreate{Past: []string{"PRIV-2", "ALPHA-2"}},
		Cause:  &model.IssueEventCause{Kind: model.IssueEventCauseRank, Issue: "PRIV-2"},
	}
	frames["issue.updated on ALPHA-1, naming PRIV-2 and ALPHA-2 in its relationships"] = routedFrame(t, frameIssueEvent("ALPHA", "issue.updated", related), alpha("issue.updated"), "", "")
	related.Parent, related.PriorityFrom, related.Cause = nil, nil, nil
	related.BlockedBy, related.Needs, related.Ancestors = []string{"ALPHA-2"}, []string{"ALPHA-2"}, []string{"ALPHA-2"}
	related.ReferencesChanged = related.ReferencesChanged[1:]
	related.Forced = &model.ForcedCreate{Past: []string{"ALPHA-2"}}
	frames["issue.updated on ALPHA-1, naming ALPHA-2 alone in its relationships"] = routedFrame(t, frameIssueEvent("ALPHA", "issue.updated", related), alpha("issue.updated"), "", "")
	frames["issue.created on ALPHA-1, naming PRIV's parent, dependency and citation"] = routedFrame(t, frameIssueEvent("ALPHA", "issue.created", model.IssueEventPayload{
		Issue: model.Issue{
			Key: "ALPHA-1", Project: "ALPHA", Number: 1, Title: "Visible issue with relationships", Status: "todo",
			Parent: new("PRIV-1"), BlockedBy: []string{"PRIV-2", "ALPHA-2"}, Needs: []string{"PRIV-2", "ALPHA-2"},
		},
		Ancestors: []string{"PRIV-1"},
		ReferenceChangesPayload: model.ReferenceChangesPayload{ReferencesChanged: []model.ChangedReference{
			{Kind: "issue", ID: "PRIV-3"}, {Kind: "issue", ID: "ALPHA-2"},
		}},
	}), alpha("issue.created"), "", "")
	for _, issue := range []struct{ project, parent string }{{"PRIV", "INFRA-2"}, {"INFRA", "PRIV-2"}} {
		key, parent := issue.project+"-1", issue.parent
		frames["issue.updated on "+key+", naming its parent "+parent] = routedFrame(t, frameIssueEvent(issue.project, "issue.updated", model.IssueEventPayload{
			Issue: model.Issue{Key: key, Title: "The session's issue", Status: "todo", Parent: &parent},
		}), own, "", "")
	}
	frames["issue.updated on PUB-1, blocked by PRIV-2 and PUB-3, under PRIV-9"] = routedFrame(t, frameIssueEvent("PUB", "issue.updated", model.IssueEventPayload{
		Issue:     model.Issue{Key: "PUB-1", Title: "open", Status: "todo", BlockedBy: []string{"PRIV-2", "PUB-3"}},
		Ancestors: []string{"PRIV-9"},
	}), contracts.DispatchIssueSubject("PUB", "PUB-1", "issue.updated"), "", "")
	statusActor := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
	for _, author := range []model.Actor{statusActor, framePerson} {
		event := frameIssueEvent("ALPHA", "comment.created", model.CommentEventPayload{
			Comment: model.Comment{ID: frameComment, Author: author,
				Body: "Dispatch changed the issues below.\n\n- PRIV-2 moved from `triage` to `done` (`include_children`)\n- ALPHA-2 moved from `todo` to `done` (`include_children`)"},
			ReferenceChangesPayload: model.ReferenceChangesPayload{ReferencesChanged: []model.ChangedReference{
				{Kind: "issue", ID: "PRIV-2"}, {Kind: "issue", ID: "ALPHA-2"},
			}},
		})
		event.Actor = author
		frames["a comment on ALPHA-1 listing PRIV-2's move, by "+author.Kind] = routedFrame(t, event, alpha("comment.created"), "", "")
	}
	frames["a reply on ALPHA-1 quoting a block of PRIV, naming its source project"] = routedFrame(t, frameIssueEvent("ALPHA", "comment.created", map[string]any{
		"id": frameComment, "author": framePerson, "body": "This reply stays visible.",
		"reply_block_projects": []string{"PRIV"},
		"reply_block": model.ReplyBlock{Node: "comment/00000000-0000-4000-8000-000000000001#b2", BlockID: "b2",
			Text: "PRIV-2 moved from triage to done", Quote: new("triage")},
	}), alpha("comment.created"), "", "")
	frames["a reply on ALPHA-1 quoting PRIV-2's move, naming no source project"] = routedFrame(t, frameIssueEvent("ALPHA", "comment.created", model.CommentEventPayload{Comment: model.Comment{
		ID: frameComment, Author: framePerson, Body: "This reply stays visible.",
		ReplyBlock: &model.ReplyBlock{
			Node: "comment/00000000-0000-4000-8000-000000000001#b2", BlockID: "b2",
			Text: "- PRIV-2 moved from `triage` to `done` (`include_children`)", Quote: new("triage"),
		},
	}}), alpha("comment.created"), "", "")
	frames["a comment on ROOM-1"+textLeftOut] = withTextLeftOut(t, routedFrame(t,
		frameIssueEvent("ROOM", "comment.created", frameCommentPayload("ROOM-1", tooLongToKeep)),
		contracts.DispatchIssueSubject("ROOM", "ROOM-1", "comment.created"), "", ""))

	conversation := func(change func(*model.MessageEventPayload)) string {
		payload := frameMessagePayload("", "Look at the build.", target)
		if change != nil {
			change(&payload)
		}
		return sentFrame(t, frameAPIEvent("", "message.created", payload), targeted, "m-1:steer", "")
	}
	reply := func(payload *model.MessageEventPayload) {
		parent := frameParent
		payload.InReplyTo, payload.ReplyBody, payload.ThreadTarget = &parent, "Can you look?", target
	}
	replyToLong := func(payload *model.MessageEventPayload) {
		reply(payload)
		payload.ReplyBody = frameLongText
	}
	agentWithLogin := framePerson
	agentWithLogin.Act = &model.ActorAct{Session: "ses_w"}
	agentsMessage, agentsComment := frameMessagePayload("", "Look at the build.", target), frameCommentPayload("PRIV-1", "PRIV's comment")
	agentsMessage.Author, agentsComment.Author = agentWithLogin, agentWithLogin
	byAgent := func(event model.Event) model.Event {
		event.Actor = agentWithLogin
		return event
	}
	documentMention := func(project string) string {
		event := frameAPIEvent("", "comment.created", frameCommentPayload("", "@ses_v please look"))
		artifact := frameDocument
		event.ArtifactID, event.Project = &artifact, project
		return sentFrame(t, event, mention, mentionKey, "")
	}
	for name, frame := range map[string]string{
		"a person's message in the session's own conversation": conversation(nil),
		"a message that an agent wrote with a person's login": sentFrame(t,
			byAgent(frameAPIEvent("", "message.created", agentsMessage)), targeted, "m-1:steer", ""),
		"a comment that an agent wrote with a person's login": sentFrame(t,
			byAgent(frameAPIEvent("PRIV-1", "comment.created", agentsComment)), mention, mentionKey, ""),
		"a person's message in the session's own conversation" + textLeftOut: withTextLeftOut(t, conversation(func(payload *model.MessageEventPayload) {
			payload.Body = tooLongToKeep
		})),
		"the small copy of a person's short message, which keeps its text": withTextLeftOut(t, conversation(nil)),
		"a BTW in the session's own conversation": sentFrame(t, frameAPIEvent("", "message.created", frameMessagePayload("", "fyi", target)),
			map[string]any{"attempt": 2, "mode": "btw"}, "m-1:btw", ""),
		"a reply in the session's own conversation":                         conversation(reply),
		"a reply in the session's own conversation to a long message":       conversation(replyToLong),
		"the small copy of a reply to a long message, which keeps its text": withTextLeftOut(t, conversation(replyToLong)),
		"a broadcast's copy to the session": conversation(func(payload *model.MessageEventPayload) {
			id := frameBroadcast
			payload.BroadcastID = &id
		}),
		"a message whose body the event cut short": conversation(func(payload *model.MessageEventPayload) {
			payload.BodyTruncated = true
		}),
		"a message on no issue aimed at another session": sentFrame(t,
			frameAPIEvent("", "message.created", frameMessagePayload("", "hi", "session:ses_w")), targeted, "m-1:steer", ""),
		"a reply in another session's thread": conversation(func(payload *model.MessageEventPayload) {
			reply(payload)
			payload.ThreadTarget = "session:ses_w"
		}),
		"a message on no issue with a key no direct message carries": conversation(func(payload *model.MessageEventPayload) {
			payload.ReferenceChangesPayload = model.NewReferenceChangesPayload(model.ReferenceChanges{Targets: []model.ChangedReference{{}}})
		}),
		"a message on no issue with its thread's logins": conversation(func(payload *model.MessageEventPayload) {
			payload.ThreadLogins = []string{"alice"}
		}),
		"a message on no issue naming a document": func() string {
			event := frameAPIEvent("", "message.created", frameMessagePayload("", "hi", target))
			artifact := frameDocument
			event.ArtifactID = &artifact
			return sentFrame(t, event, targeted, "m-1:steer", "")
		}(),
		"a message on no issue whose delivery line names a mode and more": sentFrame(t,
			frameAPIEvent("", "message.created", frameMessagePayload("", "hi", target)),
			map[string]any{"attempt": 1, "mode": "steer", "target": target}, "m-1:steer", ""),
		"a message on no issue delivered as a comment's mention": sentFrame(t,
			frameAPIEvent("", "message.created", frameMessagePayload("", "hi", target)), mention, "m-1:steer", ""),
		"a comment mention on the token's project's document whose event names no project":  documentMention(""),
		"a comment mention on the token's project's document whose event names its project": documentMention("PRIV"),
		"a comment mention on another project's document":                                   documentMention("PUB"),
	} {
		frames[name] = frame
	}
	maps.Copy(frames, directPostFrames(t))
	maps.Copy(frames, privateActorFrames(t))
	maps.Copy(frames, projectFrames(t))
	return frames
}

func privateActorFrames(t *testing.T) map[string]string {
	t.Helper()
	const daemon = "legion-daemon:PRIV"
	taken := frameIssueEvent("ALPHA", "workflow.task.changed", map[string]string{"task": "default/work"})
	taken.Actor = model.Actor{Kind: "session", ID: daemon, Project: new("PRIV"), Proven: true,
		Act: &model.ActorAct{Session: daemon, SessionProven: true}}
	taken.Notify = false
	frames := map[string]string{
		"workflow.task.changed on ALPHA-1, by PRIV's daemon": routedFrame(t, taken,
			contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", taken.Type), "", ""),
	}
	for _, kind := range []string{"workflow.task.changed", "plan.recorded"} {
		event := frameIssueEvent("PUB", kind, map[string]string{"issue": "PUB-1", "work": "completed"})
		event.Actor = model.Actor{Kind: "session", ID: daemon, Proven: true}
		frames[kind+" on PUB-1, by PRIV's daemon"] = routedFrame(t, event, contracts.LegacyAgentSubject(frameSession), "", "")
	}
	for name, actor := range map[string]model.Actor{
		"named by its project":                 {Project: new("PRIV")},
		"named by the session it acts through": {Act: &model.ActorAct{Session: daemon}},
	} {
		event := frameIssueEvent("PUB", "workflow.task.changed", map[string]string{"issue": "PUB-1", "work": tooLongToKeep})
		actor.Kind, actor.ID, actor.Origin = "session", "ses_private_writer", &model.ActorOrigin{SessionTitle: "the private plan"}
		event.Actor = actor
		frame := routedFrame(t, event, contracts.LegacyAgentSubject(frameSession), "", "")
		frames["workflow.task.changed on PUB-1, by a session of PRIV "+name] = frame
		frames["workflow.task.changed on PUB-1, by a session of PRIV "+name+textLeftOut] = withTextLeftOut(t, frame)
	}
	writer := model.Actor{Kind: "session", ID: "session-private-document-writer", Project: new("PRIV"), Proven: true}
	sourceAuthor := model.Actor{Kind: "session", ID: "session-source-document-writer", Project: new("PUB"), Proven: true}
	artifact := model.Artifact{
		ID: frameDocument, IssueKey: new("PUB-1"), Project: "PUB", RefKey: "PUB-1/plan-md",
		Slug: "plan-md", Name: "plan.md", Kind: "doc", Role: model.ArtifactRolePlan,
		CreatedBy: writer, CreatedAt: frameCreated,
		Versions: []model.Version{{Number: 1, Authors: []model.Actor{writer}, CreatedAt: frameCreated}},
	}
	revision := model.Version{
		Number: 2, Named: true, Summary: new("Revised the plan."),
		Authors: []model.Actor{writer, sourceAuthor}, CreatedAt: frameCreated,
	}
	for kind, payload := range map[string]map[string]any{
		"artifact.created": {"artifact": artifact},
		"artifact.renamed": {"artifact": artifact, "previous_name": "old-plan.md"},
		"artifact.removed": {"artifact": artifact},
		"artifact.version": {"artifact_id": artifact.ID, "name": artifact.Name, "version": revision},
	} {
		event := frameIssueEvent("PUB", kind, payload)
		event.Actor = writer
		frames[kind+" on PUB-1, by a session of PRIV"] = routedFrame(t, event, contracts.DispatchIssueSubject("PUB", "PUB-1", kind), "", "")
	}
	return frames
}

// directPostFrames are the frames of a post to one session, which Dispatch writes as a comment on no
// issue and no document.
func directPostFrames(t *testing.T) map[string]string {
	t.Helper()
	target, session := "session:"+frameSession, frameSession
	key := contracts.AgentSendDedupeKey(frameSession, model.CommentMentionIdempotencyKey(frameComment, target, "steer", 1))
	attempt := func(number int, mode, state string) model.CommentDelivery {
		return model.CommentDelivery{CommentID: frameComment, Target: target, Attempt: number, Delivery: mode, SessionID: &session, State: state}
	}
	type change func(event *model.Event, payload, delivery map[string]any)
	sideQuestion := func(id, body string, attempts ...model.CommentDelivery) change {
		return func(event *model.Event, payload, delivery map[string]any) {
			event.Actor, event.Notify = frameReviewer, false
			payload["id"], payload["thread_root_id"], delivery["comment_id"] = id, id, id
			payload["author"], payload["body"] = frameReviewer, body
			payload["mentions"] = []model.Mention{{Target: target, Delivery: "btw", SessionID: &session}}
			payload["deliveries"] = append([]model.CommentDelivery{}, attempts...)
			delivery["mode"] = "btw"
		}
	}
	post := func(edits ...change) string {
		payload := map[string]any{
			"id": frameComment, "issue_key": nil, "artifact_id": nil, "artifact_name": "", "direct_session_id": frameSession,
			"broadcast_id": nil, "author": framePerson, "body": "Look at the build.", "body_truncated": false,
			"reply_to": nil, "answers": nil, "ask_id": nil, "thread_root_id": frameComment, "created_at": frameCreated,
			"edited_at": nil, "deleted_at": nil, "deleted_by": nil,
			"mentions":    []model.Mention{{Target: target, Delivery: "steer", SessionID: &session}},
			"deliveries":  []model.CommentDelivery{attempt(1, "steer", "sent")},
			"reply_block": nil,
		}
		delivery := map[string]any{"attempt": 1, "mode": "steer", "comment_id": frameComment, "target": target}
		event := model.Event{ID: 41, Seq: 7, Type: "comment.created", Actor: framePerson, Notify: true, CreatedAt: frameCreated, Payload: payload}
		for _, edit := range edits {
			edit(&event, payload, delivery)
		}
		return sentFrame(t, event, delivery, key, "")
	}
	longBody := func(_ *model.Event, payload, _ map[string]any) { payload["body"] = tooLongToKeep }
	frames := map[string]string{}
	for name, edit := range map[string]change{
		"the post that starts the session's conversation": func(*model.Event, map[string]any, map[string]any) {},
		"a reply in the conversation": func(_ *model.Event, payload, _ map[string]any) {
			payload["reply_to"], payload["answers"], payload["thread_root_id"] = frameParent, frameParent, frameParent
		},
		"a reply that quotes a long block": func(_ *model.Event, payload, _ map[string]any) {
			payload["reply_to"], payload["reply_block"] = frameParent, model.ReplyBlock{Text: frameLongText}
		},
		"a suggestion of a long text": func(_ *model.Event, payload, _ map[string]any) {
			payload["suggestion"] = model.Suggestion{ReplaceWith: frameLongText}
		},
		"a broadcast's copy to the session": func(_ *model.Event, payload, _ map[string]any) {
			payload["broadcast_id"] = frameBroadcast
		},
		"an Ask Rewrite side question": sideQuestion(frameComment, "Which word reads plainer here?", attempt(1, "btw", "sent")),
		"a Define side question, which records no attempt": func(event *model.Event, payload, delivery map[string]any) {
			sideQuestion(frameDefinition, "What does lease mean here?")(event, payload, delivery)
			event.ID, event.Seq, event.CreatedAt = 0, 0, time.Time{}
		},
		"the attempt of a carried direct message": func(event *model.Event, payload, delivery map[string]any) {
			event.ID, event.Seq, event.Notify = 0, 0, false
			payload["deliveries"] = []model.CommentDelivery{attempt(1, "steer", "failed"), attempt(2, "steer", "pending")}
			delivery["attempt"] = 2
		},
		"a long post to the session": longBody,
		"a long post to another session": func(event *model.Event, payload, delivery map[string]any) {
			longBody(event, payload, delivery)
			other, theirs := "ses_w", attempt(1, "steer", "sent")
			theirs.Target, theirs.SessionID = "session:"+other, &other
			payload["direct_session_id"], delivery["target"] = other, theirs.Target
			payload["mentions"] = []model.Mention{{Target: theirs.Target, Delivery: "steer", SessionID: &other}}
			payload["deliveries"] = []model.CommentDelivery{theirs}
		},
	} {
		frames["a direct post: "+name] = post(edit)
		frames["a direct post: "+name+textLeftOut] = withTextLeftOut(t, post(edit, longBody))
	}
	frames["a direct post written by a session of PRIV"] = post(func(event *model.Event, payload, _ map[string]any) {
		event.Actor = ownedByPriv("private-writer")
		payload["author"] = event.Actor
	})
	return frames
}

func listenerEvents(t *testing.T) map[string]string {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	stored := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	const (
		phrase     = "zephyr-quokka-7731 is what the author deleted"
		messageID  = "0b5e7c1e-2f4a-4c0e-9d3b-6a1f8e2c4d71"
		commentID  = "7d2c9a40-5b1e-4f3a-8c6d-1e9b0a7f3c52"
		askID      = "3c8e1f5a-6b2d-4e9c-a7f0-5d1b8c3e2a96"
		artifactID = "4f1a6b2c-8d3e-4a5f-9b0c-2e7d1a3f6c84"
	)
	body := phrase + "\n\nThe rest of the post."
	target := "session:" + frameSession
	ttFeed := func(id int64, title string) string {
		return frameJSON(t, model.Event{
			ID: id, ProjectKey: new("TT"), Project: "TT", Seq: 1, Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor, Notify: true, CreatedAt: stored,
			Payload: model.ControllerFeedEventPayload{
				Project: "TT",
				Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 42, Actor: alice},
				Changes: []model.ControllerFeedChange{{Kind: "created", Issue: "TT-1", Title: title}},
				Text:    "Created TT-1: " + title,
			},
		})
	}
	return map[string]string{
		"dead letter: a Dispatch message": frameJSON(t, model.Event{
			ID: 41, IssueKey: new("CORE-12"), Type: "message.created", Actor: alice, Notify: true, CreatedAt: stored,
			Payload: model.MessageEventPayload{Message: model.Message{ID: messageID, IssueKey: new("CORE-12"), Author: alice, Body: body, CreatedAt: stored}},
		}),
		"dead letter: a Dispatch comment": frameJSON(t, model.Event{
			ID: 42, IssueKey: new("CORE-12"), Type: "comment.created", Actor: alice, Notify: true, CreatedAt: stored,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: commentID, IssueKey: new("CORE-12"), Author: alice, Body: body, CreatedAt: stored}},
		}),
		"dead letter: a Dispatch comment on a project document": frameJSON(t, model.Event{
			ID: 43, ArtifactID: new(artifactID), Project: "CORE", Type: "comment.created", Actor: alice, Notify: true, CreatedAt: stored,
			Payload: model.CommentEventPayload{
				Comment:      model.Comment{ID: commentID, ArtifactID: new(artifactID), Author: alice, Body: body, CreatedAt: stored},
				ArtifactName: "notes.md", ProjectKey: "CORE", ArtifactSlug: "notes-md",
			},
		}),
		"dead letter: a comment on a project document whose event, an older server's, names no slug": frameJSON(t, model.Event{
			ID: 45, ArtifactID: new(artifactID), Project: "CORE", Type: "comment.created", Actor: alice, Notify: true, CreatedAt: stored,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: commentID, ArtifactID: new(artifactID), Author: alice, Body: body, CreatedAt: stored}},
		}),
		"dead letter: a comment's delivery receipt": frameJSON(t, model.Event{
			ID: 46, IssueKey: new("CORE-12"), Type: "comment.delivery", Actor: alice, CreatedAt: stored,
			Payload: model.CommentDeliveryEventPayload{CommentID: commentID, Target: "session:ses_letter_target", Attempt: 1, State: "sent"},
		}),
		"dead letter: an ask's event": frameJSON(t, model.Event{
			ID: 48, IssueKey: new("CORE-12"), Type: "ask.opened", Actor: alice, Notify: true, CreatedAt: stored,
			Payload: model.AskEventPayload{Ask: model.Ask{ID: askID, IssueKey: new("CORE-12"), Author: alice, Kind: "question", Question: phrase + "?"}},
		}),
		"dead letter: an issue's event": frameJSON(t, model.Event{
			ID: 49, IssueKey: new("CORE-12"), Type: "issue.created", Actor: alice, Notify: true, CreatedAt: stored,
			Payload: publishedIssueEvent{IssueEventPayload: model.IssueEventPayload{Issue: model.Issue{Key: "CORE-12", Project: "CORE", Number: 12, Title: phrase, Status: "todo"}}},
		}),
		"dead letter: a message event a raw role publish carries": frameJSON(t, model.Event{
			ID: 47, IssueKey: new("CORE-12"), Type: "message.created", Actor: alice, CreatedAt: stored,
			Payload: model.MessageEventPayload{Message: model.Message{ID: messageID, IssueKey: new("CORE-12"), Author: alice, Body: body}},
		}),
		"edge: PRIV's issue comment event": frameJSON(t, frameIssueEvent("PRIV", "comment.created", frameCommentPayload("PRIV-1", "PRIV's comment"))),
		"edge: PUB's issue comment event":  frameJSON(t, frameIssueEvent("PUB", "comment.created", frameCommentPayload("PUB-1", "PUB's comment"))),
		"edge: PUB's issue message event, as the API's frame carries it": frameJSON(t,
			frameAPIEvent("PUB-1", "message.created", frameMessagePayload("PUB-1", "PUB's message", target))),
		"a person's direct message, as the API's frame carries it": frameJSON(t,
			frameAPIEvent("", "message.created", frameMessagePayload("", "Take this as my next turn.", target))),
<<<<<<< HEAD
		"a controller feed of PRIV": frameJSON(t, model.Event{
			ID: 41, Project: "PRIV", Seq: 1, Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor, Notify: true, CreatedAt: stored,
			Payload: model.ControllerFeedEventPayload{
				Project: "PRIV",
				Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 40, Actor: alice},
				Changes: []model.ControllerFeedChange{{Kind: "created", Issue: "PRIV-41", Title: "Issue created"}},
				Text:    "Issue created",
			},
		}),
		"a controller feed of TT: Unread past broker retention":           ttFeed(41, "Unread past broker retention"),
		"a controller feed of TT: Earlier unread feed":                    ttFeed(43, "Earlier unread feed"),
		"a controller feed of TT: Later acknowledged feed":                ttFeed(44, "Later acknowledged feed"),
		"a controller feed of TT: Feed ended without acceptance evidence": ttFeed(45, "Feed ended without acceptance evidence"),
=======
		"an issue's change, as the outbox publishes it": frameJSON(t, struct {
			model.Event
			Quiet bool `json:"quiet"`
		}{Event: frameIssueEvent("PUB", "issue.updated", publishedIssueEvent{IssueEventPayload: model.IssueEventPayload{
			Issue: model.Issue{Key: "PUB-1", Title: "open", Status: "todo", BlockedBy: []string{"PUB-2"}},
		}})}),
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	}
}

func queuedCopyMessage() queuedMessage {
	const target, messageID, mode = "ses_dispatch_queued_impl", "0193f2c1-7a7d-7c4e-9c1a-5b1d2e3f4a5b", "steer"
	input := SendInput{
		TargetSession:      target,
		Message:            "Did the migration land?",
		Payload:            json.RawMessage(`{"delivery":{"message_id":"` + messageID + `","attempt":1,"mode":"` + mode + `"},"body":"Did the migration land?"}`),
		IdempotencyKey:     messageID + ":" + mode,
		ExpectsReply:       contracts.ExpectsReplyOptional,
		ControllerDelivery: contracts.ControllerDeliveryDeliberate,
	}
	message := input.EnvelopeMessage()
	return queuedMessage{
		TargetSession: input.TargetSession, IdempotencyKey: input.IdempotencyKey,
		Source: message.Source, Text: message.Text, Payload: message.Payload, Urgency: message.Urgency, ExpectsReply: message.ExpectsReply,
	}
}

func TestTheListenersDispatchFramesAreWhatDispatchWrites(t *testing.T) {
	t.Parallel()
	types, payloads := listenerPayloads(t)
	frames := edgeVerdictFrames(t)
	maps.Copy(frames, queuedCopyFrames(t))
	holdListenerFixture(t, listenerFramesFixture, listenerFrames{
		Frames:        frames,
		Events:        listenerEvents(t),
		QueuedMessage: queuedCopyMessage(),
		Requests:      clientRequests(t),
		Actors:        listenerActors(t),
		PayloadTypes:  types,
		Payloads:      payloads,
		Fields: map[string]map[string]any{
			"model.Event":               jsonFieldsOf(reflect.TypeFor[model.Event]()),
			"model.MessageEventPayload": jsonFieldsOf(reflect.TypeFor[model.MessageEventPayload]()),
		},
	})
}

func holdListenerFixture(t *testing.T, path string, want any) {
	t.Helper()
	encoded, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	file := filepath.Join(testcheckout.RepositoryRoot(t), path)
	if *updateListenerFixtures {
		if err := os.WriteFile(file, append(encoded, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	committed, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s (-update writes it): %v", path, err)
	}
	var got, written any
	if err := json.Unmarshal(committed, &got); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if err := json.Unmarshal(encoded, &written); err != nil {
		t.Fatalf("decode what Dispatch writes for %s: %v", path, err)
	}
	if !reflect.DeepEqual(got, written) {
		t.Fatalf("%s is not what Dispatch's types write; write it again with -update and format it as cmd/listener/testdata/README.md says.\nDispatch writes:\n%s",
			path, encoded)
	}
}

func jsonFieldsOf(of reflect.Type) map[string]any {
	fields := map[string]any{}
	for index := range of.NumField() {
		field := of.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch {
		case name == "-":
		case field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct:
			maps.Copy(fields, jsonFieldsOf(field.Type))
		case !field.IsExported():
		default:
			fields[cmp.Or(name, field.Name)] = reflect.Zero(field.Type).Interface()
		}
	}
	return fields
}
