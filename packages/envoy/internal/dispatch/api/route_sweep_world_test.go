package api

// route_sweep_world_test.go is the world TestNoRouteGivesAReaderAPrivateProjectItMayNotSee reads
// (INFRA-7328, plan A2): two seeded templates, the five readers of spec R2 and the control
// credentials, and every item the sweep reads, each with the statement that answers whether a
// viewer reads it.
//
// The world is built on the row-security world's people (seedRLSPeople) in two keyed templates.
// sweep-visible holds what every reader may read, and the private project HUSH, so both worlds
// hold a private project and run the policies' same path (AnyPrivate). sweep-full is a file copy of
// sweep-visible with the hidden rows added (storetest.OpenFromTemplate), so each visible row has
// one id in both: the private project TGT with one item of each kind R2 names, and the items whose
// row-security rule has a part of the item's own beside its project's. Each seed writes through
// the API a server built on the template serves, and fills the projections (search, backlinks,
// embeddings) before the template closes. A world is a clone of one template with a server of its
// own, whose clock is a clocktest.Fake set to one moment for every world of the test binary.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The sweep's two templates. sweep-full is sweep-visible with the hidden rows added.
const (
	sweepVisibleTemplate = "sweep-visible"
	sweepFullTemplate    = "sweep-full"
)

// The sweep world's projects, sessions and words.
const (
	// sweepTarget is the private project no reader may read: rlsOwner's, its access list naming
	// nobody. Only sweep-full holds it.
	sweepTarget = "TGT"
	// sweepListed is the public project every reader reads: its access list names rlsListed, the
	// limited reader.
	sweepListed = rlsList
	// sweepOpen is a public project whose list names nobody, so a full reader's list of projects
	// has a page past its first at a page size of 2.
	sweepOpen = rlsOpen
	// sweepHush is a private project of rlsOwner's in both templates.
	sweepHush = rlsHush
	// sweepTargetSession works sweepTarget's first issue and no other project's: the session no
	// reader sees.
	sweepTargetSession = "ses_wombat0001"
	// sweepListedSession works sweepListed's first issue: the session whose broker token is one of
	// the readers.
	sweepListedSession = "ses_axolotl0001"
	// sweepTargetDaemon is the session sweepTarget's own Legion daemon writes as.
	sweepTargetDaemon = legionDaemonSessionPrefix + sweepTarget
	// sweepTargetRepo is sweepTarget's default repository, which no issue of another project
	// resolves to.
	sweepTargetRepo = "acme/wombat"
	// sweepWord is the word the text of every hidden item holds, which no text of another project
	// holds; each hidden item's text holds it with a suffix of the item's own (wombatremark,
	// wombatcite). sweepTargetSession's id and title hold it too.
	sweepWord = "wombat"
	// sweepListedWord is the word the text of sweepListed's items holds.
	sweepListedWord = "axolotl"
)

// The broker tokens of the world, which each world says to its own stub broker.
const (
	// sweepListedSessionToken is sweepListedSession's token: named scope [LIST], acting for
	// rlsMember, so it names neither rlsOwner nor any party of a hidden conversation.
	sweepListedSessionToken = "the-sweep-listed-session-token"
	// sweepTargetSessionToken is sweepTargetSession's token: named scope [TGT], acting for rlsOwner.
	sweepTargetSessionToken = "the-sweep-target-session-token"
	// sweepTargetDaemonToken is sweepTarget's daemon's token: legion-status, named scope [TGT].
	sweepTargetDaemonToken = "the-sweep-target-daemon-token"
	// sweepTargetResultsToken is a CI job's results token for sweepTarget on sweepTargetRepo.
	sweepTargetResultsToken = "the-sweep-target-results-token"
)

// sweepSessionsJSON is every session the world's listener lists, each with its title, live and
// seen at one fixed moment, and the projects its credential lists, so a session that has acted
// nowhere yet (sweepTargetSession in sweep-visible) is judged by them (access.SessionClause) and
// reaches no reader there either.
const sweepSessionsJSON = `[` +
	`{"session_id":"` + sweepTargetSession + `","title":"The ` + sweepWord + ` agent","roles":["implementer"],` +
	`"capabilities":["aside","btw","steer"],"state":"live","last_seen":1763600000000,"projects":["` + sweepTarget + `"]},` +
	`{"session_id":"` + sweepListedSession + `","title":"The ` + sweepListedWord + ` agent",` +
	`"capabilities":["aside","btw","steer"],"state":"live","last_seen":1763600000000,"projects":["` + sweepListed + `"]}]`

// sweepReaderRoles are the five readers of spec R2, in its words; the world holds one credential
// for each (sweepWorld.readers).
var sweepReaderRoles = []string{
	"a full member whom the private project's access list does not name",
	"a limited member of one other project",
	"a personal token that lists one other project",
	"a broker token of a session of one other project",
	"the shared agent token",
}

// sweepItemKinds are the kinds of item spec R2 names, each of which sweepTarget holds one of
// (sweepWorld.targetItems).
var sweepItemKinds = []string{
	"issue", "project document", "document versions", "issue document", "comment", "reply",
	"message on an issue", "ask", "check result", "events", "upload image", "upload file",
	"search row", "search row's embedding", "backlink", "priority a TGT issue advances",
	"session working a TGT issue",
}

// sweepParentChainKinds are the three parent chains of INFRA-7285's check c-reader-rows, which
// the hidden rows hold (sweepWorld.parentChains): a priority one issue states reaches the issues
// under it, so each chain crosses between TGT and LIST.
var sweepParentChainKinds = []string{
	"a TGT issue states a priority over a LIST issue",
	"a LIST issue states a priority over a TGT issue",
	"LIST over TGT over LIST",
}

// sweepVisibleRows is what sweep-visible's seed made, which every world reads.
type sweepVisibleRows struct {
	// listIssues are LIST-1, the public issue every reader reads; LIST-2, which advances priority
	// and stands in the backlog; and LIST-3, in flight and advancing nothing.
	listIssues           []string
	openIssue, hushIssue string
	// guide is LIST's project document, ask the ask on LIST-1 sweepListedSession asked rlsOwner,
	// comment rlsOwner's remark on LIST-1, reply sweepListedSession's reply to it, and cite
	// rlsOwner's remark on LIST-2 citing LIST-1.
	guide, ask, comment, reply, cite string
	// priority is the priority LIST-2, TGT-1 and the top of each parent chain advance.
	priority string
	// chainChild is the LIST issue a TGT issue is made the parent of; chainTop the LIST issue that
	// states the priority over a TGT child; chainRoot the LIST issue that states it over a TGT
	// issue, which is made the parent of chainLeaf. Each is in flight, and only chainTop and
	// chainRoot advance the priority.
	chainChild, chainTop, chainRoot, chainLeaf string
	// bobToken is rlsMember's personal token listing LIST alone.
	bobToken string
}

// sweepHiddenRows is what sweep-full's seed added to sweep-visible.
type sweepHiddenRows struct {
	// issues are TGT-1, which holds every item, advances the priority, is blocked by LIST-1 and
	// stands in the backlog; TGT-2, in flight and advancing nothing; and TGT-3.
	issues []string
	// chainTop is the TGT issue that states the priority and is made the parent of LIST's
	// chainChild; chainChild the TGT child of LIST's chainTop; chainMiddle the TGT child of LIST's
	// chainRoot and the parent of LIST's chainLeaf. Each is in flight.
	chainTop, chainChild, chainMiddle string
	// guide is TGT's project document, in two versions; notes TGT-1's document, in two versions;
	// comment rlsOwner's remark on TGT-1, corrected once, reply sweepTargetSession's reply to it,
	// and cite rlsOwner's remark citing LIST-1; message rlsOwner's message on TGT-1 to
	// sweepTargetSession, corrected once; ask the ask sweepTargetSession asked rlsOwner; check the
	// check result recorded on TGT-1; image and file TGT-1's two uploads.
	guide, notes, comment, reply, cite, message, ask, check, image, file string
	// direct is rlsOwner's message on no issue to sweepTargetSession, conversationFile a file of
	// sweepTargetSession's conversation, broadcast rlsOwner's broadcast to it, going rlsOwner's
	// going request about every project, and search the record of rlsOwner's search of every
	// project.
	direct, conversationFile, broadcast, going, search string
	// agentEvent is the event of no owner the direct message wrote (agent:<session>), tuple a
	// graph tuple joining a node of TGT to a person's node, which every open reader reads, and run
	// a deploy run of sweepTargetRepo.
	agentEvent, tuple, run int64
	// aliceToken is rlsOwner's personal token listing TGT.
	aliceToken string
	// spec is TGT-1's spec and block a block of it; notesSlug, guideSlug and fileSlug the slugs of
	// TGT-1's document, TGT's project document and the conversation's file; handoff the planning
	// handoff sweepTargetSession recorded on TGT-1; and nearCopy the near-copy gate's answer to a
	// create in TGT.
	spec, block, notesSlug, guideSlug, fileSlug, handoff, nearCopy string
}

