package generate_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/generate"
)

// The recorder's server log keeps what names the cause of an answer the run did not expect: each
// warning, each error with its error, and each line of a request answered with a server fault,
// whether the status comes with the line or with the logger. It leaves out the rest.
func TestTheServerLogKeepsWarningsErrorsAndEachServerFault(t *testing.T) {
	t.Parallel()
	var written bytes.Buffer
	logger := slog.New(generate.ServerLog(&written))
	logger.Debug("dispatch: a detail")
	logger.Info("dispatch: request", "route", "GET /api/v2/asks", "status", 200)
	logger.Warn("dispatch: relay reconnects", "error", "conn reset")
	logger.Error("dispatch: API handler failed", "error", "FATAL: terminating connection", "route", "POST /api/v1/projects")
	logger.Info("dispatch: request", "route", "POST /api/v1/projects", "status", 500)
	logger.With("status", 503).Info("dispatch: request", "route", "GET /api/v2/asks/{id}")
	logger.With("status", 404).Info("dispatch: request", "route", "GET /api/v2/asks/{id}/answers")
	type line struct {
		Severity, Message, Route, Error string
		Status                          int
	}
	var kept []line
	lines := bufio.NewScanner(&written)
	for lines.Scan() {
		var read line
		if err := json.Unmarshal(lines.Bytes(), &read); err != nil {
			t.Fatalf("the server log holds %q, not a JSON line: %v", lines.Text(), err)
		}
		kept = append(kept, read)
	}
	want := []line{
		{Severity: "WARNING", Message: "dispatch: relay reconnects", Error: "conn reset"},
		{Severity: "ERROR", Message: "dispatch: API handler failed", Route: "POST /api/v1/projects", Error: "FATAL: terminating connection"},
		{Severity: "INFO", Message: "dispatch: request", Route: "POST /api/v1/projects", Status: 500},
		{Severity: "INFO", Message: "dispatch: request", Route: "GET /api/v2/asks/{id}", Status: 503},
	}
	if !slices.Equal(kept, want) {
		t.Fatalf("the server log kept\n%+v\nwant\n%+v", kept, want)
	}
}
