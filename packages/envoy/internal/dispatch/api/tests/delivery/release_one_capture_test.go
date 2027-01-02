//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

// TestReleaseOneWritesNoMessage drives every writer of a post (postWriters) once on a server whose
// database holds a moved post of each shape, written by SQL into the message tables as a base
// write after the migration writes it, and an audit trigger of the test's own on every row a
// message holds: each message-side table, and each shared table's rows of a message. Once every
// delivery intent has settled, no frame the listener stand-in or the queue's publisher took is a
// message.* frame, no event the writers appended is a message.* event, and every audited write
// came from inside a trigger (pg_trigger_depth() of 2 or more, the bridge's) and names a moved
// post: release 1 sends no statement that writes a message, and the base, which serves beside it,
// reads its deletes and its attempts of a moved post through the bridge alone. One write is allowed: the queue's
// claim, embed or settle of a message_block window the base left pending (embedQueueColumns), and
// the update or delete of the text that waits for it in embedding_queue.
//
// Each comment.created that the writers appended holds the key direct_session_id. The trigger
// name_recipient_of_older_reply takes one without it as the build before release 1's. An omitempty
// on the member fails it.
//
// The frame of each of the six kinds of direct post has the members of its frame in the frames
// fixture of cmd/listener, no more and no less. Under -update the test writes that fixture before
// its assertions, so the fixture is written from the run whose frames the assertions judge.
func TestReleaseOneWritesNoMessage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReleaseOneRig(t)
	rig.InstallAudit(t)
	since := rig.NewestEvent(t)
	rig.StartRelay(t)
	for _, writer := range testserver.PostWriters {
		t.Run(writer.Name(), func(t *testing.T) { writer.Drive(t, rig) })
	}
	rig.SettleEveryIntent(t)
	rig.RequireMessageWindowsEmbedded(t)
	frames := rig.CapturedFrames(t)
	if *apitest.UpdateFixtures {
		writeFixture(t, apitest.ReleaseOneFramesFixture, rig.KeptFrames(t, frames))
	}
	faults := map[string]int{}
	for _, frame := range frames {
		if strings.HasPrefix(frame.Event.Type, "message.") {
			faults[fmt.Sprintf("%s was sent a %s frame of post %s: release 1 sends every targeted delivery as a comment.* frame",
				frame.To, frame.Event.Type, frame.Post())]++
		}
	}
	for _, event := range rig.MessageEventsAfter(t, since) {
		faults[fmt.Sprintf("the writers appended a %s of %s: release 1 appends no message.* event", event.Kind, event.Post)]++
	}
	if keyless := apitest.CountRows(t, rig.Database, `
		select count(*) from events where id > $1 and type = 'comment.created' and not payload ? 'direct_session_id'`, since); keyless != 0 {
		t.Errorf("the writers appended %d comment.created with no direct_session_id: the database takes such an event as an older server's", keyless)
	}
	moved := rig.MovedPosts()
	for _, write := range rig.Audited(t) {
		if write.Depth < 2 {
			faults[fmt.Sprintf("%s of a %s row of post %s came from a statement the server sent (trigger depth %d): release 1 writes a message table only through the bridge",
				write.Op, write.Table, write.Post, write.Depth)]++
		}
		if !moved[write.Post] {
			faults[fmt.Sprintf("%s of a %s row of post %s names no moved post, and the bridge carries no other",
				write.Op, write.Table, write.Post)]++
		}
	}
	for _, fault := range slices.Sorted(maps.Keys(faults)) {
		t.Errorf("%s (%d times)", fault, faults[fault])
	}
	requireTheFramesFixture(t, rig.KeptFrames(t, frames))
}

func requireTheFramesFixture(t *testing.T, sent []apitest.FixtureFrame) {
	t.Helper()
	var held []apitest.FixtureFrame
	readFixture(t, apitest.ReleaseOneFramesFixture, &held)
	if len(held) != len(sent) {
		t.Fatalf("%s holds %d frames, want one of each of the %d kinds", apitest.ReleaseOneFramesFixture, len(held), len(sent))
	}
	for index, frame := range sent {
		if held[index].Kind != frame.Kind {
			t.Errorf("frame %d of %s is a %s, want the %s", index, apitest.ReleaseOneFramesFixture, held[index].Kind, frame.Kind)
			continue
		}
		var want, got any
		if err := json.Unmarshal(held[index].Frame, &want); err != nil {
			t.Fatalf("decode the fixture's %s frame: %v", frame.Kind, err)
		}
		if err := json.Unmarshal(frame.Frame, &got); err != nil {
			t.Fatalf("decode the %s frame that was sent: %v", frame.Kind, err)
		}
		for _, difference := range memberDifferences("frame", want, got) {
			t.Errorf("the %s: %s; -update writes the fixture again", frame.Kind, difference)
		}
	}
}

