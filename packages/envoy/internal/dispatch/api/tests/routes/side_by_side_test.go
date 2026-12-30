//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sideBySideWorld is a world the recorder can build: one of the reads and one of the writes for each
// of callerServers, or a part of one that sends its share of the routes (share).
type sideBySideWorld struct {
	server      callerServer
	reads       bool
	part, parts int
}

func (w sideBySideWorld) String() string {
	name := "writes, " + w.server.String()
	if w.reads {
		name = "reads, " + w.server.String()
	}
	if w.parts > 1 {
		name += fmt.Sprintf(", part %d of %d", w.part+1, w.parts)
	}
	return name
}

// share answers the routes the world sends of those its server's worlds send together: a world's
// requests go one after the other, so the worlds that send the most are parted, and the parts run
// side by side.
func share[T any](w sideBySideWorld, routes []T) []T {
	if w.parts < 2 {
		return routes
	}
	var dealt []T
	for at := w.part; at < len(routes); at += w.parts {
		dealt = append(dealt, routes[at])
	}
	return dealt
}

// shareSteps is the world's share of the routes that sideBySideSteps answers steps of, or steps not sent.
func shareSteps(w sideBySideWorld, steps map[string][]testserver.TourStep, unsent []sidebyside.Unbuilt) (map[string][]testserver.TourStep, []sidebyside.Unbuilt) {
	routes := slices.Collect(maps.Keys(steps))
	for _, step := range unsent {
		routes = append(routes, step.Mount)
	}
	slices.Sort(routes)
	dealt := share(w, slices.Compact(routes))
	maps.DeleteFunc(steps, func(route string, _ []testserver.TourStep) bool { return !slices.Contains(dealt, route) })
	return steps, slices.DeleteFunc(unsent, func(step sidebyside.Unbuilt) bool { return !slices.Contains(dealt, step.Mount) })
}

// sideBySideParts is how many worlds the routes of a setting are dealt to: one for each it does not
// name.
var sideBySideParts = map[sideBySideWorld]int{
	{}:                                   4,
	{server: callerServer{public: true}}: 4,
}

// tours is whether the world runs the steps of the v2 tour: the writes world of the default server,
// whose projects are private, and the one whose projects are public. A step whose session no project
// holds is served on the second alone, since a caller sees such a session only where no project is
// private (access.SessionClause).
func (w sideBySideWorld) tours() bool {
	return !w.reads && !w.server.hooks && !w.server.issueCreateScope
}

func sideBySideWorlds() []sideBySideWorld {
	var worlds []sideBySideWorld
	for _, server := range callerServers {
		for _, world := range []sideBySideWorld{{server: server, reads: true}, {server: server}} {
			parts := sideBySideParts[world]
			if parts == 0 {
				worlds = append(worlds, world)
			}
			for part := range parts {
				world.part, world.parts = part, parts
				worlds = append(worlds, world)
			}
		}
	}
	return worlds
}

// TestSideBySideList writes, with -side-by-side-list, each mount of the server (callerMounts) and
// whether callerRequests holds a request for it, and each world.
//
//nolint:paralleltest // it reads a flag, and runs alone in the side-by-side run's process
func TestSideBySideList(t *testing.T) {
	if *apitest.SideBySideList == "" {
		t.Skip("the side-by-side run's list mode runs only with -" + sidebyside.ListFlag)
	}
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
	list := sidebyside.List{Form: sidebyside.Form}
	for _, mount := range mounts {
		list.Mounts = append(list.Mounts, sidebyside.Mount{
			Method: mount.method, Pattern: mount.pattern, Hook: mount.hook, Writes: mount.Writes(), Socket: mount.socket,
			Driven: requests[mount.Name()] != nil, Refusals: sideBySideRefusals(mount), Optional: sideBySideOptional(mount),
		})
	}
	for _, world := range sideBySideWorlds() {
		list.Worlds = append(list.Worlds, world.String())
	}
	for _, step := range testserver.WrittenSteps() {
		list.Steps = append(list.Steps, sidebyside.Step{Mount: step.Route(), Name: step.Name, File: step.File})
	}
	writeSideBySide(t, *apitest.SideBySideList, list)
}

