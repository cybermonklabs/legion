package corecmd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestReadIssueExplainsChildStartWait(t *testing.T) {
	for _, tc := range []struct {
		wait, extra string
		want        []string
	}{
		{"daemon_not_configured", "", []string{"the project has no Legion daemon"}},
		{"daemon_unreachable", `,"legion":{"read":{"error":"connection refused"}}`, []string{"Dispatch cannot read the project's Legion daemon: connection refused"}},
		{"dependency", `,"blocked_by":["DSP-7"]`, []string{"it waits for DSP-7"}},
		{"capacity", `,"legion":{"state":{"waiting_line":{"place":2,"length":6}}}`, []string{"it waits for a free place, as number 2 of 6 in the line"}},
		{"approval", "", []string{"it waits for the approval of its tree's design"}},
		{"held", `,"start_hold_reason":"Needs the build pool"`, []string{"the daemon holds it (Needs the build pool)"}},
		{"awaiting_daemon", "", []string{"the daemon has reported no start and no wait yet"}},
		{"", "", nil},
	} {
		t.Run(tc.wait, func(t *testing.T) {
			member := ""
			if tc.wait != "" {
				member = fmt.Sprintf(`,"start_wait":%q`, tc.wait)
			}
			body := `{"key":"DSP-5","title":"Wait for verification","status":"todo","parent":"DSP-1"` + member + tc.extra + "}"
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-issue": {{Body: []byte(body)}}}}
			if err := runReadLeaf(t, x, addRead, "read", "DSP-5"); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls) != 1 || x.Calls[0].In.Path["key"] != "DSP-5" || !strings.Contains(x.Calls[0].In.Query.Get("include"), "legion") || len(x.RawCalls) != 0 || x.SessionReads != 0 {
				t.Fatalf("requests = %+v, raw = %+v, session reads = %d, want one issue read with Legion state", x.Calls, x.RawCalls, x.SessionReads)
			}
			if len(x.Printed) != 1 {
				t.Fatalf("printed %d results, want one", len(x.Printed))
			}
			got := x.Printed[0].Text
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("could not find %q in %q", want, got)
				}
			}
			if tc.wait == "" && strings.Contains(got, "Legion:") || tc.wait != "held" && strings.Contains(got, "the daemon holds it") || tc.wait != "capacity" && strings.Contains(got, "in the line") {
				t.Errorf("printed a line with no reported value: %q", got)
			}
		})
	}
}

func TestReadIssueShowsPhaseBlockersAndQueuePlace(t *testing.T) {
	body := `{"key":"DSP-8","title":"Run the build","status":"in_progress","labels":["legion"],"legion":{"configured":true,"state":{"phase":"test","phase_since":"2026-10-01T08:00:00Z","blocked_by":["DSP-7"],"waiting_line":{"place":2,"length":6}}}}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-issue": {{Body: []byte(body)}}}}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-8"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one", len(x.Printed))
	}
	for _, want := range []string{"phase test since 2026-10-01T08:00:00Z", "it waits for DSP-7", "as number 2 of 6 in the line"} {
		if !strings.Contains(x.Printed[0].Text, want) {
			t.Errorf("could not find %q in %q", want, x.Printed[0].Text)
		}
	}
}

func TestReadIssueSummaryUnderLiveAndHistoricalCredentials(t *testing.T) {
	const cut = "2026-10-01T10:00:00Z"
	const body = `{"key":"DSP-5","title":"Claim and work","status":"todo","assignee":"owner@example.test","priority":3,"resolved_priority":2,"priority_from":"DSP-1","repo":"example/work","resolved_repo":"example/work","due_date":null,"route":"role:BUILD","components":{"mode":"explicit","ids":["cli"],"inherited_from":"DSP-1"},"advances":[{"id":"capacity","inherited":true},{"id":"speed","inherited":false}],"advances_revision":21,"progress":{"children":{"done":1,"total":3},"tasks":{"done":2,"total":4}},"claim":{"actor":{"kind":"session","id":"worker-5","origin":{"session_title":"Old title"}},"at":"2026-10-01T08:00:00Z"},"reach":{"holder_state":"unresponsive","last_seen":"2026-10-01T09:00:00Z","takeable_at":"2026-10-01T09:20:00Z","route_status":"live","route_holder":"worker-5"}}`
	for _, name := range []string{"live", "historical"} {
		t.Run(name, func(t *testing.T) {
			x := &cmdtest.Exec{
				LinkBase: "https://dispatch.example.test",
				Replies: map[string][]cmdtest.Reply{
					"read-issue":       {{Body: []byte(body)}},
					"list-agent-state": {{Body: []byte(`{"items":[{"session_id":"worker-5","title":"Current title","state":"live"}]}`)}},
				},
			}
			args := []string{"read", "DSP-5"}
			if name == "historical" {
				args = append(args, "--as-of", cut)
			}
			if err := runReadLeaf(t, x, addRead, args...); err != nil {
				t.Fatal(err)
			}
			if len(x.Printed) != 1 || len(x.Calls) == 0 {
				t.Fatalf("calls = %+v, output = %+v", x.Calls, x.Printed)
			}
			got := x.Printed[0].Text
			for _, want := range []string{"Link: https://dispatch.example.test/issues/DSP-5", "Assignee: owner@example.test", "Priority: P2 (from DSP-1)", "Advances: capacity (inherited), speed (own); revision 21", "Repository: example/work (own)", "Due date: none", "Progress: tasks 2/4, children 1/3"} {
				if !strings.Contains(got, want+"\n") {
					t.Errorf("missing %q in %q", want, got)
				}
			}
			query := x.Calls[0].In.Query
			if name == "historical" {
				if len(x.Calls) != 1 || query.Get("as_of") != cut || strings.Contains(query.Get("include"), "legion") || strings.Contains(query.Get("include"), "reach") {
					t.Errorf("historical read queried live facts: %+v", x.Calls)
				}
				for _, want := range []string{"Claimed by: Old title since 2026-10-01T08:00:00Z · liveness left out at " + cut, "Left out at " + cut + ": whether a session runs now"} {
					if !strings.Contains(got, want) {
						t.Errorf("missing %q in %q", want, got)
					}
				}
				if strings.Contains(got, "Current title") || strings.Contains(got, "takeable at") {
					t.Errorf("historical read showed live liveness: %q", got)
				}
			} else {
				if len(x.Calls) != 2 || x.Calls[1].Name != "list-agent-state" || x.Calls[1].In.Query.Encode() != "id=worker-5" || !strings.Contains(query.Get("include"), "reach") {
					t.Errorf("live read did not ask for the claim holder once: %+v", x.Calls)
				}
				for _, want := range []string{"Claimed by: Current title since 2026-10-01T08:00:00Z · unresponsive since 2026-10-01T09:00:00Z, takeable at 2026-10-01T09:20:00Z", "Route: role:BUILD (held by Current title)", "Components: cli (inherited from DSP-1)"} {
					if !strings.Contains(got, want) {
						t.Errorf("missing %q in %q", want, got)
					}
				}
			}
		})
	}
}