func memberDifferences(path string, want, got any) []string {
	switch want := want.(type) {
	case map[string]any:
		object, ok := got.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s is %T, want an object", path, got)}
		}
		var differences []string
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if value, held := object[name]; held {
				differences = append(differences, memberDifferences(path+"."+name, want[name], value)...)
			} else {
				differences = append(differences, path+"."+name+" is missing")
			}
		}
		for _, name := range slices.Sorted(maps.Keys(object)) {
			if _, held := want[name]; !held {
				differences = append(differences, path+"."+name+" is a member the fixture lacks")
			}
		}
		return differences
	case []any:
		list, ok := got.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s is %T, want an array", path, got)}
		}
		if len(want) > 0 && len(list) > 0 {
			return memberDifferences(path+"[0]", want[0], list[0])
		}
	}
	return nil
}

func readFixture(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func writeFixture(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// TestOnlyADirectPostsFrameHoldsTheCommandThatAnswersIt: the frame of a direct post, of a reply in
// its conversation, of a broadcast copy and of an Ask Rewrite side question holds in
// payload.reply_with the command that answers that post. The frame of a Define side question holds
// none, since no stored post is there to answer, and neither does the frame of an issue comment's
// mention, whose direct_session_id is null. No read of a direct post by a person holds the command,
// and no logged event does.
func TestOnlyADirectPostsFrameHoldsTheCommandThatAnswersIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReleaseOneRig(t)
	rig.StartRelay(t)
	root := rig.DirectPost(t, "s-alpha", nil)
	reply := rig.DirectPost(t, "s-alpha", &root)
	copied := rig.BroadcastTo(t, "v2")[0]
	_, question := rig.RewriteQuestion(t)
	definition := rig.DefineQuestion(t)
	mention := rig.Comment(t, "session:s-alpha")
	rig.Sent(t, root, reply, copied, question, mention)
	payloadOf := func(what, post string) map[string]json.RawMessage {
		t.Helper()
		frames := rig.FramesOf(t, post)
		if len(frames) != 1 {
			t.Fatalf("%s was sent in %d frames, want one", what, len(frames))
		}
		return frames[0].Event.Payload
	}
	for what, post := range map[string]string{
		"a direct post": root, "a reply in a direct conversation": reply, "a broadcast copy": copied, "an Ask Rewrite side question": question,
	} {
		var held map[string]string
		command := map[string]string{"command": "dispatch message --in-reply-to " + post + " --body '…'"}
		if raw := payloadOf(what, post)["reply_with"]; json.Unmarshal(raw, &held) != nil || !maps.Equal(held, command) {
			t.Errorf("the frame of %s holds reply_with %s, want %v", what, raw, command)
		}
	}
	for what, post := range map[string]string{"a Define side question": definition, "an issue comment's mention": mention} {
		if raw, held := payloadOf(what, post)["reply_with"]; held {
			t.Errorf("the frame of %s holds reply_with %s, want none", what, raw)
		}
	}
	if session := payloadOf("an issue comment's mention", mention)["direct_session_id"]; string(session) != "null" {
		t.Errorf("the frame of an issue comment's mention holds direct_session_id %s, want null", session)
	}
	for _, path := range []string{
		"/api/v1/comments/" + root, "/api/v2/comments/" + root, "/api/v1/messages/" + root,
		"/api/v2/agents/s-alpha/comments", "/api/v1/agents/s-alpha/messages",
	} {
		read := rig.Answered(t, "alice's GET "+path, rig.Alice(t, http.MethodGet, path, nil)).Body.String()
		if !strings.Contains(read, root) || strings.Contains(read, "reply_with") {
			t.Errorf("alice's GET %s answers %s, want the post and no reply_with", path, read)
		}
	}
	if events := apitest.CountRows(t, rig.Database, `select count(*) from events where payload ? 'reply_with'`); events != 0 {
		t.Errorf("%d logged events hold reply_with, want none", events)
	}
}

type directReplyAnswer struct {
	What   string         `json:"what"`
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Status int            `json:"status"`
	Body   map[string]any `json:"body"`
}

var answeredTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)

