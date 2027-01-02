//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAWriteReadsItsTextOnceAndStoresNothingWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	var guard sync.Mutex
	var failure error
	var read []string
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{Text: doctexttest.Codec{
			ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
				guard.Lock()
				defer guard.Unlock()
				for _, piece := range pieces {
					read = append(read, piece.Markdown)
				}
				if failure != nil {
					return nil, failure
				}
				return doctext.Go().Read(ctx, pieces)
			},
		}},
	})
	answer := func(err error) []string {
		guard.Lock()
		defer guard.Unlock()
		asked := read
		failure, read = err, nil
		return asked
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Texts the codec reads", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The first comment."}, "alice")
	sent := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "The first message."}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send a message: status=%d body=%s", sent.Code, sent.Body)
	}
	message := apitest.DecodeBody[model.Message](t, sent)
	stored := func() []string {
		var texts []string
		if err := database.Pool.QueryRow(t.Context(), `select array_agg(stored order by stored) from (
			select 'comment: ' || body as stored from comments
			union all select 'message: ' || body from messages
			union all select 'block: ' || excerpt from comment_blocks where position is not null
			union all select 'block: ' || excerpt from message_blocks where position is not null
			union all select 'event: ' || type from events where type like 'comment.%' or type like 'message.%'
		) everything`).Scan(&texts); err != nil {
			t.Fatal(err)
		}
		return texts
	}
	for _, write := range []struct{ name, method, path, body string }{
		{"a new comment", http.MethodPost, "/api/v1/issues/" + issue.Key + "/comments", "The second comment."},
		{"an edited comment", http.MethodPatch, "/api/v1/comments/" + comment.ID, "The first comment, edited."},
		{"a new message", http.MethodPost, "/api/v1/issues/" + issue.Key + "/messages", "The second message."},
		{"an edited message", http.MethodPatch, "/api/v1/messages/" + message.ID, "The first message, edited."},
	} {
		before := stored()
		answer(doctext.ErrUnavailable)
		refused := apitest.DispatchRequest(t, handler, write.method, write.path, map[string]any{"body": write.body}, "alice")
		requireBodyRefusal(t, write.name, refused, apicode.DocServiceUnavailable)
		if after := stored(); !slices.Equal(after, before) {
			t.Errorf("%s without an answer stored %q, want what stood before it, %q", write.name, after, before)
		}
		answer(nil)
		written := apitest.DispatchRequest(t, handler, write.method, write.path, map[string]any{"body": write.body}, "alice")
		if written.Code != http.StatusOK && written.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", write.name, written.Code, written.Body)
		}
		if asked := answer(nil); !slices.Equal(asked, []string{write.body}) {
			t.Errorf("%s asked the codec for %q, want its text once", write.name, asked)
		}
		if after := stored(); !slices.Contains(after, "block: "+write.body) {
			t.Errorf("%s stored %q, want its block", write.name, after)
		}
	}
}

func TestAReplyFindsItsQuoteInTheReadingOfTheCodec(t *testing.T) {
	t.Parallel()
	var unread atomic.Bool
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{Text: doctexttest.Codec{
			ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
				pieces = slices.Clone(pieces)
				for index, piece := range pieces {
					if piece.Source != doctext.Stored || piece.Place != doctext.Inside {
						continue
					}
					if unread.Load() {
						return nil, doctext.ErrUnavailable
					}
					pieces[index].Markdown = strings.ReplaceAll(piece.Markdown, "^", "")
				}
				return doctext.Go().Read(ctx, pieces)
			},
		}},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A quote the codec finds", "before").Key
	comment := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "Ship the 2^nd^ release."}, "alice").ID
	reply := func(quote string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Which one?", "reply_to": comment, "reply_to_block": "b1", "quote": quote,
		}, "alice")
	}
	if sent := reply("the 2nd release"); sent.Code != http.StatusCreated {
		t.Errorf("quote the words as the codec reads them: status=%d body=%s", sent.Code, sent.Body)
	}
	requireBodyRefusal(t, "words that only the source holds", reply("2^nd^"), apicode.TargetNotFound)
	unread.Store(true)
	requireBodyRefusal(t, "a quote without an answer of the codec", reply("the 2nd release"), apicode.DocServiceUnavailable)
}

