package envoy

import (
	"encoding/json"
	"flag"
	"io"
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
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testcheckout"
)

var updateListenerFixtures = flag.Bool("update", false,
	"rewrite the listener's fixture these tests write, packages/envoy/cmd/listener/testdata/dispatch-frames.json, rather than compare with it")

// listenerFramesFixture is the file of the listener's tests that read Dispatch's frames
// (edge_dispatch_payload_test.go, edge_withheld_log_test.go, role_keep_hour_test.go and the
// dispatch_*_test.go files in cmd/listener) and make the requests this client makes: no package
// outside internal/dispatch reads Dispatch's types, so those tests read what Dispatch writes from
// here.
const listenerFramesFixture = "packages/envoy/cmd/listener/testdata/dispatch-frames.json"

// listenerFrames is the whole of listenerFramesFixture.
type listenerFrames struct {
	// EventKeys and MessageEventKeys are every JSON key model.Event and model.MessageEventPayload
	// can write, which the listener's direct-message rule lists or names a reason for.
	EventKeys        []string `json:"event_keys"`
	MessageEventKeys []string `json:"message_event_keys"`
	// Frames are envelopes as Dispatch sends them to a session, by the name of the listener's row
	// that judges each.
	Frames map[string]string `json:"frames"`
	// Events are events as Dispatch writes them, by name.
	Events map[string]string `json:"events"`
	// QueuedMessage is the message of the copy Dispatch queues for a session no store of the
	// listener's holds.
	QueuedMessage queuedMessage `json:"queued_message"`
	// Requests are the requests this client makes of the listener, by name, each for
	// requestTarget and, a send for a role, requestRole: the listener's tests that stand in for
	// Dispatch make them for their own sessions and roles.
	Requests map[string]listenerRequest `json:"requests"`
}

// listenerRequest is one request this client made of the listener: its method, its path with its
// query, and its body.
type listenerRequest struct {
	Method string `json:"method"`
	Target string `json:"target"`
	Body   string `json:"body,omitempty"`
}

// requestTarget and requestRole are the session and the role the requests of listenerFrames name.
const (
	requestTarget = "ses_fixture_target"
	requestRole   = "fixture-role"
)

// clientRequests are the requests Client makes of the listener for the reads and the sends a
// delivery makes, each to requestTarget, as a listener that answers each at once meets them.
func clientRequests(t *testing.T) map[string]listenerRequest {
	t.Helper()
	made := make(chan listenerRequest, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request to %s: %v", r.URL, err)
		}
		made <- listenerRequest{Method: r.Method, Target: r.URL.RequestURI(), Body: string(body)}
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
		"a send": func() error {
			_, err := client.Send(t.Context(), SendInput{TargetSession: requestTarget, Message: "a send", Payload: frame, IdempotencyKey: "fixture-send:steer"})
			return err
		},
		"a send for a role": func() error {
			_, err := client.Send(t.Context(), SendInput{TargetSession: requestTarget, Message: "a send for a role", Payload: frame, IdempotencyKey: "fixture-role-send:steer", Role: requestRole})
			return err
		},
		"a direct Send": func() error {
			const body = "Take this as my next turn."
			direct := frameJSON(t, struct {
				Event    model.Event `json:"event"`
				Delivery any         `json:"delivery"`
			}{frameAPIEvent("", "message.created", frameMessagePayload("", body, "session:"+requestTarget)), map[string]any{"attempt": 1, "mode": "steer"}})
			_, err := client.Send(t.Context(), SendInput{TargetSession: requestTarget, Message: body, Payload: json.RawMessage(direct),
				IdempotencyKey: frameMessage + ":steer", DirectSend: &listenerwire.DirectSend{MessageID: frameMessage, Attempt: 1}})
			return err
		},
	} {
		if err := call(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		requests[name] = <-made
	}
	return requests
}

// queuedMessage is contracts.Message as SendInput.EnvelopeMessage writes it, with the target and
// key of its send, from which the listener builds the queued envelope
// (contracts.AgentSendEnvelope).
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
	frameSession   = "ses_v"
	framePrivRole  = "legion-priv-priv-1-tester"
	frameMessage   = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	frameParent    = "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	frameBroadcast = "2d1f0c0e-5b8a-4c1e-9e4b-3f2a1b0c9d8e"
	frameComment   = "6f1c2a3b-4d5e-4f60-8a1b-2c3d4e5f6a7b"
	frameDocument  = "6c1f3a52-0000-4000-8000-000000000001"
	// withheldMark is the word edge_withheld_log_test.go in cmd/listener finds in each frame it
	// withholds (withheldPayloadMark there), so a log line that held the payload would hold it.
	withheldMark = "WITHHELD-PAYLOAD-MARK"
)

