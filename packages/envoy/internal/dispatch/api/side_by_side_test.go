package api

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var (
	sideBySideList = flag.String(sidebyside.ListFlag, "",
		"write every mount, and whether a drive holds a request for it, to this file, for cmd/dispatch-side-by-side")
	sideBySideRecord = flag.String(sidebyside.RecordFlag, "",
		"record the drives' requests of the mounts this directory's selection names, then serve their worlds' fakes until standard input closes, for cmd/dispatch-side-by-side")
	sideBySideServe = flag.String(sidebyside.ServeFlag, "",
		"serve the worlds this file names on the databases it names until standard input closes, for cmd/dispatch-side-by-side")
)

// TestSideBySideList writes, with -side-by-side-list, each mount of the server (callerMounts) and
// whether callerRequests holds a request for it.
//
//nolint:paralleltest // it reads a flag, and runs alone in the side-by-side run's process
func TestSideBySideList(t *testing.T) {
	if *sideBySideList == "" {
		t.Skip("the side-by-side run's list mode runs only with -" + sidebyside.ListFlag)
	}
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
	list := sidebyside.List{Form: sidebyside.Form}
	for _, mount := range mounts {
		list.Mounts = append(list.Mounts, sidebyside.Mount{
			Method: mount.method, Pattern: mount.pattern, Hook: mount.hook, Writes: mount.writes(), Socket: mount.socket,
			Driven: requests[mount.name()] != nil,
		})
	}
	writeSideBySide(t, *sideBySideList, list)
}

// TestSideBySideRecord records, with -side-by-side-record, the requests of the drives for the
// mounts the run selected: on the capture's worlds (one of the reads and one of the writes for each
// of callerServers), each mount on each server that sends it (callerServer.sends), as each kind of
// caller (capturedCallers). It runs each request's builder, every setup write it makes included,
// before the run sends anything, so that the world's database after the last builder and its
// settle is the seed; a mount that writes gets a request built afresh for each caller, so that no
// caller's write leaves a later caller's target spent. It then writes the record and serves the
// worlds' fakes, which the served worlds call, until standard input closes.
//
//nolint:paralleltest // it reads a flag, and runs alone in the side-by-side run's process
func TestSideBySideRecord(t *testing.T) {
	if *sideBySideRecord == "" {
		t.Skip("the side-by-side run's record mode runs only with -" + sidebyside.RecordFlag)
	}
	dir := *sideBySideRecord
	var selection sidebyside.Selection
	readSideBySide(t, filepath.Join(dir, sidebyside.SelectionFile), &selection)
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
	service, iap := newServiceTokenIssuer(t), newCallerIAP(t)
	file, err := os.Create(filepath.Join(dir, sidebyside.RequestsFile))
	if err != nil {
		t.Fatalf("create the requests file: %v", err)
	}
	written := bufio.NewWriter(file)
	lines := json.NewEncoder(written)
	record := sidebyside.Record{Form: sidebyside.Form}
	for _, server := range callerServers {
		for _, reads := range []bool{true, false} {
			var sent []callerMount
			for _, mount := range mounts {
				if slices.Contains(selection.Mounts, mount.name()) && server.sends(mount) && (mount.method == http.MethodGet) == reads {
					sent = append(sent, mount)
				}
			}
			if len(sent) == 0 {
				continue
			}
			name := "writes, " + server.String()
			var world *callerWorld
			if reads {
				name = "reads, " + server.String()
				world = newCallerReads(t, server, service, iap)
			} else {
				world = newCallerWrites(t, server, service, iap)
			}
			for _, mount := range sent {
				var built []sidebyside.Request
				if !t.Run(name+": "+mount.name(), func(t *testing.T) {
					built = sideBySideRequests(t, world, name, mount, requests[mount.name()])
				}) {
					record.Unbuilt = append(record.Unbuilt, sidebyside.Unbuilt{World: name, Mount: mount.name(),
						Reason: "its drive failed to build its request: the recorder's log names the failure"})
					continue
				}
				for _, request := range built {
					if err := lines.Encode(request); err != nil {
						t.Fatalf("write a request: %v", err)
					}
				}
			}
			sideBySideSettle(t, world.served, world.database)
			record.Worlds = append(record.Worlds, world.sideBySide(t, name, server, !reads))
		}
	}
	if err := written.Flush(); err != nil {
		t.Fatalf("write the requests file: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close the requests file: %v", err)
	}
	writeSideBySide(t, filepath.Join(dir, sidebyside.RecordFile), record)
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Errorf("read standard input to its end: %v", err)
	}
}

func sideBySideRequests(t *testing.T, w *callerWorld, world string, mount callerMount, request callerRequest) []sidebyside.Request {
	t.Helper()
	build := request(t, w, mount)
	var made []sidebyside.Request
	var built callerBuilt
	for _, kind := range capturedCallers {
		if kind.only != nil && !slices.Contains(kind.only, mount.name()) {
			continue
		}
		if made == nil || mount.writes() {
			built = build(t)
		} else {
			built.send = built.send.rekeyed()
		}
		selected, _ := w.forCaller(t, mount, kind)
		signIn := ""
		if selected != w {
			signIn = sidebyside.SignInCookie
			if kind.id == "iap" {
				signIn = sidebyside.SignInIAP
			}
		}
		made = append(made, sideBySideRequestOf(t, world, mount, kind.id, signIn, kind.present(t, selected, built.send, built.target)))
	}
	return made
}