func TestABareReferenceStandsInCodeWhereTheCodecSaysSo(t *testing.T) {
	t.Parallel()
	const onlyTheCodec = "only the codec reads code here"
	var guard sync.Mutex
	var failure error
	asked := 0
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{Text: doctexttest.Codec{
			PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
				guard.Lock()
				defer guard.Unlock()
				asked += len(pieces)
				if failure != nil {
					return nil, failure
				}
				places, err := doctext.Go().Places(ctx, pieces)
				for index, piece := range pieces {
					if err == nil && strings.Contains(piece.Markdown, onlyTheCodec) {
						places[index].Code = []text.CodeRange{{Start: 0, End: len(piece.Markdown)}}
					}
				}
				return places, err
			},
		}},
	})
	answer := func(err error) int {
		guard.Lock()
		defer guard.Unlock()
		before := asked
		failure, asked = err, 0
		return before
	}
	cited := apitest.CreateInteractionIssue(t, handler, "TEST", "The issue that the texts name", "cited").Key
	issue := apitest.CreateIssue(t, handler, map[string]any{"project": "TEST", "title": "The issue that holds the texts"}, "alice").Key
	stored := func() (texts int, references []string) {
		if err := database.Pool.QueryRow(t.Context(), `select
			(select count(*) from comments) + (select count(*) from asks),
			(select coalesce(array_agg(r.from_kind || ': ' || coalesce(c.body, a.question) order by coalesce(c.created_at, a.created_at)), '{}')
				from refs r left join comments c on c.id::text = r.from_id left join asks a on a.id::text = r.from_id
				where r.from_kind in ('comment', 'ask') and r.to_kind = 'issue' and r.to_id = $1)`, cited,
		).Scan(&texts, &references); err != nil {
			t.Fatal(err)
		}
		return texts, references
	}
	comment := func(body string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")
	}
	ask := func(question string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": question, "actor": apitest.SessionActor(),
		}, "agent-token")
	}
	for _, write := range []struct {
		name string
		send func(body string) *httptest.ResponseRecorder
	}{{"a comment", comment}, {"a question", ask}} {
		body := "What holds " + cited + " up for " + write.name + "?"
		texts, references := stored()
		answer(doctext.ErrUnavailable)
		requireBodyRefusal(t, write.name, write.send(body), apicode.DocServiceUnavailable)
		if nowTexts, nowReferences := stored(); nowTexts != texts || !slices.Equal(nowReferences, references) {
			t.Errorf("%s without an answer left %d texts and the references %q, want %d and %q", write.name, nowTexts, nowReferences, texts, references)
		}
		answer(nil)
		if written := write.send(body); written.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", write.name, written.Code, written.Body)
		}
		if asked := answer(nil); asked != 1 {
			t.Errorf("%s asked the codec for %d texts, want its text once", write.name, asked)
		}
		_, after := stored()
		if len(after) != len(references)+1 {
			t.Errorf("%s left the references %q, want one more than %q", write.name, after, references)
		}
		if written := write.send("What holds " + cited + " up, where " + onlyTheCodec + "?"); written.Code != http.StatusCreated {
			t.Fatalf("%s in code: status=%d body=%s", write.name, written.Code, written.Body)
		}
		if _, now := stored(); !slices.Equal(now, after) {
			t.Errorf("%s in code left the references %q, want %q as before it", write.name, now, after)
		}
		answer(doctext.ErrUnavailable)
		if written := write.send("What holds dispatch://" + issue + " up?"); written.Code != http.StatusCreated {
			t.Fatalf("%s with no bare reference, without an answer: status=%d body=%s", write.name, written.Code, written.Body)
		}
		answer(nil)
	}
}

const unlinkedByTheCodec = "only the codec sees no link here"

func countedLines(t *testing.T) (handler http.Handler, answer func(failure error) int) {
	t.Helper()
	var guard sync.Mutex
	var failure error
	calls := 0
	handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{Text: doctexttest.Codec{
			WriterNumber: doctext.EditorWriter,
			PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
				guard.Lock()
				defer guard.Unlock()
				calls++
				if failure != nil {
					return nil, failure
				}
				places, err := doctext.Go().Places(ctx, pieces)
				for index, piece := range pieces {
					if err == nil && strings.Contains(piece.Markdown, unlinkedByTheCodec) {
						places[index].Links = nil
					}
				}
				return places, err
			},
		}},
	})
	answer = func(err error) int {
		guard.Lock()
		defer guard.Unlock()
		before := calls
		failure, calls = err, 0
		return before
	}
	return handler, answer
}

