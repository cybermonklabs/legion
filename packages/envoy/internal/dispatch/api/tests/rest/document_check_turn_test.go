//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openHungDocument(t *testing.T, spec string) (*turnProcess, model.Issue) {
	t.Helper()
	stand := modeltest.New(t, modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t)}})
	clock := clocktest.Held()
	process := newTurnProcessOf(t, storetest.Open(t), "turn-one", turnPoolSize, testserver.TestServerOptions{
		DocumentClock: clock, Rooms: roombus.None(),
		RewriteDefine: api.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	process.documentClock = clock
	turnProject(t, process.handler, "TEST")
	return process, turnIssue(t, process.handler, "TEST", "Checked", spec)
}

func (p *turnProcess) sendWhileReadsHang(t *testing.T, document string, write turnRequest, stored string) (check *turnCall, release func()) {
	t.Helper()
	release, err := p.documents.HoldRoomReadForTest(testwait.Context(t), document)
	if err != nil {
		t.Fatalf("hold the room as another read does: %v", err)
	}
	testcleanup.Add(t, release)
	check = p.send(t, write)
	testwait.Until(t, write.name+" to be stored", func() (string, bool) {
		markdown := testserver.DocumentMarkdown(t, p.handler, document)
		return markdown, strings.Contains(markdown, stored)
	})
	return check, release
}

func (p *turnProcess) endPauseOf(t *testing.T, what string, atMost time.Duration) {
	t.Helper()
	var next time.Time
	soon := p.documentClock.Now().Add(atMost)
	p.documentClock.AwaitArmedWhere(t, what, func(armed []time.Time) bool {
		if len(armed) == 0 {
			return false
		}
		next = slices.MinFunc(armed, time.Time.Compare)
		return next.Before(soon)
	})
	p.documentClock.Set(next)
}

func turnReplace(artifactID, find, with string) turnRequest {
	return turnRequest{
		name: "edit of " + find + " to " + with, method: http.MethodPost, target: "/api/v1/artifacts/" + artifactID + "/edits",
		body: map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}},
	}
}

func TestAMessageIsAnsweredWhileTheTextOfEarlierWritesIsChecked(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		write   func(t *testing.T, process *turnProcess, issue model.Issue, paragraph string) turnRequest
		verdict string
	}{
		{"edits", func(_ *testing.T, _ *turnProcess, issue model.Issue, paragraph string) turnRequest {
			return turnReplace(issue.PrimaryArtifactID, paragraph, "new "+paragraph)
		}, `"lost_ops":[]`},
		{"accepted suggestions", func(t *testing.T, process *turnProcess, issue model.Issue, paragraph string) turnRequest {
			return process.suggest(t, issue.Key, paragraph, "new "+paragraph)
		}, `"lost":false`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process, issue := openHungDocument(t, turnParagraphs(3))
			writes := make([]turnRequest, 3)
			for index := range writes {
				writes[index] = test.write(t, process, issue, turnParagraph(index))
			}
			events, unsubscribe := process.subscribe()
			testcleanup.Add(t, unsubscribe)
			written := "new " + turnParagraph(0)
			check, release := process.sendWhileReadsHang(t, issue.PrimaryArtifactID, writes[0], written)
			later := process.sendAll(t, append(writes[1:], turnReplace(issue.PrimaryArtifactID, written, "gone")))
			if places := process.awaitPlaces(t, "the later writes of the document to wait", later...); places.InMemory != len(later) {
				t.Errorf("while the text of an earlier write is checked, of %d later writes of the document %s; want all in memory", len(later), places)
			}
			process.requireAnswered(t, process.send(t, turnMessage(issue.Key, "the message")), "while the text is checked")
			if check.answered() {
				t.Fatalf("%s answered while the document's other read hangs, so nothing here is tested: %s", check.name, check.answer())
			}
			var published []string
			for !strings.HasPrefix(strings.Join(published, " "), "message.created") {
				event := testwait.Receive(t, "the message's event", events)
				if event.Type == "artifact.version" || event.Type == "message.created" {
					published = append([]string{event.Type}, published...)
				}
			}
			if len(published) < 2 {
				t.Errorf("the message's event went out before that of %s", check.name)
			}
			release()
			requireTurnsSucceed(t, append(later, check)...)
			if answer := check.response.Body.String(); !strings.Contains(answer, test.verdict) {
				t.Errorf("%s answered %s; want %s, since a later edit deleted its text and it was stored", check.name, answer, test.verdict)
			}
		})
	}
}

