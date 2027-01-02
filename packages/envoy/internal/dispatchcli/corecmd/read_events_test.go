package corecmd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestReadIssueEventSelection(t *testing.T) {
	for _, tc := range []struct {
		flag                           []string
		wantAfter, wantLimit, wantLine string
	}{
		{[]string{"--all-events"}, "0", "5", "- #1 issue.created"},
		{[]string{"--events", "2"}, "3", "2", "- #4 issue.updated"},
	} {
		t.Run(tc.flag[0], func(t *testing.T) {
			var first int
			var typ string
			if tc.wantAfter == "0" {
				first, typ = 1, "issue.created"
			} else {
				first, typ = 4, "issue.updated"
			}
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
				"read-issue": {{Body: []byte(`{"key":"DSP-5","last_seq":5,"title":"Build","status":"done"}`)}},
				"list-event": {{Body: []byte(fmt.Sprintf(`{"items":[{"seq":%d,"type":%q,"actor":{"kind":"user","id":"alice"},"created_at":"2026-10-01T08:00:00Z","payload":{}}]}`, first, typ))}},
			}}
			if err := runReadLeaf(t, x, addRead, append([]string{"read", "DSP-5"}, tc.flag...)...); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls) != 2 || x.Calls[1].Name != "list-event" || x.Calls[1].In.Query.Get("after") != tc.wantAfter || x.Calls[1].In.Query.Get("limit") != tc.wantLimit {
				t.Fatalf("calls = %+v, want event selection after %s, limit %s", x.Calls, tc.wantAfter, tc.wantLimit)
			}
			if len(x.Printed) != 1 || !strings.Contains(x.Printed[0].Text, tc.wantLine) {
				t.Fatalf("output = %+v, want %q", x.Printed, tc.wantLine)
			}
		})
	}
	x := &cmdtest.Exec{}
	args := []string{"read", "DSP-5", "--events", "2", "--all-events"}
	requireUsageWithoutCall(t, x, runReadLeaf(t, x, addRead, args...), "name one, --events N for the last N or --all-events for every one")
}