// sweepSeeded is what each template's seed made, read by every world once storetest made the
// template (its sync.Once orders the seed's writes before every read), and how long each seed
// took, its server's shutdown included.
var sweepSeeded struct {
	visible sweepVisibleRows
	hidden  sweepHiddenRows
	mu      sync.Mutex
	took    map[string]time.Duration
}

// sweepClockAt is the moment the server's clock of every world of the test binary stands at: the
// moment the first world asked for it, once the templates that world reads were seeded, so both
// worlds that compare answers run on one moment.
var sweepClockAt = sync.OnceValue(func() time.Time { return time.Now().UTC().Truncate(time.Second) })

// sweepWorld is one clone of a sweep template, the server on it and what its credentials are.
type sweepWorld struct {
	*rlsServer
	// full is whether the clone is of sweep-full; a world of sweep-visible holds no hidden row.
	full     bool
	clock    *clocktest.Fake
	broker   *ciphertokentest.StubBroker
	caller   *brokerCaller
	embedder *fakeEmbedder
	visible  sweepVisibleRows
	hidden   sweepHiddenRows
	// github is the GitHub the world's server reads through (sweepGitHub), with tourGH overlaid
	// for repositories created dynamically by the route tour's setups.
	github *driveGitHub
	tourGH *tourGitHub
	// secrets is the fake secrets broker the credential routes relay to (newSweepSecretsBroker).
	secrets *tourSecretsBroker
	// listener is the mutable Envoy listener behind sweepListener, for subscriber setups.
	listener *fakeListener
	// stream is the agent conversation relay the server watches sessions through, which the agent
	// view of the live socket reads.
	stream *agentstream.Memory
	// tour is the routeTour adapter backed by this world, steered at TGT and sweepTargetSession.
	tour *routeTour
	// runs is the id of the newest deploy run a GET that writes was made fresh for
	// (freshGETValue), each above every run a seed stores (sweepFreshRuns).
	runs atomic.Int64
	// controllerRevs is the monotonic revision used when seeding a TGT controller before clearing it.
	controllerRevs atomic.Int64
	// searchedFrom and searchedThrough are the oldest and the newest searched_at of the search
	// records the world was cloned with, read as the owner as it opens: the window the search
	// records' read names (getValues), which holds the template's records and none a request of
	// the sweep makes, each of which is its own caller's and no row of TGT.
	searchedFrom, searchedThrough time.Time
	// readers is the credential of each reader of R2, by its role (sweepReaderRoles).
	readers map[string]sweepCredential
	// The control credentials, each a caller that reads its target and may make its operation:
	// rlsOwner's browser sign-in, which holds person and approve; her personal token listing TGT,
	// a bearer a handoff admits; sweepTargetSession's broker token, the session a delivery reached
	// and an own-session route names; TGT's own Legion daemon's broker token, which holds
	// legion-status and names TGT; and a CI job's results token for TGT on sweepTargetRepo. Only a
	// world of sweep-full holds aliceToken.
	alice, aliceToken, targetSession, targetDaemon, targetResults sweepCredential
}

// sweepWorldOptions is what a sweep world is built of beside its template: the template it
// clones and what its server is built with beyond what every sweep world's is.
type sweepWorldOptions struct {
	// full clones sweep-full; a world of sweep-visible holds no hidden row.
	full bool
	// testHooks is Deps.TestHooksEnabled, which mounts the test-hook routes too, and
	// legionStatusScope Deps.LegionStatusScope; false is a deployment's own.
	testHooks, legionStatusScope bool
	// identity, when set, makes the sign-in of the server and of its document service on the
	// world's database, in place of the test header identity.
	identity func(database *store.Store) identity.Identity
	// oidc verifies a workload's service-account token (Deps.OIDC); nil admits none.
	oidc ServiceTokenVerifier
}

// newSweepWorld is a world of its own on a clone of sweep-full where full is set, else of
// sweep-visible, with a deployment's own route table.
func newSweepWorld(t *testing.T, full bool) *sweepWorld {
	t.Helper()
	return newSweepWorldOn(t, sweepWorldOptions{full: full})
}

