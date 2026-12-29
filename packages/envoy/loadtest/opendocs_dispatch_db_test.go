package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOpenDocsMarkersPassOnARealDispatchBehindTwoURLs(t *testing.T) {
	database := storetest.Open(t)
	const agentToken = "open-docs-markers-fixture-agent"
	tokens, err := auth.ParseSharedAgentTokens(agentToken)
	if err != nil {
		t.Fatal(err)
	}
	people := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("open-docs-markers-signing-key"), nil)}
	mux := http.NewServeMux()
	var sockets [2]atomic.Int32
	var urls [2]string
	for i := range urls {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/ws/doc/") {
				sockets[i].Add(1)
			}
			mux.ServeHTTP(w, r)
		}))
		if err := server.Listener.Close(); err != nil {
			t.Fatal(err)
		}
		server.Listener = listener
		server.Start()
		t.Cleanup(server.Close)
		urls[i] = server.URL
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: people, Origins: text.ServerOrigins(urls[0], nil, nil), TestHooks: true})
	shutdownCtx := testwait.Context(t)
	t.Cleanup(func() {
		if err := docstest.Shutdown(t, shutdownCtx, documents); err != nil {
			t.Errorf("shut down Dispatch document service: %v", err)
		}
	})
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{
		Store: database, Docs: documents, Events: broker, ServerURL: urls[0], Identity: people, AgentTokens: tokens, TestHooksEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dispatchapi.Register(mux, t.Context(), deps).Wait)

	const project = "MARK"
	writer := askSeedWriter{api: newAPI(urls[0], agentToken, 1)}
	t.Cleanup(writer.api.client.CloseIdleConnections)
	if err := writer.request(t.Context(), "POST", "/api/v1/projects", who{person: seedPerson}, map[string]any{"key": project, "name": "Markers"}, nil); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mix := filepath.Join(dir, "mix.json")
	writeFixtureJSON(t, mix, map[string]any{
		"peak": map[string]any{"documents": 2, "sockets": 3},
		"rows": []map[string]any{{"bytes": 900, "sockets": 2}, {"bytes": 0, "sockets": 1}},
	})
	out := filepath.Join(dir, "run")
	var driveLog bytes.Buffer
	drive := openDocsDriveDeps{stdout: &driveLog, stderr: t.Output(), lookup: func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }}
	if err := openDocsDriveRunWith(t.Context(), []string{
		"-url", urls[0], "-url", urls[1], "-markers", "-multiple", "1", "-mix", mix, "-project", project,
		"-token-file", credentialFileAt(t, "dispatch-token", agentToken), "-warmup", "0", "-duration", "2s", "-updates-per-minute", "600", "-out", out,
	}, drive); err != nil {
		t.Fatal(err)
	}
	for i := range sockets {
		if sockets[i].Load() == 0 {
			t.Errorf("-url %d of 2 got no socket", i+1)
		}
	}
	var report openDocsReport
	if err := readJSONFile(filepath.Join(out, "open-docs.json"), &report); err != nil {
		t.Fatal(err)
	}
	if report.AwarenessSent < 3+report.Updates.Sent {
		t.Errorf("awareness writes %d, want at least three synced sockets and %d edits", report.AwarenessSent, report.Updates.Sent)
	}
	if report.AwarenessReceived == 0 {
		t.Fatal("no browser socket received awareness from Dispatch")
	}
	started, err := openDocsReportTime(out, "started", report.Started)
	if err != nil {
		t.Fatal(err)
	}
	window := "open-docs: measured from=" + *openDocsStamp(started) + " to=" + *openDocsStamp(started.Add(2 * time.Second))
	if !strings.Contains(driveLog.String(), window) {
		t.Errorf("drive log has no measured window %q: %s", window, driveLog.String())
	}
	var markers openDocsMarkersFile
	if err := readJSONFile(filepath.Join(out, "markers.json"), &markers); err != nil {
		t.Fatal(err)
	}
	if len(markers.Documents) != 2 {
		t.Fatalf("markers of %d documents, want 2", len(markers.Documents))
	}
	for _, doc := range markers.Documents {
		if len(doc.Acknowledged) == 0 {
			t.Errorf("document %s has no acknowledged edit", doc.ID)
		}
	}
	if t.Failed() {
		return
	}

	recount := func(dir string) error {
		return openDocsDriveRunWith(t.Context(), []string{"-recount", dir}, drive)
	}
	if err := recount(out); err != nil {
		t.Fatalf("recount the run: %v", err)
	}
	lost := markerTag(markers.Nonce, markers.Documents[0].Acknowledged[0])
	stored := filepath.Join(out, "stored-text.jsonl")
	b, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, bytes.Replace(b, []byte(lost), nil, 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := recount(out); err == nil || !strings.Contains(err.Error(), lost) {
		t.Errorf("the recount without %s said %v, want it to name the lost edit", lost, err)
	}
}
