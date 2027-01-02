package commentcmd

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const threadID = "01942af2-2000-7000-8000-000000000043"

var followPlace = dispatchcli.Origin{Host: "omp", Cwd: "/work", SessionID: session}

func followExec(replies map[string][]cmdtest.Reply) *cmdtest.Exec {
	return &cmdtest.Exec{Place: followPlace, Identity: dispatchcli.Identity{Session: session, Source: dispatchcli.Terminal}, Replies: replies}
}

func followActor() *issues.Actor {
	return &issues.Actor{Kind: "session", ID: session, Origin: &issues.ActorOrigin{Host: "omp", Cwd: "/work"}}
}

func TestFollowLeavesRegisterUnderTheSpecPaths(t *testing.T) {
	program := dispatchcli.NewProgram(func(string) string { return "" }, dispatchcli.Stdio{}, tools.All(), Add)
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
	for _, path := range [][]string{{"comment", "follow"}, {"comment", "unfollow"}, {"follower", "list"}} {
		cmd, _, err := program.Root.Find(path)
		if err != nil || cmd.CommandPath() != "dispatch "+strings.Join(path, " ") || cmd.RunE == nil {
			t.Errorf("dispatch %v: found %q, err %v", path, cmd.CommandPath(), err)
		}
	}
}

func TestCommentFollowPutsTheCallingSessionOnTheThreadAndSaysSoAsToday(t *testing.T) {
	answer := `{"session_id":"` + session + `","title":"","how":"explicit","write_recipients":{"known":true,"event_ids":[7],"items":[{"kind":"session","id":"` + session + `","state":"live"}]}}`
	x := followExec(map[string][]cmdtest.Reply{"set-comment-follower": {{Status: 200, Body: []byte(answer)}}})
	if err := run(t, x, "dispatch comment follow", threadID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"set-comment-follower"}) || !reflect.DeepEqual(x.Calls[0].In.Path, map[string]string{"id": threadID, "session_id": session}) {
		t.Fatalf("calls %+v", x.Calls)
	}
	if want := (posts.PostAct{Actor: followActor()}); !reflect.DeepEqual(x.Calls[0].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[0].In.Body, want)
	}
	want := "Following the thread of comment " + threadID + ": its replies reach this session directly.\nRecipients: session:" + session + " (live)."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
	if x.Printed[0].Kind != clikit.Resource || string(x.Printed[0].Body) != answer {
		t.Fatalf("printed kind %s body %s; want the answer whole", x.Printed[0].Kind, x.Printed[0].Body)
	}
}

func TestCommentFollowLooksTheStartOfAnIDUpWithOneReadAndWritesUnderTheWholeID(t *testing.T) {
	x := followExec(map[string][]cmdtest.Reply{
		"read-comment":         {cmdtest.JSON(map[string]any{"id": threadID, "issue_key": "DSP-1", "body": "q"})},
		"set-comment-follower": {cmdtest.JSON(map[string]any{"session_id": session, "title": "", "how": "explicit"})},
	})
	if err := run(t, x, "dispatch comment follow", "01942af2"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"read-comment", "set-comment-follower"}) || x.Calls[0].In.Path["id"] != "01942af2" || x.Calls[1].In.Path["id"] != threadID {
		t.Fatalf("calls %+v", x.Calls)
	}
	if got := printed(t, x); !strings.HasPrefix(got, "Following the thread of comment "+threadID+":") {
		t.Fatalf("text %q", got)
	}
}

func TestCommentFollowResolvesAnIssueAddressOfTheComment(t *testing.T) {
	x := followExec(map[string][]cmdtest.Reply{
		"list-issue-comment":   {cmdtest.JSON(map[string]any{"items": []map[string]any{{"id": threadID, "issue_key": "DSP-1"}}, "total": 1, "limit": 50, "offset": 0})},
		"read-comment":         {cmdtest.JSON(map[string]any{"id": threadID, "issue_key": "DSP-1", "body": "q"})},
		"set-comment-follower": {cmdtest.JSON(map[string]any{"session_id": session, "title": "", "how": "explicit"})},
	})
	if err := run(t, x, "dispatch comment follow", "dispatch://DSP-1/comment/01942af2"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"list-issue-comment", "read-comment", "set-comment-follower"}) || x.Calls[2].In.Path["id"] != threadID {
		t.Fatalf("calls %+v", x.Calls)
	}
}