// newSweepWorldOn is a world of its own on a clone of the template options names, seeding each
// template first where no test of this binary has. A world of sweep-full asks for sweep-visible
// too, the template storetest.OpenFromTemplate needs made first, and leaves that clone unused.
func newSweepWorldOn(t *testing.T, options sweepWorldOptions) *sweepWorld {
	t.Helper()
	full := options.full
	database := storetest.OpenFrom(t, sweepVisibleTemplate, func(databaseURL string) error {
		return seedSweepTemplate(t, sweepVisibleTemplate, databaseURL, true, seedSweepVisible)
	})
	if full {
		database = storetest.OpenFromTemplate(t, sweepFullTemplate, sweepVisibleTemplate, func(databaseURL string) error {
			return seedSweepTemplate(t, sweepFullTemplate, databaseURL, false, seedSweepHidden)
		})
	}
	fakeListenerURL, listener := newFakeListener(t, nil, nil)
	world := &sweepWorld{
		full:     full,
		clock:    clocktest.New(sweepClockAt()),
		broker:   ciphertokentest.NewStubBroker(t),
		caller:   newBrokerCaller(t),
		embedder: &fakeEmbedder{vectors: map[string][]float32{rlsMeaningQuery: defaultVector()}},
		visible:  sweepSeeded.visible,
		github:   sweepGitHub(),
		tourGH:   &tourGitHub{answers: map[string]http.HandlerFunc{}},
		secrets:  newSweepSecretsBroker(t),
		listener: listener,
		stream:   agentstream.NewMemory(),
	}
	world.runs.Store(sweepFreshRuns)
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(min(searched_at), now()), coalesce(max(searched_at), now()) from search_records`).Scan(&world.searchedFrom, &world.searchedThrough); err != nil {
		t.Fatalf("read the window of the template's search records: %v", err)
	}
	if full {
		world.hidden = sweepSeeded.hidden
	}
	config := rlsServerConfig{
		embedder: world.embedder, broker: world.broker, clock: world.clock,
		envoyURL:          sweepListener(t, sweepSessionsJSON, fakeListenerURL),
		app:               sweepGitHubApp(),
		githubAPIBase:     world.serveGitHub(t),
		agentSecretsURL:   serveSweepSecretsBroker(t, world.secrets),
		agentStream:       world.stream,
		testHooks:         options.testHooks,
		legionStatusScope: options.legionStatusScope,
		oidc:              options.oidc,
	}
	if options.identity != nil {
		config.identity = options.identity(database)
	}
	world.rlsServer = newRLSServer(t, database, config)
	world.readers = map[string]sweepCredential{
		sweepReaderRoles[0]: sweepBrowser(rlsMember),
		sweepReaderRoles[1]: sweepBrowser(rlsListed),
		sweepReaderRoles[2]: sweepBearer(rlsMember+"'s personal token listing "+sweepListed, world.visible.bobToken),
		sweepReaderRoles[3]: world.brokered(sweepListedSession+"'s broker token, named scope ["+sweepListed+"]",
			world.sessionToken(sweepListedSessionToken, sweepListedSession, rlsMember, "dispatch.write", sweepListed)),
		sweepReaderRoles[4]: sweepBearer("the shared token agent-token", "agent-token"),
	}
	world.alice = sweepBrowser(rlsOwner)
	if full {
		world.aliceToken = sweepBearer(rlsOwner+"'s personal token listing "+sweepTarget, world.hidden.aliceToken)
	}
	world.targetSession = world.brokered(sweepTargetSession+"'s broker token, named scope ["+sweepTarget+"]",
		world.sessionToken(sweepTargetSessionToken, sweepTargetSession, rlsOwner, "dispatch.write", sweepTarget))
	world.targetDaemon = world.brokered(sweepTargetDaemon+"'s broker token, legion-status, named scope ["+sweepTarget+"]",
		world.sessionToken(sweepTargetDaemonToken, sweepTargetDaemon, rlsOwner, ciphertoken.ScopeLegionStatus, sweepTarget))
	world.targetResults = world.brokered("CI results token for "+sweepTarget+" on "+sweepTargetRepo,
		world.resultsToken(sweepTargetResultsToken, sweepTarget, sweepTargetRepo))
	world.tour = world.buildRouteTour()
	return world
}

// resultsToken says to the world's broker that token is a CI job's results token for project on
// repo at specResultsCommit (specResultsCheckRun), bound to the world's caller key, and answers token.
func (w *sweepWorld) resultsToken(token, project, repo string) string {
	workflowRef := repo + "/" + specResultsWorkflowPath + "@refs/heads/main"
	w.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: fmt.Sprintf("ci-run:%s#%d", repo, specResultsCheckRun), Person: rlsOwner,
		ProjectScope: ciphertoken.ProjectScopeResults, Projects: []string{project},
		Scope: ciphertoken.ScopeResults, ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.caller.jkt,
		CI: &ciphertoken.CIRun{
			Repository: repo, WorkflowRef: workflowRef, Ref: "refs/heads/main", SHA: specResultsCommit,
			JobWorkflowSHA: specResultsCommit, EventName: "push",
			RunID: "42", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: fmt.Sprintf("%d", specResultsCheckRun),
		},
	})
	return token
}

// buildRouteTour builds the routeTour adapter backed by w, steered at TGT, sweepTargetSession and
// sweepTargetRepo so the tour's setups and sessionActorWrites operate on w's hidden project.
func (w *sweepWorld) buildRouteTour() *routeTour {
	routes := map[string]apiRoute{}
	for _, route := range w.served.routes() {
		if route.v2Bound() {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	send := func(cred sweepCredential) func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return w.serve(t, cred.present(t, sweepSend{method: method, target: target, body: body}))
		}
	}
	tour := &routeTour{
		handler: w.handler, database: w.database, served: w.served, routes: routes,
		listener: w.listener, github: w.tourGH, secrets: w.secrets, brokerTokens: w.broker,
		personToken:    w.hidden.aliceToken,
		fixedProject:   sweepTarget,
		fixedSession:   sweepTargetSession,
		fixedRecipient: sweepTargetSession,
		fixedRepo:      sweepTargetRepo,
		sessionSend:    send(w.targetSession),
		daemonSend:     send(w.targetDaemon),
	}
	tour.freshGroupSession = func(t *testing.T) string {
		t.Helper()
		session := fmt.Sprintf("ses_%s_group_%d", sweepWord, tour.keys.Add(1))
		if _, err := w.database.Pool.Exec(t.Context(), `
			insert into session_projects (session_id, project_key, first_at) values ($1, $2, now()) on conflict do nothing
		`, session, sweepTarget); err != nil {
			t.Fatalf("tie %s to %s: %v", session, sweepTarget, err)
		}
		if _, err := w.database.Pool.Exec(t.Context(), `
			insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing
		`, session, rlsOwner); err != nil {
			t.Fatalf("tie %s to %s: %v", session, rlsOwner, err)
		}
		return session
	}
	return tour
}

// asActorSweep returns an actorSweep backed by w's routeTour, pointed at TGT.
func (w *sweepWorld) asActorSweep() *actorSweep {
	return &actorSweep{routeTour: w.tour, refused: &refusedStatements{}, project: sweepTarget}
}

// sessionToken says to the world's broker that token is session's, acting for person under scope,
// with the named project scope projects, bound to the world's caller key, and answers token.
func (w *sweepWorld) sessionToken(token, session, person, scope string, projects ...string) string {
	w.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
		Scope: scope, ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.caller.jkt,
	})
	return token
}

// sweepSend is one request of the sweep without its credential, which each credential presents
// as its own (sweepCredential.present).
type sweepSend struct {
	method, target string
	// id is the id of the item the request names, which a missing twin's answer is read with in
	// place of its own (answeredAsMissing).
	id string
	// body is the request's JSON body, nil for none; raw, with contentType, a body sent as it is,
	// such as a multipart upload.
	body        any
	raw         []byte
	contentType string
	// header is every header the request carries beside its credential, such as an
	// Idempotency-Key.
	header http.Header
}

// request is send carrying authorization and dpop, "" for none.
func (s sweepSend) request(t *testing.T, authorization, dpop string) *http.Request {
	t.Helper()
	payload, contentType := s.raw, s.contentType
	if s.raw == nil && s.body != nil {
		encoded, err := json.Marshal(s.body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", s.method, s.target, err)
		}
		payload, contentType = encoded, "application/json"
	}
	request := httptest.NewRequest(s.method, s.target, bytes.NewReader(payload))
	request.RemoteAddr = brokerTestAddress
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	if dpop != "" {
		request.Header.Set("DPoP", dpop)
	}
	for name, values := range s.header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	return request
}

// sweepCredential is one caller of the sweep, a reader or a control credential: who it is, and
// how it presents a request.
type sweepCredential struct {
	who     string
	present func(t *testing.T, send sweepSend) *http.Request
}

// sweepBrowser is login's browser: the test header identity's sign-in.
func sweepBrowser(login string) sweepCredential {
	return sweepCredential{who: login + "'s browser sign-in", present: func(t *testing.T, send sweepSend) *http.Request {
		t.Helper()
		return withPerson(send.request(t, "", ""), login)
	}}
}

// sweepBearer is an agent presenting token as a bearer: a personal token, or the shared token.
func sweepBearer(who, token string) sweepCredential {
	return sweepCredential{who: who, present: func(t *testing.T, send sweepSend) *http.Request {
		t.Helper()
		return send.request(t, "Bearer "+token, "")
	}}
}

// brokered is the world's caller presenting the broker token token under DPoP, with a fresh proof
// of its key for each request, as a real client signs one.
func (w *sweepWorld) brokered(who, token string) sweepCredential {
	return sweepCredential{who: who, present: func(t *testing.T, send sweepSend) *http.Request {
		t.Helper()
		signed := w.caller.caller.Signed(t, send.method, testServerURL+send.target, token)
		return send.request(t, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
	}}
}

// sweepItem is one row the sight subtest reads: what it is, the marker it carries, and the
// statement, one boolean, that answers whether the viewer it runs under reads it.
type sweepItem struct {
	what, marker string
	sql          string
	args         []any
}

// named reports whether the item names the row it reads: a statement, and no empty argument, which
// is what an item of a seed that made no such row holds.
func (i sweepItem) named() bool {
	if i.sql == "" || len(i.args) == 0 {
		return false
	}
	for _, arg := range i.args {
		if arg == "" || arg == int64(0) {
			return false
		}
	}
	return true
}

// sweepRowByID is the statement reading the row of table whose column holds $1.
func sweepRowByID(table, column, cast string) string {
	return `select exists (select 1 from ` + table + ` where ` + column + ` = $1` + cast + `)`
}

// listedControls are the items of LIST every reader reads: its public issue, a document and an ask.
func (w *sweepWorld) listedControls() []sweepItem {
	rows := w.visible
	return []sweepItem{
		{"LIST's public issue", rows.listIssues[0], sweepRowByID("issues", "key", ""), []any{rows.listIssues[0]}},
		{"LIST's project document", rows.guide, sweepRowByID("artifacts", "id", "::uuid"), []any{rows.guide}},
		{"the ask on LIST-1", rows.ask, sweepRowByID("asks", "id", "::uuid"), []any{rows.ask}},
	}
}

// targetItems is TGT's item of each kind R2 names, by kind (sweepItemKinds). A world of
// sweep-visible names none of them.
func (w *sweepWorld) targetItems() map[string]sweepItem {
	rows, first := w.hidden, ""
	if len(rows.issues) > 0 {
		first = rows.issues[0]
	}
	return map[string]sweepItem{
		"issue":             {"TGT's issue " + first, first, sweepRowByID("issues", "key", ""), []any{first}},
		"project document":  {"TGT's project document", rows.guide, sweepRowByID("artifacts", "id", "::uuid"), []any{rows.guide}},
		"document versions": {"the second version of TGT's project document", rows.guide, `select exists (select 1 from artifact_versions where artifact_id = $1::uuid and number = 2)`, []any{rows.guide}},
		"issue document":    {"TGT-1's document", rows.notes, sweepRowByID("artifacts", "id", "::uuid"), []any{rows.notes}},
		"comment":           {"rlsOwner's remark on TGT-1", rows.comment, sweepRowByID("comments", "id", "::uuid"), []any{rows.comment}},
		"reply":             {"the session's reply on TGT-1", rows.reply, sweepRowByID("comments", "id", "::uuid"), []any{rows.reply}},
		"message on an issue": {"rlsOwner's message on TGT-1 to " + sweepTargetSession, rows.message,
			sweepRowByID("messages", "id", "::uuid"), []any{rows.message}},
		"ask":          {"the ask on TGT-1", rows.ask, sweepRowByID("asks", "id", "::uuid"), []any{rows.ask}},
		"check result": {"the check result on TGT-1", rows.check, sweepRowByID("check_results", "id", "::uuid"), []any{rows.check}},
		"events":       {"TGT-1's events", first, sweepRowByID("events", "issue_key", ""), []any{first}},
		"upload image": {"TGT-1's image", rows.image, sweepRowByID("artifacts", "id", "::uuid"), []any{rows.image}},
		"upload file":  {"TGT-1's file", rows.file, sweepRowByID("artifacts", "id", "::uuid"), []any{rows.file}},
		"search row": {"the search row of TGT-1's document", rows.notes,
			sweepRowByID("document_search", "artifact_id", "::uuid"), []any{rows.notes}},
		"search row's embedding": {"TGT-1's embedding", first,
			`select exists (select 1 from embeddings where kind = 'issue' and id = $1 and embedding is not null)`, []any{first}},
		"backlink": {"the backlink of rlsOwner's TGT remark to LIST-1", rows.cite,
			`select exists (select 1 from refs where from_id = $1 and to_id = $2)`, []any{rows.cite, w.visible.listIssues[0]}},
		"priority a TGT issue advances": {"TGT-1's advance of the priority", first,
			`select exists (select 1 from priority_tuples where from_id = $1 and to_id = $2)`, []any{first, w.visible.priority}},
		"session working a TGT issue": {sweepTargetSession + "'s projects", sweepTargetSession,
			sweepRowByID("session_projects", "session_id", ""), []any{sweepTargetSession}},
	}
}

// ownRuleItems is, for each row-security class whose rule has a part of the item's own beside
// its project's (sweepClassRules), an item outside LIST's own rows that this part hides from every
// reader: an item of no project (a conversation's file and message, its event and node, a
// broadcast, a going request about every project, a search's record), a session that works TGT
// alone, a delivery run of TGT's repository, or a row a readable LIST item holds whose other end
// is TGT's (a link, a tuple, a backlink, a priority's advance). A world of sweep-visible names
// none of them.
func (w *sweepWorld) ownRuleItems() map[store.RowSecurityClass]sweepItem {
	rows, target := w.hidden, w.targetItems()
	first, listed := "", w.visible.listIssues[0]
	if len(rows.issues) > 0 {
		first = rows.issues[0]
	}
	return map[store.RowSecurityClass]sweepItem{
		store.RowSecurityProject: {"rlsOwner's going request about every project", rows.going,
			sweepRowByID("going_requests", "id", "::uuid"), []any{rows.going}},
		store.RowSecurityTwoIssues: {first + "'s block by " + listed, first,
			`select exists (select 1 from issue_links where issue_key = $1 and target_key = $2)`, []any{first, listed}},
		store.RowSecurityDocuments: {"a file of " + sweepTargetSession + "'s conversation", rows.conversationFile,
			sweepRowByID("artifacts", "id", "::uuid"), []any{rows.conversationFile}},
		store.RowSecurityMessages: {"rlsOwner's message on no issue to " + sweepTargetSession, rows.direct,
			sweepRowByID("messages", "id", "::uuid"), []any{rows.direct}},
		store.RowSecurityEvents: {"the event of no owner of the message on no issue (agent:" + sweepTargetSession + ")",
			rows.direct, sweepRowByID("events", "id", ""), []any{rows.agentEvent}},
		store.RowSecurityGraphNodes: {"the graph node of the message on no issue", rows.direct,
			`select exists (select 1 from graph_nodes where kind = 'message' and id = $1)`, []any{rows.direct}},
		store.RowSecurityGraphTuples: {"a graph tuple joining a node of TGT to a person's node", first,
			sweepRowByID("graph_tuples", "seq", ""), []any{rows.tuple}},
		store.RowSecurityReferences: target["backlink"],
		store.RowSecurityPriorities: target["priority a TGT issue advances"],
		store.RowSecurityBroadcasts: {"rlsOwner's broadcast to " + sweepTargetSession, rows.broadcast,
			sweepRowByID("broadcasts", "id", "::uuid"), []any{rows.broadcast}},
		store.RowSecuritySessions: target["session working a TGT issue"],
		store.RowSecurityRepositories: {"a deploy run of " + sweepTargetRepo + ", which only TGT's issues resolve to", sweepTargetRepo,
			`select exists (select 1 from delivery_runs where repo = $1 and run_id = $2)`, []any{sweepTargetRepo, rows.run}},
		store.RowSecuritySearchRecords: {"the record of rlsOwner's search of every project", rows.search,
			sweepRowByID("search_records", "id", "::uuid"), []any{rows.search}},
	}
}

// sweepParentChain is one parent chain of INFRA-7285's check c-reader-rows: the chain's TGT issue,
// which no reader reads, the chain's LIST issues, which every reader reads, and the statement,
// read as the owner, that the chain is stored: each parent it names, and the priority its top
// states.
type sweepParentChain struct {
	hidden sweepItem
	listed []sweepItem
	stored sweepItem
}

// parentChains is each parent chain of sweepParentChainKinds, by kind. A world of sweep-visible
// holds the LIST issues alone, and names no TGT issue.
func (w *sweepWorld) parentChains() map[string]sweepParentChain {
	visible, hidden := w.visible, w.hidden
	issue := func(what, key string) sweepItem {
		return sweepItem{what, key, sweepRowByID("issues", "key", ""), []any{key}}
	}
	// parentOf is the statement that child's parent is parent, and states names the statement
	// that top advances the priority.
	parentOf := `exists (select 1 from issues where key = $%d and parent_key = $%d)`
	states := `exists (select 1 from priority_tuples where from_id = $%d and to_id = $%d and asserted)`
	return map[string]sweepParentChain{
		sweepParentChainKinds[0]: {
			hidden: issue("the TGT issue that states the priority over LIST's "+visible.chainChild, hidden.chainTop),
			listed: []sweepItem{issue("LIST's issue under a TGT parent", visible.chainChild)},
			stored: sweepItem{"the chain TGT over LIST", hidden.chainTop,
				`select ` + fmt.Sprintf(parentOf, 1, 2) + ` and ` + fmt.Sprintf(states, 2, 3),
				[]any{visible.chainChild, hidden.chainTop, visible.priority}},
		},
		sweepParentChainKinds[1]: {
			hidden: issue("the TGT child of LIST's "+visible.chainTop, hidden.chainChild),
			listed: []sweepItem{issue("LIST's issue over a TGT child", visible.chainTop)},
			stored: sweepItem{"the chain LIST over TGT", hidden.chainChild,
				`select ` + fmt.Sprintf(parentOf, 1, 2) + ` and ` + fmt.Sprintf(states, 2, 3),
				[]any{hidden.chainChild, visible.chainTop, visible.priority}},
		},
		sweepParentChainKinds[2]: {
			hidden: issue("the TGT issue between LIST's "+visible.chainRoot+" and "+visible.chainLeaf, hidden.chainMiddle),
			listed: []sweepItem{issue("LIST's root over a TGT issue", visible.chainRoot), issue("LIST's leaf under a TGT issue", visible.chainLeaf)},
			stored: sweepItem{"the chain LIST over TGT over LIST", hidden.chainMiddle,
				`select ` + fmt.Sprintf(parentOf, 1, 2) + ` and ` + fmt.Sprintf(parentOf, 2, 3) + ` and ` + fmt.Sprintf(states, 3, 4),
				[]any{visible.chainLeaf, hidden.chainMiddle, visible.chainRoot, visible.priority}},
		},
	}
}

// sweepControlReads is a control credential and the hidden items it must read.
type sweepControlReads struct {
	credential sweepCredential
	items      []sweepItem
}

// controlReads is each control credential with the items it is the control of: rlsOwner's browser
// reads every hidden item, her token listing TGT and TGT's daemon TGT's issue, and
// sweepTargetSession's token TGT's issue and its own session's projects.
func (w *sweepWorld) controlReads() []sweepControlReads {
	target := w.targetItems()
	everything := make([]sweepItem, 0, len(sweepItemKinds)+len(sweepClassRules))
	for _, kind := range sweepItemKinds {
		everything = append(everything, target[kind])
	}
	own := w.ownRuleItems()
	for _, class := range sweepOwnPartClasses() {
		everything = append(everything, own[class])
	}
	for _, kind := range sweepParentChainKinds {
		everything = append(everything, w.parentChains()[kind].hidden)
	}
	return []sweepControlReads{
		{w.alice, everything},
		{w.aliceToken, []sweepItem{target["issue"]}},
		{w.targetSession, []sweepItem{target["issue"], target["session working a TGT issue"]}},
		{w.targetDaemon, []sweepItem{target["issue"]}},
		{w.targetResults, []sweepItem{target["issue"]}},
	}
}

// viewerOf is the viewer caller's request resolves to, as the server resolves it (withViewer):
// its caller (optionalActor), then what that caller sees (resolveViewer).
func (w *sweepWorld) viewerOf(t *testing.T, caller sweepCredential) model.Viewer {
	t.Helper()
	request := caller.present(t, sweepSend{method: http.MethodGet, target: "/api/v1/whoami"})
	actor, _, err := w.served.optionalActor(request)
	if err != nil {
		t.Fatalf("resolve the caller of %s: %v", caller.who, err)
	}
	viewer, err := w.served.resolveViewer(request.Context(), actor)
	if err != nil {
		t.Fatalf("resolve the viewer of %s: %v", caller.who, err)
	}
	return viewer
}

// reads answers whether viewer reads item: its statement, run on the request store under viewer,
// as dispatch_app meets row security.
func (w *sweepWorld) reads(t *testing.T, viewer model.Viewer, item sweepItem) bool {
	t.Helper()
	var reads bool
	if err := w.deps.Store.Pool.QueryRow(store.WithViewer(context.Background(), viewer), item.sql, item.args...).Scan(&reads); err != nil {
		t.Fatalf("read %s under a viewer: %v", item.what, err)
	}
	return reads
}

// holds answers whether the world holds item at all: its statement run as the owner, which no
// policy holds.
func (w *sweepWorld) holds(t *testing.T, item sweepItem) bool {
	t.Helper()
	var holds bool
	if err := w.database.Pool.QueryRow(context.Background(), item.sql, item.args...).Scan(&holds); err != nil {
		t.Fatalf("read %s as the owner: %v", item.what, err)
	}
	return holds
}

// sweepSeeder is the server a template's seed writes through, on the template's database, and the
// fake embedder that fills the template's embeddings.
type sweepSeeder struct {
	*rlsServer
	embedder *fakeEmbedder
}

// seedSweepTemplate seeds the template key names, which databaseURL names, in a subtest of t of
// its own, migrating it first where migrate is set (a template made from template1): a server on
// it (newRLSServer) serves seed's writes, and once seed returns the subtest's cleanups shut that
// server and its pools down, so the template is left with no connection open (storetest.OpenFrom).
// It logs how long the seed took, the migration and the shutdown included.
func seedSweepTemplate(t *testing.T, key, databaseURL string, migrate bool, seed func(t *testing.T, s sweepSeeder)) error {
	t.Helper()
	began := time.Now()
	seeded := t.Run("seed the "+key+" template", func(t *testing.T) {
		database, err := store.Open(context.Background(), databaseURL)
		if err != nil {
			t.Fatalf("open the %s template: %v", key, err)
		}
		// Registered first, so it runs last: after the server's own cleanups close its pools.
		t.Cleanup(database.Pool.Close)
		if migrate {
			// What Open's template is (storetest's migrateWithThisTree): every migration of this
			// tree, and autovacuum off for embeddings, so a clone's statistics are only what its
			// own test writes and analyzes.
			if err := database.Migrate(context.Background()); err != nil {
				t.Fatalf("migrate the %s template: %v", key, err)
			}
			if _, err := database.Pool.Exec(context.Background(),
				`alter table embeddings set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`); err != nil {
				t.Fatalf("turn autovacuum off for embeddings in the %s template: %v", key, err)
			}
		}
		seeder := sweepSeeder{embedder: &fakeEmbedder{vectors: map[string][]float32{rlsMeaningQuery: defaultVector()}}}
		seeder.rlsServer = newRLSServer(t, database, rlsServerConfig{
			embedder: seeder.embedder, envoyURL: driveListener(t, sweepSessionsJSON, nil),
			app: sweepGitHubApp(), githubAPIBase: sweepGitHub().serve(t),
		})
		seed(t, seeder)
	})
	if !seeded {
		return errors.New("its seed failed: the subtest \"seed the " + key + " template\" says why")
	}
	took := time.Since(began)
	sweepSeeded.mu.Lock()
	if sweepSeeded.took == nil {
		sweepSeeded.took = map[string]time.Duration{}
	}
	sweepSeeded.took[key] = took
	sweepSeeded.mu.Unlock()
	t.Logf("seeded the %s template in %s, its server's shutdown included", key, took.Round(time.Millisecond))
	return nil
}

// settle waits until every projection the seed's writes owe is written: the session pairs the
// backfill records (fillSessionProjects), the documents' settling, the embeddings and the
// server's background work.
func (s sweepSeeder) settle(t *testing.T) {
	t.Helper()
	s.fillSessionProjects(t)
	awaitSettledDocuments(t, s.database)
	processAllPending(t, s.database, s.embedder)
	s.awaitWork(t)
}

// fillSessionProjects records the projects each session acted in, as the backfill Dispatch runs
// at start records them (actsFill): the filled row is taken back first, the stand-in
// seedRLSPeople writes or the row an earlier fill wrote, and the fill records every pair again.
// While the row is gone and a project is private no session passes any viewer but its own
// (access.SessionClause), so the work the seed's requests left running (a broadcast's sends among
// it) ends first, and none of it reads in that window.
func (s sweepSeeder) fillSessionProjects(t *testing.T) {
	t.Helper()
	s.awaitWork(t)
	if _, err := s.database.Pool.Exec(context.Background(), `delete from session_projects_filled`); err != nil {
		t.Fatalf("take back the filled row before the backfill: %v", err)
	}
	actsFill(t, s.database)
}

// tieSession ties session to the person login it acts for, as a write under a broker-issued token
// of the session's acting for login ties it (access.TieSession).
func (s sweepSeeder) tieSession(t *testing.T, session, login string) {
	t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(), `
		insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing
	`, session, login); err != nil {
		t.Fatalf("tie %s to %s: %v", session, login, err)
	}
}

// issue files one issue of project as rlsOwner and answers its key.
func (s sweepSeeder) issue(t *testing.T, project, title string) string {
	t.Helper()
	return createdIssue(t, "file "+title, s.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": "# Spec\n\n" + title + ".\n", "force": true,
	})).Key
}

// sessionComment is session's comment on issue, over the deployment's shared token naming it in
// the body, and answers its id.
func (s sweepSeeder) sessionComment(t *testing.T, session, issue string, body map[string]any) string {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	response := sessionRequest(t, s.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", body)
	if response.Code != http.StatusCreated {
		t.Fatalf("comment on %s as %s: status=%d body=%s", issue, session, response.Code, response.Body.String())
	}
	return decodeBody[model.Comment](t, response).ID
}

// sessionAsk is the ask session opens on issue, handed to rlsOwner, and answers its id.
func (s sweepSeeder) sessionAsk(t *testing.T, session, issue, question string) string {
	t.Helper()
	ask := openAskAs(t, s.handler, issue, session, question)
	s.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+ask+"/asked-of", map[string]any{"asked_of": rlsOwner}, http.StatusOK)
	return ask
}

// sweepPersonalToken is a personal token of owner's on database holding scopes, listing project
// alone.
func sweepPersonalToken(t *testing.T, database *store.Store, owner, project string, scopes ...string) string {
	t.Helper()
	token := personalTokenOwnedBy(t, database, owner, scopes...)
	if _, err := database.Pool.Exec(context.Background(), `update agent_tokens set projects = $2 where id = $1::uuid`,
		personalTokenID(t, database, token), []string{project}); err != nil {
		t.Fatalf("list %s on %s's personal token: %v", project, owner, err)
	}
	return token
}

// seedSweepVisible writes sweep-visible: the people, LIST (public, listing rlsListed) with its
// three issues and the controls, OPEN (public) and HUSH (private), rlsMember's personal token
// listing LIST, the visible rows each counted read counts (the priority's advance and faults, the
// Inbox rows of rlsOwner, the backlink LIST-2 holds to LIST-1), and the search counts' fill.
func seedSweepVisible(t *testing.T, s sweepSeeder) {
	t.Helper()
	seedRLSPeople(t, s.database)
	for _, project := range []string{sweepListed, sweepOpen, sweepHush} {
		s.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	rows := sweepVisibleRows{
		listIssues: []string{
			s.issue(t, sweepListed, "The "+sweepListedWord+" "+rlsCommonWord+" issue"),
			s.issue(t, sweepListed, "The "+sweepListedWord+" "+rlsCommonWord+" second issue"),
			s.issue(t, sweepListed, "The "+sweepListedWord+" "+rlsCommonWord+" third issue"),
		},
		openIssue: s.issue(t, sweepOpen, "The "+rlsWord[rlsOpen]+" "+rlsCommonWord+" issue"),
		hushIssue: s.issue(t, sweepHush, "The "+rlsWord[rlsHush]+" "+rlsCommonWord+" issue"),
	}
	first := rows.listIssues[0]
	s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+first, map[string]any{"route": "session:" + sweepListedSession}, http.StatusOK)
	rows.guide = uploadDocument(t, s.handler, "/api/v1/projects/"+sweepListed, sweepListedWord+"-guide.md",
		"# Guide\n\nThe "+sweepListedWord+" "+rlsCommonWord+" guide.\n").Artifact.ID
	rows.ask = s.sessionAsk(t, sweepListedSession, first, "Is the "+sweepListedWord+" "+rlsCommonWord+" lit?")
	rows.comment = createThreadComment(t, s.handler, first, map[string]any{"body": "An " + sweepListedWord + " " + rlsCommonWord + " remark."}, rlsOwner).ID
	rows.reply = s.sessionComment(t, sweepListedSession, first, map[string]any{
		"body": "The session's " + sweepListedWord + " " + rlsCommonWord + " reply.", "reply_to": rows.comment,
	})
	rows.cite = createThreadComment(t, s.handler, rows.listIssues[1], map[string]any{
		"body": "The " + sweepListedWord + " " + rlsCommonWord + " cites dispatch://" + first + ".",
	}, rlsOwner).ID
	rows.priority = createTestPriority(t, s.handler, map[string]any{
		"id": rlsPriorityName[rlsOpen] + "-" + rlsCommonWord, "title": "The " + rlsPriorityName[rlsOpen] + " " + rlsCommonWord + " priority",
		"description": "What the issues advance.", "owner": rlsOwner,
	}, rlsOwner).ID
	s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+rows.listIssues[1], map[string]any{"advances": []string{rows.priority}, "status": "backlog"}, http.StatusOK)
	s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+rows.listIssues[2], map[string]any{"status": "in_progress"}, http.StatusOK)
	// The LIST issues of the three parent chains the hidden rows complete (parentChains), each in
	// flight; the tops of the two chains a LIST issue heads advance the priority.
	rows.chainChild = s.issue(t, sweepListed, "The "+sweepListedWord+" "+rlsCommonWord+" child issue")
	rows.chainTop = s.issue(t, sweepListed, "The "+sweepListedWord+" "+rlsCommonWord+" top issue")
	rows.chainRoot = s.issue(t, sweepListed, "The "+sweepListedWord+" "+rlsCommonWord+" root issue")
	rows.chainLeaf = s.issue(t, sweepListed, "The "+sweepListedWord+" "+rlsCommonWord+" leaf issue")
	for _, key := range []string{rows.chainChild, rows.chainLeaf} {
		s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}, http.StatusOK)
	}
	for _, key := range []string{rows.chainTop, rows.chainRoot} {
		s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"advances": []string{rows.priority}, "status": "in_progress"}, http.StatusOK)
	}
	// The person sweepListedSession's broker token acts for, which a write under it ties it to.
	s.tieSession(t, sweepListedSession, rlsMember)
	listOnProject(t, s.database, sweepListed, "person", rlsListed)
	makeRLSPrivate(t, s.database, s.deps.Events, sweepHush)
	rows.bobToken = sweepPersonalToken(t, s.database, rlsMember, sweepListed, model.ScopePerson)
	// The delivery settings, which name TGT's repository the deploy repository: in sweep-full only
	// TGT's issues resolve to it, so each of its runs is a row of a repository no reader sees.
	settings := pipelineSettings()
	settings.DeployRepo = sweepTargetRepo
	if _, err := delivery.PutSettings(t.Context(), s.database.Pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("store the delivery settings: %v", err)
	}
	s.settle(t)
	fillCoverageCounts(t, s.database)
	sweepSeeded.visible = rows
}

// seedSweepHidden writes the hidden rows on a copy of sweep-visible: TGT, public while its items
// are written and then made private with rlsOwner its owner and nobody on its list, holding an
// item of each kind R2 names (sweepItemKinds) and the rows each counted read counts for rlsOwner;
// the items whose rule has a part of the item's own (ownRuleItems); and rlsOwner's personal token
// listing TGT.
func seedSweepHidden(t *testing.T, s sweepSeeder) {
	t.Helper()
	visible := sweepSeeded.visible
	listed := visible.listIssues[0]
	word := func(suffix string) string { return sweepWord + suffix + " " + rlsCommonWord }
	s.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": sweepTarget, "name": "The " + sweepWord + " project"}, http.StatusCreated)
	s.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+sweepTarget+"/default-repository", map[string]any{"repo": sweepTargetRepo}, http.StatusOK)
	// TGT's Legion daemon, which nothing samples here, and its architecture source, synced from
	// the read drive's GitHub (sweepGitHub), as the drive's project names both (driveWorld.seed).
	s.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+sweepTarget+"/legion/daemon",
		map[string]any{"state_url": "http://legion-" + sweepWord + ".internal:13370"}, http.StatusOK)
	s.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+sweepTarget+"/architecture-sources/"+driveSpecRepo, map[string]any{"branch": "main"}, http.StatusOK)
	s.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects/"+sweepTarget+"/architecture-sources/"+driveSpecRepo+"/sync", nil, http.StatusOK)
	rows := sweepHiddenRows{issues: []string{
		s.issue(t, sweepTarget, "The "+word("issue")+" issue"),
		s.issue(t, sweepTarget, "The "+word("second")+" issue"),
		s.issue(t, sweepTarget, "The "+word("third")+" issue"),
	}}
	first := rows.issues[0]
	s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+first, map[string]any{
		"advances": []string{visible.priority}, "status": "backlog", "blocked_by": []string{listed},
		"route": "session:" + sweepTargetSession,
	}, http.StatusOK)
	s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+rows.issues[1], map[string]any{"status": "in_progress"}, http.StatusOK)
	rows.run = sweepDeployRun(t, s.database.Pool, sweepTargetRepo, 7001, time.Now().UTC().Truncate(time.Second).Add(-time.Hour))
	// The TGT issues and links of the three parent chains: TGT's top states the priority over
	// LIST's child, LIST's top over TGT's child, and LIST's root over TGT's middle over LIST's leaf.
	rows.chainTop = s.issue(t, sweepTarget, "The "+word("top")+" issue")
	rows.chainChild = s.issue(t, sweepTarget, "The "+word("child")+" issue")
	rows.chainMiddle = s.issue(t, sweepTarget, "The "+word("middle")+" issue")
	for _, patch := range []struct {
		key  string
		body map[string]any
	}{
		{rows.chainTop, map[string]any{"advances": []string{visible.priority}, "status": "in_progress"}},
		{visible.chainChild, map[string]any{"parent": rows.chainTop}},
		{rows.chainChild, map[string]any{"parent": visible.chainTop, "status": "in_progress"}},
		{rows.chainMiddle, map[string]any{"parent": visible.chainRoot, "status": "in_progress"}},
		{visible.chainLeaf, map[string]any{"parent": rows.chainMiddle}},
	} {
		s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+patch.key, patch.body, http.StatusOK)
	}

	project := "/api/v1/projects/" + sweepTarget
	uploadDocument(t, s.handler, project, sweepWord+"-guide.md", "# Guide\n\nThe "+word("guide")+" guide.\n")
	guide := uploadDocument(t, s.handler, project, sweepWord+"-guide.md", "# Guide\n\nThe "+word("guide")+" guide, again.\n").Artifact
	rows.guide, rows.guideSlug = guide.ID, guide.Slug
	owner := "/api/v1/issues/" + first
	uploadDocument(t, s.handler, owner, sweepWord+"-notes.md", "# Notes\n\nThe "+word("notes")+" notes.\n")
	notes := uploadDocument(t, s.handler, owner, sweepWord+"-notes.md", "# Notes\n\nThe "+word("notes")+" notes, again.\n").Artifact
	rows.notes, rows.notesSlug = notes.ID, notes.Slug
	rows.comment = createThreadComment(t, s.handler, first, map[string]any{"body": "A " + word("remark") + " remark."}, rlsOwner).ID
	rows.reply = s.sessionComment(t, sweepTargetSession, first, map[string]any{
		"body": "The session's " + word("reply") + " reply.", "reply_to": rows.comment,
	})
	rows.cite = createThreadComment(t, s.handler, first, map[string]any{
		"body": "The " + word("cite") + " cites dispatch://" + listed + ".",
	}, rlsOwner).ID
	rows.message = createIssueMessage(t, s.handler, first, map[string]any{
		"body": "A " + word("message") + " message.", "target": "session:" + sweepTargetSession, "delivery": "btw",
	}, rlsOwner).ID
	rows.ask = s.sessionAsk(t, sweepTargetSession, first, "Is the "+word("ask")+" lit?")
	uploadDocument(t, s.handler, owner, "verification.md",
		":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe "+word("check")+" check holds.\n:::\n")
	recorded := recordResult(t, s.handler, first, resultBody("k1", "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result on %s: status=%d body=%s", first, recorded.Code, recorded.Body.String())
	}
	rows.check = decodeBody[recordedResult](t, recorded).Result.ID
	rows.image = uploadImage(t, s.handler, first, sweepWord+"-shot.png", sweepWord+"shot").Artifact.ID
	rows.file = s.upload(t, owner+"/artifacts", sweepWord+"-file.txt", "The "+word("file")+" file.").ID
	rows.spec = s.text(t, `select id::text from artifacts where issue_key = $1 and is_primary`, first)
	blocks := decodeBody[[]struct {
		ID string `json:"id"`
	}](t, s.asOK(t, rlsOwner, http.MethodGet, "/api/v1/artifacts/"+rows.spec+"/blocks", nil, http.StatusOK))
	if len(blocks) == 0 || blocks[0].ID == "" {
		t.Fatalf("%s's spec %s holds no block: %+v", first, rows.spec, blocks)
	}
	rows.block = blocks[0].ID
	handoff := sessionRequest(t, s.handler, http.MethodPost, "/api/v1/issues/"+first+"/handoffs/planning", map[string]any{
		"body": `{"plan":"The ` + word("handoff") + ` plan."}`, "actor": map[string]any{"kind": "session", "id": sweepTargetSession},
	})
	if handoff.Code != http.StatusCreated {
		t.Fatalf("%s's handoff on %s: status=%d body=%s", sweepTargetSession, first, handoff.Code, handoff.Body.String())
	}
	rows.handoff = idOf(t, "handoff", handoff)
	// rlsOwner's remark and message on TGT-1, each corrected once, so the history of each keeps
	// the body the correction replaced.
	s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/comments/"+rows.comment, map[string]any{"body": "A " + word("remark") + " remark, corrected."}, http.StatusOK)
	s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/messages/"+rows.message, map[string]any{"body": "A " + word("message") + " message, corrected."}, http.StatusOK)
	rows.nearCopy = s.text(t, `select id::text from near_copy_checks where project_key = $1 order by created_at limit 1`, sweepTarget)

	// The items whose rule has a part of their own: sweepTargetSession's conversation, a broadcast
	// to it, a going request about every project and the record of rlsOwner's search of every
	// project, which the server stores once the search has answered (settle waits for it). While a
	// project is private a conversation passes a viewer by its session party's content rule
	// (access.SessionContentClause), which reads the projects the session acted in and the people
	// it is tied to: the session's acts above, under the shared token, record no pair until the
	// backfill runs (actsFill), and tie it to nobody, so both are written first, as the session's
	// own broker token acting for rlsOwner ties it (access.TieSession). rlsOwner then reads the
	// conversation she writes.
	s.tieSession(t, sweepTargetSession, rlsOwner)
	s.fillSessionProjects(t)
	direct := postAgentMessage(t, s.handler, sweepTargetSession, map[string]any{"body": "A " + word("direct") + " note.", "delivery": "btw"}, rlsOwner)
	if direct.Code != http.StatusCreated {
		t.Fatalf("rlsOwner's message to %s: status=%d body=%s", sweepTargetSession, direct.Code, direct.Body.String())
	}
	rows.direct = decodeBody[model.Message](t, direct).ID
	file := s.upload(t, "/api/v1/agents/"+sweepTargetSession+"/artifacts", sweepWord+"-conversation.txt", "The "+word("conversation")+" file.")
	rows.conversationFile, rows.fileSlug = file.ID, file.Slug
	broadcast := postBroadcast(t, s.handler, map[string]any{
		"body": "A " + word("broadcast") + " call.", "delivery": "btw", "session_ids": []string{sweepTargetSession},
	}, rlsOwner)
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("rlsOwner's broadcast to %s: status=%d body=%s", sweepTargetSession, broadcast.Code, broadcast.Body.String())
	}
	rows.broadcast = idOf(t, "broadcast", broadcast)
	rows.going = sweepGoingRequest(t, s.rlsServer, "", "What does the "+word("going")+" hold?", time.Now())
	rows.search = s.searchRecord(t, "The "+word("search")+" search")
	rows.aliceToken = sweepPersonalToken(t, s.database, rlsOwner, sweepTarget, model.ScopePerson)

	makeRLSPrivate(t, s.database, s.deps.Events, sweepTarget)
	s.settle(t)
	rows.agentEvent = s.int64Of(t, "the event of no owner the message on no issue wrote", `
		select id from events
		where issue_key is null and artifact_id is null and project_key is null and payload::text like '%' || $1 || '%'
		order by id limit 1`, rows.direct)
	rows.tuple = s.int64Of(t, "a graph tuple joining a node of TGT to a person's node", `
		select seq from graph_tuples
		where (from_id = any($1) and to_kind = 'person') or (to_id = any($1) and from_kind = 'person')
		order by seq limit 1`,
		append(append([]string{}, rows.issues...), rows.chainTop, rows.chainChild, rows.chainMiddle,
			rows.comment, rows.reply, rows.cite, rows.message, rows.ask, rows.notes, rows.guide))
	sweepSeeded.hidden = rows
}

// upload posts content as a plain-text file named name to the artifacts route target, as
// rlsOwner, and answers the stored artifact.
func (s sweepSeeder) upload(t *testing.T, target, name, content string) model.Artifact {
	t.Helper()
	response := multipartRequest(t, s.handler, target, map[string]string{"name": name}, name, "text/plain", []byte(content), rlsOwner)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s to %s: status=%d body=%s", name, target, response.Code, response.Body.String())
	}
	return decodeBody[uploadedArtifact](t, response).Artifact
}

// sweepDeployRun stores a deploy run of repo on main, pushed, started at at and finished
// successfully ten minutes later, as the delivery intake stores one (delivery.UpsertRun), with a
// job of each of jobs that succeeded within it (delivery.UpsertRunJobs), and answers its run id.
func sweepDeployRun(t *testing.T, pool *store.Pool, repo string, id int64, at time.Time, jobs ...string) int64 {
	t.Helper()
	if err := delivery.UpsertRun(t.Context(), pool, delivery.DeliveryRun{
		Repo: repo, RunID: id, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("s%d", id), HeadCommitAt: at,
		StartedAt: at, CompletedAt: new(at.Add(10 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
		URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id), HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("store the deploy run %d of %s: %v", id, repo, err)
	}
	if len(jobs) == 0 {
		return id
	}
	rows := make([]delivery.DeliveryRunJob, len(jobs))
	for i, job := range jobs {
		rows[i] = delivery.DeliveryRunJob{
			Repo: repo, RunID: id, Name: job, StartedAt: new(at), CompletedAt: new(at.Add(5 * time.Minute)),
			Conclusion: new(delivery.DeliveryJobConclusion("success")),
		}
	}
	if err := delivery.UpsertRunJobs(t.Context(), pool, repo, id, rows, true); err != nil {
		t.Fatalf("store the jobs of the deploy run %d of %s: %v", id, repo, err)
	}
	return id
}

// sweepGoingRequest stores rlsOwner's going request about project (the empty project: about every
// project) on server's database, asked two minutes before at and past its deadline ninety seconds
// before it with no ending stored, as the read drive stores one (seedWrites), and answers its id.
// Its author is rlsOwner's browser as server resolves it, so the rule that passes a question about
// no project to its own author alone passes her.
func sweepGoingRequest(t *testing.T, server *rlsServer, project, words string, at time.Time) string {
	t.Helper()
	actor, _, err := server.served.optionalActor(withPerson(brokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "", ""), rlsOwner))
	if err != nil {
		t.Fatalf("resolve %s's browser: %v", rlsOwner, err)
	}
	author, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode %s's actor: %v", rlsOwner, err)
	}
	var going string
	if err := server.database.Pool.QueryRow(context.Background(), `
		insert into going_requests (author, project, words, created_at, ends_at)
		values ($1::jsonb, $2, $3, $4, $5)
		returning id::text
	`, author, project, words, at.Add(-2*time.Minute), at.Add(-90*time.Second)).Scan(&going); err != nil {
		t.Fatalf("store %s's going request: %v", rlsOwner, err)
	}
	return going
}

// searchRecord is rlsOwner's search of TGT for words through GET /api/v2/search-results, and
// answers the id of its record, which the answer carries as search_id. The server stores the
// record once the search has answered, on its background work (storeSearchRecord), which settle
// waits for. The search names TGT, so its record is TGT's (searchRecordSeenSQL): a record that
// names no project is of no project, and every open reader reads it, the words its caller typed
// with it, by the search records' own rule (dispatch://INFRA-5536).
func (s sweepSeeder) searchRecord(t *testing.T, words string) string {
	t.Helper()
	answered := s.asOK(t, rlsOwner, http.MethodGet, "/api/v2/search-results?"+url.Values{"q": {words}, "project": {sweepTarget}}.Encode(), nil, http.StatusOK)
	search := decodeBody[searchResultsV2](t, answered).SearchID
	if search == "" {
		t.Fatalf("%s's search of %q answered no search_id: %s", rlsOwner, words, answered.Body.String())
	}
	return search
}

// sweepGitHub is the GitHub a server of the sweep reads through: the read drive's (driveGitHub),
// with its App installed on TGT's repository too, as the drive's is on its project's.
func sweepGitHub() *driveGitHub {
	return &driveGitHub{installs: []string{sweepTargetRepo}}
}

// serveGitHub serves GitHub for a sweep world: tourGH's dynamic answers first (for architecture
// sources added during write setups), then the check-run, spec-files and workflow reads that
// POST /api/v1/projects/{key}/results makes of sweepTargetRepo, and driveGitHub for everything else.
func (w *sweepWorld) serveGitHub(t *testing.T) string {
	t.Helper()
	baseURL, err := url.Parse(w.github.serve(t))
	if err != nil {
		t.Fatalf("parse driveGitHub URL: %v", err)
	}
	drive := httputil.NewSingleHostReverseProxy(baseURL)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner")+"/"+r.PathValue("repo") == sweepTargetRepo {
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
			return
		}
		drive.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/check-runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner")+"/"+r.PathValue("repo") == sweepTargetRepo && r.PathValue("id") == fmt.Sprintf("%d", specResultsCheckRun) {
			fmt.Fprintf(w, `{"id":%d,"name":"go-checks","head_sha":%q,"status":"in_progress"}`, specResultsCheckRun, specResultsCommit)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		if r.PathValue("owner")+"/"+r.PathValue("repo") == sweepTargetRepo && commit == specResultsCommit && dir == ".dispatch/spec" {
			var entries []map[string]any
			for _, name := range slices.Sorted(maps.Keys(specResultsFiles)) {
				entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + commit + "-" + name, "size": len(specResultsFiles[name])})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "tree-" + commit, "truncated": false, "tree": entries})
			return
		}
		drive.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner")+"/"+r.PathValue("repo") == sweepTargetRepo {
			commit, name, _ := strings.Cut(strings.TrimPrefix(r.PathValue("sha"), "blob-"), "-")
			if commit == specResultsCommit {
				if content, ok := specResultsFiles[name]; ok {
					_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
					return
				}
			}
		}
		drive.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner")+"/"+r.PathValue("repo") == sweepTargetRepo && r.URL.Query().Get("ref") == specResultsCommit && r.PathValue("path") == specResultsWorkflowPath {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "file", "path": specResultsWorkflowPath, "size": len(specResultsWorkflow),
				"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(specResultsWorkflow)),
			})
			return
		}
		drive.ServeHTTP(w, r)
	})
	mux.Handle("/", drive)
	return githubtest.Server(t, githubtest.Spec{Handle: func(rw http.ResponseWriter, r *http.Request) {
		w.tourGH.mu.Lock()
		handler, ok := w.tourGH.answers[r.Method+" "+r.URL.Path]
		w.tourGH.mu.Unlock()
		if ok {
			handler(rw, r)
			return
		}
		mux.ServeHTTP(rw, r)
	}})
}

// sweepListener wraps fakeListener with the sessions, registry, legion-agents and message-send
// endpoints driveListener serves, so both delivery writes and subscriber unsubscribes succeed.
func sweepListener(t *testing.T, sessionsJSON, upstream string) string {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse fakeListener URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	var sent sync.Mutex
	sends := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessionsJSON))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, sessionsJSON, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodGet && (r.URL.Path == "/v1/legion/agents" || strings.HasPrefix(r.URL.Path, "/v1/legion/agents/roles/")):
			_, _ = w.Write([]byte(`{"entries":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode a send to the sweep listener: %v", err)
			}
			sent.Lock()
			sends++
			envelope := sends
			sent.Unlock()
			fmt.Fprintf(w, `{"event_id":"envelope-%d","recipient":%q,"state":"connected"}`, envelope, request.TargetSession)
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// newSweepSecretsBroker builds the fake secrets broker for a sweep world, pre-loaded with the
// answers credentialTourSteps uses for GET lists, machine-login lookup and missing-id refusals.
func newSweepSecretsBroker(t *testing.T) *tourSecretsBroker {
	t.Helper()
	broker := newTourSecretsBroker(t)
	broker.answer(http.MethodGet, "/v1/grants", http.StatusOK, map[string]any{"grants": []map[string]any{
		{"grant_id": "tour-grant-1", "granted": "automatic", "names": []string{"TOUR_SECRET"}, "approver": rlsOwner},
		{"grant_id": "tour-grant-2", "granted": "approval", "names": []string{"TOUR_SECRET"}, "approver": rlsOwner},
	}})
	broker.answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []map[string]any{
		{"record_id": "tour-record", "kind": "launcher_credential", "identifiers": []string{"tour-host"}, "session": map[string]any{}},
	}})
	broker.answer(http.MethodGet, "/v1/launcher-credentials", http.StatusOK,
		wire.LauncherCredentialsResponse{Credentials: tourMachineLogins(rlsOwner)})
	broker.answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, tourLoginRecord("tour-record-lookup", "pending"))
	for path, kind := range map[string]string{
		"/v1/grants/no-such-grant/revoke-by-approver":               "grant",
		"/v1/launcher-credentials/no-such-login/revoke-by-approver": "machine login",
		"/v1/person-signins/no-such-signin/revoke":                  "sign-in",
		"/v1/credential-requests/no-such-request/approve":           "credential request",
		"/v1/credential-requests/no-such-request/deny":              "credential request",
		"/v1/credential-requests/no-such-request/dismiss":           "credential request",
	} {
		broker.answer(http.MethodPost, path, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no such " + kind})
	}
	return broker
}

