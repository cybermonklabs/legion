package corecmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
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

func TestReadIssueEventHeadsAndPages(t *testing.T) {
	const cut = "2026-10-01T10:00:00Z"
	for _, tc := range []struct {
		name, path, first, second string
		flags                     []string
		count                     int
	}{
		{"limited", "/api/v2/issues/DSP-5/events", "2", "202", []string{"--events", "201"}, 201},
		{"all-at-a-cut", "/api/v1/issues/DSP-5/events", "0", "200", []string{"--all-events", "--as-of", cut}, 203},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := make([]json.RawMessage, 203)
			for n := range events {
				events[n] = json.RawMessage(fmt.Sprintf(`{"seq":%d,"type":"issue.updated","issue_key":"DSP-5","actor":{"kind":"user","id":"alice"},"created_at":"2026-10-01T08:00:00Z","payload":{"status":"in_progress"}}`, n+1))
			}
			events[199] = json.RawMessage(`{"seq":200,"type":"ask.answered","issue_key":"DSP-5","actor":{"kind":"user","id":"alice"},"created_at":"2026-10-01T08:00:00Z","payload":{"id":"answer-5","question":"Ship now?","answer":{"selected":["yes"],"text":"After tests"},"previous_answer":{"text":"Wait"}}}`)
			events[201] = json.RawMessage(`{"seq":202,"type":"comment.deleted","issue_key":"DSP-5","actor":{"kind":"user","id":"alice"},"created_at":"2026-10-01T08:00:00Z","payload":{"id":"comment-5","body":"Deleted words","deleted_at":"2026-10-01T09:00:00Z"}}`)
			events[202] = json.RawMessage(`{"seq":203,"type":"artifact.version","issue_key":"DSP-5","actor":{"kind":"session","id":"worker","origin":{"session_title":"Build agent"}},"created_at":"2026-10-01T08:00:00Z","payload":{"name":"Plan","version":{"number":2,"summary":"Add\n tests"}}}`)
			page := func(rows []json.RawMessage) clitest.FakeAnswer {
				data, err := json.Marshal(rows)
				if err != nil {
					t.Fatal(err)
				}
				if tc.name == "limited" {
					data = []byte(`{"items":` + string(data) + `}`)
				}
				return clitest.FakeAnswer{Body: data}
			}
			first := len(events) - tc.count
			server, err := clitest.NewFakeServer("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = server.Close() })
			server.Route(http.MethodGet, "/api/v2/openapi", clitest.FakeAnswer{Body: []byte(`{"openapi":"3.1.0","paths":{"/api/v2/issues/{key}":{"get":{"parameters":[{"in":"query","name":"as_of"}]}},"/api/v2/issues/{key}/events":{"get":{"parameters":[{"in":"query","name":"after"},{"in":"query","name":"limit"}]}}}}`)})
			server.Route(http.MethodGet, "/api/v2/issues/DSP-5", clitest.FakeAnswer{Body: []byte(`{"key":"DSP-5","last_seq":203}`)})
			server.Route(http.MethodGet, tc.path, page(events[first:first+200]), page(events[first+200:]))
			env := map[string]string{"DISPATCH_URL": server.Endpoint, "DISPATCH_STATE_DIR": t.TempDir(), "DISPATCH_TOKEN": "event-test"}
			var stdout, stderr bytes.Buffer
			stdio := dispatchcli.Stdio{Stdout: &stdout, Stderr: &stderr}
			if status := dispatchcli.Main(append([]string{"read", "DSP-5/log"}, tc.flags...), func(name string) string { return env[name] }, stdio, tools.All(), Add); status != 0 {
				t.Fatalf("read exited %d: %s", status, &stderr)
			}
			requests := server.Requests()
			if len(requests) != 4 || requests[0].Path != "/api/v2/openapi" || requests[1].Path != "/api/v2/issues/DSP-5" {
				t.Fatalf("requests = %+v, want one schema read, one issue read and two event pages", requests)
			}
			for i, after := range []string{tc.first, tc.second} {
				call := requests[i+2]
				limit := "200"
				if i == 1 {
					limit = fmt.Sprint(tc.count - 200)
				}
				want := url.Values{"after": {after}, "limit": {limit}}
				if tc.name == "all-at-a-cut" {
					want.Set("as_of", cut)
				}
				if call.Method != http.MethodGet || call.Path != tc.path || call.Headers.Get("Authorization") != "Bearer event-test" || !reflect.DeepEqual(call.Query, want) {
					t.Errorf("page %d requested %s %s with query %s, want GET %s with bearer and query %s", i+1, call.Method, call.Path, call.Query.Encode(), tc.path, want.Encode())
				}
			}
			text := stdout.String()
			for _, line := range []string{
				fmt.Sprintf("- #%d issue.updated · user alice · 2026-10-01T08:00:00Z · status in_progress", first+1),
				"- #200 ask.answered dispatch://DSP-5/ask/answer-5 · user alice · 2026-10-01T08:00:00Z · Ship now? -> yes - After tests (was: Wait)",
				"- #202 comment.deleted dispatch://DSP-5/comment/comment-5 · user alice · 2026-10-01T08:00:00Z · Deleted by its author at 2026-10-01T09:00:00Z",
				"- #203 artifact.version · session worker (Build agent) · 2026-10-01T08:00:00Z · Plan v2: Add tests",
			} {
				if !strings.Contains(text, "\n"+line+"\n") {
					t.Errorf("missing event line %q", line)
				}
			}
			if strings.Count(text, "\n- #") != tc.count || strings.Contains(text, "Deleted words") {
				t.Fatal("event window had the wrong number of rows or exposed a deleted comment")
			}
		})
	}
}