var (
	framePerson  = model.Actor{Kind: "user", ID: "alice"}
	frameCreated = time.Date(2026, 11, 23, 20, 0, 0, 0, time.UTC)
)

func frameJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func frameIssueEvent(project, typ string, payload any) model.Event {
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
	// The listener mints the envelope's ids and stamps its time at each send; the fixture holds
	// fixed ones so it is the same file at every run, and no row that reads it judges them.
	item.EventID, item.SourceEventID, item.TraceID, item.IssuedAt = "sent-event", "sent-source-event", "sent-trace", frameCreated.UnixMilli()
	item.Role = role
	return frameJSON(t, item)
}

// edgeVerdictFrames are the frames the listener's edge frame rule and private rule judge
// (TestEdgeFrameVerdictPassesADispatchFrameOnlyOfAListedProject,
// TestEdgeFrameVerdictPassesAPersonsMessageInTheSessionsOwnConversation,
// TestTheEdgeRequiresBothProjectsOfAChildEvent, edge_issue_visibility_test.go, edge_withheld_log_test.go,
// edge_notice_isolation_test.go, delivery_outcomes_test.go, dispatch_resolution_test.go,
// private_frames_test.go and private_scope_test.go in cmd/listener),
// each by its row's name: every kind Dispatch sends an issue's or a document's event to a session
// by, and the outbox's copy of a child's event on its parent's subject, built as Dispatch builds it.
func edgeVerdictFrames(t *testing.T) map[string]string {
	t.Helper()
	own := contracts.LegacyAgentSubject(frameSession)
	privLane := contracts.RoleTopicPrefix + framePrivRole
	target := "session:" + frameSession
	mention := map[string]any{"attempt": 1, "mode": "steer", "comment_id": frameComment, "target": target}
	targeted := map[string]any{"attempt": 1, "mode": "steer"}
	mentionKey := contracts.AgentSendDedupeKey(frameSession, model.CommentMentionIdempotencyKey(frameComment, target, "steer"))
	frames := map[string]string{}
	for _, p := range []string{"PUB", "PRIV"} {
		issue := p + "-1"
		ownComment := frameIssueEvent(p, "comment.created", frameCommentPayload(issue, p+"'s comment"))
		reply := frameCommentPayload(issue, "a reply")
		root := frameComment
		reply.ReplyTo = &root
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
			"author route: a reply in " + p + "'s thread": routedFrame(t, frameIssueEvent(p, "comment.created", reply), own, "", ""),
			"follower: " + p + "'s ask answered": routedFrame(t,
				frameIssueEvent(p, "ask.answered", map[string]any{"id": "ask-1", "answer": "yes"}), own, "", ""),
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
	for _, p := range []string{"OTHER", "INFRA"} {
		frames["owner route: "+p+"'s issue event"] = routedFrame(t,
			frameIssueEvent(p, "comment.created", frameCommentPayload(p+"-1", p+"'s comment")), own, "", "")
	}
	frames["role forward: PRIV's issue event on a lane naming no project"] = routedFrame(t,
		frameIssueEvent("PRIV", "comment.created", frameCommentPayload("PRIV-1", "PRIV's comment")), contracts.RoleTopicPrefix+"lead-reviewer",
		contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: "dispatch-41"}, frameSession), "")
	contradictory := frameIssueEvent("PRIV", "comment.created", frameCommentPayload("PRIV-1", "PRIV's comment"))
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
	frames["issue.updated on ALPHA-1, naming PRIV-2 and ALPHA-2 in its relationships"] = routedFrame(t, frameIssueEvent("ALPHA", "issue.updated", model.IssueEventPayload{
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
	}), alpha("issue.updated"), "", "")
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
	const reopenedBody = "Dispatch reopened this issue because PRIV-2 is open."
	reopened := frameIssueEvent("ALPHA", "comment.created", map[string]any{"id": frameComment, "author": statusActor, "body": reopenedBody})
	reopened.Actor = statusActor
	var summarized contracts.Envelope
	if err := json.Unmarshal([]byte(routedFrame(t, reopened, alpha("comment.created"), "", "")), &summarized); err != nil {
		t.Fatal(err)
	}
	summarized.PayloadSummary = contracts.DispatchPayloadSummary("ALPHA-1", reopened.Type, reopenedBody)
	frames["the outbox's copy of a status comment on ALPHA-1 naming PRIV-2 in its summary"] = frameJSON(t, summarized)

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
	documentMention := func(project string) string {
		event := frameAPIEvent("", "comment.created", frameCommentPayload("", "@ses_v please look"))
		artifact := frameDocument
		event.ArtifactID, event.Project = &artifact, project
		return sentFrame(t, event, mention, mentionKey, "")
	}
	for name, frame := range map[string]string{
		"a person's message in the session's own conversation": conversation(nil),
		"a BTW in the session's own conversation": sentFrame(t, frameAPIEvent("", "message.created", frameMessagePayload("", "fyi", target)),
			map[string]any{"attempt": 2, "mode": "btw"}, "m-1:btw", ""),
		"a reply in the session's own conversation": conversation(reply),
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
	return frames
}