func TestEachWriteThatChangesADocumentWaitsForItsCheckWithNoConnection(t *testing.T) {
	t.Parallel()
	process, issue := openHungDocument(t, turnParagraphs(12)+apitest.WaveAsk)
	document := issue.PrimaryArtifactID
	if err := process.documents.SettleIssueDocuments(testwait.Context(t), issue.Key); err != nil {
		t.Fatalf("settle the document, which makes the ask of its block: %v", err)
	}
	removed := turnIssueDocument(t, process.handler, issue.Key, "removed", turnParagraphs(1))
	blockAsk := "/api/v1/asks/" + apitest.BlockAskID(t, process.handler, issue.Key, "wave")
	onComment := func(name, method, comment, action string, body map[string]any) turnRequest {
		return turnRequest{name: name, method: method, target: comment + action, body: body}
	}
	suggestion := func(index int) string {
		return strings.TrimSuffix(process.suggest(t, issue.Key, turnParagraph(index), "other text").target, "/accept")
	}
	quoting := func(request turnRequest, index int) turnRequest {
		request.body.(map[string]any)["anchor"] = map[string]any{"artifact": "spec", "quote": turnParagraph(index)}
		return request
	}
	posted := func(request turnRequest) string {
		comment := process.send(t, request)
		requireTurnsSucceed(t, comment)
		return "/api/v1/comments/" + apitest.DecodeBody[model.Comment](t, comment.response).ID
	}
	thread := func(index int) string {
		return posted(quoting(turnComment(issue.Key, "a comment on "+turnParagraph(index)), index))
	}
	replyIn := func(thread string) turnRequest {
		reply := turnComment(issue.Key, "a reply in a thread on the document")
		reply.body.(map[string]any)["reply_to"] = strings.TrimPrefix(thread, "/api/v1/comments/")
		return reply
	}
	resolved := thread(1)
	requireTurnsSucceed(t, process.send(t, onComment("the first resolve", http.MethodPost, resolved, "/resolve", map[string]any{})))
	answered := thread(2)
	replied := posted(replyIn(answered))
	writes := []turnRequest{
		turnReplace(document, turnParagraph(3), "edited"),
		onComment("the accept", http.MethodPost, suggestion(4), "/accept", map[string]any{}),
		onComment("the reject", http.MethodPost, suggestion(5), "/reject", map[string]any{}),
		onComment("the delete of a suggestion", http.MethodDelete, suggestion(6), "", nil),
		onComment("the correction of a comment", http.MethodPatch, thread(7), "", map[string]any{"body": "corrected"}),
		onComment("the resolve", http.MethodPost, thread(8), "/resolve", map[string]any{}),
		onComment("the reopen", http.MethodPost, resolved, "/reopen", map[string]any{}),
		replyIn(answered),
		onComment("the correction of a reply", http.MethodPatch, posted(replyIn(answered)), "", map[string]any{"body": "corrected"}),
		onComment("the delete of a reply", http.MethodDelete, posted(replyIn(answered)), "", nil),
		quoting(turnComment(issue.Key, "the comment that quotes the document"), 9),
		quoting(turnAsk(issue.Key, "Does the ask quote the document?"), 10),
		{name: "the answer to an ask of the document", method: http.MethodPost, target: blockAsk + "/answer",
			body: map[string]any{"selected": []string{"Two"}, "expected_edited_at": nil}},
		{name: "the rewording of an ask of the document", method: http.MethodPatch, target: blockAsk,
			body: map[string]any{"question": "How many regions?"}},
		turnUpload("/api/v1/issues/"+issue.Key, "spec", "uploaded\n"),
		turnRebuild(document, "the rebuild"),
		{name: "the removal", method: http.MethodDelete, target: "/api/v1/artifacts/" + removed},
	}
	check, release := process.sendWhileReadsHang(t, document, turnReplace(document, turnParagraph(0), "checked"), "checked")
	checkRemoved, releaseRemoved := process.sendWhileReadsHang(t, removed, turnReplace(removed, turnParagraph(0), "checked"), "checked")
	waiting := process.sendAll(t, writes)
	if places := process.awaitPlaces(t, "each write of the document to wait", waiting...); places.InMemory != len(waiting) {
		t.Errorf("while the documents' texts are checked, of %d writes that change one %s; want all in memory", len(waiting), places)
	}
	for _, write := range []turnRequest{
		turnMessage(issue.Key, "the message"),
		{name: "the hand-over of an ask of the document", method: http.MethodPut, target: blockAsk + "/asked-of", body: map[string]any{"asked_of": "bob"}},
		{name: "the start of a rewrite of an ask of the document", method: http.MethodPost, target: strings.Replace(blockAsk, "/api/v1/", "/api/v2/", 1) + "/rewrites"},
		onComment("the resolve of a reply", http.MethodPost, replied, "/resolve", map[string]any{}),
	} {
		process.requireAnswered(t, process.send(t, write), "while they wait")
	}
	for _, checked := range []*turnCall{check, checkRemoved} {
		if checked.answered() {
			t.Fatalf("a check ended while the document's other read hangs, so nothing here is tested: %s", checked.answer())
		}
	}
	release()
	releaseRemoved()
	requireTurnsSucceed(t, check, checkRemoved)
	for _, write := range waiting {
		testwait.Receive(t, write.name+" to answer after the check", write.done)
		if write.response.Code >= http.StatusInternalServerError {
			t.Errorf("%s failed after the check: %s", write.name, write.answer())
		}
	}
}