func TestCommentUnfollowLeavesTheThreadAndNamesTheNewReleaseCommand(t *testing.T) {
	x := followExec(map[string][]cmdtest.Reply{"delete-comment-follower": {{Status: 204}}})
	if err := run(t, x, "dispatch comment unfollow", threadID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"delete-comment-follower"}) || !reflect.DeepEqual(x.Calls[0].In.Path, map[string]string{"id": threadID, "session_id": session}) {
		t.Fatalf("calls %+v", x.Calls)
	}
	if want := (posts.PostAct{Actor: followActor()}); !reflect.DeepEqual(x.Calls[0].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[0].In.Body, want)
	}
	want := "Left the thread of comment " + threadID + ": its replies no longer reach this session; a reply that mentions it still does, the session that holds the issue's claim still gets every reply (dispatch issue release KEY ends that for later replies), and so does a session the issue is routed to."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(x.Printed[0].Body, &body); err != nil || string(body["value"]) != "null" {
		t.Fatalf("a 204 prints %s (%v); want the route's answer 200 with a null value", x.Printed[0].Body, err)
	}
}

func TestCommentUnfollowKeepsTheAnswerAndItsRecipients(t *testing.T) {
	answer := `{"value":null,"write_recipients":{"known":true,"event_ids":[8],"items":[{"kind":"session","id":"` + session + `","state":"live"}]}}`
	x := followExec(map[string][]cmdtest.Reply{"delete-comment-follower": {{Status: 200, Body: []byte(answer)}}})
	if err := run(t, x, "dispatch comment unfollow", threadID); err != nil {
		t.Fatal(err)
	}
	if got := printed(t, x); !strings.HasSuffix(got, "\nRecipients: session:"+session+" (live).") || string(x.Printed[0].Body) != answer {
		t.Fatalf("text %q body %s", got, x.Printed[0].Body)
	}
}

func TestCommentFollowAndUnfollowRefuseACallWithNoSessionAndSendNothing(t *testing.T) {
	for _, path := range []string{"dispatch comment follow", "dispatch comment unfollow"} {
		for _, dry := range []bool{false, true} {
			x := &cmdtest.Exec{Dry: dry, Identity: dispatchcli.Identity{Source: dispatchcli.NoSession}}
			exit, p := exitOf(t, run(t, x, path, threadID))
			if exit != 1 || p.Code != "NO_SESSION" || !strings.Contains(p.Detail, "DISPATCH_SESSION_ID") || len(x.Calls) != 0 || len(x.Printed) != 0 {
				t.Errorf("%s dry %v: exit %d problem %+v steps %v printed %d", path, dry, exit, p, x.Names(), len(x.Printed))
			}
		}
	}
}

func TestCommentFollowDryRunRefusesAnUnknownHostWithNoRequest(t *testing.T) {
	unknownHost := clikit.Failure(clikit.Problem{Code: "UNKNOWN_DISPATCH_HOST", Detail: `DISPATCH_HOST is "bogus". Choose omp, claude, or codex.`})
	for _, path := range []string{"dispatch comment follow", "dispatch comment unfollow"} {
		x := &cmdtest.Exec{Dry: true, SessionErr: unknownHost}
		exit, p := exitOf(t, run(t, x, path, threadID))
		if exit != 1 || p.Code != "UNKNOWN_DISPATCH_HOST" || len(x.Calls) != 0 || len(x.Printed) != 0 {
			t.Errorf("%s: exit %d problem %+v steps %v printed %d", path, exit, p, x.Names(), len(x.Printed))
		}
	}
}

func TestCommentFollowDryRunPrintsTheIDAsGivenAsToday(t *testing.T) {
	for _, value := range []string{"0194-2af2", "01942AF2-2000", "dispatch://LEG/artifact/notes/comment/01942af2"} {
		x := followExec(nil)
		x.Dry = true
		if err := run(t, x, "dispatch comment follow", value); err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		if got, want := printed(t, x), "{\n  \"comment\": \""+value+"\"\n}"; got != want || len(x.Calls) != 0 || x.SessionReads == 0 {
			t.Errorf("%s: printed %q, steps %v, session reads %d; want %q after the session", value, got, x.Names(), x.SessionReads, want)
		}
	}
}

func TestCommentFollowRefusesAnIDThatNamesNoCommentBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"01942af", "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> reference"},
		{"dispatch://LEG-1/comment/01942af2#b-abc", "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> reference"},
		{"", "is empty, so the call names no comment: a variable that gives it may be empty or unset"},
	} {
		for _, path := range []string{"dispatch comment follow", "dispatch comment unfollow"} {
			x := followExec(nil)
			if got := usage(t, run(t, x, path, tc.value), x); !strings.Contains(got, tc.want) {
				t.Errorf("%s %q: %q; want %q", path, tc.value, got, tc.want)
			}
		}
	}
}

func TestCommentFollowNamesACommentThatDispatchDoesNotHold(t *testing.T) {
	x := followExec(map[string][]cmdtest.Reply{"set-comment-follower": {refusal(404, "COMMENT_NOT_FOUND", "comment not found")}})
	p := remote(t, run(t, x, "dispatch comment follow", threadID))
	if p.Code != "COMMENT_NOT_FOUND" || !strings.Contains(p.Detail, "holds no comment "+threadID) || len(x.Printed) != 0 {
		t.Fatalf("problem %+v printed %d", p, len(x.Printed))
	}
}