func sideBySideRequestOf(t *testing.T, world string, mount callerMount, caller, signIn string, request *http.Request) sidebyside.Request {
	t.Helper()
	var body []byte
	if request.Body != nil {
		read, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("read the body of %s %s: %v", request.Method, request.URL, err)
		}
		body = read
	}
	header := request.Header.Clone()
	dpop := strings.HasPrefix(header.Get("Authorization"), "DPoP ") && header.Get("DPoP") != ""
	if dpop {
		header.Del("DPoP")
	}
	return sidebyside.Request{
		World: world, Mount: mount.name(), Caller: caller, Server: signIn, Method: request.Method, Target: request.URL.RequestURI(),
		Host: request.Host, Header: header, Body: body, Writes: mount.writes(), Socket: mount.socket, DPoP: dpop,
	}
}

// sideBySideSettle waits until the server's detached work has ended, its outbox has published what
// it can and its documents have settled.
func sideBySideSettle(t *testing.T, served *server, database *store.Store) {
	t.Helper()
	awaitBackgroundWrites(t, served)
	awaitRelayAndOutboxIdle(t, database)
	awaitSettledDocuments(t, database)
}

func (w *callerWorld) sideBySide(t *testing.T, name string, server callerServer, writes bool) sidebyside.World {
	t.Helper()
	encoded, err := json.Marshal(w.fakes)
	if err != nil {
		t.Fatalf("encode the fakes of %s: %v", name, err)
	}
	var fakes map[string]string
	if err := json.Unmarshal(encoded, &fakes); err != nil {
		t.Fatalf("decode the fakes of %s: %v", name, err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(w.key.key)
	if err != nil {
		t.Fatalf("encode the broker caller's key of %s: %v", name, err)
	}
	return sidebyside.World{
		Name: name, Writes: writes, Hooks: server.hooks, IssueCreateScope: server.issueCreateScope, Public: server.public,
		Database: w.database.Pool.Config().ConnConfig.Database, Fakes: fakes, AppKey: w.appKey,
		DPoPKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})), Origin: testServerURL,
	}
}

// sideBySideServed is a world as the serve mode serves it: its server, the outbox relay beside it
// and the publishers both write to.
type sideBySideServed struct {
	served   *server
	database *store.Store
	outbox   *recordingOutboxPublisher
	agents   *AgentPublishRecorder
	read     struct{ outbox, agents int }
}

// TestSideBySideServe serves, with -side-by-side-serve, each world its file names: it migrates the
// world's database with this build's migrations, builds the world's server with the world's options
// (callerReadsOptions, callerWritesOptions) on the recorder's fakes, with the two sign-in servers
// forCaller gives the going-run review routes, and an outbox relay beside it whose publisher it
// reads. Each request reaches the server from the address the recorder's did (brokerTestAddress).
// A control server settles a world (sideBySideSettle) and answers what it published since the last
// read, until standard input closes.
//
//nolint:paralleltest // it reads a flag, and runs alone in the side-by-side run's process
func TestSideBySideServe(t *testing.T) {
	if *sideBySideServe == "" {
		t.Skip("the side-by-side run's serve mode runs only with -" + sidebyside.ServeFlag)
	}
	var serve sidebyside.Serve
	readSideBySide(t, *sideBySideServe, &serve)
	ready := sidebyside.Ready{Form: sidebyside.Form, Worlds: map[string]map[string]string{}}
	worlds := map[string]*sideBySideServed{}
	for _, entry := range serve.Worlds {
		world, urls := serveSideBySideWorld(t, entry)
		worlds[entry.World.Name], ready.Worlds[entry.World.Name] = world, urls
	}
	type job struct {
		world  *sideBySideServed
		settle bool
		done   chan sidebyside.Published
	}
	jobs := make(chan job)
	ended := make(chan struct{})
	defer close(ended)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		world := worlds[r.URL.Query().Get("world")]
		if world == nil {
			http.Error(w, "no world of that name", http.StatusNotFound)
			return
		}
		work := job{world: world, settle: r.Method == http.MethodPost && r.URL.Path == "/settle", done: make(chan sidebyside.Published, 1)}
		if !work.settle && (r.Method != http.MethodGet || r.URL.Path != "/published") {
			http.Error(w, "POST /settle or GET /published", http.StatusNotFound)
			return
		}
		select {
		case jobs <- work:
		case <-ended:
			http.Error(w, "the serve mode has ended", http.StatusServiceUnavailable)
			return
		}
		select {
		case published := <-work.done:
			WriteJSON(w, http.StatusOK, published)
		case <-ended:
			http.Error(w, "the serve mode ended before the work did", http.StatusServiceUnavailable)
		}
	}))
	testcleanup.Add(t, control.Close)
	ready.Control = control.URL
	writeSideBySide(t, serve.Ready, ready)
	stdin := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(stdin)
	}()
	for {
		select {
		case work := <-jobs:
			if work.settle {
				sideBySideSettle(t, work.world.served, work.world.database)
				work.done <- sidebyside.Published{}
				continue
			}
			work.done <- work.world.published(t)
		case <-stdin:
			return
		}
	}
}

