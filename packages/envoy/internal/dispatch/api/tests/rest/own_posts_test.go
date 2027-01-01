//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

var directPostPayloadKeys = []string{
	"answers", "artifact_id", "artifact_name", "ask_id", "author", "body", "broadcast_id", "created_at", "deleted_at",
	"deleted_by", "deliveries", "direct_session_id", "edited_at", "id", "issue_key", "mentions", "reply_block", "reply_to",
	"reply_with",
}

func requireStoredHeader(t *testing.T, rig *testserver.ReleaseOneRig, what, post string, frame apitest.FramedPost) {
	t.Helper()
	var (
		id        int64
		seq       int
		actor     []byte
		notify    bool
		createdAt time.Time
	)
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select id, seq, actor, notify, created_at from events where type = 'comment.created' and payload->>'id' = $1`, post).
		Scan(&id, &seq, &actor, &notify, &createdAt); err != nil {
		t.Fatalf("%s: read the stored comment.created of %s: %v", what, post, err)
	}
	var stored model.Actor
	if err := json.Unmarshal(actor, &stored); err != nil {
		t.Fatalf("%s: decode the stored actor: %v", what, err)
	}
	header := frame.Event
	if header.Type != "comment.created" || header.ID != id || header.Seq != seq || header.Notify != notify || !header.CreatedAt.Equal(createdAt) ||
		header.IssueKey != nil || header.ArtifactID != nil || header.Project != "" || header.Actor.Kind != stored.Kind || header.Actor.ID != stored.ID {
		t.Errorf("%s: the frame's header is %+v, want the stored comment.created's: id %d seq %d notify %v at %s by %s:%s, no issue, document or project",
			what, header, id, seq, notify, createdAt, stored.Kind, stored.ID)
	}
}

func requireDirectPostFrame(t *testing.T, what, post, session string, reply bool, attempts int, frame apitest.FramedPost) {
	t.Helper()
	want := slices.Clone(directPostPayloadKeys)
	if reply {
		want = append(want, "thread_root_id")
	}
	if attempts == 0 {
		want = slices.DeleteFunc(want, func(key string) bool { return key == "reply_with" })
	}
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(frame.Event.Payload)); !slices.Equal(got, want) {
		t.Errorf("%s: the payload holds %v, want exactly %v", what, got, want)
	}
	if got := slices.Sorted(maps.Keys(frame.Delivery)); !slices.Equal(got, []string{"attempt", "comment_id", "mode", "target"}) {
		t.Errorf("%s: the delivery line holds %v, want attempt, comment_id, mode and target alone", what, got)
	}
	if frame.Text(frame.Event.Payload["id"]) != post || frame.Text(frame.Delivery["comment_id"]) != post ||
		frame.Text(frame.Event.Payload["direct_session_id"]) != session || frame.Text(frame.Delivery["target"]) != "session:"+session ||
		string(frame.Event.Payload["issue_key"]) != "null" || string(frame.Event.Payload["artifact_id"]) != "null" ||
		frame.Text(frame.Event.Payload["artifact_name"]) != "" {
		t.Errorf("%s: the frame names post %s of %s's conversation as %s / %s", what, post, session, frame.Event.Payload, frame.Delivery)
	}
	var deliveries []map[string]json.RawMessage
	if err := json.Unmarshal(frame.Event.Payload["deliveries"], &deliveries); err != nil || len(deliveries) != attempts {
		t.Errorf("%s: the payload lists the attempts %s (%v), want %d", what, frame.Event.Payload["deliveries"], err, attempts)
	}
}

// TestADirectPostFrameCarriesOnlyItsKeys: a direct post's frame, a reply's in its conversation and
// a broadcast copy's, at its first send and at each of two Retries, holds in its payload exactly the
// keys a direct post's frame holds, and keeps the header of the post's stored comment.created.
// Production change that fails it: a relay that builds the frame with mentionFrameEvent, which
// replays the stored event whole, anchor, turn and thread_logins among its keys.
func TestADirectPostFrameCarriesOnlyItsKeys(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReleaseOneRig(t)
	rig.StartRelay(t)
	root := rig.DirectPost(t, "s-alpha", nil)
	rig.Sent(t, root)
	reply := rig.DirectPost(t, "s-alpha", &root)
	rig.Sent(t, reply)
	copies := rig.BroadcastTo(t, "v1")
	rig.Sent(t, copies...)
	for _, post := range []struct {
		name, id string
		reply    bool
	}{
		{"a direct post", root, false},
		{"a reply in a direct conversation", reply, true},
		{"a broadcast copy", copies[0], false},
	} {
		t.Run(post.name, func(t *testing.T) {
			for range 2 {
				rig.Answered(t, "alice's Retry", rig.Alice(t, http.MethodPost, "/api/v1/comments/"+post.id+"/deliveries",
					map[string]any{"delivery": "steer", "target": "session:s-alpha"}))
				rig.Sent(t, post.id)
			}
			frames := testwait.Until(t, "three frames of "+post.id, func() ([]apitest.FramedPost, bool) {
				frames := rig.FramesOf(t, post.id)
				return frames, len(frames) == 3
			})
			for index, what := range []string{"the first send", "a Retry", "a second Retry"} {
				requireDirectPostFrame(t, what, post.id, "s-alpha", post.reply, index+1, frames[index])
				requireStoredHeader(t, rig, what, post.id, frames[index])
			}
		})
	}
}

// TestABroadcastCopyIsADirectPost: each copy of a broadcast is a direct post of its session's
// conversation, which names the broadcast and its place in the order the sender listed the
// sessions, with its mention of the session, attempt 1 requested by the sender and a comment's
// intent, and no message row; its frame is a direct post's frame naming the broadcast; and the
// broadcast's reads answer each copy in the message shape they always answered, the copy's id, its
// session's target and its attempt in it. Production change that fails it: a broadcast that writes
// its copies as messages, or a read that reads them from the message tables.
func TestABroadcastCopyIsADirectPost(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReleaseOneRig(t)
	rig.StartRelay(t)
	copies := rig.BroadcastTo(t, "v1")
	rig.Sent(t, copies...)
	var broadcast string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select broadcast_id::text from comments where id = $1`, copies[0]).Scan(&broadcast); err != nil {
		t.Fatalf("read the broadcast of copy %s: %v", copies[0], err)
	}
	for position, session := range []string{"s-alpha", "s-beta"} {
		copied := copies[position]
		var (
			owner, mention, requester, intent string
			at                                int
			owned                             bool
		)
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select c.direct_session_id, c.broadcast_position, c.issue_key is null and c.artifact_id is null and c.broadcast_id = $2::uuid,
			       (select string_agg(m.target || ' ' || m.delivery, ',') from comment_mentions m where m.comment_id = c.id),
			       (select d.requested_by->>'id' from comment_deliveries d where d.comment_id = c.id and d.attempt = 1),
			       (select string_agg(i.post_kind || ' ' || i.target, ',') from delivery_intents i where i.post_id = c.id)
			from comments c where c.id = $1`, copied, broadcast).Scan(&owner, &at, &owned, &mention, &requester, &intent); err != nil {
			t.Fatalf("read copy %s: %v", copied, err)
		}
		if owner != session || at != position || !owned || mention != "session:"+session+" steer" || requester != "alice" ||
			intent != "comment session:"+session {
			t.Errorf("copy %s is owned by %s at %d (only its session's %v), mentions %q, requested by %q, with intents %q; want %s's at %d, its steer mention, alice's attempt and a comment's intent",
				copied, owner, at, owned, mention, requester, intent, session, position)
		}
		if messages := apitest.CountRows(t, rig.Database, `select count(*) from messages where id = $1::uuid or broadcast_id = $2::uuid`, copied, broadcast); messages != 0 {
			t.Errorf("%d message rows hold copy %s or name its broadcast, want none", messages, copied)
		}
		frame := testwait.Until(t, "the frame of copy "+copied, func() (apitest.FramedPost, bool) {
			frames := rig.FramesOf(t, copied)
			if len(frames) == 0 {
				return apitest.FramedPost{}, false
			}
			return frames[0], true
		})
		requireDirectPostFrame(t, "copy "+copied, copied, session, false, 1, frame)
		if frame.Text(frame.Event.Payload["broadcast_id"]) != broadcast {
			t.Errorf("copy %s's frame names broadcast %s, want %s", copied, frame.Event.Payload["broadcast_id"], broadcast)
		}
	}
	if events := apitest.CountRows(t, rig.Database, `select count(*) from events where type = 'message.created' and payload->>'id' = any($1)`, copies); events != 0 {
		t.Errorf("the copies appended %d message.created events, want none", events)
	}
	for _, version := range []string{"v1", "v2"} {
		read := apitest.DecodeBody[apitest.BroadcastResponse](t, rig.Answered(t, "alice's read of the broadcast at "+version,
			rig.Alice(t, http.MethodGet, "/api/"+version+"/broadcasts/"+broadcast, nil)))
		if len(read.Recipients) != 2 {
			t.Fatalf("the broadcast's read at %s answers %d recipients, want 2", version, len(read.Recipients))
		}
		for position, recipient := range read.Recipients {
			message := recipient.Message
			if recipient.SessionID != []string{"s-alpha", "s-beta"}[position] || message.ID != copies[position] ||
				message.Target == nil || *message.Target != "session:"+recipient.SessionID || message.BroadcastID == nil || *message.BroadcastID != broadcast ||
				len(message.Deliveries) != 1 || message.Deliveries[0].MessageID != copies[position] || message.Deliveries[0].SessionID != recipient.SessionID {
				t.Errorf("the broadcast's read at %s answers recipient %+v, want copy %s of session %s in the message shape", version, recipient, copies[position], recipient.SessionID)
			}
		}
	}
	summaries := apitest.DecodeBody[[]conversations.BroadcastSummaryForTest](t, rig.Answered(t, "alice's broadcast list", rig.Alice(t, http.MethodGet, "/api/v1/broadcasts", nil)))
	listed := slices.IndexFunc(summaries, func(summary conversations.BroadcastSummaryForTest) bool { return summary.ID == broadcast })
	if listed < 0 || summaries[listed].Recipients != 2 {
		t.Errorf("the broadcast list answers %+v, want the broadcast with its two copies", summaries)
	}
}

// TestTheAskRewriteSideQuestionIsADirectPostAndItsAnswerIsRead: a Rewrite's side question is
// Dispatch's reviewer's direct post to the asking session, sent btw, which the run names in
// ask_rewrites.question_comment and no message row holds; its frame is a direct post's frame; and
// the session's answer at the route that frame names is read into the refine, which names the
// post. Production change that fails it: a side question written as a message, a run that names it
// in question_message, or an answer read from the message tables.
func TestTheAskRewriteSideQuestionIsADirectPostAndItsAnswerIsRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"}, apitest.RefineRule(t))
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	rig.WaitRewrite(id, model.RewriteRewritten)
	question := rig.SideQuestionOf(id)
	var (
		owner, author, mention string
		named, unnamed         bool
	)
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select c.direct_session_id, c.author->>'kind' || ':' || (c.author->>'id'),
		       (select string_agg(m.target || ' ' || m.delivery, ',') from comment_mentions m where m.comment_id = c.id),
		       r.question_comment = c.id, r.question_message is null
		from comments c join ask_rewrites r on r.ask_id = $2::uuid
		where c.id = $1 and c.issue_key is null and c.artifact_id is null`, question, id).Scan(&owner, &author, &mention, &named, &unnamed); err != nil {
		t.Fatalf("read the side question %s: %v", question, err)
	}
	if owner != apitest.AskWriter || author != "system:dispatch-reviewer" || mention != "session:"+apitest.AskWriter+" btw" || !named || !unnamed {
		t.Errorf("the side question is %s's post by %s mentioning %q, named in question_comment %v and not in question_message %v",
			owner, author, mention, named, unnamed)
	}
	if messages := apitest.CountRows(t, rig.Database, `select count(*) from messages where id = $1::uuid`, question); messages != 0 {
		t.Errorf("%d message rows hold the side question, want none", messages)
	}
	rig.Listener.Mu.Lock()
	sends := slices.Clone(rig.Listener.Sends)
	rig.Listener.Mu.Unlock()
	if len(sends) != 1 {
		t.Fatalf("the listener was sent %d frames, want the side question's", len(sends))
	}
	payload, _ := sends[0]["payload"].(string)
	frame := apitest.DecodeFramedPost(t, []byte(payload))
	if frame.Event.Type != "comment.created" || frame.Text(frame.Delivery["mode"]) != "btw" {
		t.Errorf("the side question's frame is a %s in mode %s, want a comment.created sent btw", frame.Event.Type, frame.Delivery["mode"])
	}
	requireDirectPostFrame(t, "the side question", question, apitest.AskWriter, false, 1, frame)
	rig.AnswerSideQuestion(question, apitest.AgentAnswer)
	edits := testwait.Until(t, "the refine's ask.edited", func() ([]model.AskEditEventPayload, bool) {
		edits := rig.Edits(id)
		return edits, len(edits) == 2
	})
	if requests := rig.RewriteRequests(); len(requests) != 2 || !strings.Contains(requests[1].Text, "<writer_answer>\n"+apitest.AgentAnswer) {
		t.Errorf("the stand-in got %d rewrite requests, want a second that read the writer's answer", len(requests))
	}
	if refined := edits[1]; refined.Rewrite == nil || !refined.Rewrite.AgentAnswer || refined.Rewrite.QuestionMessage != question {
		t.Errorf("the refine's record is %+v, want one that read the answer to %s", refined.Rewrite, question)
	}
}

