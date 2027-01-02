package sessionanswers

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const serverVisibility = `{"all":true}`

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.MainEager, which makes the answers fixture's template (answersTemplate) and the message
// deliveries' template (messageDeliveriesTemplate) before the tests, so the tests that clone them
// pay for none of their writes.
func TestMain(m *testing.M) {
	output := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if output == "" {
		panic("request index evidence needs the native test output directory")
	}
	if err := os.Setenv("TEST_INDEX_EVIDENCE_DIR", output); err != nil {
		panic(err)
	}
	storetest.SetDefaultParallel()
	storetest.SetDefaultDecorators(asof.Decorate)
	os.Exit(storetest.MainEager(m, answersTemplate, messageDeliveriesTemplate))
}

// A message the listener stored for a session that is not running (state 'queued') is a person's
// words the session owes an answer for exactly as a sent one is: it reaches that session when it
// runs again, so both delivery arms read the two states alike (INFRA-626). An attempt that
// failed, and one still pending, reach nobody and are left out.
func TestAQueuedDeliveryIsListedAsASentOneIs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for state, want := range map[string]int{"sent": 1, "queued": 1, "failed": 0, "pending": 0} {
		t.Run(state, func(t *testing.T) {
			var messageID string
			if err := database.Pool.QueryRow(ctx, `
				insert into messages (author, body, target)
				values ('{"kind":"user","id":"alice"}', $1, 'session:reader-' || $2::text)
				returning id::text
			`, "A person wrote this ("+state+").", state).Scan(&messageID); err != nil {
				t.Fatalf("seed the message: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state)
				values ($1::uuid, 1, 'steer', 'reader-' || $2::text, $2)
			`, messageID, state); err != nil {
				t.Fatalf("seed the %s delivery: %v", state, err)
			}
			items, err := List(ctx, database.Pool, *model.ServerViewer, "reader-"+state, time.Now().Add(-time.Hour), false)
			if err != nil {
				t.Fatalf("list what reached the session: %v", err)
			}
			if len(items) != want {
				t.Fatalf("a %s delivery listed %d items, want %d: %#v", state, len(items), want, items)
			}
			if want == 1 && (items[0].Kind != "message" || items[0].ID != messageID) {
				t.Fatalf("a %s delivery listed %#v, want message %s", state, items[0], messageID)
			}
		})
	}
}

func TestSessionAnswersAtCutUseProjectOfOwnerMissingFromShadow(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('AN', 'Answers', 'alice', 'private')`)
	topic := agentTopic(answersReader)
	at := f.now.Add(-time.Hour)
	f.issue("AN-1", 1, "An issue from a seed", nil, nil)
	issue := f.ask(issueOwner("AN-1"), alice, "What did the issue import find?", at)
	// The import keeps older post history; the document row itself has the import time.
	document := f.document(nil, "imported", "Imported notes", answersReader)
	doc := f.ask(document.owner(), alice, "What did the document import find?", at)
	const fileID = "48e00fd9-1ee1-489a-b4e8-8bebf3827e63"
	f.exec(`insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, $2, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $2::text))`,
		fileID, answersReader)
	conversation := f.ask(eventOwner{artifactID: new(fileID), key: fileID}, alice, "What did the conversation import find?", at)
	f.answer(issue, alice, "A private issue report.", at.Add(time.Second), topic)
	f.answer(doc, alice, "A private document report.", at.Add(time.Second), topic)
	f.answer(conversation, alice, "A conversation report.", at.Add(time.Second), topic)
	f.send()

	cut := asof.CutAt(at.Add(2 * time.Second))
	for _, tc := range []struct {
		name   string
		viewer model.Viewer
		want   map[string]string
	}{
		{"member", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN"}},
			map[string]string{issue.ID: "A private issue report.", doc.ID: "A private document report.", conversation.ID: "A conversation report."}},
		{"nonmember", model.Viewer{Person: "bob", Open: true, AnyPrivate: true},
			map[string]string{conversation.ID: "A conversation report."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := List(asof.WithCut(t.Context(), cut), f.database.Pool, tc.viewer, answersReader, at.Add(-time.Minute), false)
			if err != nil {
				t.Fatal(err)
			}
			got := make(map[string]string, len(items))
			for _, item := range items {
				got[item.ID] = item.Text
			}
			if len(items) != len(tc.want) || !maps.Equal(got, tc.want) {
				t.Fatalf("got answers %v, want %v", got, tc.want)
			}
		})
	}
}

// The read at the present shows the caller's viewer only the items it sees, whether they reached
// the session on its topic or only on Dispatch's form of its copy: a member of the private project
// lists the answers on its issue, on its document and on the session's conversation file, and the
// message on its issue, and a viewer outside the project lists only the conversation file's
// answer, which names no project.
func TestTheListShowsAViewerOnlyTheItemsItSeesOnDispatchsFormAsOnTheTopic(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{agentTopic(answersReader), "notifications.dispatch.agent.AN.session-reader"} {
		t.Run(topic, func(t *testing.T) {
			t.Parallel()
			f := newCommandAnswersFixture(t)
			f.exec(`insert into projects (key, name, default_assignee, visibility) values ('AN', 'Answers', 'alice', 'private')`)
			at := f.now.Add(-time.Hour)
			f.issue("AN-1", 1, "The queue's database", nil, nil)
			issue := f.ask(issueOwner("AN-1"), alice, "Which database backs the queue?", at)
			document := f.document(nil, "queue-notes", "Queue notes", answersReader)
			doc := f.ask(document.owner(), alice, "Should the notes list each queue?", at)
			const fileID = "8d0b5f0e-7c1a-4b8e-9f43-2a6d1c5e7b90"
			f.exec(`insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, $2, 'queue-png', 'queue.png', 'image', jsonb_build_object('kind', 'session', 'id', $2::text))`,
				fileID, answersReader)
			conversation := f.ask(eventOwner{artifactID: new(fileID), key: fileID}, alice, "What does the screenshot show?", at)
			f.answer(issue, alice, "A private issue report.", at.Add(time.Second), topic)
			f.answer(doc, alice, "A private document report.", at.Add(time.Second), topic)
			f.answer(conversation, alice, "A conversation report.", at.Add(time.Second), topic)
			message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "A private message.", at: at.Add(2 * time.Second)})
			f.messageCreated(message, topic)
			f.send()

			for _, tc := range []struct {
				name   string
				viewer model.Viewer
				want   map[string]string
			}{
				{"member", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN"}}, map[string]string{
					issue.ID: "A private issue report.", doc.ID: "A private document report.", conversation.ID: "A conversation report.",
					message.ID: "A private message.",
				}},
				{"nonmember", model.Viewer{Person: "bob", Open: true, AnyPrivate: true},
					map[string]string{conversation.ID: "A conversation report."}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					items, err := List(t.Context(), f.database.Pool, tc.viewer, answersReader, at.Add(-time.Minute), false)
					if err != nil {
						t.Fatal(err)
					}
					got := make(map[string]string, len(items))
					for _, item := range items {
						got[item.ID] = item.Text
					}
					if len(items) != len(tc.want) || !maps.Equal(got, tc.want) {
						t.Fatalf("got answers %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
}

// Targeted (model.SessionAnswer.Targeted) marks every message the session's own delivery reached,
// whatever its target names: a person's direct message the listener sent, a message on an issue
// sent to the session that the listener stored while the session did not run (queued), the
// session's broadcast copy, whose target is its recipient, a message sent to a role the session
// holds (role:<name>), on an issue and on none, with a person's reply in each of those threads,
// which takes its root's target, and a message whose target is another session that a delivery
// to this one lists all the same. No route stores a message on no issue for a role, but the list
// reads a delivery whatever its message's target, so the rows stand for one. A message on the
// issue routed to the session that names no target, and a comment, reached it through the route
// alone and carry no mark. Each session's list marks its own: the other recipient's copy is marked
// in that recipient's list and is in none of the reader's. The read at a cut marks each item as
// the read of the present does.
func TestTheListMarksEveryMessageTheSessionsOwnDeliveryReached(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	toReader, toAsker, toRole := "session:"+answersReader, "session:"+answersAsker, "role:reviewer"
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the reader", &toReader, nil)
	f.event(issueOwner("AN-1"), "issue.created", alice, map[string]any{"title": "Routed to the reader", "status": "backlog"}, at.Add(-time.Second))
	// deliver writes the listener's attempt of m to session in state, with the receipt that dates
	// that state for a read at a cut (asof's messageDeliveriesShadow).
	deliver := func(m *writtenMessage, session, state string) {
		f.messageDelivery(m, session, "btw", state, m.CreatedAt)
		f.event(m.owner, "message.delivery", m.Author, model.MessageDeliveryEventPayload{
			MessageID: m.ID, Attempt: 1, Delivery: "btw", SessionID: session, State: state,
		}, m.CreatedAt)
	}
	written := func(m fixtureMessage, topics ...string) *writtenMessage {
		message := f.message(m)
		f.messageCreated(message, topics...)
		return message
	}
	direct := written(fixtureMessage{author: alice, body: "Are you free?", target: &toReader, at: at})
	deliver(direct, answersReader, "sent")
	onIssue := written(fixtureMessage{issue: "AN-1", author: alice, body: "Please resize the pool.", target: &toReader, at: at.Add(time.Second)})
	deliver(onIssue, answersReader, "queued")
	readerCopy := written(fixtureMessage{author: alice, body: "Stand down.", target: &toReader, at: at.Add(2 * time.Second)})
	askerCopy := written(fixtureMessage{author: alice, body: "Stand down.", target: &toAsker, at: at.Add(2 * time.Second)})
	f.exec(`
		with sent as (
			insert into broadcasts (author, body, delivery) values ($1, 'Stand down.', 'btw') returning id
		)
		update messages set broadcast_id = (select id from sent) where id in ($2::uuid, $3::uuid)
	`, f.encode(alice), readerCopy.ID, askerCopy.ID)
	deliver(readerCopy, answersReader, "sent")
	deliver(askerCopy, answersAsker, "sent")
	routed := written(fixtureMessage{issue: "AN-1", author: alice, body: "Ship it today.", at: at.Add(3 * time.Second)}, agentTopic(answersReader))
	comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The queue needs an index.", at: at.Add(4 * time.Second)})
	f.commentCreated(comment, agentTopic(answersReader))
	elsewhere := written(fixtureMessage{author: alice, body: "For the asker.", target: &toAsker, at: at.Add(5 * time.Second)})
	deliver(elsewhere, answersReader, "sent")
	roleOnIssue := written(fixtureMessage{issue: "AN-1", author: alice, body: "Review the pool change.", target: &toRole, at: at.Add(6 * time.Second)})
	deliver(roleOnIssue, answersReader, "sent")
	roleReplyOnIssue := written(fixtureMessage{issue: "AN-1", author: alice, body: "The diff is up.", target: &toRole, inReplyTo: roleOnIssue, at: at.Add(7 * time.Second)})
	deliver(roleReplyOnIssue, answersReader, "sent")
	roleDirect := written(fixtureMessage{author: alice, body: "Review the queue.", target: &toRole, at: at.Add(8 * time.Second)})
	deliver(roleDirect, answersReader, "queued")
	roleDirectReply := written(fixtureMessage{author: alice, body: "Any news on the queue?", target: &toRole, inReplyTo: roleDirect, at: at.Add(9 * time.Second)})
	deliver(roleDirectReply, answersReader, "sent")
	f.send()

	readerMarks := map[string]bool{
		direct.ID: true, onIssue.ID: true, readerCopy.ID: true, elsewhere.ID: true,
		roleOnIssue.ID: true, roleReplyOnIssue.ID: true, roleDirect.ID: true, roleDirectReply.ID: true,
		routed.ID: false, comment.ID: false,
	}
	cut := asof.CutAt(at.Add(10 * time.Second))
	for _, read := range []struct {
		name    string
		ctx     context.Context
		session string
		since   time.Time
		want    map[string]bool
	}{
		{"the reader's list", t.Context(), answersReader, f.now.Add(-72 * time.Hour), readerMarks},
		{"the reader's list at a cut", asof.WithCut(t.Context(), cut), answersReader, cut.Time().Add(-72 * time.Hour), readerMarks},
		{"the other recipient's list", t.Context(), answersAsker, f.now.Add(-72 * time.Hour), map[string]bool{askerCopy.ID: true}},
	} {
		t.Run(read.name, func(t *testing.T) {
			items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, read.session, read.since, false)
			if err != nil {
				t.Fatal(err)
			}
			got := make(map[string]bool, len(items))
			for _, item := range items {
				got[item.ID] = item.Targeted
				wire, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				// The mark is sent as true where it holds, and left out where it does not.
				if strings.Contains(string(wire), `"targeted"`) != item.Targeted {
					t.Errorf("%s %s is sent as %s, want targeted present only as true", item.Kind, item.ID, wire)
				}
			}
			if !maps.Equal(got, read.want) {
				t.Errorf("the list marks %v targeted, want %v", got, read.want)
			}
		})
	}
}

func TestCommandAnswersUseRecordedAttemptOutcomes(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	target := "session:" + answersReader
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Not a direct Send", &target, nil)
	broadcast := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.exec(`
		with delivery_group as (
			insert into broadcasts (author, body, delivery) values ($1, '/cost', 'steer') returning id
		)
		update messages set broadcast_id = (select id from delivery_group) where id = $2
	`, f.encode(alice), broadcast.ID)
	f.commandDelivery(broadcast, 1, commandAttempt{mode: "steer", state: "sent", receiptAt: at})
	// These are literal examples of what the hosts store, not output produced by the reader.
	const hardStop = "The message was not sent: this session closed before the command ran."
	const waiting = "/cost is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply."
	const tokenlessRefusal = "This message was not run: the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command's name without the slash)"
	cases := []struct {
		name, line, reply string
		mode, failure     string
		unaccepted        bool
		otherReplyAuthor  bool
		scope             string
		retry             string
		followUp          string
		afterFollowUp     string
		notListed         bool
		want              model.SessionAnswerCommandOutcome
		id                string
	}{
		{name: "Oh My Pi model pick wins over an unaccepted retry", line: "/model test/dummy",
			reply: "Model set to test/dummy.", retry: "aside", want: "ran"},
		{name: "an accepted Aside cannot become a Send on retry", line: "/effort high", mode: "aside",
			reply: "Thinking set to high.", retry: "steer", want: "ran"},
		{name: "an Aside shell ran", line: "!true", mode: "aside",
			reply: "!true\n\nThe command printed nothing.", want: "ran"},
		{name: "an Aside slash was refused", line: "/new", mode: "aside",
			reply: "/new runs only in the session's own terminal; nothing was sent.", want: "refused"},
		{name: "an Aside failed before handoff", line: "/cost", mode: "aside", failure: hardStop, want: "not_sent"},
		{name: "an Aside has no reported outcome", line: "!printf hi", mode: "aside", want: "not_known"},
		{name: "an Aside waiting notice is not a completed run", line: "/cost", mode: "aside",
			reply: waiting, want: "not_known"},
		{name: "an Aside completion follows a waiting notice", line: "/cost", mode: "aside", reply: waiting,
			followUp: "/cost ran in this session and printed nothing.", want: "ran"},
		{name: "an Aside replacement reply is not this session's outcome", line: "/cost", mode: "aside",
			reply: "/cost ran in this session and printed nothing.", otherReplyAuthor: true, want: "not_known"},
		{name: "an unaccepted Aside proves no outcome", line: "/cost", mode: "aside",
			reply: "/cost ran in this session and printed nothing.", unaccepted: true, want: "not_known"},
		{name: "Claude refuses Unicode whitespace after a nameless slash", line: "/\ufeff\t", reply: tokenlessRefusal, want: "refused"},
		{name: "Claude refuses a nameless Aside", line: "/ reply with one word", mode: "aside", reply: tokenlessRefusal, want: "refused"},
		{name: "nameless refusal words for a named command are not evidence", line: "/cost", reply: tokenlessRefusal, want: "not_known"},
		{name: "named slash token ends at Unicode whitespace", line: "/unlisted\ufeffargument",
			reply: "/unlisted was not run: unknown command", want: "refused"},
		{name: "Oh My Pi nameless Aside has no reported outcome", line: "/ reply with one word", mode: "aside", want: "not_known"},
		{name: "nameless slash prompt refusal is not a command outcome", line: "/ reply with one word",
			reply: "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it", want: "not_known"},
		{name: "nameless slash unframed reply is not evidence", line: "/ ", reply: "banana", want: "not_known"},
		{name: "Claude blank bang Aside has no reported outcome", line: "!\u00a0\t", mode: "aside", want: "not_known"},
		{name: "Claude bang prompt refusal is not a command outcome", line: "!",
			reply: "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it", want: "not_known"},
		{name: "Oh My Pi hard-stop reply", line: "/cost", reply: hardStop, want: "not_sent"},
		{name: "Claude failed-attempt hard stop", line: "/cost", failure: hardStop, want: "not_sent"},
		{name: "Oh My Pi moved before handoff", line: "/cost",
			reply: "The message was not sent: this session is no longer the one open here.", want: "not_sent"},
		{name: "shell stdout is not a refusal", line: "!  printf hi\t",
			reply: "!  printf hi\t\n\n````\n```\nThe command was not run: this session is shutting down.\n```\n````\n\nThe command ended with exit status 3.", want: "ran"},
		{name: "shell with no output", line: "!true", reply: "!true\n\nThe command printed nothing.", want: "ran"},
		{name: "shell busy", line: "!printf hi", reply: "!printf hi\n\nThe command was not run: this session is still running !true.", want: "refused"},
		{name: "shell could not start", line: "!true",
			reply: "!true\n\nThe command printed nothing.\n\nThe command could not start: shell unavailable.", want: "refused"},
		{name: "reply echoes a different shell line", line: "!  printf hi", reply: "!printf hi\n\n```\nhi\n```", want: "not_known"},
		{name: "a waiting notice is not a completed run", line: "/cost", reply: waiting, want: "not_known"},
		{name: "a newer ordinary follow-up does not hide a recognized completion", line: "/cost", reply: waiting,
			followUp: "/cost ran in this session and printed nothing.", afterFollowUp: "I can answer a question about it.", want: "ran"},
		{name: "unknown old output under a waiting notice is not evidence", line: "/cost", reply: waiting,
			followUp: "123 tokens; 0 errors.", want: "not_known"},
		{name: "unframed reply does not prove a run", line: "/unknown", reply: "Model set to dummy.", want: "not_known"},
		{name: "unframed model failure is not another command's outcome", line: "/cost",
			reply: "Failed to set model: No API key for openai/gpt-5.5", want: "not_known"},
		{name: "older output rejection reports that the command ran", line: "/cost",
			reply: "Your command ran, and Dispatch refused its output: body too large", want: "ran"},
		{name: "model query words with an argument are not evidence", line: "/model bogus",
			reply: "Current model: anthropic/claude-haiku-4-5", want: "not_known"},
		{name: "colon model query words with an argument are not evidence", line: "/models:bogus",
			reply: "Current model: anthropic/claude-haiku-4-5", want: "not_known"},
		{name: "thinking query words with an argument are not evidence", line: "/effort low",
			reply: "Thinking: off\nAvailable: off, auto, minimal, low, medium, high, xhigh", want: "not_known"},
		{name: "model query trims every JavaScript whitespace character",
			line:  "/models:\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff",
			reply: "Current model: anthropic/claude-haiku-4-5", want: "ran"},
		{name: "thinking query trims every JavaScript whitespace character",
			line:  "/effort:\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff",
			reply: "Thinking: off\nAvailable: off, auto, minimal, low, medium, high, xhigh", want: "ran"},
		{name: "model query does not trim non-JavaScript whitespace", line: "/model:\u0085",
			reply: "Current model: anthropic/claude-haiku-4-5", want: "not_known"},
		{name: "thinking query does not trim non-JavaScript whitespace", line: "/effort:\u0085",
			reply: "Thinking: off\nAvailable: off, auto, minimal, low, medium, high, xhigh", want: "not_known"},
		{name: "Claude effort refusal words are not another command's outcome", line: "/cost",
			reply: "Invalid argument: bogus. Valid options are: low, medium, high, xhigh, max, auto", want: "not_known"},
		{name: "Claude effort refusal words do not classify a colon command", line: "/effort:bogus",
			reply: "Invalid argument: bogus. Valid options are: low, medium, high, xhigh, max, auto", want: "not_known"},
		{name: "a refusal names a different slash command", line: "/cost", reply: "/other was not run: unknown command", want: "not_known"},
		{name: "reply by a replacement is not this session's outcome", line: "/cost",
			reply: "/cost ran in this session and printed nothing.", otherReplyAuthor: true, want: "not_known"},
		{name: "unaccepted Send does not take credit for a reply", line: "/cost",
			reply: "/cost ran in this session and printed nothing.", unaccepted: true, want: "not_known"},
		{name: "an unaccepted delivery failure stays out", line: "/cost", failure: hardStop, unaccepted: true, notListed: true},
		{name: "generic failure stays out", line: "/cost", failure: "listener unreachable", notListed: true},
		{name: "a failed ordinary Send stays out even with the same failure text", line: "Please wait.", failure: hardStop, notListed: true},
		{name: "ordinary Send text is unmarked", line: "Please run /model later.", reply: hardStop},
		{name: "nameless slash stopped before handoff", line: "/\u00a0not a command", reply: hardStop, want: "not_sent"},
		{name: "blank bang stopped before handoff", line: "!\u00a0\t", reply: hardStop, want: "not_sent"},
		{name: "indented command-like text", line: " /model", reply: hardStop},
		{name: "BTW stays unmarked", line: "/cost", reply: hardStop, mode: "btw", unaccepted: true},
		{name: "issue message stays unmarked", line: "/cost", scope: "issue", unaccepted: true},
		{name: "broadcast thread reply stays unmarked", line: "/cost", scope: "broadcast", unaccepted: true},
		{name: "message written by an agent for a person stays unmarked", line: "/cost", scope: "act", unaccepted: true},
		{name: "delivery to a session other than the target stays unmarked", line: "/cost", scope: "target", unaccepted: true},
		{name: "another person's retry is a command with no known outcome", line: "/cost", scope: "requester", unaccepted: true, want: "not_known"},
	}
	for i := range cases {
		tc := &cases[i]
		message := fixtureMessage{author: alice, body: tc.line, target: &target, at: at}
		switch tc.scope {
		case "issue":
			message.issue = "AN-1"
		case "broadcast":
			message.inReplyTo = broadcast
		case "act":
			message.author.Act = &model.ActorAct{Session: answersAsker}
		case "target":
			message.target = new("session:" + answersAsker)
		}
		m := f.message(message)
		tc.id = m.ID
		a := commandAttempt{mode: tc.mode, state: "sent", failure: tc.failure, receiptAt: at}
		if a.mode == "" {
			a.mode = "steer"
		}
		if !tc.unaccepted {
			a.acceptedAt = new(at.Add(time.Second))
		}
		if tc.failure != "" {
			a.state, a.receiptAt = "failed", at.Add(2*time.Second)
		}
		if tc.reply != "" {
			author := reader
			if tc.otherReplyAuthor {
				author = asker
			}
			a.reply = f.message(fixtureMessage{author: author, body: tc.reply, target: &target, inReplyTo: m, at: at.Add(2 * time.Second)})
		}
		f.commandDelivery(m, 1, a)
		if tc.followUp != "" {
			f.message(fixtureMessage{author: reader, body: tc.followUp, target: &target, inReplyTo: a.reply, at: at.Add(3 * time.Second)})
		}
		if tc.afterFollowUp != "" {
			f.message(fixtureMessage{author: reader, body: tc.afterFollowUp, target: &target, inReplyTo: a.reply, at: at.Add(4 * time.Second)})
		}
		if tc.scope == "requester" {
			f.exec(`update message_deliveries set requested_by = $2 where message_id = $1`, m.ID, f.encode(bob))
		}
		if tc.retry != "" {
			// A later delivery exists but does not run the command; its reply is not evidence.
			retry := f.message(fixtureMessage{author: reader, body: hardStop, target: &target, inReplyTo: m, at: at.Add(3 * time.Second)})
			f.commandDelivery(m, 2, commandAttempt{mode: tc.retry, state: "sent", reply: retry, receiptAt: retry.CreatedAt})
		}
	}
	f.send()
	items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, f.now.Add(-72*time.Hour), true)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]model.SessionAnswer, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	if item, listed := byID[broadcast.ID]; !listed || item.CommandOutcome != "" {
		t.Fatalf("broadcast should be listed without a command outcome: %+v", item)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item, listed := byID[tc.id]
			if tc.notListed {
				if listed {
					t.Fatalf("undelivered item was listed: %+v", item)
				}
				return
			}
			if !listed || item.Text != tc.line || item.CommandOutcome != tc.want {
				t.Fatalf("listed = %t, text = %q, outcome = %q; want %q, %q", listed, item.Text, item.CommandOutcome, tc.line, tc.want)
			}
			wire, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(wire), `"command_outcome"`) != (tc.want != "") {
				t.Fatalf("unexpected command_outcome presence in %s", wire)
			}
		})
	}
}

func TestCommandReplyOutcomesMatchHostFixture(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../../contracts/fixtures/command-reply-outcomes.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string                            `json:"name"`
		Line    string                            `json:"line"`
		Reply   string                            `json:"reply"`
		Outcome model.SessionAnswerCommandOutcome `json:"outcome"`
		id      string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("the shared command reply fixture is empty")
	}
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	target := "session:" + answersReader
	for i := range cases {
		tc := &cases[i]
		m := f.message(fixtureMessage{author: alice, body: tc.Line, target: &target, at: at})
		tc.id = m.ID
		var reply *writtenMessage
		if tc.Reply != "" {
			reply = f.message(fixtureMessage{author: reader, body: tc.Reply, target: &target, inReplyTo: m, at: at.Add(2 * time.Second)})
		}
		f.commandDelivery(m, 1, commandAttempt{
			mode: "steer", state: "sent", acceptedAt: new(at.Add(time.Second)),
			reply: reply, receiptAt: at.Add(2 * time.Second),
		})
	}
	f.send()
	items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, f.now.Add(-72*time.Hour), true)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]model.SessionAnswer, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got, listed := byID[tc.id]
			if !listed || got.Text != tc.Line || got.CommandOutcome != tc.Outcome {
				t.Fatalf("%q replied %q: listed %t, got %+v, want outcome %q", tc.Line, tc.Reply, listed, got, tc.Outcome)
			}
		})
	}
}