// sideBySideSettle waits until the server's detached work has ended, its outbox has published what
// it can and its documents have settled, and fills search_items with what the writes queued, as the
// search items worker of a deployed server does.
//
// It answers the documents it had to resume (resumeSideBySideSettlements).
func sideBySideSettle(t *testing.T, served *api.ServerForTest, database *store.Store) []string {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	testserver.AwaitRelayAndOutboxIdle(t, database)
	resumed := resumeSideBySideSettlements(t, served, database)
	testserver.AwaitSettledDocuments(t, database)
	// A document's settlement writes events of its own, after the outbox was found idle.
	testserver.AwaitRelayAndOutboxIdle(t, database)
	apitest.DrainSearchItems(t, context.Background(), database)
	return resumed
}

// resumeSideBySideSettlements arms the settlement of each document that still owes one once the server's
// other work has ended, and answers those documents. Nobody has such a document open, as after a rebuild
// from given Markdown, so the deployed server settles it in its resumption pass
// (docs.RunSettlementResumption), which no world runs. A server that forgot to begin a settlement leaves
// its document so too: the run holds the two sides to have resumed the same ones.
func resumeSideBySideSettlements(t *testing.T, served *api.ServerForTest, database *store.Store) []string {
	t.Helper()
	owed := func() []string {
		rows, err := database.Pool.Query(context.Background(), `select artifact_id::text from doc_settlements_pending order by marked_at, artifact_id`)
		if err != nil {
			t.Fatalf("list the documents that owe their settlement: %v", err)
		}
		documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the documents that owe their settlement: %v", err)
		}
		return documents
	}
	if len(owed()) == 0 {
		return nil
	}
	testserver.AwaitQuietDatabase(t, database, false)
	left := owed()
	if len(left) == 0 {
		return nil
	}
	// A world with test hooks runs a second document service, which no request writes through.
	if err := testserver.RoutedDocuments(t, served).ResumeOwedSettlementsForTest(testwait.Context(t), 0); err != nil {
		t.Fatalf("resume the settlements still owed: %v", err)
	}
	return left
}

// sideBySideServed is a world as the serve mode serves it: its server, the fakes that hold what a
// drive sets in them, the outbox relay beside the server and the publishers both write to, and the
// source of the ids the process makes.
type sideBySideServed struct {
	testserver.WorldParts
	handler  http.Handler
	database *store.Store
	outbox   *apitest.RecordingOutboxPublisher
	agents   *api.AgentPublishRecorder
	read     struct{ outbox, agents int }
	resumed  []string
	urls     map[string]string
	ids      *sidebyside.LineIDs
	tags     *sideBySideQuestionMaps
}

// TestSideBySideServe serves, with -side-by-side-serve, the world its file names: it migrates the
// world's database with this build's migrations, builds the world's server with the world's options
// (callerReadsOptions, callerWritesOptions) on the recorder's fakes, but for a listener and a secrets
// broker of its own, with the two sign-in servers forCaller gives the going-run review routes, and an
// outbox relay beside it whose publisher it reads. Each request reaches the server from the address
// the recorder's did (brokerTestAddress). A control server settles the world (sideBySideSettle), sets
// what a drive set outside a request and the database (worldParts.set), answers what the world
// published since the last read, and returns captured question-map ETag associated data on
// POST /question-map-tag, until standard input closes.
//
//nolint:paralleltest // it reads a flag, and runs alone in the side-by-side run's process
func TestSideBySideServe(t *testing.T) {
	if *apitest.SideBySideServe == "" {
		t.Skip("the side-by-side run's serve mode runs only with -" + sidebyside.ServeFlag)
	}
	var serve sidebyside.Serve
	readSideBySide(t, *apitest.SideBySideServe, &serve)
	serverLog, err := os.Create(serve.ServerLog)
	if err != nil {
		t.Fatalf("create the server log: %v", err)
	}
	testcleanup.Add(t, func() { _ = serverLog.Close() })
	opened, err := store.Open(context.Background(), serve.DatabaseURL, store.WithDecorator(asof.Decorate))
	if err != nil {
		t.Fatalf("open the database of %s: %v", serve.World.Name, err)
	}
	testcleanup.Add(t, opened.Pool.Close)
	ids := &sidebyside.LineIDs{}
	uuid.SetRand(ids)
	pmdoc.SetBlockIDGenerator(func() string { return uuid.Must(uuid.NewRandomFromReader(ids)).String() })
	world := serveSideBySideWorld(t, storetest.WithTestDeadline(t, opened), serve.World, slog.New(sidebyside.ServerLog(serverLog)))
	world.ids = ids
	type answer struct {
		published sidebyside.Published
		err       error
	}
	type job struct {
		call string
		body []byte
		done chan answer
	}
	jobs := make(chan job)
	ended := make(chan struct{})
	defer close(ended)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/question-map-tag" {
			world.tags.Serve(w, string(body))
			return
		}
		work := job{call: r.Method + " " + r.URL.Path, body: body, done: make(chan answer, 1)}
		select {
		case jobs <- work:
		case <-ended:
			http.Error(w, "the serve mode has ended", http.StatusServiceUnavailable)
			return
		}
		select {
		case done := <-work.done:
			if done.err != nil {
				http.Error(w, done.err.Error(), http.StatusBadRequest)
				return
			}
			core.WriteJSON(w, http.StatusOK, done.published)
		case <-ended:
			http.Error(w, "the serve mode ended before the work did", http.StatusServiceUnavailable)
		}
	}))
	testcleanup.Add(t, control.Close)
	writeSideBySide(t, serve.Ready, sidebyside.Ready{Form: sidebyside.Form, Control: control.URL, Servers: world.urls,
		TagKey: sideBySideQuestionMapKey(api.ServerDepsForTest(world.Served).QuestionMapETagKeys)})
	stdin := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(stdin)
	}()
	for {
		select {
		case work := <-jobs:
			published, err := world.do(t, work.call, work.body)
			work.done <- answer{published: published, err: err}
		case <-stdin:
			return
		}
	}
}

