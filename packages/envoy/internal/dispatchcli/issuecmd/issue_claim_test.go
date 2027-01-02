package issuecmd

import (
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

const legionOwnsStatus = "Legion's daemon moves this issue's status on an issue it runs, so leave it alone: the daemon undoes a status anyone else writes."

func TestIssueClaimTakesTheClaim(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legion bool
		want   string
	}{
		{"ordinary", false, "DSP-1: claimed by you since 2027-01-02T12:00:00.000Z. Its status is todo; a claim moves nothing, so move it to in_progress with dispatch issue update DSP-1 --status in_progress when you start, and release the claim when you stop. A person's answers, comments and messages on DSP-1 now reach you directly."},
		{"legion", true, "DSP-1: claimed by you since 2027-01-02T12:00:00.000Z. Its status is todo; " + legionOwnsStatus + " Release the claim when you stop. A person's answers, comments and messages on DSP-1 now reach you directly."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := map[string]any{"key": "DSP-1", "status": "todo", "legion_managed_status": tc.legion,
				"claim": map[string]any{"actor": map[string]any{"kind": "session", "id": "ses-1"}, "at": "2027-01-02T12:00:00.000Z"}}
			x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"set-claim": {cmdtest.JSON(answer)}}}
			if err := runLeaf(t, x, "issue", "claim", "DSP-1"); err != nil {
				t.Fatal(err)
			}
			requireNames(t, x, "set-claim")
			in := x.Calls[0].In
			if !reflect.DeepEqual(in.Path, map[string]string{"key": "DSP-1"}) || len(in.Query) != 0 {
				t.Fatalf("claim sent path %v query %v", in.Path, in.Query)
			}
			requireBody(t, in.Body, `{"actor":`+placeActor+`}`)
			if text := printedText(t, x); text != tc.want {
				t.Fatalf("text %q\nwant %q", text, tc.want)
			}
		})
	}
}

func TestIssueClaimWithNoClaimInTheAnswer(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"set-claim": {cmdtest.JSON(map[string]any{"key": "DSP-1", "status": "todo", "claim": nil})}}}
	err := runLeaf(t, x, "issue", "claim", "DSP-1")
	requireFailure(t, err, "CLAIM_MISSING", "Dispatch claimed DSP-1 but answered with no claim")
	if len(x.Printed) != 0 {
		t.Fatalf("printed %+v", x.Printed)
	}
}

func TestIssueReleaseReleasesTheClaim(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legion bool
		want   string
	}{
		{"ordinary", false, "DSP-1: claim released; nobody is working it now. Its status is still in_progress — move it yourself if that is no longer where the work is."},
		{"legion", true, "DSP-1: claim released; nobody is working it now. Its status is still in_progress; " + legionOwnsStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
				"delete-claim": {cmdtest.JSON(map[string]any{"key": "DSP-1", "status": "in_progress", "claim": nil, "legion_managed_status": tc.legion})},
			}}
			if err := runLeaf(t, x, "issue", "release", "DSP-1"); err != nil {
				t.Fatal(err)
			}
			requireNames(t, x, "delete-claim")
			in := x.Calls[0].In
			if !reflect.DeepEqual(in.Path, map[string]string{"key": "DSP-1"}) {
				t.Fatalf("release sent path %v", in.Path)
			}
			requireBody(t, in.Body, `{"actor":`+placeActor+`}`)
			if text := printedText(t, x); text != tc.want {
				t.Fatalf("text %q\nwant %q", text, tc.want)
			}
		})
	}
}

func TestIssueClaimResolvesAnExternalReference(t *testing.T) {
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
		"resolve-issue": {cmdtest.JSON(map[string]any{"items": []map[string]string{{"key": "DSP-5"}}, "total": 1})},
		"set-claim":     {cmdtest.JSON(map[string]any{"key": "DSP-5", "status": "todo", "claim": map[string]any{"at": "2027-01-02T12:00:00Z"}})},
	}}
	if err := runLeaf(t, x, "issue", "claim", "acme/app#5"); err != nil {
		t.Fatal(err)
	}
	requireNames(t, x, "resolve-issue", "set-claim")
	if got := x.Calls[0].In.Query; !reflect.DeepEqual(got, url.Values{"ref": {"acme/app#5"}}) {
		t.Fatalf("resolve query %v, want ref=acme/app#5", got)
	}
	if got := x.Calls[1].In.Path["key"]; got != "DSP-5" {
		t.Fatalf("claim of %q, want DSP-5", got)
	}
	if text := printedText(t, x); !strings.HasPrefix(text, "DSP-5: claimed by you since 2027-01-02T12:00:00Z.") {
		t.Fatalf("text %q", text)
	}
}