func TestCommandAnswersRespectTheCut(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	acceptedAt, outcomeAt := at.Add(time.Second), at.Add(3*time.Second)
	target := "session:" + answersReader
	run := f.message(fixtureMessage{author: alice, body: "/effort high", target: &target, at: at})
	reply := f.message(fixtureMessage{author: reader, body: "Thinking set to high.", target: &target, inReplyTo: run, at: outcomeAt})
	f.commandDelivery(run, 1, commandAttempt{mode: "steer", state: "sent", acceptedAt: &acceptedAt, reply: reply, receiptAt: at})

	stopped := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.event(stopped.owner, "message.delivery", alice, model.MessageDeliveryEventPayload{
		MessageID: stopped.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader, State: "sent",
	}, at)
	f.commandDelivery(stopped, 1, commandAttempt{mode: "steer", state: "failed", acceptedAt: &acceptedAt,
		failure: "The message was not sent: this session closed before the command ran.", receiptAt: outcomeAt})
	f.send()

	for _, tc := range []struct {
		name string
		at   time.Time
		want [2]model.SessionAnswerCommandOutcome
	}{
		{"before acceptance", at, [2]model.SessionAnswerCommandOutcome{"not_known", "not_known"}},
		{"after acceptance but before the outcomes", at.Add(2 * time.Second), [2]model.SessionAnswerCommandOutcome{"not_known", "not_known"}},
		{"once both outcomes are recorded", outcomeAt, [2]model.SessionAnswerCommandOutcome{"ran", "not_sent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := List(asof.WithCut(t.Context(), asof.CutAt(tc.at)), f.database.Pool, *model.ServerViewer, answersReader, tc.at.Add(-72*time.Hour), true)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]model.SessionAnswerCommandOutcome{}
			for _, item := range items {
				got[item.ID] = item.CommandOutcome
			}
			if len(items) != 2 || got[run.ID] != tc.want[0] || got[stopped.ID] != tc.want[1] {
				t.Fatalf("outcomes at the cut: %v; want run = %q, stopped = %q", got, tc.want[0], tc.want[1])
			}
		})
	}
}