func TestACloseThatWaitsForTheCheckOfItsDocumentHoldsUpNoMessage(t *testing.T) {
	t.Parallel()
	done := map[string]any{"status": "done"}
	for _, test := range []struct {
		name    string
		write   func(issue, name string, status map[string]any) turnRequest
		settles bool
		earlier int
	}{
		{"a patch", turnPatch, true, 0},
		{"a patch behind a waiting edit", turnPatch, true, 1},
		{"a state write", turnState, false, 0},
		{"a state write behind a waiting edit", turnState, false, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process, issue := openHungDocument(t, turnParagraphs(2)+apitest.WaveAsk)
			document := issue.PrimaryArtifactID
			if err := process.documents.SettleIssueDocuments(testwait.Context(t), issue.Key); err != nil {
				t.Fatalf("settle the document, which makes the ask of its block: %v", err)
			}
			check, release := process.sendWhileReadsHang(t, document, turnReplace(document, turnParagraph(0), "checked"), "checked")
			earlier := process.sendAll(t, slices.Repeat([]turnRequest{turnReplace(document, turnParagraph(1), "edited before the close")}, test.earlier))
			process.awaitPlaces(t, "the earlier edit to wait for the check", earlier...)
			closing := process.send(t, test.write(issue.Key, "the close", done))
			if test.settles {
				process.endPauseOf(t, "the settlement before the close to end its wait", 4*time.Second)
			}
			testwait.Eventually(t, "the close to stand in the queue", func() bool {
				return process.store.Pool.WritersInMemoryForTest() > test.earlier
			})
			if places := process.awaitPlaces(t, "the close to wait for the check of the document", closing); places.InMemory != 1 {
				t.Errorf("while the document's text is checked, the close %s; want it in memory", places)
			}
			process.requireAnswered(t, process.send(t, turnMessage(issue.Key, "sent meanwhile")), "while a close waits for the check of a document")
			release()
			requireTurnsSucceed(t, append(earlier, check, closing)...)
		})
	}
}

func TestASettlementThatWaitsForTheCheckOfItsDocumentHoldsUpNoMessage(t *testing.T) {
	t.Parallel()
	process, issue := openHungDocument(t, turnParagraphs(2))
	check, release := process.sendWhileReadsHang(t, issue.PrimaryArtifactID, turnReplace(issue.PrimaryArtifactID, turnParagraph(0), "checked"), "checked")
	other := newTurnProcess(t, process.seen, "turn-two", turnPoolSize)
	other.requireAnswered(t, other.send(t, turnReplace(issue.PrimaryArtifactID, turnParagraph(1), "of the other process")), "while the text is checked")
	settlement := process.run(t, "the settlement", func(ctx context.Context) error {
		return process.documents.SettleIssueDocuments(ctx, issue.Key)
	})
	if places := process.awaitPlaces(t, "the settlement to wait for the check of its document", settlement); places.InMemory != 1 {
		t.Errorf("while the document's text is checked, the settlement %s; want it in memory", places)
	}
	process.requireAnswered(t, process.send(t, turnMessage(issue.Key, "sent meanwhile")), "while a settlement waits for the check of its document")
	release()
	requireTurnsSucceed(t, check)
	process.endPauseOf(t, "the settlement to begin again after the edit that it waited for", 100*time.Millisecond)
	requireTurnsSucceed(t, settlement)
}
