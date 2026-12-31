//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func withdrawnGoingStream(sequence int) string {
	return fmt.Sprintf("id: %d\nevent: %s\ndata: {\"code\":%q}\n\n",
		sequence, contracts.GoingEventError, contracts.GoingErrorAnswerWithdrawn)
}

func askQuotingPost(t *testing.T, rig testserver.GoingRoutesRig, answerer *fakeAnswerer, project, kind, id, phrase string) apitest.AskedRun {
	t.Helper()
	return askQuotingPostFound(t, rig, answerer, project, phrase, kind, id, phrase)
}

func askQuotingPostFound(t *testing.T, rig testserver.GoingRoutesRig, answerer *fakeAnswerer, project, searches, kind, id, phrase string) apitest.AskedRun {
	t.Helper()
	answerer.searches = searches
	answerer.frames = apitest.QuotingFrames(kind, id, phrase)
	response := rig.Ask(t, "alice", map[string]any{"words": "what does the note say about " + phrase + "?", "project": project})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := apitest.DecodeBody[apitest.AskedRun](t, response)
	if stored := rig.AwaitTerminal(t, run.ID); len(stored) != 3 {
		t.Fatalf("the run stored %v, want the three frames it answered", stored)
	}
	_, _, bodies := answerer.Read()
	if body := bodies[going.Hit{Kind: kind, ID: id}.Key()]; !strings.Contains(body.Passage, phrase) {
		t.Fatalf("the run was given %+v for %s %s, want that post's text: bodies %v", body, kind, id, bodies)
	}
	return run
}

func TestGoingStreamAfterACommentItReadIsDeletedGivesOnlyTheWithdrawal(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{}
	rig := newGoingRoutesRig(t, answerer)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWC", "Where the answer reads", "The issue the comment is on.")
	const phrase = "zarquonwithdrawncomment"
	comment := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
	run := askQuotingPost(t, rig, answerer, "GWC", "comment", comment.ID, phrase)

	if before := rig.ReadStream(t, run.ID, ""); before != apitest.QuotingStream("comment", comment.ID, phrase) {
		t.Fatalf("before the delete the stream wrote\n%q\nwant\n%q", before, apitest.QuotingStream("comment", comment.ID, phrase))
	}
	apitest.DeleteThreadComment(t, rig.Handler, comment.ID, "alice")

	after := rig.ReadStream(t, run.ID, "")
	if after != withdrawnGoingStream(3) {
		t.Fatalf("after the delete the stream wrote\n%q\nwant the withdrawal alone\n%q", after, withdrawnGoingStream(3))
	}
	if strings.Contains(after, phrase) {
		t.Fatalf("after the delete the stream carries the comment's words: %q", after)
	}
}

// TestGoingStreamWithdrawsBetweenTextFramesOfOneRead deletes a source while the first saved frame
// is written. Checking replay access once per batch sends the second frame and the saved ending.
func TestGoingStreamWithdrawsBetweenTextFramesOfOneRead(t *testing.T) {
	t.Parallel()
	for _, withdraw := range []bool{false, true} {
		t.Run(fmt.Sprintf("withdraw=%t", withdraw), func(t *testing.T) {
			t.Parallel()
			const phrase = "zarquonbatchwithdrawal"
			answerer := &fakeAnswerer{searches: phrase, frames: []going.Event{
				going.Text("Before the change."), going.Text("Words from the withdrawn source."), going.End(10, 0),
			}}
			rig := newGoingRoutesRig(t, answerer)
			issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWB", "A source lost between frames", "A scope.")
			comment := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": phrase}, "alice")
			response := rig.Ask(t, "alice", map[string]any{"words": phrase, "project": "GWB"})
			run := apitest.DecodeBody[apitest.AskedRun](t, apitest.WantStatus(t, "start the answer", response, http.StatusCreated))
			if frames := rig.AwaitTerminal(t, run.ID); len(frames) != 3 {
				t.Fatalf("stored %v, want the whole three-frame batch before streaming", frames)
			}
			if _, _, bodies := answerer.Read(); !strings.Contains(bodies[going.Hit{Kind: "comment", ID: comment.ID}.Key()].Passage, phrase) {
				t.Fatal("the answer did not read the source this test withdraws")
			}
			sink := &apitest.StartedSink{
				GoingStreamSink: &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 1)},
				Started:         make(chan struct{}),
			}
			var first sync.Once
			sink.Wrote = func() {
				first.Do(func() {
					if withdraw {
						apitest.DeleteThreadComment(t, rig.Handler, comment.ID, "alice")
					}
				})
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil)
			request.Header.Set("X-Dispatch-User", "alice")
			rig.Handler.ServeHTTP(sink, request)
			_, _ = sink.Unflushed.WriteTo(sink.GoingStreamSink)
			sent := sink.Text()
			const firstFrame = "id: 1\nevent: text\ndata: {\"text\":\"Before the change.\"}\n\n"
			if withdraw {
				if want := firstFrame + withdrawnGoingStream(3); sent != want {
					t.Errorf("the stream sent %q, want the first frame and withdrawal %q", sent, want)
				}
			} else if !strings.Contains(sent, "Words from the withdrawn source.") || !strings.Contains(sent, "event: end\n") {
				t.Errorf("the standing source's stream omitted the remaining batch: %q", sent)
			}
		})
	}
}

