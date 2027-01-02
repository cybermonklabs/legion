package commentcmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const agentThread = `{"id":"` + wholeA + `","issue_key":null,"direct_session_id":"` + session + `","body":"q","replies":[]}`

func TestCommentCreateToAnAgentSendsOnlyTheAgentPostAndNamesItsWriter(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-agent-comment": {{Status: 201, Body: []byte(`{"id":"` + wholeB + `","issue_key":null,"direct_session_id":"` + session + `","author":{"kind":"person","id":"bob@example.com"},"deliveries":[{"attempt":1,"state":"queued","delivery":"aside"}],` + nobody + `}`)}}}}
	if err := run(t, x, "dispatch comment create", "--session", session, "--delivery", "aside", "--body", "done", "--mention", "role:reviewer"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"create-agent-comment"}) || x.Calls[0].In.Path["session_id"] != session {
		t.Fatalf("steps %+v", x.Calls)
	}
	if want := (posts.AgentComment{Body: "done", Delivery: "aside", Mentions: []posts.Mention{{Target: "role:reviewer"}}}); !reflect.DeepEqual(x.Calls[0].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[0].In.Body, want)
	}
	want := "Posted comment " + wholeB + " to session " + session + "; that session is stopped, so its delivery is queued: it gets the post if it runs again within 72 hours. dispatch read " + wholeB + " reads the conversation back.\nWritten in the name of person bob@example.com.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
}

func TestCommentCreateOnAnIssueWritesItsLineFirst(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Env: map[string]string{"LEGION_ISSUE": "DSP-4"}, Replies: map[string][]cmdtest.Reply{"create-issue-comment": {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-4", "joined_thread": wholeA})}}}
	if err := run(t, x, "dispatch comment create", "--body", "ready"); err != nil {
		t.Fatal(err)
	}
	want := posts.CommentPost{Actor: hostActor()}
	want.Body = "ready"
	if !slices.Equal(x.Names(), []string{"create-issue-comment"}) || x.Calls[0].In.Path["key"] != "DSP-4" || !reflect.DeepEqual(x.Calls[0].In.Body, want) {
		t.Fatalf("calls %+v", x.Calls)
	}
	head := "Posted comment " + wholeA
	if !slices.Equal(x.WrittenLines, []string{head}) {
		t.Fatalf("written %q", x.WrittenLines)
	}
	if got := printed(t, x); got != head+"\nYou now follow this thread: a person's replies in it reach you directly; dispatch comment unfollow "+wholeA+" leaves it." {
		t.Fatalf("text %q", got)
	}
}

func TestCommentCreateRefusesBadInputBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"--session", session, "--body", "b"}, "--delivery is required with --session: btw, aside or steer"},
		{[]string{"--session", session, "--body", "b", "--delivery", "now"}, `--delivery must be btw, aside or steer, not "now"`},
		{[]string{"--body", "b"}, "issue is required; supply issue or set LEGION_ISSUE"},
		{[]string{"--issue", "DSP-1", "--body", "b", "--mention", "bob"}, `--mention "bob" must be role:<name>, session:<id> or person:<login>`},
		{[]string{"--issue", "DSP-1", "--body", "b", "--mention", "role:a", "--mention", "role:a"}, "--mention role:a is listed twice: list each target once"},
		{[]string{"--issue", "DSP-1"}, "--body or --body-file is required"},
	} {
		x := &cmdtest.Exec{}
		if got := usage(t, run(t, x, "dispatch comment create", tc.argv...), x); got != tc.want {
			t.Errorf("%v: %q; want %q", tc.argv, got, tc.want)
		}
	}
}

func TestCommentReplyToAPostToAnAgentAnswersInItsConversation(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"read-comment":         {{Status: 200, Body: []byte(agentThread)}},
		"create-agent-comment": {cmdtest.JSON(map[string]any{"id": wholeB, "issue_key": nil, "reply_to": wholeA, "author": map[string]any{"kind": "session", "id": "s-host"}, "deliveries": []map[string]any{{"attempt": 1, "state": "delivered", "delivery": "btw"}}})},
	}}
	if err := run(t, x, "dispatch comment reply", wholeA, "--delivery", "btw", "--body", "ok"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"read-comment", "create-agent-comment"}) || x.Calls[0].In.Query.Get("session") != "s-host" || x.Calls[1].In.Path["session_id"] != session {
		t.Fatalf("calls %+v", x.Calls)
	}
	reply := wholeA
	if want := (posts.AgentComment{Body: "ok", ReplyTo: &reply, Delivery: "btw"}); !reflect.DeepEqual(x.Calls[1].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[1].In.Body, want)
	}
	want := "Posted comment " + wholeB + " to session " + session + "; it reached that session as btw. dispatch read " + wholeA + " reads the conversation back.\nWritten in the name of session s-host."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
}