// TestTheAskRewriteSideQuestionNamesTheHiddenProjectOfItsAsk: while an ask's project is private, the frame of its Rewrite's side
// question names that project in protected_projects, though the post is of no project and no broker's token placed its reader.
// Production change that fails it: a relay that reads a direct post's projects from its agents alone, or a question whose text no
// longer gives the ask's id where store.RewrittenAskSQL reads it.
func TestTheAskRewriteSideQuestionNamesTheHiddenProjectOfItsAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"}, apitest.RefineRule(t))
	id := rig.Ask(apitest.RewriteQuestion)
	apitest.SeedExec(t, rig.Database, "make the ask's project private", `update projects set visibility = 'private', owner = 'alice' where key = 'RWD'`)
	rig.Rewrite(id)
	rig.WaitRewrite(id, model.RewriteRewritten)
	frames := rig.DefinitionFrames(rig.SideQuestionOf(id))
	if len(frames) != 1 {
		t.Fatalf("the Rewrite sent %+v, want one side question", frames)
	}
	var sent struct {
		Event struct {
			Protected []string `json:"protected_projects"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(frames[0].Payload), &sent); err != nil {
		t.Fatalf("decode the side question's frame %s: %v", frames[0].Payload, err)
	}
	if !slices.Equal(sent.Event.Protected, []string{"RWD"}) {
		t.Errorf("the side question of a private project's ask names the hidden projects %q, want RWD: %s", sent.Event.Protected, frames[0].Payload)
	}
}

// TestTheDefineSideQuestionLeavesNoRowAndNoEventAndKeepsItsAnswer: a Define's side question is a
// direct post's frame from Dispatch's reviewer to the writer whose post id and delivery comment_id
// are the definition's id, whose attempts are none and whose header is a frame no stored event
// heads, and it writes no comment, no message and no event; the writer's answer, at each route a
// direct post takes an answer at - direct-replies, the comment reply route and the message reply
// route - is kept with the definition (202) and writes nothing else. Production change that fails
// it: a side question sent as a message frame, or an answer route that answers a definition's id
// 404.
func TestTheDefineSideQuestionLeavesNoRowAndNoEventAndKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	for _, route := range []string{"/api/v1/comments/%s/direct-replies", "/api/v2/comments/%s/replies", "/api/v1/messages/%s/reply"} {
		t.Run(route, func(t *testing.T) {
			eventsBefore := apitest.CountRows(t, rig.Database, `select coalesce(max(id), 0) from events`)
			defined := rig.Define("alice", map[string]any{"ask_id": askID, "words": []string{"store"}})
			raw := testwait.Until(t, "the side question of definition "+defined.ID, func() (string, bool) {
				rig.Listener.Mu.Lock()
				defer rig.Listener.Mu.Unlock()
				for _, send := range rig.Listener.Sends {
					if payload, _ := send["payload"].(string); strings.Contains(payload, defined.ID) {
						return payload, true
					}
				}
				return "", false
			})
			frame := apitest.DecodeFramedPost(t, []byte(raw))
			requireDirectPostFrame(t, "the side question", defined.ID, apitest.AskWriter, false, 0, frame)
			var mentions []model.Mention
			if err := json.Unmarshal(frame.Event.Payload["mentions"], &mentions); err != nil || len(mentions) != 1 ||
				mentions[0].Target != "session:"+apitest.AskWriter || mentions[0].Delivery != "btw" || mentions[0].SessionID == nil || *mentions[0].SessionID != apitest.AskWriter {
				t.Errorf("the side question mentions %s (%v), want the writer's btw mention alone", frame.Event.Payload["mentions"], err)
			}
			if header := frame.Event; header.Type != "comment.created" || header.ID != 0 || header.Seq != 0 || header.Notify ||
				!header.CreatedAt.IsZero() || header.Actor != conversationkit.ReviewerActorForTest {
				t.Errorf("the side question's header is %+v, want a comment.created no stored event heads, from Dispatch's reviewer", header)
			}
			answered := apitest.AgentRequest(t, rig.Handler, http.MethodPost, strings.Replace(route, "%s", defined.ID, 1), map[string]any{
				"actor": map[string]any{"kind": "session", "id": apitest.AskWriter}, "attempt": 1, "body": apitest.AgentAnswer,
			}, "agent-token")
			if answered.Code != http.StatusAccepted {
				t.Fatalf("the writer's answer: %d %s, want 202", answered.Code, answered.Body.String())
			}
			if got := apitest.DecodeBody[conversations.DefinitionAnswerReadForTest](t, answered); got != (conversations.DefinitionAnswerReadForTest{ID: defined.ID, State: graphkit.DefinitionAgentAnsweredForTest, Body: apitest.AgentAnswer}) {
				t.Errorf("the writer's answer = %+v, want the definition answered with it", got)
			}
			if kept := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions/"+defined.ID, nil, "alice")); kept.Agent.Answer != apitest.AgentAnswer {
				t.Errorf("the definition keeps %+v, want the writer's answer", kept.Agent)
			}
			if rows := apitest.CountRows(t, rig.Database, `
				select (select count(*) from comments where id = $1::uuid) + (select count(*) from messages where id = $1::uuid)`, defined.ID); rows != 0 {
				t.Errorf("%d comment or message rows hold the definition's id, want none", rows)
			}
			if appended := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1`, eventsBefore); appended != 0 {
				t.Errorf("the side question and its answer appended %d events, want none", appended)
			}
		})
	}
}

