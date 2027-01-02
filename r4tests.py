import os
D=os.environ['TMPDIR']+'/r4/packages/envoy/internal/dispatch/'
def app(p,t,imports=()):
    s=open(D+p).read()
    for after,line in imports:
        if line not in s:
            assert after in s,(p,after); s=s.replace(after,after+line,1)
    open(D+p,'w').write(s.rstrip('\n')+'\n'+t)
app('text/mentions/code_test.go','''
func TestTheCodeOfATextIsAskedForOnlyWhereABareReferenceLeadsSomewhere(t *testing.T) {
	origins := text.NewOrigins("https://dispatch.test")
	resolver := mapResolver{
		issues:    map[string]bool{"CORE-1": true},
		questions: map[string]text.Ref{"q2": {Kind: "ask", IssueKey: "CORE-1", ID: "a2"}},
	}
	failure := errors.New("no answer")
	for _, test := range []struct {
		body  string
		asked int
	}{
		{"No reference.", 0},
		{"CORE-9 is no issue, and dispatch://CORE-1 is an address.", 0},
		{"CORE-1 and #q2 stand here.", 1},
	} {
		asked := 0
		located, err := MentionsByCode(test.body, origins, resolver, func() ([]text.CodeRange, error) {
			asked++
			return []text.CodeRange{{Start: 0, End: len(test.body)}}, nil
		})
		if err != nil || asked != test.asked {
			t.Errorf("MentionsByCode(%q) asked for the code %d times (%v), want %d", test.body, asked, err, test.asked)
		}
		for _, item := range located {
			if test.asked == 1 && !item.InCode {
				t.Errorf("MentionsByCode(%q) puts %+v outside code, want inside the code it was told of", test.body, item)
			}
		}
		if _, err := MentionsByCode(test.body, origins, resolver, func() ([]text.CodeRange, error) { return nil, failure }); errors.Is(err, failure) != (test.asked == 1) {
			t.Errorf("MentionsByCode(%q) without an answer gives %v, want the failure only where it asks", test.body, err)
		}
	}
}
''',[('import (\n','\t"errors"\n')])
app('refs/question_blocks_cache_test.go','''
func TestTheQuestionsOfAVersionAreThoseThatTheCodecFinds(t *testing.T) {
	t.Parallel()
	failure := doctext.ErrUnavailable
	cache := NewQuestionBlocksCache().ReadingWith(doctext.NewTexts(doctexttest.Codec{
		PlacesFunc: func(_ context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
			if failure != nil {
				return nil, failure
			}
			places := make([]doctext.Places, len(pieces))
			for index := range places {
				places[index].Questions = []pmdoc.QuestionBlock{{ID: "of-the-codec"}}
			}
			return places, nil
		},
	}))
	markdown := ":::ask{#q1}\\nWhich region goes first?\\n:::\\n"
	if blocks, err := cache.versionBlocks(t.Context(), "doc", 1, 1, &markdown, true, nil); !errors.Is(err, doctext.ErrNoAnswer) {
		t.Fatalf("without an answer the version reads as %#v, %v; want ErrNoAnswer", blocks, err)
	}
	if _, _, held := cache.snapshot("doc", pmdoc.ServedSchema()); len(held) != 0 {
		t.Fatalf("without an answer the cache holds %#v, want nothing", held)
	}
	failure = nil
	blocks, err := cache.versionBlocks(t.Context(), "doc", 1, 1, &markdown, true, nil)
	if err != nil || len(blocks) != 1 || blocks[0].ID != "of-the-codec" {
		t.Fatalf("the version reads as %#v, %v; want the question that the codec finds", blocks, err)
	}
	if _, _, held := cache.snapshot("doc", pmdoc.ServedSchema()); !reflect.DeepEqual(held[1].blocks, blocks) {
		t.Fatalf("the cache holds %#v, want what the codec found, %#v", held, blocks)
	}
}
''',[('import (\n','\t"context"\n\t"errors"\n'),('\t"unsafe"\n\n','\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n\t"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"\n')])
app('api/tests/conversations/text_codec_test.go','''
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
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The issue that holds the texts", "holder").Key
	stored := func() (texts, references int) {
		if err := database.Pool.QueryRow(t.Context(), `select
			(select count(*) from comments) + (select count(*) from asks),
			(select count(*) from refs where from_kind in ('comment', 'ask') and to_kind = 'issue' and to_id = $1)`, cited,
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
			"question": question, "kind": "question", "urgency": "low", "actor": map[string]any{"kind": "session", "id": "the-asker"},
		})
	}
	for _, write := range []struct {
		name string
		send func(body string) *httptest.ResponseRecorder
	}{{"a comment", comment}, {"a question", ask}} {
		texts, references := stored()
		answer(doctext.ErrUnavailable)
		requireBodyRefusal(t, write.name, write.send("What holds "+cited+" up?"), apicode.DocServiceUnavailable)
		if nowTexts, nowReferences := stored(); nowTexts != texts || nowReferences != references {
			t.Errorf("%s without an answer left %d texts and %d references, want %d and %d", write.name, nowTexts, nowReferences, texts, references)
		}
		answer(nil)
		if written := write.send("What holds " + cited + " up?"); written.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", write.name, written.Code, written.Body)
		}
		if asked := answer(nil); asked != 1 {
			t.Errorf("%s asked the codec for %d texts, want its text once", write.name, asked)
		}
		if _, now := stored(); now != references+1 {
			t.Errorf("%s left %d references to %s, want %d", write.name, now, cited, references+1)
		}
		if written := write.send("What holds " + cited + " up, where " + onlyTheCodec + "?"); written.Code != http.StatusCreated {
			t.Fatalf("%s in code: status=%d body=%s", write.name, written.Code, written.Body)
		}
		if _, now := stored(); now != references+1 {
			t.Errorf("%s in code left %d references to %s, want %d as before it", write.name, now, cited, references+1)
		}
		answer(doctext.ErrUnavailable)
		if written := write.send("What holds dispatch://" + issue + " up?"); written.Code != http.StatusCreated {
			t.Fatalf("%s with no bare reference, without an answer: status=%d body=%s", write.name, written.Code, written.Body)
		}
		answer(nil)
	}
}
''',[('\t"net/http"\n','\t"net/http/httptest"\n'),('\t"slices"\n','\t"strings"\n'),('dispatch/model"\n','\t"github.com/sjawhar/envoy/internal/dispatch/text"\n')])