func TestCommentReplyRefusesAWrongDeliveryAfterOneReadAndNoWrite(t *testing.T) {
	issueThread := `{"id":"` + wholeA + `","issue_key":"DSP-1","body":"q"}`
	for _, tc := range []struct {
		thread, code, detail string
		argv                 []string
	}{
		{agentThread, "DELIVERY_REQUIRED", "comment " + wholeA + " is a post to an agent, so a reply needs --delivery btw, aside or steer: say how that agent receives it", nil},
		{issueThread, "DELIVERY_NOT_ALLOWED", "--delivery applies only to a reply to a post to an agent", []string{"--delivery", "steer"}},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-comment": {{Status: 200, Body: []byte(tc.thread)}}}}
		exit, p := exitOf(t, run(t, x, "dispatch comment reply", append([]string{wholeA, "--body", "b"}, tc.argv...)...))
		if exit != 1 || p.Code != tc.code || p.Detail != tc.detail || !slices.Equal(x.Names(), []string{"read-comment"}) || len(x.Printed) != 0 {
			t.Errorf("%s: exit %d problem %+v steps %v", tc.code, exit, p, x.Names())
		}
	}
}

func TestCommentReplyOnAnIssueOrADocumentKeepsItsOwnersRoute(t *testing.T) {
	for _, tc := range []struct {
		thread, step, param, value string
	}{
		{`{"id":"` + wholeA + `","issue_key":"DSP-9","body":"q"}`, "create-issue-comment", "key", "DSP-9"},
		{`{"id":"` + wholeA + `","issue_key":null,"artifact_id":"art-1","body":"q"}`, "create-document-comment", "id", "art-1"},
	} {
		x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
			"read-comment": {{Status: 200, Body: []byte(tc.thread)}},
			tc.step:        {cmdtest.JSON(map[string]any{"id": wholeB, "issue_key": nil})},
		}}
		if err := run(t, x, "dispatch comment reply", wholeA, "--body", "b"); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(x.Names(), []string{"read-comment", tc.step}) || x.Calls[1].In.Path[tc.param] != tc.value {
			t.Fatalf("calls %+v", x.Calls)
		}
		body := x.Calls[1].In.Body.(posts.CommentPost)
		if body.ReplyTo == nil || *body.ReplyTo != wholeA || body.Body != "b" || !reflect.DeepEqual(body.Actor, hostActor()) || body.Delivery != nil {
			t.Fatalf("body %+v", body)
		}
		if got := printed(t, x); !strings.HasPrefix(got, "Posted comment "+wholeB) {
			t.Fatalf("text %q", got)
		}
	}
}

func TestCommentReplyRefusesAnIDThatNamesNoWholeCommentBeforeAnyRequest(t *testing.T) {
	for _, argv := range [][]string{
		{"01234567", "--body", "b"},
		{"dispatch://DSP-1/message/" + wholeA, "--body", "b"},
		{"dispatch://DSP-1/comment/01234567", "--body", "b", "--delivery", "btw"},
	} {
		x := &cmdtest.Exec{}
		if got := usage(t, run(t, x, "dispatch comment reply", argv...), x); !strings.Contains(got, "ID must be a comment's whole id") {
			t.Errorf("%v: %q", argv, got)
		}
	}
}

func TestCommentCreateToAnAgentWaitsForTheServerToDeclareTheRoute(t *testing.T) {
	const agentRoute = `"/api/v2/agents/{session_id}/comments":{"post":{"requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{"body":{},"delivery":{},"reply_to":{},"reply_to_block":{},"mentions":{}}}}}}}}`
	for _, tc := range []struct {
		name  string
		paths string
		exit  int
		sent  int
	}{
		{"before INFRA-9373 release 1", `"/api/v2/me":{"get":{}}`, 1, 0},
		{"after INFRA-9373 release 1", agentRoute, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var posted [][]byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v2/openapi":
					_, _ = io.WriteString(w, `{"openapi":"3.1.0","paths":{`+tc.paths+`}}`)
				case r.Method == http.MethodPost && r.URL.Path == "/api/v2/agents/"+session+"/comments":
					body, _ := io.ReadAll(r.Body)
					mu.Lock()
					posted = append(posted, body)
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{"id":"`+wholeB+`","issue_key":null,"author":{"kind":"person","id":"bob@example.com"},"deliveries":[]}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			state := t.TempDir()
			env := map[string]string{"DISPATCH_URL": server.URL, "DISPATCH_TOKEN": "fixture", "DISPATCH_STATE_DIR": state, "XDG_CACHE_HOME": state, "HOME": state}
			var stdout, stderr bytes.Buffer
			code := dispatchcli.Main([]string{"comment", "create", "--session", session, "--delivery", "steer", "--body", "hello"}, func(name string) string { return env[name] }, dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr}, tools.All(), Add)
			mu.Lock()
			defer mu.Unlock()
			if code != tc.exit || len(posted) != tc.sent {
				t.Fatalf("exit %d, posts %d; want %d and %d; stdout %q stderr %q", code, len(posted), tc.exit, tc.sent, stdout.String(), stderr.String())
			}
			if tc.sent == 0 {
				if !strings.Contains(stderr.String(), "SERVER_LACKS_OPERATION") || stdout.Len() != 0 {
					t.Fatalf("refusal stdout %q stderr %q", stdout.String(), stderr.String())
				}
				return
			}
			var sent map[string]any
			if err := json.Unmarshal(posted[0], &sent); err != nil || !reflect.DeepEqual(sent, map[string]any{"body": "hello", "delivery": "steer"}) {
				t.Fatalf("sent %s (%v)", posted[0], err)
			}
			if !strings.Contains(stdout.String(), "Posted comment "+wholeB+" to session "+session) {
				t.Fatalf("stdout %q stderr %q", stdout.String(), stderr.String())
			}
		})
	}
}