// listenerEvents are events as Dispatch writes them, which the listener's tests read whole: the
// payload of an outbox copy (TestADeadLetterNamesADispatchPostAndQuotesNoneOfIt in
// role_keep_hour_test.go), the events the edge frame rule's rows edit
// (TestEdgeFrameVerdictPassesADispatchFrameOnlyOfAListedProject), and the direct message whose ids
// a stored Send's frame puts its own in place of (session_relay_test.go).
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
			Payload: model.IssueEventPayload{Issue: model.Issue{Key: "CORE-12", Project: "CORE", Number: 12, Title: phrase, Status: "todo"}},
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
	}
}

func queuedCopyMessage() queuedMessage {
	const target, messageID, mode = "ses_dispatch_queued_impl", "0193f2c1-7a7d-7c4e-9c1a-5b1d2e3f4a5b", "steer"
	input := SendInput{
		TargetSession:  target,
		Message:        "Did the migration land?",
		Payload:        json.RawMessage(`{"delivery":{"message_id":"` + messageID + `","attempt":1,"mode":"` + mode + `"},"body":"Did the migration land?"}`),
		IdempotencyKey: messageID + ":" + mode,
		ExpectsReply:   contracts.ExpectsReplyOptional,
	}
	message := input.EnvelopeMessage()
	return queuedMessage{
		TargetSession: input.TargetSession, IdempotencyKey: input.IdempotencyKey,
		Source: message.Source, Text: message.Text, Payload: message.Payload, Urgency: message.Urgency, ExpectsReply: message.ExpectsReply,
	}
}

// TestTheListenersDispatchFramesAreWhatDispatchWrites holds listenerFramesFixture to what
// Dispatch's types write: a frame, an event or a member of a type that changes here fails this
// test until the fixture is written again (-update), and the listener's tests then judge the
// frames Dispatch sends now. The keys of model.Event and model.MessageEventPayload are among
// them, so a key either type gains fails the listener's TestADirectMessagesKeysAreTheOnesDispatchWrites
// until its direct-message rule lists or names it.
func TestTheListenersDispatchFramesAreWhatDispatchWrites(t *testing.T) {
	t.Parallel()
	holdListenerFixture(t, listenerFramesFixture, listenerFrames{
		EventKeys:        jsonKeysOf(reflect.TypeFor[model.Event]()),
		MessageEventKeys: jsonKeysOf(reflect.TypeFor[model.MessageEventPayload]()),
		Frames:           edgeVerdictFrames(t),
		Events:           listenerEvents(t),
		QueuedMessage:    queuedCopyMessage(),
		Requests:         clientRequests(t),
	})
}

func jsonKeysOf(of reflect.Type) []string {
	var keys []string
	for index := range of.NumField() {
		field := of.Field(index)
		tag := field.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		switch {
		case name == "-":
		case field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct:
			keys = append(keys, jsonKeysOf(field.Type)...)
		case !field.IsExported():
		case name == "":
			keys = append(keys, field.Name)
		default:
			keys = append(keys, name)
		}
	}
	return keys
}

// holdListenerFixture fails t unless the file at path, from the repository root, holds want as
// JSON, or writes it there under -update. It compares values rather than bytes, since the
// repository's formatter lays the committed file out (cmd/listener/testdata/README.md).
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