// TestASessionReplyFromACallbackIsACommentReply: a session's answer to a delivery callback at the
// message reply route is a comment of the post's conversation that answers the post, appended as
// comment.answered with no message.answered, and it answers the post's attempt on its comment.
// Production change that fails it: insertSessionReply writing the reply as a message.
func TestASessionReplyFromACallbackIsACommentReply(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReleaseOneRig(t)
	rig.StartRelay(t)
	message := rig.Direct(t, "s-alpha", "btw")
	rig.Sent(t, message)
	since := rig.NewestEvent(t)
	reply := rig.AnsweredID(t, "s-alpha's answer", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+message+"/reply",
		apitest.SessionAnswer("s-alpha", "The callback, answered")))
	var answered bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select c.answers = $2::uuid and c.reply_to = $2::uuid and c.direct_session_id = 's-alpha'
		       and c.author->>'kind' = 'session' and c.author->>'id' = 's-alpha'
		       and exists (select 1 from comment_deliveries d where d.comment_id = $2::uuid and d.attempt = 1 and d.reply_id = c.id)
		from comments c where c.id = $1`, reply, message).Scan(&answered); err != nil || !answered {
		t.Errorf("the reply %s is no comment of s-alpha's that answers %s and its attempt (%v)", reply, message, err)
	}
	var types []string
	rows, err := rig.Database.Pool.Query(context.Background(), `select type from events where id > $1 and payload->>'id' = $2 order by id`, since, reply)
	if err != nil {
		t.Fatalf("read the reply's events: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventType string
		if err := rows.Scan(&eventType); err != nil {
			t.Fatalf("scan an event of the reply: %v", err)
		}
		types = append(types, eventType)
	}
	if !slices.Equal(types, []string{"comment.answered"}) {
		t.Errorf("the reply appended %v, want comment.answered alone", types)
	}
}