// An agent's answers at a cut list a post whose attempt to the agent had been sent by the cut: one
// whose attempt failed after it, which the present read leaves out, and one whose attempt began
// less than an hour before the window, on a comment written inside it. They leave out a post sent
// to another agent.
func TestTheAnswersAtACutListWhatHadReachedTheSessionByThen(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "What reached the session", nil, nil)
	cut := f.now.Add(-time.Hour)
	since := cut.Add(-72 * time.Hour)
	mention := func(session, state string, at, attempted time.Time) *writtenComment {
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "@" + session + ", look at this.", at: at})
		f.commentCreated(comment)
		f.commentDelivery(comment, session, state, attempted)
		f.commentReceipt(comment, session, "sent", attempted)
		return comment
	}
	sent := cut.Add(-10 * time.Minute)
	failedMention := mention(answersReader, "failed", sent, sent)
	f.commentReceipt(failedMention, answersReader, "failed", cut.Add(5*time.Minute))
	early := mention(answersReader, "sent", since.Add(10*time.Minute), since.Add(-30*time.Minute))
	mention(answersAsker, "sent", sent, sent)
	writtenLater := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "@" + answersReader + ", look at this.", at: sent})
	f.commentCreated(writtenLater)
	f.commentDelivery(writtenLater, answersReader, "sent", cut.Add(30*time.Minute))
	f.commentReceipt(writtenLater, answersReader, "sent", sent)
	failedMessage := f.message(fixtureMessage{author: alice, body: "Are you free?", target: new("session:" + answersReader), at: sent})
	f.messageCreated(failedMessage)
	f.messageDelivery(failedMessage, answersReader, "steer", "failed", sent)
	for state, at := range map[string]time.Time{"sent": sent, "failed": cut.Add(5 * time.Minute)} {
		f.event(failedMessage.owner, "message.delivery", alice, model.MessageDeliveryEventPayload{
			MessageID: failedMessage.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader, State: state,
		}, at)
	}
	f.send()

	for _, read := range []struct {
		name string
		ctx  context.Context
		want []string
	}{
		{"at the cut", asof.WithCut(t.Context(), asof.CutAt(cut)), []string{failedMention.ID, failedMessage.ID, early.ID, writtenLater.ID}},
		{"at the present", t.Context(), []string{early.ID, writtenLater.ID}},
	} {
		items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, answersReader, since, false)
		if err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		var listed []string
		for _, item := range items {
			listed = append(listed, item.ID)
		}
		slices.Sort(listed)
		slices.Sort(read.want)
		if !slices.Equal(listed, read.want) {
			t.Errorf("%s the answers list %v, want %v (the mention that failed later is %s, the message %s, the mention from before the window %s, the mention whose row was written after the cut %s)",
				read.name, listed, read.want, failedMention.ID, failedMessage.ID, early.ID, writtenLater.ID)
		}
	}
}

