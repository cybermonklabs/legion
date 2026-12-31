package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

//nolint:paralleltest // a run points the process's own stdin at the lines the command reads.
func TestAgentEditShareJudgesNoWindowWithoutAnAgentEdit(t *testing.T) {
	const from = "2026-12-01T00:00:00Z"
	start, err := time.Parse(time.RFC3339, from)
	if err != nil {
		t.Fatal(err)
	}
	failed := requestLine{
		at: start.Add(time.Hour), elapsed: 40 * time.Millisecond, method: http.MethodPost,
		route: "/api/v1/artifacts/{id}/edits", path: "/api/v1/artifacts/doc-1/edits",
		callerKind: accesslog.KindSession, caller: editCostSession, status: http.StatusInternalServerError,
	}
	for _, row := range []struct {
		name  string
		lines string
	}{
		{name: "an empty log"},
		{name: "a window whose only edit line answered 500", lines: failed.text(t) + "\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, out := runAgentEditShare(t, map[string]string{"DATABASE_URL": "postgres://unused.invalid/dispatch"}, row.lines,
				"--from", from, "--hours", "24")
			if code != 3 || !strings.Contains(out, agentEditShareLabel+": verdict inconclusive\n") {
				t.Fatalf("agent-edit-share exited %d over a window with no agent edit, want 3 and verdict inconclusive:\n%s", code, out)
			}
			if !strings.Contains(out, agentEditShareLabel+": agent edits=0 ") {
				t.Fatalf("agent-edit-share counted agent edits in a window that holds none:\n%s", out)
			}
		})
	}
}
