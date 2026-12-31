//go:build testhooks

package github_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func goldenRecordCommand(base string) string {
	return "cd packages/envoy && DISPATCH_RECORD_GOLDENS=1 DISPATCH_RECORD_BASE=" + base +
		" go test -count=1 -v -run '^(TestRecordTheCollaboratorsParityGoldens|TestTheAgentsListAnswersTheSameBytes)$' ./internal/dispatch/api/"
}

const goldenRecorderCommit = "6d15ed3e7f87"

func readGolden(t *testing.T, path string, golden any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s is missing: it is recorded at commit %s, the base plus the recorders (`git fetch origin pull/6804/head` reaches it), with %s, and committed",
			path, goldenRecorderCommit, goldenRecordCommand("5da5c22c384523dc03c95239debba563dee69f17"))
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(raw, golden); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func readGoldenBodies(t *testing.T, handler http.Handler, targets map[string]string) map[string]string {
	t.Helper()
	bodies := make(map[string]string, len(targets))
	for route, target := range targets {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		bodies[route] = response.Body.String()
	}
	return bodies
}