func TestGoingStreamAfterAnIssueMessageItReadIsDeletedGivesOnlyTheWithdrawal(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{}
	rig := newGoingRoutesRig(t, answerer)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWM", "Where the answer reads", "The issue the message is on.")
	const phrase = "zarquonwithdrawnmessage"
	message := apitest.CreateIssueMessage(t, rig.Handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
	run := askQuotingPost(t, rig, answerer, "GWM", "message", message.ID, phrase)

	if before := rig.ReadStream(t, run.ID, ""); before != apitest.QuotingStream("message", message.ID, phrase) {
		t.Fatalf("before the delete the stream wrote\n%q\nwant\n%q", before, apitest.QuotingStream("message", message.ID, phrase))
	}
	apitest.DeleteIssueMessage(t, rig.Handler, message.ID, "alice")

	after := rig.ReadStream(t, run.ID, "")
	if after != withdrawnGoingStream(3) {
		t.Fatalf("after the delete the stream wrote\n%q\nwant the withdrawal alone\n%q", after, withdrawnGoingStream(3))
	}
	if strings.Contains(after, phrase) {
		t.Fatalf("after the delete the stream carries the message's words: %q", after)
	}
}

func TestGoingStreamResumedAfterTheDeleteGivesOnlyTheWithdrawal(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{}
	rig := newGoingRoutesRig(t, answerer)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWR", "Where the answer reads", "The issue the comment is on.")
	const phrase = "zarquonresumedcomment"
	comment := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
	run := askQuotingPost(t, rig, answerer, "GWR", "comment", comment.ID, phrase)
	apitest.DeleteThreadComment(t, rig.Handler, comment.ID, "alice")

	for _, held := range []string{"1", "2"} {
		if got := rig.ReadStream(t, run.ID, held); got != withdrawnGoingStream(3) {
			t.Fatalf("resuming after frame %s wrote\n%q\nwant the withdrawal alone\n%q", held, got, withdrawnGoingStream(3))
		}
	}
	if got := rig.ReadStream(t, run.ID, "3"); got != "" {
		t.Fatalf("resuming after the ending wrote %q, want nothing: that reader holds the run's one ending", got)
	}
}

func TestGoingStreamOfARunGivenOnlyStandingPostsIsUnchanged(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{}
	rig := newGoingRoutesRig(t, answerer)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWS", "Where the answer reads", "The issue the comments are on.")
	const phrase, other = "zarquonstandingcomment", "zarquondeletedelsewhere"
	standing := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
	deleted := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "The " + other + " drifted."}, "alice")
	run := askQuotingPost(t, rig, answerer, "GWS", "comment", standing.ID, phrase)
	if _, _, bodies := answerer.Read(); bodies[going.Hit{Kind: "comment", ID: deleted.ID}.Key()] != (going.Body{}) {
		t.Fatalf("the run was given the comment this row deletes, %v: the control decides nothing", bodies)
	}

	want := apitest.QuotingStream("comment", standing.ID, phrase)
	if before := rig.ReadStream(t, run.ID, ""); before != want {
		t.Fatalf("before the other delete the stream wrote\n%q\nwant\n%q", before, want)
	}
	apitest.DeleteThreadComment(t, rig.Handler, deleted.ID, "alice")
	if after := rig.ReadStream(t, run.ID, ""); after != want {
		t.Fatalf("after the delete of a comment the run never read, the stream wrote\n%q\nwant it unchanged\n%q", after, want)
	}
	if resumed := rig.ReadStream(t, run.ID, "1"); resumed != strings.SplitAfterN(want, "\n\n", 2)[1] {
		t.Fatalf("resuming after frame 1 wrote %q, want the frames past it as before", resumed)
	}
}

type heldAnswerer struct {
	searches string
	first    going.Event
	rest     []going.Event
	release  chan struct{}
	stored   chan error
}

