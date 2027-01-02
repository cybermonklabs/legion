import os,shutil
T=os.environ['TMPDIR']; P='packages/envoy/internal/dispatch/api/tests/conversations/text_codec_test.go'
os.makedirs(os.path.dirname(f'{T}/x5/{P}'),exist_ok=True); shutil.copy(f'{T}/r4/{P}',f'{T}/x5/{P}')
s=open(f'{T}/x5/{P}').read()
s=s.rstrip('\n')+'''

func TestTheInboxCutsItsLinesWithTheCodecInOneCall(t *testing.T) {
	t.Parallel()
	const marker = "only the codec sees no link here"
	var guard sync.Mutex
	var failure error
	calls := 0
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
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
					if err == nil && strings.Contains(piece.Markdown, marker) {
						places[index].Links = nil
					}
				}
				return places, err
			},
		}},
	})
	answer := func(err error) int {
		guard.Lock()
		defer guard.Unlock()
		before := calls
		failure, calls = err, 0
		return before
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Long lines", "A spec")
	lead := func(words string) string { return words + strings.Repeat("x", 151-len(words)) + " " }
	link := "[the spec](dispatch://" + issue.Key + "/spec) agrees."
	thread := func(subject, reply string) string {
		root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": subject}, "alice")
		apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": reply, "reply_to": root.ID})
		return root.ID
	}
	linked := thread(lead("first ")+link, lead("second ")+link)
	unlinked := thread(lead(marker)+link, lead("third ")+link)
	whole := func(words string) string { return strings.TrimSpace(lead(words)) + "…" }
	byLength := func(words string) string { return lead(words) + "[the sp…" }
	for _, read := range []struct {
		name    string
		failure error
		calls   int
		lines   [4]string
	}{
		{"without an answer", doctext.ErrUnavailable, 1, [4]string{byLength("first "), byLength("second "), byLength(marker), byLength("third ")}},
		{"with an answer", nil, 1, [4]string{whole("first "), whole("second "), byLength(marker), whole("third ")}},
		{"once the answer is kept", nil, 0, [4]string{whole("first "), whole("second "), byLength(marker), whole("third ")}},
	} {
		answer(read.failure)
		page := apitest.GetMyReplies(t, handler, "alice", "")
		asked := answer(nil)
		first, second := apitest.ReplyRow(t, page, linked), apitest.ReplyRow(t, page, unlinked)
		if got := [4]string{first.Subject, first.Reply.FirstLine, second.Subject, second.Reply.FirstLine}; got != read.lines {
			t.Errorf("%s the lines are %q, want %q", read.name, got, read.lines)
		}
		if asked != read.calls {
			t.Errorf("%s the page made %d calls, want %d", read.name, asked, read.calls)
		}
	}
}
'''
open(f'{T}/x5/{P}','w').write(s)
