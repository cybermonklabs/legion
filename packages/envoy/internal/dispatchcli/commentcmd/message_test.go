package commentcmd

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestMessagePostsOnTheNamedIssueAndWritesItsLineBeforeAnyFollowUpRead(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"create-issue-message": {{Status: 201, Body: []byte(`{"id":"` + wholeA + `","issue_key":"DSP-1","body":"hi",` + nobody + `}`)}}}}
	if err := run(t, x, "dispatch message", "--issue", "dsp-1", "--body", "hi"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"create-issue-message"}) || x.Calls[0].In.Path["key"] != "DSP-1" {
		t.Fatalf("steps %+v", x.Calls)
	}
	if want := (posts.MessagePost{Body: "hi", Actor: hostActor()}); !reflect.DeepEqual(x.Calls[0].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[0].In.Body, want)
	}
	head := "Posted message " + wholeA + " (dispatch://DSP-1/message/" + wholeA + ")"
	if !slices.Equal(x.WrittenLines, []string{head}) {
		t.Fatalf("written %q; want %q", x.WrittenLines, head)
	}
	if got := printed(t, x); got != head+"\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestMessageAnswersABlockOfAnIssueMessage(t *testing.T) {
	x := &cmdtest.Exec{Env: map[string]string{"LEGION_ISSUE": "DSP-2"}, Replies: map[string][]cmdtest.Reply{"create-issue-message": {cmdtest.JSON(map[string]any{"id": wholeB, "issue_key": "DSP-2"})}}}
	if err := run(t, x, "dispatch message", "--body", "b", "--in-reply-to", "dispatch://DSP-2/message/"+wholeA+"#b-k3"); err != nil {
		t.Fatal(err)
	}
	body := x.Calls[0].In.Body.(posts.MessagePost)
	if x.Calls[0].In.Path["key"] != "DSP-2" || body.InReplyTo == nil || *body.InReplyTo != wholeA || body.InReplyToBlock == nil || *body.InReplyToBlock != "k3" {
		t.Fatalf("call %+v body %+v", x.Calls[0].In, body)
	}
}

func TestMessageFindsTheIssueOfAnExternalReference(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		repo string
		argv []string
		ref  string
	}{
		{nil, "", []string{"--issue", "acme/site#7"}, "acme/site#7"},
		{map[string]string{"LEGION_ISSUE": "acme/site#8"}, "", nil, "acme/site#8"},
		{map[string]string{"LEGION_ISSUE": "9"}, "acme/site", nil, "acme/site#9"},
	} {
		x := &cmdtest.Exec{Env: tc.env, Repo: tc.repo, Replies: map[string][]cmdtest.Reply{
			"list-issue-by-reference": {cmdtest.JSON(map[string]any{"items": []map[string]any{{"key": "DSP-3"}}, "total": 1})},
			"create-issue-message":    {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-3"})},
		}}
		if err := run(t, x, "dispatch message", append([]string{"--body", "b"}, tc.argv...)...); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(x.Names(), []string{"list-issue-by-reference", "create-issue-message"}) || x.Calls[0].In.Query.Get("ref") != tc.ref || x.Calls[1].In.Path["key"] != "DSP-3" {
			t.Errorf("%v: calls %+v", tc, x.Calls)
		}
	}
}

func TestMessageNamesAnExternalReferenceThatNoIssueCarries(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-issue-by-reference": {cmdtest.JSON(map[string]any{"items": []any{}, "total": 0})}}}
	exit, p := exitOf(t, run(t, x, "dispatch message", "--body", "b", "--issue", "acme/site#7"))
	want := "no Dispatch issue is linked to acme/site#7; create it first with dispatch issue create --external acme/site#7 --project <key> --title <title>"
	if exit != 1 || p.Code != "ISSUE_NOT_FOUND" || p.Detail != want || len(x.Calls) != 1 {
		t.Fatalf("exit %d problem %+v steps %v", exit, p, x.Names())
	}
}

func TestMessageAnswersAMessageThatReachedThisSessionThroughTheAttemptItAccepted(t *testing.T) {
	thread := `{"id":"` + wholeA + `","issue_key":null,"body":"q","deliveries":[
		{"attempt":2,"state":"delivered","delivery":"aside","session_id":"s-host","accepted_as":"user_turn"},
		{"attempt":3,"state":"delivered","delivery":"aside","session_id":"s-host"},
		{"attempt":4,"state":"delivered","delivery":"aside","session_id":"s-other"},
		{"attempt":5,"state":"delivered","delivery":"aside","session_id":"s-host","accepted_as":"user_turn","withdrawn_at":"2027-01-01T00:00:00Z"}]}`
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"read-message":  {{Status: 200, Body: []byte(thread)}},
		"reply-message": {{Status: 201, Body: []byte(`{"id":"` + wholeB + `","issue_key":null,"body":"done","in_reply_to":"` + wholeA + `",` + nobody + `}`)}},
	}}
	if err := run(t, x, "dispatch message", "--in-reply-to", wholeA, "--body", "done"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"read-message", "reply-message"}) || x.Calls[0].In.Query.Get("session") != "s-host" {
		t.Fatalf("steps %+v", x.Calls)
	}
	if in := x.Calls[1].In; in.Path["id"] != wholeA || in.Query.Get("follow_up") != "true" || !reflect.DeepEqual(in.Body, posts.MessageAnswer{Body: "done", Attempt: 2, Actor: hostActor()}) {
		t.Fatalf("reply %+v", in)
	}
	want := "Replied to message " + wholeA + " with message " + wholeB + ". dispatch read " + wholeA + " reads the conversation back.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
}