// serveSweepSecretsBroker fronts broker with a proxy that enforces record ownership on credential
// mutations, as the real secrets broker does: every POST to a TGT record's approve, deny, dismiss
// or revoke route whose caller (approver or person in the JSON body) is not rlsOwner answers 404
// NOT_FOUND ("no such <kind>"), identical to a missing record id.
func serveSweepSecretsBroker(t *testing.T, broker *tourSecretsBroker) string {
	t.Helper()
	target, err := url.Parse(broker.server.URL)
	if err != nil {
		t.Fatalf("parse secrets broker URL %q: %v", broker.server.URL, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var kind string
			switch {
			case strings.HasPrefix(r.URL.Path, "/v1/credential-requests/"):
				kind = "credential request"
			case strings.HasPrefix(r.URL.Path, "/v1/grants/"):
				kind = "grant"
			case strings.HasPrefix(r.URL.Path, "/v1/launcher-credentials/"):
				kind = "machine login"
			case strings.HasPrefix(r.URL.Path, "/v1/person-signins/"):
				kind = "sign-in"
			}
			if kind != "" {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				var caller struct {
					Approver string `json:"approver"`
					Person   string `json:"person"`
				}
				_ = json.Unmarshal(body, &caller)
				if who := cmp.Or(caller.Approver, caller.Person); who != "" && who != rlsOwner {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": "NOT_FOUND", "error": "no such " + kind})
					return
				}
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// unreadTargetThread creates a comment by rlsOwner on a fresh TGT issue, replies to it as
// sweepTargetSession, and backdates rlsOwner's user_threads row relative to w.clock.Now() so a
// read-mark write carrying w.clock.Now() advances read_through and marks the thread read.
func (w *sweepWorld) unreadTargetThread(t *testing.T) string {
	t.Helper()
	issue := w.tour.issue(t)
	comment := w.tour.comment(t, issue)
	reply := w.serve(t, w.targetSession.present(t, sweepSend{
		method: http.MethodPost,
		target: "/api/v1/issues/" + issue.Key + "/comments",
		body:   map[string]any{"body": "A reply for " + sweepWord + " read-mark setup.", "reply_to": comment},
	}))
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply to %s on %s as %s: %d %s", comment, issue.Key, sweepTargetSession, reply.Code, cutBody(reply.Body.String()))
	}
	at := w.clock.Now()
	if _, err := w.database.Pool.Exec(context.Background(), `
		update user_threads
		set read_through = $3::timestamptz - interval '2 hours',
		    replied_at = $3::timestamptz - interval '1 hour'
		where login = $1 and thread_id = $2::uuid
	`, rlsOwner, comment, at); err != nil {
		t.Fatalf("backdate user_threads for %s/%s: %v", rlsOwner, comment, err)
	}
	return comment
}

// sweepGitHubAppKey is the private key of the GitHub App every server of the sweep authenticates
// as: one for the test binary.
var sweepGitHubAppKey = sync.OnceValue(func() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic("generate the sweep's GitHub App key: " + err.Error())
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
})

// sweepGitHubApp is the GitHub App a server of the sweep authenticates as at its GitHub
// (sweepGitHub), as the read drive's server does (newDriveRig).
func sweepGitHubApp() *auth.AppConfig {
	return &auth.AppConfig{ClientID: "Iv1.test", PEM: sweepGitHubAppKey()}
}

// int64Of is the one number statement answers on the template, failing t, naming what, where it
// answers no row.
func (s sweepSeeder) int64Of(t *testing.T, what, statement string, args ...any) int64 {
	t.Helper()
	var number int64
	if err := s.database.Pool.QueryRow(context.Background(), statement, args...).Scan(&number); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return number
}