func TestTheInboxCutsItsLinesWithTheCodecInOneCall(t *testing.T) {
	t.Parallel()
	for _, page := range []struct {
		name string
		rows func(t *testing.T, handler http.Handler) displaymodel.MyRepliesResponse
	}{
		{"replies", func(t *testing.T, handler http.Handler) displaymodel.MyRepliesResponse {
			return apitest.GetMyReplies(t, handler, "alice", "")
		}},
		{"inbox", func(t *testing.T, handler http.Handler) (rows displaymodel.MyRepliesResponse) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read the Inbox: status=%d body=%s", response.Code, response.Body)
			}
			for _, item := range apitest.DecodeBody[struct {
				Items []struct{ Thread *displaymodel.MyReplyRow }
			}](t, response).Items {
				if item.Thread != nil {
					rows.Rows = append(rows.Rows, *item.Thread)
				}
			}
			return rows
		}},
	} {
		handler, answer := countedLines(t)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Long lines", "A spec")
		lead := func(words string) string {
			words = page.name + " " + words
			return words + strings.Repeat("x", 151-len(words)) + " "
		}
		link := "[the spec](dispatch://" + issue.Key + "/spec) agrees."
		thread := func(subject, reply string) string {
			root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": subject}, "alice")
			apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": reply, "reply_to": root.ID})
			return root.ID
		}
		linked := thread(lead("first ")+link, lead("second ")+link)
		unlinked := thread(lead(unlinkedByTheCodec)+link, lead("third ")+link)
		whole := func(words string) string { return strings.TrimSpace(lead(words)) + "…" }
		byLength := func(words string) string { return lead(words) + "[the sp…" }
		for _, read := range []struct {
			name    string
			failure error
			calls   int
			lines   [4]string
		}{
			{"without an answer", doctext.ErrUnavailable, 1, [4]string{byLength("first "), byLength("second "), byLength(unlinkedByTheCodec), byLength("third ")}},
			{"with an answer", nil, 1, [4]string{whole("first "), whole("second "), byLength(unlinkedByTheCodec), whole("third ")}},
			{"once the answer is kept", nil, 0, [4]string{whole("first "), whole("second "), byLength(unlinkedByTheCodec), whole("third ")}},
		} {
			answer(read.failure)
			shown := page.rows(t, handler)
			asked := answer(nil)
			first, second := apitest.ReplyRow(t, shown, linked), apitest.ReplyRow(t, shown, unlinked)
			if got := [4]string{first.Subject, first.Reply.FirstLine, second.Subject, second.Reply.FirstLine}; got != read.lines {
				t.Errorf("%s the lines of %s are %q, want %q", read.name, page.name, got, read.lines)
			}
			if asked != read.calls {
				t.Errorf("%s %s made %d calls, want %d", read.name, page.name, asked, read.calls)
			}
		}
	}
}

func TestEachReadThatNamesItemsCutsTheNamesWithTheCodecInOneCall(t *testing.T) {
	t.Parallel()
	handler, answer := countedLines(t)
	source := apitest.CreateInteractionIssue(t, handler, "TEST", "The comments", "A spec")
	for _, read := range []struct {
		project, name, ellipsis string
		limit                   int
		path                    func(target, spec string, comments []string) string
	}{
		{"EDGES", "the edges into an issue", "", 480, func(target, _ string, _ []string) string {
			return "/api/v1/references?" + url.Values{"to": {"dispatch://" + target}}.Encode()
		}},
		{"CLOSED", "the references of an issue", "", 240, func(target, _ string, _ []string) string {
			return "/api/v1/issues/" + target + "/references"
		}},
		{"SUMMED", "the summary of an issue's references", "", 240, func(target, _ string, _ []string) string {
			return "/api/v2/issues/" + target + "/references?relation=linked_from"
		}},
		{"CITED", "the references of a document", "", 240, func(_, spec string, _ []string) string {
			return "/api/v1/artifacts/" + spec + "/references"
		}},
		{"AIMED", "the targets of references", "", 240, func(_, _ string, comments []string) string {
			return "/api/v1/reference-targets?" + url.Values{"ref": comments}.Encode()
		}},
		{"PERSON", "the page of a person", "…", 240, func(string, string, []string) string { return "/api/v1/people/alice/nodes" }},
	} {
		t.Run(read.name, func(t *testing.T) {
			target := apitest.CreateInteractionIssue(t, handler, read.project, read.name, "A spec")
			lead := func(words string) string {
				words = target.Key + " " + words + " "
				return words + strings.Repeat("x", read.limit-len([]rune(read.ellipsis))-len("[the spe")-1-len(words)) + " "
			}
			link := "[the spec](dispatch://" + target.Key + "/spec) agrees."
			var comments []string
			for _, words := range []string{"linked", unlinkedByTheCodec} {
				comment := apitest.CreateThreadComment(t, handler, source.Key, map[string]any{"body": lead(words) + link}, "alice")
				comments = append(comments, "dispatch://"+source.Key+"/comment/"+comment.ID)
			}
			answer(nil)
			path := read.path(target.Key, target.PrimaryArtifactID, comments)
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if calls := answer(nil); response.Code != http.StatusOK || calls > 1 {
				t.Fatalf("GET %s: status=%d after %d calls, want 200 after one, or none where the write kept its answer: %s", path, response.Code, calls, response.Body.String())
			}
			for _, name := range []string{strings.TrimSpace(lead("linked")) + read.ellipsis, lead(unlinkedByTheCodec) + "[the spe" + read.ellipsis} {
				if !strings.Contains(response.Body.String(), strconv.Quote(name)) {
					t.Errorf("GET %s shows no %q: %s", path, name, response.Body.String())
				}
			}
		})
	}
}