// TestTheDirectReplyAnswersAreTheFixture: the session of a direct post, of a broadcast copy and of an
// Ask Rewrite side question answers it at POST /api/v2/comments/{id}/direct-replies and is answered
// 201 with the stored reply. The same answer sent again is answered 200 with the first reply, and an
// answer to an id no comment holds 404 COMMENT_NOT_FOUND. Those answers, with fixed names for their
// ids, sessions, times and events, are the head half of
// packages/contracts/fixtures/no_route_answers.json, which the daemon's answer loop test replays.
// Under -update the test writes that half once its other assertions pass. The base half is what the
// release before the route answered there, which no build of this tree answers, so it stays as it is.
func TestTheDirectReplyAnswersAreTheFixture(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReleaseOneRig(t)
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		destinations, err := outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database}, ids)
		for index := range destinations {
			destinations[index].Subjects = nil
		}
		return destinations, err
	}
	rig.StartRelay(t)
	direct := rig.DirectPost(t, "s-alpha", nil)
	copied := rig.BroadcastTo(t, "v2")[0]
	_, question := rig.RewriteQuestion(t)
	rig.Sent(t, direct, copied, question)
	missing := uuid.NewString()

	fixtureID := func(number int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", number) }
	names := []string{
		missing, fixtureID(0), direct, fixtureID(1), copied, fixtureID(2), question, fixtureID(3),
		"s-alpha", "s-fixture", apitest.AskWriter, "release-one-writer",
	}
	var answers []directReplyAnswer
	events := 0
	answer := func(what, post, session, text string, status int) {
		t.Helper()
		path := "/api/v2/comments/" + post + "/direct-replies"
		response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, apitest.SessionAnswerOf(session, text))
		if response.Code != status {
			t.Errorf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
		}
		reply := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
		if reply != "" && !slices.Contains(names, reply) {
			names = append(names, reply, fixtureID(11+len(answers)))
		}
		named := strings.NewReplacer(names...)
		var body map[string]any
		if err := json.Unmarshal([]byte(answeredTime.ReplaceAllString(named.Replace(response.Body.String()), "2026-01-01T00:00:00Z")), &body); err != nil {
			t.Fatalf("%s: decode the answer: %v", what, err)
		}
		if recipients, ok := body["write_recipients"].(map[string]any); ok {
			ids, _ := recipients["event_ids"].([]any)
			for index := range ids {
				events++
				ids[index] = events
			}
		}
		answers = append(answers, directReplyAnswer{What: what, Method: http.MethodPost, Path: named.Replace(path), Status: response.Code, Body: body})
	}
	answer("the answer to a direct post", direct, "s-alpha", "The answer to a direct post.", http.StatusCreated)
	answer("the answer to a broadcast copy", copied, "s-alpha", "The answer to a broadcast copy.", http.StatusCreated)
	answer("the answer to an Ask Rewrite side question", question, apitest.AskWriter, "The answer to an Ask Rewrite side question.", http.StatusCreated)
	answer("the answer to a direct post sent again", direct, "s-alpha", "The answer to a direct post.", http.StatusOK)
	answer("an answer to a comment that does not exist", missing, "s-alpha", "An answer to no comment.", http.StatusNotFound)

	var fixture struct {
		Base json.RawMessage     `json:"base"`
		Head []directReplyAnswer `json:"head"`
	}
	readFixture(t, apitest.DirectReplyAnswersFixture, &fixture)
	if *apitest.UpdateFixtures && !t.Failed() {
		fixture.Head = answers
		writeFixture(t, apitest.DirectReplyAnswersFixture, fixture)
	}
	if len(fixture.Head) != len(answers) {
		t.Fatalf("%s holds %d head answers, want %d", apitest.DirectReplyAnswersFixture, len(fixture.Head), len(answers))
	}
	for index := range answers {
		got, err := json.Marshal(answers[index])
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(fixture.Head[index])
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s is\n%s\nwhere %s holds\n%s", answers[index].What, got, apitest.DirectReplyAnswersFixture, want)
		}
	}
}