func TestIssueClaimRefusesAnUnresolvedReference(t *testing.T) {
	for _, tc := range []struct {
		items  []map[string]string
		code   string
		detail string
	}{
		{nil, "ISSUE_NOT_FOUND", "no Dispatch issue is linked to acme/app#5"},
		{[]map[string]string{{"key": "OPS-2"}, {"key": "DSP-5"}}, "AMBIGUOUS_ISSUE_REF", `external issue reference "acme/app#5" is linked to multiple Dispatch issues: DSP-5, OPS-2`},
	} {
		x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{
			"resolve-issue": {cmdtest.JSON(map[string]any{"items": tc.items, "total": len(tc.items)})},
		}}
		err := runLeaf(t, x, "issue", "release", "acme/app#5")
		requireFailure(t, err, tc.code, tc.detail)
		requireNames(t, x, "resolve-issue")
	}
}

func TestIssueClaimPassesARefusalOn(t *testing.T) {
	refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "ISSUE_CLAIMED", Status: 409, Detail: "held by ses-2"}, Outcome: dispatchclient.NotApplied, Sent: true}
	x := &cmdtest.Exec{Place: place, Replies: map[string][]cmdtest.Reply{"set-claim": {{Err: refusal}}}}
	err := runLeaf(t, x, "issue", "claim", "DSP-1")
	if !errors.Is(err, refusal) && !errors.As(err, new(*dispatchclient.Error)) {
		t.Fatalf("error %v, want the server's refusal", err)
	}
	if len(x.Printed)+len(x.WrittenLines) != 0 {
		t.Fatalf("printed %+v after a refusal", x.Printed)
	}
}

func TestIssueClaimSuffixAndRecipients(t *testing.T) {
	answer := `{"key":"DSP-1","status":"todo","claim":null,"write_recipients":{"known":true,"event_ids":[3],"items":[]}}`
	line, ok := recipients.Line([]byte(answer))
	if !ok {
		t.Fatal("the fixture holds no write_recipients the shared line reads")
	}
	x := &cmdtest.Exec{Place: place, TopicsKnown: true, Replies: map[string][]cmdtest.Reply{"delete-claim": {{Status: 200, Body: []byte(answer)}}}}
	if err := runLeaf(t, x, "issue", "release", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	want := "DSP-1: claim released; nobody is working it now. Its status is still todo — move it yourself if that is no longer where the work is." +
		" (not subscribed to DSP-1; envoy_subscribe notifications.dispatch.issue.DSP.DSP-1.> for every event on it)\n" + line
	if text := printedText(t, x); text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
	if string(x.Printed[0].Body) != answer {
		t.Fatalf("printed body %s, want the server's bytes", x.Printed[0].Body)
	}
}

func TestIssueClaimUsageAndDryRun(t *testing.T) {
	for _, args := range [][]string{{"issue", "claim"}, {"issue", "release"}, {"issue", "claim", "DSP-1", "DSP-2"}, {"issue", "claim", " "}} {
		x := &cmdtest.Exec{Place: place}
		err := runLeaf(t, x, args...)
		requireUsageWithoutCall(t, x, err, "KEY")
	}
	for _, tc := range []struct {
		verb string
		want map[string]any
	}{
		{"claim", map[string]any{"issue": "DSP-1"}},
		{"release", map[string]any{"issue": "DSP-1", "release": true}},
	} {
		x := &cmdtest.Exec{Place: place, Dry: true}
		if err := runLeaf(t, x, "issue", tc.verb, "DSP-1"); err != nil {
			t.Fatal(err)
		}
		requireNames(t, x)
		var parsed map[string]any
		if len(x.Printed) != 1 || json.Unmarshal([]byte(x.Printed[0].Text), &parsed) != nil || !reflect.DeepEqual(parsed, tc.want) {
			t.Fatalf("%s dry run printed %+v, want %v", tc.verb, x.Printed, tc.want)
		}
	}
}

func TestIssueClaimAndReleaseUseTheClaimTool(t *testing.T) {
	for _, verb := range []string{"claim", "release"} {
		_, leaf := leafOf(t, "issue", verb)
		if leaf.Tool != "dispatch_claim" || leaf.Run == nil {
			t.Fatalf("issue %s registers tool %q", verb, leaf.Tool)
		}
	}
	_, leaf := leafOf(t, "issue", "create")
	if leaf.Tool != "dispatch_issue" {
		t.Fatalf("issue create registers tool %q", leaf.Tool)
	}
}
