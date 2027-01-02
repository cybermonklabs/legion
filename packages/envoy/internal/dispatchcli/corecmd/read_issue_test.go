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
		{"daemon_not_configured", "", []string{"daemon_not_configured"}},
		{"daemon_unreachable", "", []string{"daemon_unreachable"}},
		{"dependency", `,"blocked_by":["DSP-7"]`, []string{"dependency", "DSP-7"}},
		{"capacity", "", []string{"capacity"}},
		{"approval", "", []string{"approval"}},
		{"held", `,"start_hold_reason":"Needs the build pool"`, []string{"held", "Needs the build pool"}},
		{"awaiting_daemon", "", []string{"awaiting_daemon"}},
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
			if tc.wait == "" && strings.Contains(got, "Start wait:") || tc.wait != "held" && strings.Contains(got, "Hold reason:") || strings.Contains(got, "Place in line:") {
				t.Errorf("printed a line with no reported value: %q", got)
			}
		})
	}
}

func TestReadIssueShowsPhaseBlockersAndQueuePlace(t *testing.T) {
	body := `{"key":"DSP-8","title":"Run the build","status":"in_progress","legion":{"state":{"phase":"test","blocked_by":["DSP-7"],"waiting_line":{"place":2,"length":6}}}}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-issue": {{Body: []byte(body)}}}}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-8"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one", len(x.Printed))
	}
	for _, want := range []string{"Phase: test", "Blocked by: DSP-7", "Place in line: 2 of 6"} {
		if !strings.Contains(x.Printed[0].Text, want) {
			t.Errorf("could not find %q in %q", want, x.Printed[0].Text)
		}
	}
}
