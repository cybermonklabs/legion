package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func coverageLines(t *testing.T, logs *logtest.Buffer, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for text := range strings.Lines(logs.String()) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(text), &fields); err != nil {
			t.Fatalf("a log line is not JSON: %v\n%s", err, text)
		}
		if fields["msg"] == msg {
			found = append(found, fields)
		}
	}
	return found
}

// A suspended installation is skipped without a mint and covers no project's default. A live
// installation whose mint GitHub refuses is unread instead, and the check goes on with the others.
func TestAnInstallationWhoseRepositoriesCannotBeReadLeavesTheOthersChecked(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for i, repository := range []string{"acme/widgets", "acme/gone", "frozen/tools", "broken/tools"} {
		seedProjectRepository(t, ctx, pool, fmt.Sprintf("APP%d", i+1), "App coverage", repository)
	}
	fake := newFakeGitHub(t)
	fake.installations = []fakeInstallation{
		{id: 1, account: "Acme", repos: []string{"Acme/Widgets"}},
		{id: 2, account: "Frozen", suspended: true},
		{id: 3, account: "Broken"},
	}
	refuse := func(message string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, fmt.Sprintf(`{"message":%q}`, message), http.StatusForbidden)
		}
	}
	fake.handle("POST /app/installations/2/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		t.Error("the pass tried to mint a token for a suspended installation")
		refuse("This installation has been suspended")(w, r)
	})
	fake.handle("POST /app/installations/3/access_tokens", refuse("Resource not accessible by integration"))
	reads, logs := &readRecorder{}, &logtest.Buffer{}
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).RecordGitHubReads(reads.record)
	reconcile.log = slog.New(slog.NewJSONHandler(logs, nil))

	reconcile.runOnce(ctx)

	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded || got[0].failure.Kind != githubreads.Refused {
		t.Fatalf("the pass recorded %+v, want one failed delivery reconcile attempt of kind %q", got, githubreads.Refused)
	}
	suspendedCause, missingCause, _ := strings.Cut(got[0].failure.Cause, "installed on no repository")
	if !strings.Contains(suspendedCause, "the App installation on Frozen is suspended") || !strings.Contains(suspendedCause, "frozen/tools") ||
		!strings.Contains(missingCause, "acme/gone") || strings.Contains(strings.ToLower(missingCause), "frozen") {
		t.Errorf("the cause was %q, want Frozen's suspension with frozen/tools, and acme/gone alone without an installation", got[0].failure.Cause)
	}
	if lines := coverageLines(t, logs, "dispatch delivery skipped a repository it holds no token for"); len(lines) != 1 ||
		lines[0]["repositories_without_app"] != "acme/gone" || lines[0]["count"] != 1.0 {
		t.Errorf("the pass logged %v, want one missing line naming acme/gone alone", lines)
	}
	if lines := coverageLines(t, logs, "dispatch delivery skipped a repository whose App installation is suspended"); len(lines) != 1 ||
		lines[0]["level"] != "WARN" || lines[0]["account"] != "Frozen" || lines[0]["defaults_unchecked"] != "frozen/tools" {
		t.Errorf("the pass logged %v, want one suspended warning naming Frozen and frozen/tools", lines)
	}
	if lines := coverageLines(t, logs, "dispatch delivery did not read the repositories of an App installation"); len(lines) != 1 ||
		lines[0]["installation"] != 3.0 || lines[0]["account"] != "Broken" || lines[0]["defaults_unchecked"] != "broken/tools" {
		t.Errorf("the pass logged %v, want one unread line naming installation 3 on Broken and broken/tools", lines)
	}
}

// The check ends with its context where GitHub does not answer. The request for the token of the one
// installation ends the context, and GitHub holds it until the check has ended. The control: a check
// that waited for GitHub would never end.
func TestTheCoverageCheckEndsWhereGitHubDoesNotAnswer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "APP", "App coverage", "acme/widgets")
	fake := newFakeGitHub(t)
	fake.installations = []fakeInstallation{{id: 1, account: "Acme", repos: []string{"Acme/Widgets"}}}
	limited, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan struct{})
	defer close(ended)
	fake.handle("POST /app/installations/1/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		<-ended
		http.Error(w, `{"message":"Service Unavailable"}`, http.StatusServiceUnavailable)
	})
	logs := &logtest.Buffer{}
	var coverage ProjectAppCoverage
	coverage.Check(limited, time.Now(), pool, fake.newTestClient(), slog.New(slog.NewJSONHandler(logs, nil)), "the check")
	if lines := coverageLines(t, logs, "the check did not read the repositories of an App installation"); len(lines) != 1 {
		t.Errorf("the check logged %v, want one line for the installation that it did not read", lines)
	}
}