func TestMessageReplySaysHowAReplyThatPostedNothingStands(t *testing.T) {
	for _, tc := range []struct{ answer, want string }{
		{`{"id":"r-1","body":"other text","in_reply_to":"` + wholeA + `"}`, "Message " + wholeA + " was already answered by message r-1; Dispatch kept that reply and posted nothing. Wait for their next message rather than answering this one again."},
		{`{"id":"r-2","body":"same\r\ntext","duplicate":true}`, "Dispatch already has this exact text in the conversation (message r-2); nothing new was posted. Send different text if you have more to say."},
		{`{"id":"r-3","body":"same\ntext","in_reply_to":"f-1"}`, "Replied to message " + wholeA + " with message r-3, a follow-up threaded under your reply f-1. dispatch read " + wholeA + " reads the conversation back."},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"read-message":  {refusal(403, "THREAD_FORBIDDEN", "not yours")},
			"reply-message": {{Status: 200, Body: []byte(tc.answer)}},
		}}
		if err := run(t, x, "dispatch message", "--in-reply-to", wholeA, "--body", "same\ntext"); err != nil {
			t.Fatal(err)
		}
		if got := printed(t, x); got != tc.want {
			t.Errorf("text\n%q\nwant\n%q", got, tc.want)
		}
		if attempt := x.Calls[1].In.Body.(posts.MessageAnswer).Attempt; attempt != 1 {
			t.Errorf("attempt %d after a hidden thread; want 1", attempt)
		}
	}
}

func TestMessageRefusesBadInputBeforeAnyRequest(t *testing.T) {
	comment := "dispatch://DSP-1/comment/" + wholeA + "#b-x"
	for _, tc := range []struct {
		env  map[string]string
		argv []string
		want string
	}{
		{nil, []string{"--body", "b"}, "issue is required; supply issue or set LEGION_ISSUE"},
		{nil, []string{"--issue", "DSP-1"}, "--body or --body-file is required"},
		{map[string]string{"LEGION_ISSUE": "x-y"}, []string{"--body", "b"}, "LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number"},
		{map[string]string{"LEGION_ISSUE": "4"}, []string{"--body", "b"}, "issue is required; LEGION_ISSUE needs a GitHub repository in cwd"},
		{nil, []string{"--body", "b", "--in-reply-to", "01234567"}, messageIDProblem},
		{nil, []string{"--body", "b", "--in-reply-to", "dispatch://DSP-1/comment/" + wholeA}, messageIDProblem},
		{nil, []string{"--body", "b", "--in-reply-to", comment}, "in_reply_to " + comment + " names a block of a comment, but a message reply answers a block of a message (dispatch://KEY/message/<id>#b-<block id>); answer it with dispatch comment reply " + comment},
		{nil, []string{"--body", "b", "--in-reply-to", "dispatch://DSP-1/message/" + wholeA + "#b-x@v2"}, "in_reply_to dispatch://DSP-1/message/" + wholeA + "#b-x@v2 names revision 2 of the block, but a reply answers the block whatever its text becomes: drop @v2"},
	} {
		x := &cmdtest.Exec{Env: tc.env}
		if got := usage(t, run(t, x, "dispatch message", tc.argv...), x); got != tc.want {
			t.Errorf("%v: %q; want %q", tc.argv, got, tc.want)
		}
	}
}

func TestMessageRefusesAnImageBeforeAnyRequest(t *testing.T) {
	x := &cmdtest.Exec{}
	exit, p := exitOf(t, run(t, x, "dispatch message", "--issue", "DSP-1", "--body", "b", "--image", "a.png"))
	if exit != 1 || p.Code != "IMAGES_NOT_SENT" || len(x.Calls) != 0 {
		t.Fatalf("exit %d code %s steps %v", exit, p.Code, x.Names())
	}
}

func TestMessageDryRunPrintsTheOwnerAndSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true, Env: map[string]string{"LEGION_ISSUE": "DSP-5"}}
	if err := run(t, x, "dispatch message", "--body", "b"); err != nil {
		t.Fatal(err)
	}
	if got := printed(t, x); got != "{\n  \"issue\": \"DSP-5\",\n  \"body\": \"b\"\n}" || len(x.Calls) != 0 {
		t.Fatalf("dry run %q, %d steps", got, len(x.Calls))
	}
}
