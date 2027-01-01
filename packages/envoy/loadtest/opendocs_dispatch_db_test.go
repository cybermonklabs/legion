package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	dispatchapi "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestOpenDocsMarkersPassOnARealDispatchBehindTwoURLs(t *testing.T) {
	database := storetest.Open(t)
	const agentToken = "open-docs-markers-fixture-agent"
	tokens, err := auth.ParseSharedAgentTokens(agentToken)
	if err != nil {
		t.Fatal(err)
	}
	people := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("open-docs-markers-signing-key"), nil)}
	var muxes [2]*http.ServeMux
	var services [2]*docs.Service
	var sockets [2]atomic.Int32
	var urls [2]string
	for i := range urls {
		muxes[i] = http.NewServeMux()
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/ws/doc/") {
				sockets[i].Add(1)
				w = docs.WithUpgradeHeader(w, r, docs.ProcessHeader, services[i].ProcessID())
			}
			muxes[i].ServeHTTP(w, r)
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
	seal, err := envoybus.NewRoomSeal(auth.SingleSigningKey("open-docs-fixture").Derive(roombus.KeysInfo))
	if err != nil {
		t.Fatal(err)
	}
	for i := range services {
		processStore := database
		if i > 0 {
			processStore = storetest.SecondProcess(t, database)
		}
		documents := docs.New(docs.Deps{Store: processStore, Events: broker, Identity: people,
			Origins: text.ServerOrigins(urls[0], nil, nil), Rooms: roombus.Unreachable(), RoomSeal: seal})
		services[i] = documents
		shutdownCtx := testwait.Context(t)
		t.Cleanup(func() {
			if err := docstest.Shutdown(t, shutdownCtx, documents); err != nil {
				t.Errorf("shut down Dispatch document service: %v", err)
			}
		})
		hub := &pglisten.Hub{Owner: "open-docs fixture", Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return processStore.Pool.Dedicated(ctx, store.ListenerApplicationPrefix+documents.ProcessID())
		}}
		connected := make(chan struct{}, 1)
		hub.OnConnected(func() {
			select {
			case connected <- struct{}{}:
			default:
			}
		})
		run := documents.RegisterRoomSync(hub)
		ctx, stop := context.WithCancel(context.Background())
		var running sync.WaitGroup
		running.Add(2)
		go func() {
			defer running.Done()
			hub.Run(ctx)
		}()
		go func() {
			defer running.Done()
			run(ctx)
		}()
		t.Cleanup(func() {
			stop()
			testwait.Returns(t, "both room sync loops to stop", running.Wait)
		})
		testwait.Receive(t, "the process to listen for PostgreSQL awareness", connected)
		deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{
			Store: processStore, Docs: documents, Events: broker, ServerURL: urls[0], Identity: people, AgentTokens: tokens,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(dispatchapi.Register(muxes[i], t.Context(), deps).Wait)
	}
	if services[0].ProcessID() == services[1].ProcessID() {
		t.Fatal("both URLs share a document process")
	}

	if _, err := database.Pool.Exec(t.Context(), `
		insert into server_processes (instance, signing_keys, schema_version, schema_creatable, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', $1, $1, $2, now() + interval '1 hour')`, pmdoc.SchemaVersion()-1, store.OwnerLockProtocol); err != nil {
		t.Fatalf("add a live process of the build before this one: %v", err)
	}
	databaseURL := credentialFileAt(t, "database-url", database.Pool.Config().ConnString())
	const project = "MARK"
	writer := askSeedWriter{api: newAPI(urls[0], agentToken, 1)}
	t.Cleanup(writer.api.client.CloseIdleConnections)
	if err := writer.request(t.Context(), "POST", "/api/v2/projects", who{person: seedPerson}, map[string]any{"key": project, "name": "Markers"}, nil); err != nil {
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
	driveCtx, stopDrive := context.WithTimeout(t.Context(), 30*time.Second)
	defer stopDrive()
	if err := openDocsDriveRunWith(driveCtx, []string{
		"-url", urls[0], "-url", urls[1], "-markers", "-multiple", "1", "-mix", mix, "-project", project,
		"-token-file", credentialFileAt(t, "dispatch-token", agentToken), "-pg-file", databaseURL, "-warmup", "0", "-duration", "2s", "-updates-per-minute", "600", "-out", out,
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
	for _, socket := range report.Sockets {
		if socket.Process != services[0].ProcessID() && socket.Process != services[1].ProcessID() {
			t.Fatalf("socket has no fixture process pin: %+v", socket)
		}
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
		live := map[string]bool{}
		for _, c := range doc.Copies {
			if c.live() {
				live[c.Process] = true
			}
		}
		if len(doc.Serving) == 0 || len(live) != len(doc.Serving) {
			t.Errorf("document %s has live copies of %d processes, and %v served it", doc.ID, len(live), doc.Serving)
		}
	}
	doc := markers.Documents[0].ID
	var peers [2]*docstest.Peer
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	for i := range peers {
		state := crdt.New()
		header := http.Header{"X-Dispatch-User": []string{"opendocs-0-0"}}
		peers[i] = docstest.Dial(t, strings.Replace(urls[i], "http://", "ws://", 1)+"/ws/doc/"+doc+"?"+schemapage.QueryTyping(), header, doc, state)
		if scope, err := peers[i].Authenticate(schema, 5*time.Second); err != nil || scope != "read-write" {
			t.Fatalf("awareness peer %d granted %q (%v), want read-write", i, scope, err)
		}
		if got := peers[i].UpgradeHeader.Get("X-Dispatch-Process"); got != services[i].ProcessID() {
			t.Fatalf("awareness receiver %d pinned to %q, want %q", i, got, services[i].ProcessID())
		}
	}
	for i, sender := range peers {
		client := uint64(sender.Doc.ClientID())
		want := `{"user":{"name":"cross-process"},"cursor":{"edit":1}}`
		if err := sender.SetAwareness(client, json.RawMessage(want)); err != nil {
			t.Fatal(err)
		}
		receiver := peers[1-i]
		if err := receiver.WaitForAwareness(5*time.Second, func(states map[uint64]json.RawMessage) bool {
			var state struct {
				User   struct{ Name string }
				Cursor struct{ Edit int }
			}
			return json.Unmarshal(states[client], &state) == nil && state.User.Name == "cross-process" && state.Cursor.Edit == 1
		}); err != nil {
			t.Fatalf("the other process's socket received no sender awareness: %v", err)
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
