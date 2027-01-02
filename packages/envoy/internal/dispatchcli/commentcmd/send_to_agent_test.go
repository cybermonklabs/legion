package commentcmd

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestSendToAgentPostsOneMessageToTheSessionsOwnConversation(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-agent-message": {{Status: 201, Body: []byte(`{"id":"` + wholeA + `","issue_key":null,"body":"hi","deliveries":[{"attempt":1,"state":"delivered","delivery":"aside"}],` + nobody + `}`)}}}}
	err := run(t, x, "dispatch send-to-agent", "--session", session, "--delivery", "aside", "--body", "hi", "--in-reply-to", wholeB)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"create-agent-message"}) || x.Calls[0].In.Path["session_id"] != session {
		t.Fatalf("steps %v path %v; want one create-agent-message to the session", x.Names(), x.Calls)
	}
	reply := wholeB
	if want := (posts.AgentMessage{Body: "hi", Delivery: "aside", InReplyTo: &reply}); !reflect.DeepEqual(x.Calls[0].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[0].In.Body, want)
	}
	want := "Sent message " + wholeA + " to session " + session + "; it reached that session as aside. dispatch read " + wholeA + " reads the conversation back.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
}

func TestSendToAgentSaysHowADeliveryThatDidNotArriveStands(t *testing.T) {
	for _, tc := range []struct{ deliveries, want string }{
		{`[]`, "Dispatch recorded no delivery attempt for it"},
		{`[{"attempt":1,"state":"failed","delivery":"steer","error":"listener down"}]`, "its delivery failed: listener down"},
		{`[{"attempt":1,"state":"failed","delivery":"steer"}]`, "its delivery failed: the listener gave no reason"},
		{`[{"attempt":1,"state":"pending","delivery":"btw"}]`, "its delivery is still on its way"},
		{`[{"attempt":1,"state":"failed","delivery":"btw"},{"attempt":2,"state":"queued","delivery":"btw"}]`, "that session is stopped, so its delivery is queued: it gets the message if it runs again within 72 hours"},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-agent-message": {{Status: 201, Body: []byte(`{"id":"m-1","issue_key":null,"deliveries":` + tc.deliveries + `}`)}}}}
		if err := run(t, x, "dispatch send-to-agent", "--session", session, "--delivery", "btw", "--body", "b"); err != nil {
			t.Fatal(err)
		}
		if got := printed(t, x); !strings.Contains(got, "; "+tc.want+". dispatch read m-1") {
			t.Errorf("deliveries %s: text %q; want %q", tc.deliveries, got, tc.want)
		}
	}
}

func TestSendToAgentRefusesAMissingOrInvalidFlagBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"--delivery", "aside", "--body", "b"}, "--session is required: the bare session ID of the agent"},
		{[]string{"--session", session, "--delivery", "aside"}, "--body or --body-file is required"},
		{[]string{"--session", session, "--delivery", "aside", "--body", ""}, "--body must not be empty"},
		{[]string{"--session", session, "--body", "b"}, "--delivery is required: btw, aside or steer"},
		{[]string{"--session", session, "--body", "b", "--delivery", "loud"}, `--delivery must be btw, aside or steer, not "loud"`},
	} {
		x := &cmdtest.Exec{}
		if got := usage(t, run(t, x, "dispatch send-to-agent", tc.argv...), x); got != tc.want {
			t.Errorf("%v: %q; want %q", tc.argv, got, tc.want)
		}
	}
}

func TestSendToAgentReadsTheBodyFromAFile(t *testing.T) {
	x := &cmdtest.Exec{Files: map[string][]byte{"note.txt": []byte("from a file")}, Replies: map[string][]cmdtest.Reply{"create-agent-message": {cmdtest.JSON(map[string]any{"id": "m-2", "issue_key": nil})}}}
	if err := run(t, x, "dispatch send-to-agent", "--session", session, "--delivery", "steer", "--body-file", "note.txt"); err != nil {
		t.Fatal(err)
	}
	if body := x.Calls[0].In.Body.(posts.AgentMessage); body.Body != "from a file" || body.InReplyTo != nil {
		t.Fatalf("body %+v", body)
	}
}

func TestSendToAgentDryRunPrintsTheInputAndSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := run(t, x, "dispatch send-to-agent", "--session", session, "--delivery", "btw", "--body", "b"); err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"session\": \"" + session + "\",\n  \"body\": \"b\",\n  \"delivery\": \"btw\"\n}"
	if got := printed(t, x); got != want || len(x.Calls) != 0 {
		t.Fatalf("dry run printed %q with %d steps; want %q and none", got, len(x.Calls), want)
	}
}