func serveSideBySideWorld(t *testing.T, entry sidebyside.ServeWorld) (*sideBySideServed, map[string]string) {
	t.Helper()
	ctx := context.Background()
	opened, err := store.Open(ctx, entry.DatabaseURL)
	if err != nil {
		t.Fatalf("open the database of %s: %v", entry.World.Name, err)
	}
	testcleanup.Add(t, opened.Pool.Close)
	database := storetest.WithTestDeadline(t, opened)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the database of %s: %v", entry.World.Name, err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes of %s: %v", entry.World.Name, err)
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		t.Fatalf("drop the retired indexes of %s: %v", entry.World.Name, err)
	}
	encoded, err := json.Marshal(entry.World.Fakes)
	if err != nil {
		t.Fatalf("encode the fakes of %s: %v", entry.World.Name, err)
	}
	var fakes callerFakes
	if err := json.Unmarshal(encoded, &fakes); err != nil {
		t.Fatalf("decode the fakes of %s: %v", entry.World.Name, err)
	}
	setting := callerServer{hooks: entry.World.Hooks, issueCreateScope: entry.World.IssueCreateScope, public: entry.World.Public}
	var options testServerOptions
	if entry.World.Writes {
		options = callerWritesOptions(t, setting, fakes, database, entry.World.AppKey)
	} else {
		fakes.Envoy = callerReadsListener(t)
		options = callerReadsOptions(t, setting, fakes, database, entry.World.AppKey)
	}
	world := &sideBySideServed{outbox: &recordingOutboxPublisher{}, agents: NewAgentPublishRecorder()}
	options.agentPublisher = world.agents
	handler, served, deps, registered := newRegisteredTestServer(t, options)
	if setting.hooks {
		callerHookedDocuments(t, registered, &deps, served)
	}
	world.served, world.database = registered, served
	runRelayBesideUntil(registered, world.outbox, cleanupsOf(t))
	for _, quiet := range quietServersOn(served.Pool.Config().ConnConfig.Database) {
		if quiet.served == registered {
			quiet.relaying.Store(true)
		}
	}
	urls := map[string]string{"": sideBySideListen(t, handler)}
	identities := deps.Identity.(*callerIdentity)
	for name, signIn := range map[string]identity.Identity{sidebyside.SignInCookie: identities.cookie, sidebyside.SignInIAP: identities.iap} {
		signedDeps := registered.deps
		signedDeps.Identity = signIn
		mux := http.NewServeMux()
		signedServer := register(mux, registered.lifetime, signedDeps)
		testcleanup.Add(t, func() { waitBackgroundOf(t, signedServer) })
		urls[name] = sideBySideListen(t, mux)
	}
	return world, urls
}

func sideBySideListen(t *testing.T, handler http.Handler) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = brokerTestAddress
		handler.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

func (world *sideBySideServed) published(t *testing.T) sidebyside.Published {
	t.Helper()
	world.outbox.mu.Lock()
	outbox := slices.Clone(world.outbox.items[world.read.outbox:])
	world.read.outbox = len(world.outbox.items)
	world.outbox.mu.Unlock()
	agents := world.agents.Published()
	agents, world.read.agents = agents[world.read.agents:], len(agents)
	return sidebyside.Published{Outbox: sideBySideEnvelopes(t, outbox), Agents: sideBySideEnvelopes(t, agents)}
}

func sideBySideEnvelopes(t *testing.T, envelopes []contracts.Envelope) []json.RawMessage {
	t.Helper()
	encoded := make([]json.RawMessage, 0, len(envelopes))
	for _, envelope := range envelopes {
		line, err := json.Marshal(envelope)
		if err != nil {
			t.Fatalf("encode a published envelope: %v", err)
		}
		encoded = append(encoded, line)
	}
	return encoded
}

func readSideBySide(t *testing.T, path string, into any) {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(text, into); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if form := (struct {
		Form int `json:"form"`
	}{}); json.Unmarshal(text, &form) != nil || form.Form != sidebyside.Form {
		t.Fatalf("%s is of form %d, and this build reads form %d", path, form.Form, sidebyside.Form)
	}
}

func writeSideBySide(t *testing.T, path string, value any) {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	partial := path + ".partial"
	if err := os.WriteFile(partial, encoded, 0o600); err != nil {
		t.Fatalf("write %s: %v", partial, err)
	}
	if err := os.Rename(partial, path); err != nil {
		t.Fatalf("move %s into place: %v", path, err)
	}
}