// do answers one call of the control server, in the test's own goroutine, whose waits can end the
// test.
func (world *sideBySideServed) do(t *testing.T, call string, body []byte) (sidebyside.Published, error) {
	t.Helper()
	switch call {
	case "POST /settle":
		world.resumed = append(world.resumed, sideBySideSettle(t, world.Served, world.database)...)
		return sidebyside.Published{}, nil
	case "POST /state":
		var state sidebyside.State
		if err := json.Unmarshal(body, &state); err != nil {
			return sidebyside.Published{}, fmt.Errorf("decode the state: %w", err)
		}
		world.Set(t, state)
		return sidebyside.Published{}, nil
	case "POST /line":
		line, err := strconv.Atoi(string(body))
		if err != nil {
			return sidebyside.Published{}, fmt.Errorf("read the line: %w", err)
		}
		world.ids.Start(line)
		return sidebyside.Published{}, sidebyside.StartLine(t.Context(), world.database.Pool, line)
	case "GET /published":
		return world.Published(t), nil
	}
	return sidebyside.Published{}, fmt.Errorf("%s is none of POST /line, POST /settle, POST /state and GET /published", call)
}

func serveSideBySideWorld(t *testing.T, database *store.Store, of sidebyside.World, logs *slog.Logger) *sideBySideServed {
	t.Helper()
	ctx := context.Background()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the database of %s: %v", of.Name, err)
	}
	filled, err := store.FillPersonAnswers(ctx, database.Pool)
	if err != nil {
		t.Fatalf("fill the person answers of %s: %v", of.Name, err)
	}
	t.Logf("person_answers fill completed: world=%s rows=%d", of.Name, filled)
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes of %s: %v", of.Name, err)
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		t.Fatalf("drop the retired indexes of %s: %v", of.Name, err)
	}
	encoded, err := json.Marshal(of.Fakes)
	if err != nil {
		t.Fatalf("encode the fakes of %s: %v", of.Name, err)
	}
	var fakes callerFakes
	if err := json.Unmarshal(encoded, &fakes); err != nil {
		t.Fatalf("decode the fakes of %s: %v", of.Name, err)
	}
	world := &sideBySideServed{outbox: &apitest.RecordingOutboxPublisher{}, agents: api.NewAgentPublishRecorder()}
	world.Secrets = apitest.NewTourSecretsBroker(t)
	fakes.AgentSecrets = world.Secrets.Server.URL
	setting := callerServer{hooks: of.Hooks, issueCreateScope: of.IssueCreateScope, public: of.Public}
	var options testserver.TestServerOptions
	if of.Writes {
		listenerURL, listener := testserver.NewFakeListener(t, nil, nil)
		world.Listener, fakes.Envoy = listener, testserver.TourDeliveryListener(t, listenerURL)
		options = callerWritesOptions(t, setting, fakes, database, of.AppKey)
	} else {
		fakes.Envoy = callerReadsListener(t)
		options = callerReadsOptions(t, setting, fakes, database, of.AppKey)
	}
	options.Logger, options.DocumentLogger = logs, logs
	options.AgentPublisher = world.agents
	world.Stream = options.AgentStream.(*agentstream.Memory)
	handler, served, deps, registered := testserver.NewRegisteredTestServer(t, options)
	world.tags = captureSideBySideQuestionMaps(registered)
	if setting.hooks {
		callerHookedDocuments(t, registered, &deps, served)
	}
	// An armed socket pause holds the next socket of its document, so the rooms open first.
	holdSideBySideRooms(t, registered, of.Rooms)
	armSideBySidePauses(t, handler, of.Armed)
	world.handler, world.Served, world.database = handler, registered, served
	testserver.RunRelayBesideUntil(registered, world.outbox, apitest.CleanupsOf(t))
	for _, quiet := range testserver.QuietServersOn(served.Pool.Config().ConnConfig.Database) {
		if quiet.Served == registered {
			quiet.Relaying.Store(true)
		}
	}
	world.urls = map[string]string{"": sideBySideListen(t, handler)}
	identities := deps.Identity.(*callerIdentity)
	for name, signIn := range map[string]identity.Identity{sidebyside.SignInCookie: identities.cookie, sidebyside.SignInIAP: identities.iap} {
		signedDeps := (*api.ServerDepsForTest(registered))
		signedDeps.Identity = signIn
		mux := http.NewServeMux()
		signedServer := api.RegisterForTest(mux, (*api.ServerLifetimeForTest(registered)), signedDeps)
		world.tags.Watch(signedServer)
		testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, signedServer) })
		world.urls[name] = sideBySideListen(t, mux)
	}
	return world
}