func (h *heldAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	found, err := request.Search(ctx, h.searches)
	if err != nil {
		return emit(going.Fault(contracts.GoingErrorAnswerFailed))
	}
	if _, err := request.Bodies(ctx, found.Hits); err != nil {
		return emit(going.Fault(contracts.GoingErrorAnswerFailed))
	}
	if err := emit(h.first); err != nil {
		return err
	}
	select {
	case <-h.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	for _, frame := range h.rest {
		if err := emit(frame); err != nil {
			h.stored <- err
			return err
		}
	}
	h.stored <- nil
	return nil
}

func TestGoingRunStillAnsweringAtTheDeleteSlipsNoFramePastIt(t *testing.T) {
	t.Parallel()
	const phrase = "zarquonheldcomment"
	answerer := &heldAnswerer{
		searches: phrase,
		first:    going.Text("Before the delete, "),
		release:  make(chan struct{}),
		stored:   make(chan error, 1),
	}
	rig := newGoingRoutesRig(t, answerer)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWH", "Where the answer reads", "The issue the comment is on.")
	comment := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
	answerer.rest = apitest.QuotingFrames("comment", comment.ID, phrase)
	response := rig.Ask(t, "alice", map[string]any{"words": "what does the note say about " + phrase + "?", "project": "GWH"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := apitest.DecodeBody[apitest.AskedRun](t, response)
	release := sync.OnceFunc(func() { close(answerer.release) })
	testcleanup.Add(t, release)

	sink := &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 4)}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.Handler.ServeHTTP(sink, request)
	}()
	const first = "id: 1\nevent: text\ndata: {\"text\":\"Before the delete, \"}\n\n"
	apitest.WaitUntil(t, "the open stream writing the answer's first frame", func() bool {
		return sink.Text() == first
	})

	apitest.DeleteThreadComment(t, rig.Handler, comment.ID, "alice")
	release()
	if err := testwait.Receive(t, "the rest of the answer, stored once its release came", answerer.stored); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("storing the rest of the answer answered %v, want it stored or refused as an ended run's", err)
	}
	testwait.Receive(t, "the end of the open stream after the delete", served)

	ending, err := apiMoveGoing.ReadGoingTerminalEventForTest(ctx, api.ServerDepsForTest(rig.Server).Store.Pool, run.ID)
	if err != nil {
		t.Fatalf("read the run's ending: %v", err)
	}
	if got, want := sink.Text(), first+withdrawnGoingStream(ending.Sequence); got != want {
		t.Fatalf("the open stream wrote\n%q\nwant the first frame, then the withdrawal alone\n%q", got, want)
	}
	if later := rig.ReadStream(t, run.ID, ""); later != withdrawnGoingStream(ending.Sequence) {
		t.Fatalf("a reader after the run ended was written\n%q\nwant the withdrawal alone\n%q", later, withdrawnGoingStream(ending.Sequence))
	}
}

func TestTheGraphReadOfAWithdrawnRunAnswersWhatItsStreamAnswers(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{}
	rig := newGoingRoutesRig(t, answerer)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWG", "Where the answer reads", "The issue the comment is on.")
	const phrase = "zarquongraphreadcomment"
	comment := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
	run := askQuotingPost(t, rig, answerer, "GWG", "comment", comment.ID, phrase)

	stored := rig.StoredFrames(t, run.ID)
	if len(stored) != 3 {
		t.Fatalf("run %s stored %+v, want the three frames it answered", run.ID, stored)
	}
	if before := rig.RequireTheGraphReadAnswersTheStream(t, run.ID, "before the delete"); !reflect.DeepEqual(before, stored) {
		t.Fatalf("before the delete the stream and the graph read answer %+v, want every frame the run stored, %+v", before, stored)
	}
	apitest.DeleteThreadComment(t, rig.Handler, comment.ID, "alice")

	want := apitest.StreamedFrames(t, withdrawnGoingStream(3))
	if after := rig.RequireTheGraphReadAnswersTheStream(t, run.ID, "after the delete"); !reflect.DeepEqual(after, want) {
		t.Fatalf("after the delete the stream and the graph read answer %+v, want the withdrawal alone, %+v", after, want)
	}
}

