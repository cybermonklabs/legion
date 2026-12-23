package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// deliverySettingsCall is one request the command sent the copy's Dispatch.
type deliverySettingsCall struct{ method, path, authorization, body string }

// TestDeliverySettingsGivesACopyThatHoldsNoneAgentInfrasThroughTheRoute: loadgen delivery-settings
// reads the copy's settings as the token's bearer; a copy that holds settings a person wrote gets no
// write, and the record says the load test gave none; a copy that holds none (the route's null) gets
// one PUT of agent-infra's settings in the route's input shape, as the bearer, naming its session,
// and the record says they were given, and when; a later run on that record keeps it as it is and
// sends nothing, though the copy now holds settings; with no record, as on a new runner, settings
// the copy holds that the command's own session wrote get no write and are recorded as given; a
// refused PUT ends the command naming the answer's status and body, with no record written.
func TestDeliverySettingsGivesACopyThatHoldsNoneAgentInfrasThroughTheRoute(t *testing.T) {
	t.Parallel()
	const token = "replay-personal-token"
	const heldSettings = `{"deploy_repo":"cybermonklabs/legion","deploy_workflow_path":".github/workflows/release.yaml","population_authors":["alice"],"updated_by":{"kind":"user","id":"alice"}}`
	var mu sync.Mutex
	var calls []deliverySettingsCall
	held, putStatus, putBody := "null", http.StatusOK, "{}"
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, deliverySettingsCall{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(body)})
		switch {
		case r.URL.Path != deliverySettingsPath:
			w.WriteHeader(http.StatusTeapot)
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, held)
		case r.Method == http.MethodPut:
			w.WriteHeader(putStatus)
			_, _ = io.WriteString(w, putBody)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(dispatch.Close)
	copyHolds := func(settings string, status int, body string) {
		mu.Lock()
		defer mu.Unlock()
		held, putStatus, putBody = settings, status, body
	}
	sent := func() []deliverySettingsCall {
		mu.Lock()
		defer mu.Unlock()
		out := calls
		calls = nil
		return out
	}
	dir := t.TempDir()
	tokenFile := writeSecretFile(t, dir, "personal-token", []byte(token+"\n"))
	give := func(out string) error {
		return runDeliverySettings([]string{"-url", dispatch.URL, "-token-file", tokenFile, "-out", out})
	}
	record := func(path string) deliverySettingsRecord {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("delivery-settings wrote no record: %v", err)
		}
		var rec deliverySettingsRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			t.Fatalf("the record %s is not JSON: %v", b, err)
		}
		return rec
	}
	bearer := "Bearer " + token

	copyHolds(heldSettings, http.StatusOK, "{}")
	before := time.Now()
	ownOut := filepath.Join(dir, "own", "delivery-settings.json")
	if err := os.MkdirAll(filepath.Dir(ownOut), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := give(ownOut); err != nil {
		t.Fatalf("delivery-settings on a copy that holds settings: %v", err)
	}
	if got, want := sent(), []deliverySettingsCall{{http.MethodGet, deliverySettingsPath, bearer, ""}}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivery-settings on a copy that holds settings sent %+v, want only %+v", got, want)
	}
	if rec := record(ownOut); rec.Given || rec.At.Before(before) || rec.At.After(time.Now()) {
		t.Errorf("the record of a copy that holds settings is %+v, want given false at the run's time", rec)
	}

	copyHolds("null", http.StatusOK, "{}")
	out := filepath.Join(dir, "delivery-settings.json")
	before = time.Now()
	if err := give(out); err != nil {
		t.Fatalf("delivery-settings on a copy that holds none: %v", err)
	}
	got := sent()
	if len(got) != 2 || got[0] != (deliverySettingsCall{http.MethodGet, deliverySettingsPath, bearer, ""}) ||
		got[1].method != http.MethodPut || got[1].path != deliverySettingsPath || got[1].authorization != bearer {
		t.Fatalf("delivery-settings on a copy that holds none sent %+v, want a GET then one PUT of %s, each with the bearer", got, deliverySettingsPath)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(got[1].body), &body); err != nil {
		t.Fatalf("the PUT's body %q is not JSON: %v", got[1].body, err)
	}
	want := map[string]any{
		"deploy_repo": "theorem-labs/agent-infra", "deploy_workflow_path": ".github/workflows/envoy.yaml",
		"production_job_names": []any{"dispatch"}, "pr_checks_workflow_path": ".github/workflows/pull-request.yaml",
		"population_authors": []any{"legion-implementer[bot]", "sjawhar-agent[bot]", "theorem-labs-main-push[bot]", "legion-reviewer[bot]"},
		"actor":              map[string]any{"kind": "session", "id": "loadgen-delivery-settings"},
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("delivery-settings PUT %v, want agent-infra's settings in the route's input shape, %v", body, want)
	}
	if rec := record(out); !rec.Given || rec.At.Before(before) || rec.At.After(time.Now()) {
		t.Errorf("the record of a copy that was given settings is %+v, want given true at the PUT's time", rec)
	}

	kept, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	copyHolds(heldSettings, http.StatusOK, "{}")
	if err := give(out); err != nil {
		t.Fatalf("a second delivery-settings on the copy it gave settings: %v", err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("a second delivery-settings on a record that says given sent %+v, want nothing", got)
	}
	if again, err := os.ReadFile(out); err != nil || string(again) != string(kept) {
		t.Errorf("a second delivery-settings left the record %q (%v), want it kept as %q, which says the load test gave the settings", again, err, kept)
	}

	copyHolds(`{"deploy_repo":"theorem-labs/agent-infra","deploy_workflow_path":".github/workflows/envoy.yaml","population_authors":["legion-implementer[bot]"],`+
		`"updated_by":{"kind":"session","id":"loadgen-delivery-settings","owner":"replay"}}`, http.StatusOK, "{}")
	newRunnerOut := filepath.Join(dir, "new-runner", "delivery-settings.json")
	if err := os.MkdirAll(filepath.Dir(newRunnerOut), 0o755); err != nil {
		t.Fatal(err)
	}
	before = time.Now()
	if err := give(newRunnerOut); err != nil {
		t.Fatalf("delivery-settings with no record on a copy whose settings its own session wrote: %v", err)
	}
	if got, want := sent(), []deliverySettingsCall{{http.MethodGet, deliverySettingsPath, bearer, ""}}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivery-settings with no record on a copy whose settings its own session wrote sent %+v, want only %+v", got, want)
	}
	if rec := record(newRunnerOut); !rec.Given || rec.At.Before(before) || rec.At.After(time.Now()) {
		t.Errorf("the record, where none was, of a copy whose settings delivery-settings' own session wrote is %+v, want given true at the run's time", rec)
	}

	copyHolds("null", http.StatusConflict, `{"code":"DELIVERY_SETTINGS_ACCESS","error":"the GitHub App has no installation on theorem-labs"}`)
	refusedOut := filepath.Join(dir, "refused", "delivery-settings.json")
	if err := os.MkdirAll(filepath.Dir(refusedOut), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := give(refusedOut); err == nil || !strings.Contains(err.Error(), "409") || !strings.Contains(err.Error(), "DELIVERY_SETTINGS_ACCESS") ||
		!strings.Contains(err.Error(), "no installation on theorem-labs") {
		t.Errorf("a PUT the route refused ended delivery-settings with %v, want an error naming the 409 and its body", err)
	}
	if _, err := os.Stat(refusedOut); !os.IsNotExist(err) {
		t.Errorf("a refused PUT left a record at %s (%v), want none", refusedOut, err)
	}
	sent()

	notRecord := writeSecretFile(t, dir, "not-a-record.json", []byte("{}\n"))
	for _, bad := range [][]string{
		{"-url", dispatch.URL, "-token-file", tokenFile},
		{"-url", "dispatch", "-token-file", tokenFile, "-out", out},
		{"-url", dispatch.URL, "-token-file", filepath.Join(dir, "no-token"), "-out", out},
		{"-url", dispatch.URL, "-token-file", tokenFile, "-out", notRecord},
	} {
		if err := runDeliverySettings(bad); err == nil {
			t.Errorf("delivery-settings took %q", bad)
		}
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("refused flags still sent %+v, want nothing", got)
	}
}