// messageDeliveriesTemplate is the template
// TestTheReadOfASessionsMessageDeliveriesReadsItsWindowsRange clones. Its Fill
// (writeMessageDeliveries) writes, freezes and analyzes the deliveries once per test binary, and
// TestMain names it (storetest.MainEager), so the test clones their pages, their visibility map
// and their statistics rather than writing and vacuuming them itself.
var messageDeliveriesTemplate = storetest.Filled{Key: "the message deliveries fixture", Fill: writeMessageDeliveries}

// writeMessageDeliveries is messageDeliveriesTemplate's Fill: one message and 4,000 deliveries of
// it over 20 sessions, one an hour back from the database's now, as long-lived sessions' histories
// of broadcast copies, on pages every one of which is all-visible, as autovacuum keeps a
// production table's: Postgres costs an index-only scan by that share, and with none it reads the
// same index through a bitmap heap scan. A VACUUM after a plain insert marks a page only once
// every snapshot in the database sees the insert committed and its commit is flushed, so a server
// with synchronous_commit off (the seed's commit not yet flushed when VACUUM reaches its pages), or
// a snapshot older than the seed in this database, such as an autovacuum worker's, leaves none
// marked. So the seed is written frozen, by COPY FREEZE, which writes only into a table its own
// transaction created or truncated: VACUUM marks the page of a frozen row whatever any snapshot or
// the WAL flush says. COPY marks no page itself, because the table has a trigger before each row.
// VACUUM FULL drops the empty pages that COPY's bulk extension leaves past the last row, which a
// plain VACUUM keeps where they are few, and ANALYZE gathers the statistics. The test reads its window's start off its own clock once the tests run, which
// moves it by far less than the hour between two rows. Every connection the Fill takes goes back
// to the store's pool before it returns, its transaction committed or rolled back.
func writeMessageDeliveries(ctx context.Context, database *store.Store) error {
	var messageID string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'Broadcast.', 'session:session-0')
		returning id
	`).Scan(&messageID); err != nil {
		return fmt.Errorf("seed message: %w", err)
	}
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the seed: %w", err)
	}
	defer seed.Rollback(ctx)
	if _, err := seed.Exec(ctx, `truncate message_deliveries`); err != nil {
		return fmt.Errorf("truncate deliveries for the frozen copy: %w", err)
	}
	var now time.Time
	if err := seed.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return fmt.Errorf("read the seed's now: %w", err)
	}
	var rows strings.Builder
	for n := 1; n <= 4000; n++ {
		fmt.Fprintf(&rows, "%s\t%d\tbtw\tsession-%d\tsent\t%s\n",
			messageID, n, n%20, now.Add(-time.Duration(n)*time.Hour).Format(time.RFC3339Nano))
	}
	if _, err := storetest.ConnOf(seed).PgConn().CopyFrom(ctx, strings.NewReader(rows.String()), `
		copy message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
		from stdin (freeze)
	`); err != nil {
		return fmt.Errorf("seed deliveries: %w", err)
	}
	if err := seed.Commit(ctx); err != nil {
		return fmt.Errorf("commit the seed: %w", err)
	}
	for _, statement := range []string{`vacuum full message_deliveries`, `vacuum analyze message_deliveries`} {
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

// The read of a session's message deliveries (S2) is an index-only scan of
// message_deliveries_session_taken (20261114081435) over the window's range, the session's entries
// created since an hour before the window's start, never a read of every delivery the session ever
// received: through message_deliveries_session (0051), or through the window's own index by the
// session alone. It is explained twice for each read, as the current state decides it (query) and
// as of a position (asOfQuery): as the custom plan a statement's first runs get, and as the generic
// plan Postgres caches for it afterwards, which knows neither the session nor the window's start.
func TestTheReadOfASessionsMessageDeliveriesReadsItsWindowsRange(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFilled(t, messageDeliveriesTemplate)
	ctx := context.Background()
	// The clone holds the template's pages, visibility map and statistics as the Fill left them
	// (writeMessageDeliveries).
	var pages, visible int
	if err := database.Pool.QueryRow(ctx, `
		select relpages, relallvisible from pg_class where oid = 'message_deliveries'::regclass
	`).Scan(&pages, &visible); err != nil {
		t.Fatalf("read the deliveries' visibility: %v", err)
	}
	if pages == 0 || visible != pages {
		t.Fatalf("the seed left %d of message_deliveries' %d pages all-visible, want every one", visible, pages)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	explain := func(statement string, args ...any) json.RawMessage {
		t.Helper()
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+statement, args...).Scan(&raw); err != nil {
			t.Fatalf("explain %s: %v", statement, err)
		}
		return explaintest.OnePlan(t, raw)
	}

	since := time.Now().Add(-72 * time.Hour)
	const session = "session-1"
	requireMessageDeliveryPlan(t, explain(query, session, since, serverVisibility), "custom plan", false)
	requireMessageDeliveryPlan(t, explain(commandQuery, session, since, serverVisibility), "capable custom plan", false)
	requireMessageDeliveryPlan(t, explain(asOfQuery, session, since, serverVisibility, int64(math.MaxInt64), []string{}), "custom plan as of a position", true)
	requireMessageDeliveryPlan(t, explain(commandAsOfQuery, session, since, serverVisibility, int64(math.MaxInt64), []string{}), "capable custom plan as of a position", true)
	// Move the message test outside the ordered subquery: the result is the same, but
	// every command reads the recipient's window again before checking message IDs.
	control := strings.NewReplacer(
		"select attempt, delivery, session_id, state, created_at",
		"select message_id, attempt, delivery, session_id, state, created_at",
		"where message_id = m.id and accepted.session_id is null and cmd.head is not null",
		"where accepted.session_id is null and cmd.head is not null"+
			" and session_id = $1 and state in "+model.DeliveryTakenStatesSQL+" and created_at >= $2 - interval '1 hour'",
		"where t.took or x.pending_delivery is not null",
		"where d.message_id = m.id and (t.took or x.pending_delivery is not null)",
	).Replace(query)
	broad := explain(control, session, since, serverVisibility)
	explaintest.RequireControlFails(t, "custom plan", "window scan on each command", "a window scan from a message-keyed probe",
		broad, func(t testing.TB) { requireMessageDeliveryPlan(t, broad, "window scan on each command", false) })
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("force generic plans: %v", err)
	}
	for _, read := range []struct {
		name, statement, parameters, arguments string
		asOf                                   bool
	}{
		{"generic plan", query, "text, timestamptz, jsonb", "", false},
		{"capable generic plan", commandQuery, "text, timestamptz, jsonb", "", false},
		{"generic plan as of a position", asOfQuery, "text, timestamptz, jsonb, bigint, text[]", ", 9223372036854775807, '{}'", true},
		{"capable generic plan as of a position", commandAsOfQuery, "text, timestamptz, jsonb, bigint, text[]", ", 9223372036854775807, '{}'", true},
	} {
		name := strings.ReplaceAll(read.name, " ", "_")
		if _, err := tx.Exec(ctx, "prepare "+name+" ("+read.parameters+") as "+read.statement); err != nil {
			t.Fatalf("prepare the %s: %v", read.name, err)
		}
		requireMessageDeliveryPlan(t, explain(`execute `+name+`('session-1', now() - interval '72 hours', '`+serverVisibility+`'`+read.arguments+`)`),
			read.name, read.asOf)
	}
}

// requireMessageDeliveryPlan permits only the source's one index-only scan of the window, the two
// command probes keyed by message ID, and, as of a position (asOf), the one probe by message ID of
// the attempts of a post another attempt of which moved after the position
// (attemptKind.takenAtBound), or else the one read by message ID of the attempts of each message
// intent's post (attemptKind.unsettled), not a window scan for each command. As of a position it requires the intent
// arms to read each intent's receipts by its post (isReceiptLookup) rather than its attempt, and
// else no read of receipts at all.
func requireMessageDeliveryPlan(t testing.TB, plan json.RawMessage, subject string, asOf bool) {
	t.Helper()
	var windows, probes, unmoved, attempts int
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "message_deliveries" {
			continue
		}
		switch {
		case node.Alias == "md" && node.Type == "Index Only Scan" && node.Index == "message_deliveries_session_taken" &&
			strings.Contains(node.IndexCond, "(session_id = ") && strings.Contains(node.IndexCond, "(created_at >= "):
			windows++
		case strings.HasPrefix(node.Alias, "unmoved") && strings.Contains(node.IndexCond, "(message_id = "):
			unmoved++
		case strings.HasPrefix(node.Alias, "settled_attempt") && strings.Contains(node.IndexCond, "(message_id = "):
			attempts++
		case node.Alias != "md" && strings.Contains(node.IndexCond, "(message_id = "):
			probes++
		default:
			t.Errorf("%s: %s (alias %s) reads deliveries on %q, want a bounded source or a message ID probe:\n%s",
				subject, node, node.Alias, node.IndexCond, plan)
		}
	}
	wantUnmoved, wantAttempts := 0, 1
	if asOf {
		wantUnmoved, wantAttempts = 1, 0
	}
	if windows != 1 || probes != 2 || unmoved != wantUnmoved || attempts != wantAttempts {
		t.Errorf("%s: %d window scans, %d command probes, %d probes of a moved post's attempts and %d reads of an intent's post's attempts, both by message ID; want 1, 2, %d and %d:\n%s",
			subject, windows, probes, unmoved, attempts, wantUnmoved, wantAttempts, plan)
	}
	if lookup := slices.ContainsFunc(explaintest.Nodes(t, plan), isReceiptLookup); lookup != asOf {
		t.Errorf("%s reads the intents' receipts by a read of %s that names the post and bounds the id: %t, want %t:\n%s",
			subject, receiptsIndex, lookup, asOf, plan)
	}
}

// List reads the list as the current state decides it, so its statement reads each relation by a
// range of an index - by the session and its window, or by a post's or an attempt's key - and
// nothing by a position in the log: under the generic plan a prepared statement settles on and
// under the plan made for its values, both run, with sequential scans off, the statement List sends
// (listStatement), with command outcomes and without, reads at no position (readsAtNoPosition).
// Postgres prices a generic plan's read of the events above a position it does not know at a third
// of the log, so a statement with such a read is planned afresh on every run. The control, the read
// as of a position at the newest event (asOfQuery), must fail the check.
func TestListReadsTheCurrentStateByIndexRanges(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	sent := &listStatement{}
	traced := storetest.TracedStore(t, f.database, sent)
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)
	since := time.Now().Add(-Window)
	type read struct {
		name, statement string
		arguments       []any
		control         bool
	}
	var reads []read
	for _, commandOutcomes := range []bool{false, true} {
		sent.sql, sent.arguments = "", nil
		if _, err := List(ctx, traced.Pool, *model.ServerViewer, answersReader, since, commandOutcomes); err != nil {
			t.Fatalf("list the reader's answers: %v", err)
		}
		if sent.sql == "" {
			t.Fatal("List sent no answers read")
		}
		arguments := slices.Clone(sent.arguments)
		for at, argument := range arguments {
			if text, ok := argument.([]byte); ok {
				arguments[at] = string(text)
			}
		}
		reads = append(reads, read{fmt.Sprintf("List's read with command outcomes %t", commandOutcomes), sent.sql, arguments, false})
	}
	reads = append(reads, read{"the read as of the newest event", asOfQuery, []any{answersReader, since, serverVisibility, f.newest(t), []string{}}, true})
	for number, read := range reads {
		for _, plan := range afterReadPlans(t, ctx, connection, f.database.Pool, fmt.Sprintf("list_arms_%d", number), read.name, read.statement, read.arguments) {
			subject := fmt.Sprintf("%s under %s", read.name, plan.name)
			if read.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read by a position in the log from a read of the current state",
					plan.plan, func(t testing.TB) { readsAtNoPosition(t, plan.plan, subject) })
				continue
			}
			readsAtNoPosition(t, plan.plan, subject)
		}
	}
}

// listStatement records the answers read List sends, its text and its arguments, from the trace
// of each statement its connection starts (pgx.QueryTracer).
type listStatement struct {
	sql       string
	arguments []any
}

func (s *listStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "reached_by_destination") {
		s.sql, s.arguments = data.SQL, data.Args
	}
	return ctx
}

func (*listStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// readsAtNoPosition holds plan, a plan of List's statement, to reading the current state alone:
// each relation of rangedRelations under an index condition (readsByIndexRanges), and no receipt
// through receiptsIndex, no event after a position (isReceiptsAfterScan) and no state event of an
// ask (answer_ids' state_event, as of a position). Each failure names subject and prints the plan
// through t.Errorf, which is what a control reads (explaintest.RequireControlFails).
func readsAtNoPosition(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	readsByIndexRanges(t, plan, subject)
	for _, node := range explaintest.Nodes(t, plan) {
		switch {
		case node.Index == receiptsIndex:
			t.Errorf("%s reads receipts by %s on `%s`, want no read of an attempt's receipts:\n%s", subject, node, node.IndexCond, plan)
		case isReceiptsAfterScan(node):
			t.Errorf("%s reads the events after a position by %s on `%s`, want no read of the log by a position:\n%s", subject, node, node.IndexCond, plan)
		case node.Alias == "state_event":
			t.Errorf("%s reads an ask's state events by %s on `%s`, want the ask's answer from its row:\n%s", subject, node, node.IndexCond, plan)
		}
	}
}

// A message's own delivery intent to the session lists it until its attempt's receipt, and no
// longer: an ordinary message and a command, each of whose attempts no session took yet, are listed
// from their intents, the command with the outcome not_known, and a message whose attempt the
// session accepted and then failed is not, since the failure's receipt ended the attempt: a failed
// command is listed only through its failed receipt or its recorded outcome, which only a reader of
// command outcomes takes. So it is in the read, in a read at a cut after that receipt, and in an
// after read from a cursor taken before any was written, which names changed only the messages the
// read lists and removed nothing: the list held none of them at the cursor (reachStatement). A
// command that the session had accepted by the cut, with its receipt still to come, keeps the
// outcome not_known there: the attempt's shadow holds the acceptance and no session.
func TestAPendingIntentListsOnlyWhatTheDeliveriesShow(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	cursor := f.position(t)
	at := f.now.Add(-time.Minute)
	target := "session:" + answersReader
	const hardStop = "The message was not sent: this session closed before the command ran."
	failed := commandAttempt{
		mode: "steer", state: "failed", failure: hardStop, acceptedAt: new(at.Add(time.Second)), receiptAt: at.Add(2 * time.Second),
	}
	accepted := commandAttempt{mode: "steer", state: "sent", acceptedAt: new(at.Add(time.Second)), receiptAt: at.Add(4 * time.Second)}
	cases := []struct {
		name, body       string
		attempt          *commandAttempt
		without, withOut model.SessionAnswerCommandOutcome
		listedWithout    bool
		listedWith       bool
		id               string
	}{
		{name: "an ordinary message no attempt took", body: "Please look at the queue.", listedWithout: true, listedWith: true},
		{name: "a command no attempt took", body: "/cost", listedWithout: true, without: "not_known", listedWith: true, withOut: "not_known"},
		{
			name: "a command the session accepted, whose receipt came after the cut", body: "/usage", attempt: &accepted,
			listedWithout: true, without: "not_known", listedWith: true, withOut: "not_known",
		},
		{name: "an ordinary message the session accepted and then failed", body: "Please look at the pool.", attempt: &failed},
		{name: "a command the session accepted and then failed", body: "/context", attempt: &failed, listedWith: true, withOut: "not_sent"},
	}
	for i := range cases {
		tc := &cases[i]
		message := f.message(fixtureMessage{author: alice, body: tc.body, target: &target, at: at})
		tc.id = message.ID
		f.messageCreated(message)
		if tc.attempt != nil {
			f.commandDelivery(message, 1, *tc.attempt)
		} else {
			f.messageDelivery(message, "", "steer", "pending", at)
		}
		f.intent("message", message.ID, target, answersReader, model.IntentReasonDirect, "steer", "pending", at, nil)
	}
	f.send()
	cut := asof.CutAt(at.Add(3 * time.Second))
	for _, read := range []struct {
		name  string
		ctx   context.Context
		since time.Time
	}{
		{"the read", t.Context(), f.now.Add(-72 * time.Hour)},
		{"the read at a cut", asof.WithCut(t.Context(), cut), cut.Time().Add(-72 * time.Hour)},
	} {
		for _, commandOutcomes := range []bool{false, true} {
			items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, answersReader, read.since, commandOutcomes)
			if err != nil {
				t.Fatalf("%s with command_outcomes=%t: %v", read.name, commandOutcomes, err)
			}
			for _, tc := range cases {
				var listed *model.SessionAnswer
				for i := range items {
					if items[i].ID == tc.id {
						listed = &items[i]
					}
				}
				want, outcome := tc.listedWithout, tc.without
				if commandOutcomes {
					want, outcome = tc.listedWith, tc.withOut
				}
				switch {
				case want && (listed == nil || listed.CommandOutcome != outcome):
					t.Errorf("%s with command_outcomes=%t lists %s as %+v, want it listed with outcome %q", read.name, commandOutcomes, tc.name, listed, outcome)
				case !want && listed != nil:
					t.Errorf("%s with command_outcomes=%t lists %s: %+v", read.name, commandOutcomes, tc.name, *listed)
				}
			}
		}
	}
	change, err := Changes(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, false, cursor, f.newest(t), f.now.Add(-7*24*time.Hour), false)
	if err != nil {
		t.Fatalf("read the after read: %v", err)
	}
	var changed []string
	for _, item := range change.Changed {
		changed = append(changed, item.ID)
	}
	slices.Sort(changed)
	var listed []string
	for _, tc := range cases {
		if tc.listedWithout {
			listed = append(listed, tc.id)
		}
	}
	slices.Sort(listed)
	if !slices.Equal(changed, listed) {
		t.Errorf("the after read names %v changed, want only the messages the read lists, %v", changed, listed)
	}
	if len(change.Removed) != 0 {
		t.Errorf("the after read names %v removed, want nothing, since the list held none of the messages at its cursor", change.Removed)
	}
}

// A failed command counts with its outcome only where the outcome dates at or before its failed
// receipt (failedCommandAt): the session's failure records the outcome in the receipt's own
// transaction, and an outcome a later reply records is none the attempt held at the failure. Two
// commands the session accepted eight days ago and failed, neither with the stopped error: one
// whose failure recorded not_sent, and one whose failure recorded nothing. The read from no start
// at a cursor after both lists the first and not the second (the control). Once the session's
// later reply sends the second and records that it ran, the list as of that cursor is still the
// same, and the after read from it names nothing removed, since the list as of the cursor never
// held the second; the reply leaves it past the week the after read renders.
func TestAnOutcomeALaterReplyRecordsIsNotHeldAsOfAnEarlierFailure(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-8 * 24 * time.Hour)
	failedAt := at.Add(2 * time.Second)
	target := "session:" + answersReader
	failure := commandAttempt{
		mode: "steer", state: "failed", failure: "The session's turn ended in an error.", acceptedAt: new(at.Add(time.Second)), receiptAt: failedAt,
	}
	withOutcome := f.message(fixtureMessage{author: alice, body: "/context", target: &target, at: at})
	f.commandDelivery(withOutcome, 1, failure)
	f.exec(`update message_deliveries set command_outcome = 'not_sent', command_outcome_at = $2 where message_id = $1`, withOutcome.ID, failedAt)
	laterOutcome := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.commandDelivery(laterOutcome, 1, failure)
	f.send()
	cursor := f.position(t)
	held := func(items []model.SessionAnswer) []string {
		var ids []string
		for _, item := range items {
			if item.Kind == model.SessionAnswerKindMessage {
				ids = append(ids, item.ID)
			}
		}
		slices.Sort(ids)
		return ids
	}
	atTheCursor, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, time.Time{}, true)
	if err != nil {
		t.Fatalf("read the list at the cursor: %v", err)
	}
	if got := held(atTheCursor); !slices.Equal(got, []string{withOutcome.ID}) {
		t.Fatalf("control: the read from no start at the cursor lists messages %v, want only the command whose failure recorded its outcome, %s", got, withOutcome.ID)
	}

	repliedAt := time.Now()
	reply := f.message(fixtureMessage{author: reader, body: "/cost ran in this session and printed nothing.", target: &target, inReplyTo: laterOutcome, at: repliedAt})
	f.exec(`
		update message_deliveries set state = 'sent', error = null, reply_id = $2, command_outcome = 'ran', command_outcome_at = $3
		where message_id = $1 and attempt = 1
	`, laterOutcome.ID, reply.ID, repliedAt)
	f.messageCreated(reply)
	f.event(laterOutcome.owner, "message.delivery", alice, model.MessageDeliveryEventPayload{
		MessageID: laterOutcome.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader, State: model.DeliveryStateSent,
	}, repliedAt)
	f.send()

	moved, err := movedAfter(t.Context(), f.database.Pool, cursor.ID)
	if err != nil {
		t.Fatal(err)
	}
	asOfTheCursor, err := list(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, time.Time{}, &asOfPosition{id: cursor.ID, moved: moved}, true)
	if err != nil {
		t.Fatalf("read the list as of the cursor: %v", err)
	}
	if got, want := held(asOfTheCursor), held(atTheCursor); !slices.Equal(got, want) {
		t.Errorf("once a reply after the cursor records the outcome of %s, the list as of the cursor lists messages %v, want %v as the read at the cursor did",
			laterOutcome.ID, got, want)
	}
	change, err := Changes(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, false, cursor, f.newest(t), time.Now().Add(-7*24*time.Hour), true)
	if err != nil {
		t.Fatalf("read the after read: %v", err)
	}
	if len(change.Removed) != 0 {
		t.Errorf("the after read names %v removed, want nothing: the list as of its cursor held no failed %s, whose outcome a reply recorded after it",
			change.Removed, laterOutcome.ID)
	}
}
