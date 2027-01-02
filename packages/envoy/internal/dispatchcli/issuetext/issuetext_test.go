package issuetext_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatchcli/issuetext"
)

const claimedAt = "2026-09-24T06:00:00Z"

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func stamped(id, title string) issues.Actor {
	return issues.Actor{Kind: "session", ID: id, Origin: &issues.ActorOrigin{SessionTitle: title}}
}

func claimOf(t *testing.T, actor issues.Actor) issues.Claim {
	return issues.Claim{Actor: actor, At: at(t, claimedAt)}
}

func liveness(t *testing.T, state, seen, takeable string) issues.ClaimLiveness {
	t.Helper()
	var l issues.ClaimLiveness
	if state != "" {
		l.HolderState = &state
	}
	if seen != "" {
		l.LastSeen = new(at(t, seen))
	}
	if takeable != "" {
		l.TakeableAt = new(at(t, takeable))
	}
	return l
}

func states(rows ...issues.AgentState) cmdtest.Reply {
	return cmdtest.JSON(issues.AgentStatePage{Items: rows})
}

func live(id, title string) issues.AgentState {
	return issues.AgentState{SessionID: id, Title: title, State: "live"}
}

func TestActorLabelOfAPersonIsItsID(t *testing.T) {
	got := issuetext.ActorLabel(issues.Actor{Kind: "person", ID: "sami", Owner: new("ignored")}, nil)
	if got != "sami" {
		t.Fatalf("label %q", got)
	}
}

func TestActorLabelOfASession(t *testing.T) {
	long := "0123456789abcdef"
	for _, c := range []struct {
		name   string
		actor  issues.Actor
		titles map[string]string
		want   string
	}{
		{"live title", stamped(long, "Stamped"), map[string]string{long: "  Live  "}, "Live"},
		{"blank live title falls back to the stamp", stamped(long, " Stamped "), map[string]string{long: "  "}, "Stamped"},
		{"no title shortens the id", issues.Actor{Kind: "session", ID: long}, nil, "session:01234567…"},
		{"blank stamp shortens the id", stamped(long, "   "), nil, "session:01234567…"},
		{"daemon session keeps its id", issues.Actor{Kind: "session", ID: "legion-daemon:box"}, nil, "legion-daemon:box"},
		{"owner", issues.Actor{Kind: "session", ID: long, Owner: new("sami"), Service: new("svc")}, map[string]string{long: "T"}, "T (for sami)"},
		{"service account", issues.Actor{Kind: "session", ID: long, Service: new("system:serviceaccount:ns:runner")}, map[string]string{long: "T"}, "T (as ns/runner)"},
		{"other service", issues.Actor{Kind: "session", ID: long, Service: new("system:serviceaccount::runner")}, map[string]string{long: "T"}, "T (as system:serviceaccount::runner)"},
	} {
		if got := issuetext.ActorLabel(c.actor, c.titles); got != c.want {
			t.Errorf("%s: label %q, want %q", c.name, got, c.want)
		}
	}
}