func TestTheGraphReadOfARunWithdrawnBeforeItsEndingAnswersWhatItsStreamWillAnswer(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWE", "Where the answer reads", "The issue the comment is on.")
	const phrase = "zarquonunendedcomment"
	body := "The " + phrase + " drifted."
	comment := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": body}, "alice")
	run, err := api.ServerRecordGoingRequestForTest(rig.Server, ctx, apitest.GoingAsker, "GWE", "what does the note say about "+phrase+"?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	given := going.Hit{Kind: "comment", ID: comment.ID}
	if err := api.ServerRecordGoingSourcesForTest(rig.Server, ctx, run.ID, []going.Hit{given}, map[string]going.Body{given.Key(): {Passage: body}}, nil); err != nil {
		t.Fatalf("record the comment as given to run %s: %v", run.ID, err)
	}
	if _, err := apiMoveGoing.AppendGoingEventForTest(ctx, rig.Database.Pool, run.ID, going.Text("The note says "+phrase+".")); err != nil {
		t.Fatalf("store the frame of run %s: %v", run.ID, err)
	}
	stored := rig.StoredFrames(t, run.ID)
	apitest.DeleteThreadComment(t, rig.Handler, comment.ID, "alice")

	want := apitest.StreamedFrames(t, withdrawnGoingStream(2))
	if read := rig.GraphFrames(t, run.ID); !reflect.DeepEqual(read, want) {
		t.Fatalf("the graph read of run %s, withdrawn with no ending stored, answers %+v, want the withdrawal alone where its ending goes, %+v", run.ID, read, want)
	}
	if held := rig.StoredFrames(t, run.ID); !reflect.DeepEqual(held, stored) {
		t.Fatalf("after the graph read run %s holds %+v, want the frame it stored and no ending, %+v: the read writes nothing", run.ID, held, stored)
	}
	if streamed := rig.RequireTheGraphReadAnswersTheStream(t, run.ID, "once the stream ended the run"); !reflect.DeepEqual(streamed, want) {
		t.Fatalf("the stream of run %s, withdrawn with no ending stored, and its graph read after it answer %+v, want the withdrawal alone, %+v", run.ID, streamed, want)
	}
}

func TestTheGraphReadOfAWithdrawnRunWhoseRowsAnOlderBuildDeletedQuotesNoDeletedPost(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{}
	rig := newGoingRoutesRig(t, answerer)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "GWO", "Where the answer reads", "The issue the comment is on.")
	const phrase = "zarquonolderbuilddeletedrows"
	comment := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
	run := askQuotingPost(t, rig, answerer, "GWO", "comment", comment.ID, phrase)
	apitest.DeleteThreadComment(t, rig.Handler, comment.ID, "alice")
	want := apitest.StreamedFrames(t, withdrawnGoingStream(3))
	if after := rig.RequireTheGraphReadAnswersTheStream(t, run.ID, "after the delete"); !reflect.DeepEqual(after, want) {
		t.Fatalf("after the delete the stream and the graph read answer %+v, want the withdrawal alone, %+v", after, want)
	}

	ctx := context.Background()
	if _, err := rig.Database.Pool.Exec(ctx, `delete from going_requests where id = $1::uuid`, run.ID); err != nil {
		t.Fatalf("delete the going_requests row of run %s as a process of the release before does: %v", run.ID, err)
	}
	var posts int
	var state string
	if err := rig.Database.Pool.QueryRow(ctx, `
		select (select count(*) from going_request_posts where request_id = $1::uuid),
		       (select state from graph_nodes where kind = $2 and id = $3)`,
		run.ID, graphstore.KindInteraction, run.ID).Scan(&posts, &state); err != nil {
		t.Fatalf("read the rows of run %s after the delete of its row: %v", run.ID, err)
	}
	if posts != 0 || state == graphstore.StateGone {
		t.Fatalf("after the delete of its row run %s holds %d going_request_posts rows and its node is %s, want none and a node not yet gone, as the release before leaves it", run.ID, posts, state)
	}
	if stream := rig.Stream(t, run.ID, "alice", ""); stream.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, stream).Code != apicode.GoingRequestNotFound.V1Name() {
		t.Fatalf("after the delete of its row the stream of run %s answers %d %s, want 404 %s", run.ID, stream.Code, stream.Body.String(), apicode.GoingRequestNotFound.V1Name())
	}

	address := "dispatch://" + graphstore.KindInteraction + "/" + run.ID
	response := apitest.GraphRequest(t, rig.Handler, url.Values{"from": {address}})
	if response.Code == http.StatusNotFound {
		return
	}
	if response.Code != http.StatusOK {
		t.Fatalf("after the delete of its row alice's ?from=%s answers %d %s, want 404 or the run with no part of the deleted post", address, response.Code, response.Body.String())
	}
	for _, frame := range apitest.DecodeBody[model.GraphReferences](t, response).Node.Frames {
		if data, _ := json.Marshal(frame.Data); strings.Contains(string(data), phrase) {
			t.Fatalf("the comment %s is deleted and run %s withdrawn, and once a process of the release before deleted the run's rows, before this build's sweep took its node gone, the run's own address answers its author frame %d %s %s, which quotes the deleted comment: want no part of its body", comment.ID, run.ID, frame.Sequence, frame.Name, data)
		}
	}
}
