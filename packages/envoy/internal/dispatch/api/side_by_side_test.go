package api

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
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

// sideBySideSettle waits until the server's detached work has ended, its outbox has published what
// it can and its documents have settled.
func sideBySideSettle(t *testing.T, served *server, database *store.Store) {
	t.Helper()
	awaitBackgroundWrites(t, served)
	awaitRelayAndOutboxIdle(t, database)
	awaitSettledDocuments(t, database)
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
	armSideBySidePauses(t, handler, entry.World.Armed)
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