func TestClaimHolds(t *testing.T) {
	session := issues.Claim{Actor: issues.Actor{Kind: "session", ID: "s1"}}
	person := issues.Claim{Actor: issues.Actor{Kind: "person", ID: "sami"}}
	titled := map[string]string{"s1": ""}
	for _, c := range []struct {
		name     string
		claim    issues.Claim
		titles   map[string]string
		liveness issues.ClaimLiveness
		want     issuetext.Holding
	}{
		{"person", person, nil, liveness(t, "gone", "", ""), issuetext.Holds},
		{"gone", session, titled, liveness(t, "gone", "", ""), issuetext.Lapsed},
		{"live", session, nil, liveness(t, "live", "", ""), issuetext.Holds},
		{"unknown", session, titled, liveness(t, "unknown", "", ""), issuetext.Unknown},
		{"unresponsive", session, nil, liveness(t, "unresponsive", "", ""), issuetext.Unresponsive},
		{"other state, titled", session, titled, liveness(t, "asleep", "", ""), issuetext.Holds},
		{"no state, titled", session, titled, issues.ClaimLiveness{}, issuetext.Holds},
		{"no state, untitled", session, nil, issues.ClaimLiveness{}, issuetext.Unknown},
	} {
		if got := issuetext.ClaimHolds(c.claim, c.titles, c.liveness); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestClaimTakeableAt(t *testing.T) {
	for _, c := range []struct {
		name     string
		liveness issues.ClaimLiveness
		want     string
	}{
		{"given", liveness(t, "live", "", "2026-09-24T07:00:00.25Z"), "2026-09-24T07:00:00.25Z"},
		{"live", liveness(t, "live", "2026-09-24T06:30:00Z", ""), ""},
		{"unresponsive", liveness(t, "unresponsive", "2026-09-24T06:30:00.0004Z", ""), "2026-09-24T06:50:00.000Z"},
		{"unresponsive, never seen", liveness(t, "unresponsive", "", ""), ""},
		{"unresponsive, at the epoch", liveness(t, "unresponsive", "1970-01-01T00:00:00Z", ""), ""},
	} {
		if got := issuetext.ClaimTakeableAt(c.liveness); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestClaimTextFromAgentRows(t *testing.T) {
	stalled := at(t, "2026-09-24T06:30:00Z").UnixMilli()
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{issuetext.ListAgentState: {states(
		issues.AgentState{SessionID: "s1", Title: "Implementer", State: "unresponsive", LastSeen: &stalled},
		live("s2", "Reviewer"),
		issues.AgentState{SessionID: "s3", Title: "Planner", State: "unresponsive", LastSeen: new(int64(0))},
	)}}}
	agents := issuetext.LiveAgents(context.Background(), x, []string{"s1", "s2", "s3"})
	for id, want := range map[string]string{
		"s1": "Implementer since 2026-09-24T06:00:00Z · unresponsive since 2026-09-24T06:30:00.000Z, takeable at 2026-09-24T06:50:00.000Z",
		"s2": "Reviewer since 2026-09-24T06:00:00Z",
		"s3": "Planner since 2026-09-24T06:00:00Z · unresponsive",
	} {
		if got := issuetext.ClaimText(claimOf(t, stamped(id, "Stamped")), agents, issuetext.ClaimOptions{}); got != want {
			t.Errorf("%s: %q\nwant   %q", id, got, want)
		}
	}
}

func TestClaimTextWithoutAgents(t *testing.T) {
	claim := claimOf(t, stamped("s1", "Stamped"))
	if got, want := issuetext.ClaimText(claim, nil, issuetext.ClaimOptions{}), "Stamped since 2026-09-24T06:00:00Z · liveness unknown"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	person := claimOf(t, issues.Actor{Kind: "person", ID: "sami"})
	if got, want := issuetext.ClaimText(person, nil, issuetext.ClaimOptions{}), "sami since 2026-09-24T06:00:00Z"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

func TestClaimTextFromTheRead(t *testing.T) {
	claim := claimOf(t, stamped("s1", "Stamped"))
	agents := &issuetext.Agents{
		Titles:   map[string]string{"s1": "Live registry title"},
		Liveness: map[string]issues.ClaimLiveness{"s1": liveness(t, "live", "2026-09-24T06:10:00Z", "")},
	}
	read := liveness(t, "unresponsive", "2026-09-24T06:30:00Z", "2026-09-24T06:50:00Z")
	got := issuetext.ClaimText(claim, agents, issuetext.ClaimOptions{Read: &read})
	if want := "Live registry title since 2026-09-24T06:00:00Z · unresponsive since 2026-09-24T06:30:00Z, takeable at 2026-09-24T06:50:00Z"; got != want {
		t.Fatalf("%q\nwant %q", got, want)
	}
	gone := issuetext.ClaimText(claim, nil, issuetext.ClaimOptions{Read: new(liveness(t, "gone", "", ""))})
	if want := "Stamped since 2026-09-24T06:00:00Z · not running"; gone != want {
		t.Fatalf("%q, want %q", gone, want)
	}
}

func TestClaimTextTakesEachFieldTheReadLacksFromTheRow(t *testing.T) {
	claim := claimOf(t, stamped("s1", "Stamped"))
	agents := &issuetext.Agents{
		Titles:   map[string]string{"s1": "Worker"},
		Liveness: map[string]issues.ClaimLiveness{"s1": liveness(t, "unresponsive", "2026-09-24T06:30:00Z", "")},
	}
	got := issuetext.ClaimText(claim, agents, issuetext.ClaimOptions{Read: new(liveness(t, "", "", "2026-09-24T07:00:00Z"))})
	if want := "Worker since 2026-09-24T06:00:00Z · unresponsive since 2026-09-24T06:30:00.000Z, takeable at 2026-09-24T07:00:00Z"; got != want {
		t.Fatalf("%q\nwant %q", got, want)
	}
}

func TestClaimTextOfAPersonIgnoresTheRow(t *testing.T) {
	claim := claimOf(t, issues.Actor{Kind: "person", ID: "sami"})
	agents := &issuetext.Agents{Liveness: map[string]issues.ClaimLiveness{"sami": liveness(t, "gone", "", "")}}
	if got, want := issuetext.ClaimText(claim, agents, issuetext.ClaimOptions{}), "sami since 2026-09-24T06:00:00Z"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

func TestClaimTextAsOf(t *testing.T) {
	agents := &issuetext.Agents{Titles: map[string]string{"s1": "Worker"}, Liveness: map[string]issues.ClaimLiveness{"s1": liveness(t, "gone", "", "")}}
	opts := issuetext.ClaimOptions{AsOf: "2026-09-20T00:00:00Z", Name: func(label string) string { return "[" + label + "]" }}
	if got, want := issuetext.ClaimText(claimOf(t, stamped("s1", "Stamped")), agents, opts), "[Worker] since 2026-09-24T06:00:00Z · liveness left out at 2026-09-20T00:00:00Z"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	if got, want := issuetext.ClaimText(claimOf(t, issues.Actor{Kind: "person", ID: "sami"}), agents, opts), "[sami] since 2026-09-24T06:00:00Z"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

func TestClaimTextNamesTheLabel(t *testing.T) {
	opts := issuetext.ClaimOptions{Name: func(label string) string { return "«" + label + "»" }}
	got := issuetext.ClaimText(claimOf(t, issues.Actor{Kind: "person", ID: "sami"}), nil, opts)
	if want := "«sami» since 2026-09-24T06:00:00Z"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

func TestClaimTextWritesTheReadTimesAsGivenAndTheRowTimesToTheMillisecond(t *testing.T) {
	claim := claimOf(t, stamped("s1", "Stamped"))
	read := liveness(t, "unresponsive", "2026-09-24T06:30:00.5Z", "2026-09-24T06:50:00.5Z")
	if got, want := issuetext.ClaimText(claim, nil, issuetext.ClaimOptions{Read: &read}), "Stamped since 2026-09-24T06:00:00Z · unresponsive since 2026-09-24T06:30:00.5Z, takeable at 2026-09-24T06:50:00.5Z"; got != want {
		t.Fatalf("read: %q\nwant %q", got, want)
	}
	agents := &issuetext.Agents{Liveness: map[string]issues.ClaimLiveness{"s1": liveness(t, "unresponsive", "2026-09-24T06:30:00.5Z", "")}}
	if got, want := issuetext.ClaimText(claim, agents, issuetext.ClaimOptions{Read: &issues.ClaimLiveness{HolderState: new("")}}), "Stamped since 2026-09-24T06:00:00Z · unresponsive since 2026-09-24T06:30:00.500Z, takeable at 2026-09-24T06:50:00.500Z"; got != want {
		t.Fatalf("row: %q\nwant %q", got, want)
	}
}

func TestLiveAgentsReadsNothingForNoSession(t *testing.T) {
	x := &cmdtest.Exec{}
	if agents := issuetext.LiveAgents(context.Background(), x, nil); agents != nil || len(x.Calls) != 0 {
		t.Fatalf("agents %+v, calls %v", agents, x.Names())
	}
}

func TestLiveAgentsAsksEachSessionOnceInPagesOfOneHundred(t *testing.T) {
	holders := make([]string, 150)
	for i := range holders {
		holders[i] = fmt.Sprintf("ses-%d", i)
	}
	rowsOf := func(ids []string) cmdtest.Reply {
		var rows []issues.AgentState
		for _, id := range ids {
			if id != "ses-7" {
				rows = append(rows, live(id, "Running "+id))
			}
		}
		return states(rows...)
	}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{issuetext.ListAgentState: {rowsOf(holders[:100]), rowsOf(holders[100:])}}}
	agents := issuetext.LiveAgents(context.Background(), x, append(slicesOf(holders), "ses-0", "ses-1"))
	if want := []string{issuetext.ListAgentState, issuetext.ListAgentState}; !reflect.DeepEqual(x.Names(), want) {
		t.Fatalf("steps %v", x.Names())
	}
	if got, want := x.Calls[0].In.Query, (url.Values{"id": holders[:100]}); !reflect.DeepEqual(got, want) {
		t.Fatalf("first query %v", got)
	}
	if got, want := x.Calls[1].In.Query, (url.Values{"id": holders[100:]}); !reflect.DeepEqual(got, want) {
		t.Fatalf("second query %v", got)
	}
	if x.Calls[0].In.Path != nil || x.Calls[0].In.Body != nil {
		t.Fatalf("input %+v", x.Calls[0].In)
	}
	if agents == nil || len(agents.Titles) != 149 || agents.Titles["ses-149"] != "Running ses-149" {
		t.Fatalf("agents %+v", agents)
	}
	if got := agents.Liveness["ses-3"]; got.HolderState == nil || *got.HolderState != "live" || got.LastSeen != nil || got.TakeableAt != nil {
		t.Fatalf("liveness %+v", got)
	}
	if got := issuetext.ClaimText(claimOf(t, stamped("ses-7", "Stamped ses-7")), agents, issuetext.ClaimOptions{}); got != "Stamped ses-7 since 2026-09-24T06:00:00Z · liveness unknown" {
		t.Fatalf("%q", got)
	}
	if got := issuetext.ClaimText(claimOf(t, stamped("ses-8", "Stamped ses-8")), agents, issuetext.ClaimOptions{}); got != "Running ses-8 since 2026-09-24T06:00:00Z" {
		t.Fatalf("%q", got)
	}
}

func slicesOf(s []string) []string { return append([]string(nil), s...) }

func TestLiveAgentsKnowsNothingWhenOneReadFails(t *testing.T) {
	holders := make([]string, 101)
	for i := range holders {
		holders[i] = fmt.Sprintf("ses-%d", i)
	}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{issuetext.ListAgentState: {
		states(live("ses-0", "Running ses-0")),
		{Err: errors.New("503 ENVOY_UNAVAILABLE")},
	}}}
	if agents := issuetext.LiveAgents(context.Background(), x, holders); agents != nil {
		t.Fatalf("agents %+v, want none", agents)
	}
}

func TestLiveAgentsLeavesOutAnIDTooLongToAsk(t *testing.T) {
	tooLong := strings.Repeat("s", 2049)
	fits := strings.Repeat("é", 1024)
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{issuetext.ListAgentState: {states(live("ses-running", "Running ses-running"))}}}
	agents := issuetext.LiveAgents(context.Background(), x, []string{tooLong, fits, "ses-running"})
	if len(x.Calls) != 1 || !reflect.DeepEqual(x.Calls[0].In.Query, url.Values{"id": {fits, "ses-running"}}) {
		t.Fatalf("calls %+v", x.Calls)
	}
	if got := issuetext.ClaimText(claimOf(t, stamped(tooLong, "Stamped")), agents, issuetext.ClaimOptions{}); got != "Stamped since 2026-09-24T06:00:00Z · liveness unknown" {
		t.Fatalf("%q", got)
	}
}

func TestLiveAgentsOfOnlyIDsTooLongAsksNothingAndKnowsNoSession(t *testing.T) {
	x := &cmdtest.Exec{}
	agents := issuetext.LiveAgents(context.Background(), x, []string{strings.Repeat("s", 2049)})
	if agents == nil || len(agents.Titles) != 0 || len(agents.Liveness) != 0 || len(x.Calls) != 0 {
		t.Fatalf("agents %+v calls %v", agents, x.Names())
	}
}

func TestSessionsOf(t *testing.T) {
	got := issuetext.SessionsOf(
		&issues.Actor{Kind: "session", ID: "s1"},
		nil,
		&issues.Actor{Kind: "person", ID: "sami"},
		&issues.Actor{Kind: "session", ID: "s1"},
		&issues.Actor{Kind: "session", ID: "s2"},
	)
	if want := []string{"s1", "s1", "s2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestAdvanceText(t *testing.T) {
	if got := issuetext.AdvanceText(issues.Advance{ID: "P-1", Inherited: true}); got != "P-1 (inherited)" {
		t.Fatalf("%q", got)
	}
	if got := issuetext.AdvanceText(issues.Advance{ID: "P-2"}); got != "P-2 (own)" {
		t.Fatalf("%q", got)
	}
}
