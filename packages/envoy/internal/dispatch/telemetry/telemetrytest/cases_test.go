package telemetrytest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSameCaseFollowsRunfilesSymlinksAndNoCopy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := func(name string) string {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	source, runfiles, copied, partial, empty := dir("source"), dir("runfiles"), dir("copied"), dir("partial"), dir("empty")
	for _, name := range []string{"01-publish.json", "rows.sql", "rows.want"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(source, name), filepath.Join(runfiles, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(copied, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		if name != "rows.want" {
			if err := os.Symlink(filepath.Join(source, name), filepath.Join(partial, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, row := range []struct {
		a, b string
		want bool
	}{
		{source, source, true},
		{source, runfiles, true},
		{runfiles, source, true},
		{source, copied, false},
		{source, partial, false},
		{empty, empty, false},
		{source, filepath.Join(root, "missing"), false},
	} {
		if got := SameCase(row.a, row.b); got != row.want {
			t.Errorf("SameCase(%s, %s) = %t, want %t", filepath.Base(row.a), filepath.Base(row.b), got, row.want)
		}
	}
}

func TestAGithubRatePublishIsTheMessageTheIntakePlanDefines(t *testing.T) {
	t.Parallel()
	payload := func(scopeKind, scopeID string) json.RawMessage {
		return json.RawMessage(`{"scope_kind": "` + scopeKind + `", "scope_id": "` + scopeID + `", "app_id": 5341305, "installation_id": 171974194,
			"account": "acme.widgets", "deployment": "dispatch", "project": "", "program": "dispatch", "process": "dispatch-6b9f7c-x2k4p/1",
			"process_started_at": "2026-12-18T09:58:00.123456789Z", "seq": 7, "read_at": "2026-12-18T10:06:30Z",
			"previous_read_at": "2026-12-18T10:05:30Z", "leaving": false, "windows": [],
			"callers": [{"caller": "api", "calls": [{"resource": "core", "status_class": "2xx", "count": 40}, {"resource": "core", "status_class": "304", "count": 2}, {"resource": "core", "status_class": "refused", "count": 5}]}, {"caller": "idle", "calls": []}],
			"holds_set": [{"hold_id": "installation:171974194@1797588012000"}]}`)
	}
	const started = "1797587880123456789"
	for _, row := range []struct {
		name                         string
		publish                      Publish
		subject, id, source, summary string
	}{
		{"installation", Publish{Route: "github-rate", Payload: payload("installation", "171974194")},
			"notifications.envoy.github_rate.acme_widgets._", "github-rate.dispatch.dispatch.dispatch-6b9f7c-x2k4p/1." + started + ".installation.171974194.7", "dispatch", "github rate dispatch installation 171974194 seq 7: 42 calls, 1 hold"},
		{"app", Publish{Route: "github-rate", Payload: payload("app", "5341305")},
			"notifications.envoy.github_rate._app.5341305", "github-rate.dispatch.dispatch.dispatch-6b9f7c-x2k4p/1." + started + ".app.5341305.7", "dispatch", "github rate dispatch app 5341305 seq 7: 42 calls, 1 hold"},
		{"none", Publish{Route: "github-rate", Payload: payload("none", "dispatch")},
			"notifications.envoy.github_rate._none.dispatch", "github-rate.dispatch.dispatch.dispatch-6b9f7c-x2k4p/1." + started + ".none.dispatch.7", "dispatch", "github rate dispatch none dispatch seq 7: 42 calls, 1 hold"},
		{"given", Publish{Route: "github-rate", Payload: payload("none", "dispatch"), Subject: "notifications.envoy.github_rate._none.other", ID: "github-rate.given", Source: "broker"},
			"notifications.envoy.github_rate._none.other", "github-rate.given", "broker", "github rate dispatch none dispatch seq 7: 42 calls, 1 hold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			first, err := row.publish.Messages()
			if err != nil {
				t.Fatal(err)
			}
			again, err := row.publish.Messages()
			if err != nil {
				t.Fatal(err)
			}
			if len(first) != 1 || len(again) != 1 {
				t.Fatalf("Messages() = %d and %d messages, want one each", len(first), len(again))
			}
			var got, second contracts.Envelope
			if err := json.Unmarshal(first[0].Data, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(again[0].Data, &second); err != nil {
				t.Fatal(err)
			}
			if first[0].Subject != row.subject || got.Topic != row.subject {
				t.Errorf("subject %q, topic %q; want %q", first[0].Subject, got.Topic, row.subject)
			}
			if got.SourceEventID != row.id || got.DedupeKey != row.id || got.Source != row.source || got.PayloadSummary != row.summary {
				t.Errorf("source_event_id %q, dedupe_key %q, source %q, summary %q; want the id %q, the id, %q and %q", got.SourceEventID, got.DedupeKey, got.Source, got.PayloadSummary, row.id, row.source, row.summary)
			}
			if want, _ := compact(row.publish.Payload); got.Payload != want {
				t.Errorf("payload %s, want the case's payload compact %s", got.Payload, want)
			}
			hex := regexp.MustCompile(`^[0-9a-f]{32}$`)
			if !hex.MatchString(got.EventID) || !hex.MatchString(got.TraceID) || got.EventID == second.EventID || second.SourceEventID != got.SourceEventID {
				t.Errorf("two builds carry event_id %q and %q (trace_id %q) and ids %q and %q; want a new event_id of 32 lowercase hex each, and one id", got.EventID, second.EventID, got.TraceID, got.SourceEventID, second.SourceEventID)
			}
		})
	}
	if _, err := (Publish{Route: "github-rate", Payload: json.RawMessage(`{"scope_kind": "installation", "account": "a", "program": "dispatch", "process_started_at": "1797587880"}`)}).Messages(); err == nil {
		t.Error("a publish whose process_started_at is no RFC 3339 time and that gives no id built a message, want an error asking for its id")
	}
	if _, err := (Publish{Route: "github-rate", Payload: payload("user", "1")}).Messages(); err == nil {
		t.Error("a publish of scope_kind user built a message, want an error: that scope has no subject")
	}
	odd := json.RawMessage(strings.Replace(string(payload("installation", "171974194")), `"count": 40`, `"count": "40"`, 1))
	messages, err := (Publish{Route: "github-rate", Payload: odd}).Messages()
	if err != nil || len(messages) != 1 {
		t.Fatalf("a publish with a count that is no number built %d messages, %v; want one", len(messages), err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(messages[0].Data, &item); err != nil {
		t.Fatal(err)
	}
	if want := "github rate dispatch installation 171974194 seq 7: 2 calls, 1 hold"; item.PayloadSummary != want {
		t.Errorf("the summary of a publish with a count that is no number is %q, want %q", item.PayloadSummary, want)
	}
}

func TestAPrebuiltStoreRefusesAnOverlappingLease(t *testing.T) {
	if !prebuiltStore.lease.TryLock() {
		t.Fatal("the prebuilt fixture is already leased")
	}
	defer prebuiltStore.lease.Unlock()
	for _, row := range []struct {
		name  string
		start func(testing.TB, Options) *Store
	}{
		{"direct", Start},
		{"shared", new(SharedStore).Start},
	} {
		t.Run(row.name, func(t *testing.T) {
			failed := make(chan string, 1)
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				row.start(storeLeaseTB{T: t, failed: failed}, Options{
					ClickHouseURL: "http://127.0.0.1:1",
					NATSURL:       "nats://127.0.0.1:1",
					prebuilt:      true,
				})
				t.Error("an overlapping lease returned a store")
			}()
			message := testwait.Receive(t, "the overlapping store lease's refusal", failed)
			testwait.Receive(t, "the refused store startup to return", returned)
			if !strings.Contains(message, "prebuilt event store is already in use") {
				t.Fatalf("the lease did not refuse before reaching its servers: %s", message)
			}
		})
	}
}

type storeLeaseTB struct {
	*testing.T
	failed chan<- string
}

func (t storeLeaseTB) Fatal(args ...any) {
	t.failed <- fmt.Sprint(args...)
	runtime.Goexit()
}

func (t storeLeaseTB) Fatalf(format string, args ...any) {
	t.failed <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}
