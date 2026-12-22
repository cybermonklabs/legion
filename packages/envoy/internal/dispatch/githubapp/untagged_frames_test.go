package githubapp

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The REST client wraps the Counter's transport in closures that function-typed transports run
// (buildREST), and an untagged read through it logs a github_call_untagged line whose frames are
// the client's own and its caller's: none is a RoundTrip, a closure buildREST made, or net/http's,
// so the line's frames reach the code that made the call.
func TestAnUntaggedReadNamesNoTransportFrame(t *testing.T) {
	counter := githubrate.NewCounter()
	var out bytes.Buffer
	counter.SetUntaggedLog(slog.New(slog.NewJSONHandler(&out, nil)))
	_, client := startRateGitHub(t, WithRateCounter(counter))
	token, err := client.Token(githubrate.WithCaller(t.Context(), "api"), 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	if _, status, _, err := client.Read(t.Context(), token, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusOK {
		t.Fatalf("read with no caller: status %d, %v", status, err)
	}
	var stack []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var record struct {
			Msg   string   `json:"msg"`
			Path  string   `json:"path"`
			Stack []string `json:"stack"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("an untagged-path line is not JSON: %q: %v", line, err)
		}
		if record.Msg == githubrate.UntaggedMsg && githubtest.Path(record.Path) == "/repos/acme/web/pulls/1" {
			stack = record.Stack
		}
	}
	if len(stack) == 0 {
		t.Fatalf("the untagged read logged no github_call_untagged line naming its path: %q", out.String())
	}
	for _, frame := range stack {
		function, _, _ := strings.Cut(frame, " ")
		if strings.HasSuffix(function, ".RoundTrip") || strings.Contains(function, "buildREST") || strings.HasPrefix(function, "net/http.") {
			t.Fatalf("the untagged read's line holds %q, a frame of the transport and not of the caller: %q", frame, stack)
		}
	}
	if !strings.Contains(strings.Join(stack, "\n"), "TestAnUntaggedReadNamesNoTransportFrame") {
		t.Fatalf("the untagged read's line names the frames %q, want them to reach the test that read", stack)
	}
}