func sideBySideTokenKey() []byte { return apitest.TestSigningKey.Derive(store.GitHubTokenKeyInfo)[0] }

// openSideBySideRooms answers the documents whose room served holds open.
func openSideBySideRooms(t *testing.T, served *api.ServerForTest) []string {
	t.Helper()
	rooms, ok := api.ServerDepsForTest(served).Docs.(core.DocumentTestHooksForTest)
	if !ok {
		t.Fatalf("the world's documents are a %T, which answers no open rooms", api.ServerDepsForTest(served).Docs)
	}
	return rooms.ResidentRooms()
}

// holdSideBySideRooms opens the room of each document of rooms in served's document service, as a page that
// shows the document to alice does, and closes the page's socket: the room stays open. The router keeps
// the document service it was registered with, which holds none of a world's rooms once the world writes
// through one with the test hooks (callerHookedDocuments), so the pages open on a mux of their own.
func holdSideBySideRooms(t *testing.T, served *api.ServerForTest, rooms []string) {
	t.Helper()
	mux := http.NewServeMux()
	api.DocumentSocketPathForTest.Handle(mux, api.ServerDocumentSocketHandlerForTest(served, api.ServerDepsForTest(served).Docs.(api.DocumentSocketForTest)))
	pages := httptest.NewServer(mux)
	testcleanup.Add(t, pages.Close)
	for _, room := range rooms {
		page := apitest.OpenRigRoom(t, pages, room, http.Header{"X-Dispatch-User": {"alice"}}, "alice")
		testwait.Receive(t, "the first state of the room "+room, page.Answers)
		page.Close()
	}
	if opened := openSideBySideRooms(t, served); !slices.Equal(opened, rooms) {
		t.Fatalf("the server holds the rooms %q open, want the recorder's %q", opened, rooms)
	}
}

func sideBySideListen(t *testing.T, handler http.Handler) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = apitest.BrokerTestAddress
		handler.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

func (world *sideBySideServed) Published(t *testing.T) sidebyside.Published {
	t.Helper()
	world.outbox.Mu.Lock()
	outbox := slices.Clone(world.outbox.Items[world.read.outbox:])
	world.read.outbox = len(world.outbox.Items)
	world.outbox.Mu.Unlock()
	agents := world.agents.Published()
	agents, world.read.agents = agents[world.read.agents:], len(agents)
	resumed := world.resumed
	world.resumed = nil
	return sidebyside.Published{Outbox: sideBySideEnvelopes(t, outbox), Agents: sideBySideEnvelopes(t, agents), Resumed: resumed}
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
