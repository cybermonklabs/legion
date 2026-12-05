package api

// route_sweep_world_test.go is the world TestNoRouteGivesAReaderAPrivateProjectItMayNotSee reads:
// three seeded templates, the five readers (sweepReaderRoles) and the control credentials, and
// every item the sweep reads, each with the statement that answers whether a viewer reads it.
//
// The world is built on the row-security world's people (seedRLSPeople) in three keyed templates.
// sweep-visible holds what every reader may read, and the private project HUSH, so both worlds
// hold a private project and run the policies' same path (AnyPrivate). sweep-full is a file copy of
// sweep-visible with the hidden rows added (storetest.OpenFromTemplate), so each visible row has
// one id in both: the private project TGT with one item of each kind sweepItemKinds names, and the
// items whose row-security rule has a part of the item's own beside its project's. sweep-stripped
// is a file copy of sweep-full with TGT's rows and every item no reader may read deleted
// (seedSweepStrippedTemplate), for the comparison of answers with and without the hidden rows
// (compareHiddenRowWorlds). Each seed writes through the API a server built on the template serves,
// and fills the projections (search, backlinks, embeddings) before the template closes. A world is
// a clone of one template with a server of its own, whose clock is a clocktest.Fake set to one
// moment for every world of the test binary.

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
	"github.com/jackc/pgx/v5"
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

// The sweep's three templates. sweep-full is sweep-visible with the hidden rows added;
// sweep-stripped is sweep-full with TGT's rows and the items no reader may read deleted as the owner.
const (
	sweepVisibleTemplate  = "sweep-visible"
	sweepFullTemplate     = "sweep-full"
	sweepStrippedTemplate = "sweep-stripped"
)

// The sweep world's projects, sessions and words.
const (
	// sweepTarget is the private project no reader may read. Only sweep-full holds it.
	sweepTarget = "TGT"
	// sweepGuest is the person TGT's access list names, whose access the access reads answer.
	sweepGuest = "sweep-guest@example.com"
	// sweepGroup is the access group TGT's access list names.
	sweepGroup = "sweep-keepers"
	// sweepNewOwner is the person the ownership transfer of a fresh project names its owner.
	sweepNewOwner = "sweep-owner@example.com"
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

// sweepReaderRoles are the five readers the sweep reads as; the world holds one credential
// for each (sweepWorld.readers).
var sweepReaderRoles = []string{
	"a full member whom the private project's access list does not name",
	"a limited member of one other project",
	"a personal token that lists one other project",
	"a broker token of a session of one other project",
	"the shared agent token",
}

// sweepItemKinds are the kinds of item the sweep hides, each of which sweepTarget holds one of
// (sweepWorld.targetItems).
var sweepItemKinds = []string{
	"issue", "project document", "document versions", "issue document", "comment", "reply",
	"message on an issue", "ask", "check result", "events", "upload image", "upload file",
	"search row", "search row's embedding", "backlink", "priority a TGT issue advances",
	"session working a TGT issue",
	"access list person", "access list group",
}

// sweepParentChainKinds are the three parent chains the hidden rows hold (sweepWorld.parentChains):
// a priority one issue states reaches the issues under it, so each chain crosses between TGT and
// LIST.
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
	// going request about every project, and search the record of rlsOwner's search of TGT
	// (searchRecord).
	direct, conversationFile, broadcast, going, search string
	// agentEvent is the event of no owner the direct message wrote (agent:<session>), tuple a
	// graph tuple joining a node of TGT to a person's node, which every open reader reads, and run
	// a deploy run of sweepTargetRepo.
	agentEvent, tuple, run int64
	// aliceToken is rlsOwner's personal token listing TGT.
	aliceToken string
	// accessPerson and accessGroup name the person and group on TGT's private access list.
	accessPerson, accessGroup string
	// spec is TGT-1's spec and block a block of it; notesSlug, guideSlug and fileSlug the slugs of
	// TGT-1's document, TGT's project document and the conversation's file; handoff the planning
	// handoff sweepTargetSession recorded on TGT-1; and nearCopy the near-copy gate's answer to a
	// create in TGT.
	spec, block, notesSlug, guideSlug, fileSlug, handoff, nearCopy string
	// listedNearCopy is the near-copy gate's answer to rlsOwner's create of LIST-8 under TGT-3, a
	// row of LIST's that every reader reads and that names TGT-3 its parent, the parent that
	// create named (masked to parent: null on read by leaveOutHiddenNearCopyParents).
	listedNearCopy string
	// guideCite is rlsOwner's remark on LIST-3, which every reader reads, citing TGT's project
	// document (dispatch://TGT/artifact/<guideSlug>), and fileCite her remark on LIST-3 citing the
	// conversation's file (dispatch://agent/<sweepTargetSession>/artifact/<fileSlug>): rows that
	// belong to no issue. Each is deleted once written, so no reader reads the citation's text,
	// and the events it wrote on LIST-3 name the cited row in references_changed, its id and its
	// address, which a reader reads with that node left out (maskChangedReferences).
	guideCite, fileCite string
}

// sweepSeeded is what each template's seed made, read by every world once storetest made the
// template (its sync.Once orders the seed's writes before every read).
var sweepSeeded struct {
	visible sweepVisibleRows
	hidden  sweepHiddenRows
}

// sweepClockAt is the moment the server's clock of every world of the test binary stands at: the
// moment the first world asked for it, once the templates that world reads were seeded, so both
// worlds that compare answers run on one moment.
var sweepClockAt = sync.OnceValue(func() time.Time { return time.Now().UTC().Truncate(time.Second) })

// sweepWorld is one clone of a sweep template, the server on it and what its credentials are.
type sweepWorld struct {
	*rlsServer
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
	// accessProjects numbers the fresh private projects used to test ownership transfers.
	accessProjects atomic.Int64
	// searchedFrom and searchedThrough are the oldest and the newest searched_at of the search
	// records the world was cloned with, read as the owner as it opens: the window the search
	// records' read names (getValues), which holds the template's records and none a request of
	// the sweep makes, each of which is its own caller's and no row of TGT.
	searchedFrom, searchedThrough time.Time
	// readers is the credential of each reader, by its role (sweepReaderRoles).
	readers map[string]sweepCredential
	// The control credentials, each a caller that reads its target and may make its operation:
	// rlsOwner's browser sign-in, which holds person and approve; her personal token listing TGT,
	// a bearer a handoff admits; sweepTargetSession's broker token, the session a delivery reached
	// and an own-session route names; TGT's own Legion daemon's broker token, which holds
	// legion-status and names TGT; and a CI job's results token for TGT on sweepTargetRepo. Only a
	// world of sweep-full holds aliceToken.
	alice, aliceToken, targetSession, targetDaemon, targetResults sweepCredential
	// accessService reads the access answers through the service-account-only routes.
	accessService sweepCredential
}

// sweepWorldOptions is what a sweep world is built of beside its template: the template it
// clones and what its server is built with beyond what every sweep world's is.
type sweepWorldOptions struct {
	// full clones sweep-full; a world of sweep-visible holds no hidden row. stripped clones
	// sweep-stripped, a copy of sweep-full with TGT's rows and the items no reader may read
	// deleted as the owner while every other value stays fixed.
	// stripped takes precedence over full when set.
	full     bool
	stripped bool
	// testHooks is Deps.TestHooksEnabled, which mounts the test-hook routes too, and
	// legionStatusScope Deps.LegionStatusScope; false is a deployment's own.
	testHooks, legionStatusScope bool
	// identity, when set, makes the sign-in of the server and of its document service on the
	// world's database, in place of the test header identity.
	identity func(database *store.Store) identity.Identity
	// oidc, when set, verifies a workload's service-account token (Deps.OIDC) in place of
	// service's verifier, and the world holds no accessService.
	oidc ServiceTokenVerifier
	// service is the access service account of the run of the sweep that builds the world, whose
	// verifier the world's server checks service-account tokens with where oidc is unset, and from
	// whose issuer the world mints its own accessService token.
	service *sweepAccessService
	// recordWrites makes the clone record the statements that write each table a judge's digests
	// read, before its server starts (recordSweepWrites).
	recordWrites bool
}

// sweepAccessService is the access service account of one run of the sweep: the issuer of its
// tokens and the verifier of them, made once for the run (newSweepAccessService) and shared by
// every world the run builds, since each issuer is a key, a server and a discovery fetch.
type sweepAccessService struct {
	issuer   *serviceTokenIssuer
	verifier ServiceTokenVerifier
}

// newSweepAccessService makes the access service account of a run of the sweep, whose issuer
// serves until t ends.
func newSweepAccessService(t *testing.T) *sweepAccessService {
	t.Helper()
	issuer := newServiceTokenIssuer(t)
	return &sweepAccessService{issuer: issuer, verifier: issuer.verifier(t)}
}

// newSweepWorld is a world of its own on a clone of sweep-full where full is set, else of
// sweep-visible, with a deployment's own route table and service as its access service account.
func newSweepWorld(t *testing.T, full bool, service *sweepAccessService) *sweepWorld {
	t.Helper()
	return newSweepWorldOn(t, sweepWorldOptions{full: full, service: service})
}

// newSweepWorldOn is a world of its own on a clone of the template options names, seeding each
// template first where no test of this binary has. storetest.OpenFromTemplate makes a template
// from one a test of this binary has asked for, so a world of sweep-full asks for sweep-visible
// first, and a world of sweep-stripped for sweep-visible and sweep-full, where no world of this
// binary has asked for it yet (sweepTemplatesAsked), and leaves that clone unused.
func newSweepWorldOn(t *testing.T, options sweepWorldOptions) *sweepWorld {
	t.Helper()
	full := options.full && !options.stripped
	visible := func() *store.Store {
		return storetest.OpenFrom(t, sweepVisibleTemplate, func(databaseURL string) error {
			return seedSweepTemplate(t, sweepVisibleTemplate, databaseURL, true, seedSweepVisible)
		})
	}
	fullClone := func() *store.Store {
		return storetest.OpenFromTemplate(t, sweepFullTemplate, sweepVisibleTemplate, func(databaseURL string) error {
			return seedSweepTemplate(t, sweepFullTemplate, databaseURL, false, seedSweepHidden)
		})
	}
	var database *store.Store
	switch {
	case options.stripped:
		sweepAskFirst(sweepVisibleTemplate, visible)
		sweepAskFirst(sweepFullTemplate, fullClone)
		database = storetest.OpenFromTemplate(t, sweepStrippedTemplate, sweepFullTemplate, func(databaseURL string) error {
			return seedSweepStrippedTemplate(t, databaseURL)
		})
	case full:
		sweepAskFirst(sweepVisibleTemplate, visible)
		database = fullClone()
		sweepTemplatesAsked.Store(sweepFullTemplate, true)
	default:
		database = visible()
		sweepTemplatesAsked.Store(sweepVisibleTemplate, true)
	}
	if options.recordWrites {
		recordSweepWrites(t, database)
	}
	fakeListenerURL, listener := newFakeListener(t, nil, nil)
	world := &sweepWorld{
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
	verifier := options.oidc
	if verifier == nil {
		verifier = options.service.verifier
		world.accessService = sweepBearer("the access service account", options.service.issuer.mint(t, serviceTokenAudience))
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
		oidc:              verifier,
		admins:            []string{rlsOwner},
		accessAccounts:    []string{serviceTokenSubject},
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

// sweepTemplatesAsked is each sweep template a world of this binary has asked storetest for, which
// a template made from it may then be made from (newSweepWorldOn).
var sweepTemplatesAsked sync.Map

// sweepAskFirst asks storetest for the template of key by open, and leaves its clone unused, where
// no world of this binary has asked for it yet.
func sweepAskFirst(key string, open func() *store.Store) {
	if _, asked := sweepTemplatesAsked.Load(key); !asked {
		open()
		sweepTemplatesAsked.Store(key, true)
	}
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

// targetItems is TGT's item of each kind the sweep hides, by kind (sweepItemKinds). A world of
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
		"access list person": {"the person on TGT's access list", "",
			`select exists (select 1 from project_access where project_key = $1 and principal_kind = 'person' and principal = $2)`,
			[]any{sweepTarget, rows.accessPerson}},
		"access list group": {"the group on TGT's access list", "",
			`select exists (select 1 from project_access where project_key = $1 and principal_kind = 'group' and principal = $2)`,
			[]any{sweepTarget, rows.accessGroup}},
	}
}

// ownRuleItems is, for each row-security class whose rule has a part of the item's own beside
// its project's (sweepClassRules), an item outside LIST's own rows that this part hides from every
// reader: an item of no project (a conversation's file and message, its event and node, a
// broadcast, a going request about every project), the record of rlsOwner's search of TGT, a
// session that works TGT alone, a delivery run of TGT's repository, or a row a readable LIST item holds whose other end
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
		store.RowSecuritySearchRecords: {"the record of rlsOwner's search of TGT", rows.search,
			sweepRowByID("search_records", "id", "::uuid"), []any{rows.search}},
	}
}

// sweepParentChain is one parent chain the hidden rows hold (sweepParentChainKinds): the chain's
// TGT issue, which no reader reads, the chain's LIST issues, which every reader reads, and the
// statement, read as the owner, that the chain is stored: each parent it names, and the priority
// its top states.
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
// reads every hidden item, her token listing TGT and TGT's daemon TGT's issue,
// sweepTargetSession's token TGT's issue and its own session's projects, and TGT's results token
// TGT's issue.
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
	t.Logf("seeded the %s template in %s, its server's shutdown included", key, time.Since(began).Round(time.Millisecond))
	return nil
}

// seedSweepStrippedTemplate makes sweep-stripped from a file copy of sweep-full: it deletes every
// row of project TGT and every item no reader may read as the owner (stripSweepHidden), refreshes
// search coverage counts from the kept rows, and verifies that every kept issue's updated_at,
// last_seq and last_event_at stayed fixed. It logs, per table, how many rows matching
// sweepTargetRows remain, the rows the doc comment of stripSweepHidden names; the comparison
// of the two worlds, not this log, judges what a reader is answered from them.
func seedSweepStrippedTemplate(t *testing.T, databaseURL string) error {
	t.Helper()
	began := time.Now()
	stripped := t.Run("seed the "+sweepStrippedTemplate+" template", func(t *testing.T) {
		database, err := store.Open(context.Background(), databaseURL)
		if err != nil {
			t.Fatalf("open the %s template: %v", sweepStrippedTemplate, err)
		}
		t.Cleanup(database.Pool.Close)
		stripSweepHidden(t, database)
	})
	if !stripped {
		return errors.New("its seed failed: the subtest \"seed the " + sweepStrippedTemplate + " template\" says why")
	}
	t.Logf("seeded the %s template in %s", sweepStrippedTemplate, time.Since(began).Round(time.Millisecond))
	return nil
}

// keptIssueState is the mutable metadata of a readable issue that stripSweepHidden holds fixed.
type keptIssueState struct {
	key         string
	updatedAt   time.Time
	lastSeq     int
	lastEventAt *time.Time
}

// stripSweepHidden removes every row of project TGT and every item no reader may read from a
// clone of sweep-full, as the owner, holding every other row and value fixed.
//
// The tables to strip are discovered from the catalog (information_schema.columns) and ordered by
// foreign-key dependencies (pg_constraint), with user triggers disabled on every public table for
// the transaction and re-enabled before commit (the pod's test role may not set
// session_replication_role, 42501). Disabling user triggers prevents a link-column update
// (issues.parent_key = null) or a delete from moving a kept row's timestamps or counters or from
// queueing background work. After the commit, fillCoverageCounts recalculates the coverage counts
// from the kept rows so no deleted TGT item or hidden session file stays counted.
//
// Rows matching sweepTargetRows (`\mTGT\M|wombat`) that intentionally stay after the strip, each
// readable by the five readers:
//   - delivery_settings: the single deployment settings row whose deploy_repo names acme/wombat
//     (sweepPublic: every reader reads GET /api/v1/settings/delivery and GET /api/v2/settings/delivery).
//   - events on LIST-4..LIST-7: LIST-4's and LIST-7's issue.updated events whose stored payload
//     names a TGT parent (kept, and masked to parent: null on read by maskHiddenIssueEvents), and
//     LIST-5's and LIST-6's child.added and child.status events whose
//     stored payload names a TGT child (left out of each page by servedEventsCondition and of each
//     live frame by maskHiddenIssueEvents because the child issue is gone/unseen, keeping LIST-5's
//     and LIST-6's last_seq and last_event_at fixed).
//   - events on LIST-8: its issue.created event, whose stored payload names TGT-3, the parent its
//     create named, masked to parent: null on read by maskHiddenIssueEvents as LIST-4's and
//     LIST-7's are. The near-copy gate's answer to that create stays too, a row of LIST's, with the
//     TGT parent it named set to null as a kept issue's is.
//   - events on LIST-3: the events of rlsOwner's two deleted remarks (guideCite, fileCite) whose
//     stored references_changed names TGT's project document and sweepTargetSession's file, each
//     by its id and its address (that node left out on read by maskChangedReferences, since no
//     reader reads either row and no row holds either once stripped).
//   - going_requests (if a reader had asked about asked_project TGT): none in the template, and
//     only rlsOwner's going request about every project is stripped.
func stripSweepHidden(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()

	readKeptIssues := func() []keptIssueState {
		rows, err := database.Pool.Query(ctx, `
			select key, updated_at, last_seq, last_event_at
			from issues
			where project_key <> $1
			order by key`, sweepTarget)
		if err != nil {
			t.Fatalf("read kept issues: %v", err)
		}
		defer rows.Close()
		var kept []keptIssueState
		for rows.Next() {
			var row keptIssueState
			if err := rows.Scan(&row.key, &row.updatedAt, &row.lastSeq, &row.lastEventAt); err != nil {
				t.Fatalf("scan kept issue: %v", err)
			}
			kept = append(kept, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate kept issues: %v", err)
		}
		return kept
	}
	beforeIssues := readKeptIssues()

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin strip transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Discover every public base table, its columns, and its foreign-key order from the catalog.
	tableCols := catalogTableColumns(t, ctx, tx)
	fkOrder := catalogDeleteOrder(t, ctx, tx, slices.Sorted(maps.Keys(tableCols)))

	// Identify every hidden entity set in sweep-full before deleting anything:
	//   - TGT issues
	//   - sessions that acted in TGT alone (in session_projects for TGT and no other project)
	//   - TGT's artifacts (project_key = TGT, issue_key in TGT issues, or session_id in TGT sessions)
	//   - TGT's comments, asks, messages, broadcasts, going_requests, check_results, search_records
	//   - TGT's repositories (projects.default_repo and repo_projects for TGT, excluding any repo
	//     mapped to a kept project)
	tgtIssues := queryTextSlice(t, ctx, tx, `select key from issues where project_key = $1 order by key`, sweepTarget)
	tgtSessions := queryTextSlice(t, ctx, tx, `
		select distinct sp.session_id
		from session_projects sp
		where sp.project_key = $1
		  and not exists (
			select 1 from session_projects other
			where other.session_id = sp.session_id and other.project_key <> $1
		  )
		order by sp.session_id`, sweepTarget)
	tgtRepos := queryTextSlice(t, ctx, tx, `
		select distinct repo from (
			select default_repo as repo from projects where key = $1 and default_repo is not null
			union
			select repo from repo_projects where project = $1
			union
			select repo from issues where project_key = $1 and repo is not null
		) r
		where repo is not null and repo <> ''
		  and not exists (select 1 from repo_projects rp where rp.repo = r.repo and rp.project <> $1)
		  and not exists (select 1 from projects p where p.default_repo = r.repo and p.key <> $1)
		order by repo`, sweepTarget)
	tgtArtifacts := queryTextSlice(t, ctx, tx, `
		select id::text from artifacts
		where project_key = $1
		   or issue_key = any($2)
		   or session_id = any($3)
		order by id`, sweepTarget, tgtIssues, tgtSessions)
	tgtArtifactRefs := queryTextSlice(t, ctx, tx, `
		select ref_key from artifacts
		where id::text = any($1) and ref_key is not null and ref_key <> ''
		order by ref_key`, tgtArtifacts)
	tgtComments := queryTextSlice(t, ctx, tx, `
		select id::text from comments
		where issue_key = any($1) or artifact_id::text = any($2)
		order by id`, tgtIssues, tgtArtifacts)
	tgtAsks := queryTextSlice(t, ctx, tx, `
		select id::text from asks
		where issue_key = any($1) or artifact_id::text = any($2) or block_artifact_id::text = any($2)
		order by id`, tgtIssues, tgtArtifacts)
	tgtMessages := queryTextSlice(t, ctx, tx, `
		select id::text from messages
		where issue_key = any($1)
		   or (issue_key is null and (
			target = any($2)
			or (author->>'kind' = 'session' and author->>'id' = any($3))
		   ))
		order by id`, tgtIssues, prefixAll("session:", tgtSessions), tgtSessions)
	tgtBroadcasts := queryTextSlice(t, ctx, tx, `
		select distinct b.id::text
		from broadcasts b
		where exists (select 1 from messages m where m.broadcast_id = b.id and m.id::text = any($1))
		  and not exists (select 1 from messages m where m.broadcast_id = b.id and not (m.id::text = any($1)))
		order by b.id::text`, tgtMessages)
	tgtCheckResults := queryTextSlice(t, ctx, tx, `
		select id::text from check_results
		where issue_key = any($1) or check_issue_key = any($1) or check_artifact_id::text = any($2)
		order by id`, tgtIssues, tgtArtifacts)
	tgtGoing := queryTextSlice(t, ctx, tx, `
		select id::text from going_requests
		where project = $1
		   or (project = '' and author->>'id' = $2)
		order by id`, sweepTarget, rlsOwner)
	tgtSearchRecords := queryTextSlice(t, ctx, tx, `
		select id::text from search_records
		where filters->>'project' = $1
		   or (filters->'projects') ? $1
		   or (coalesce(filters->>'project', '') = '' and not (filters ? 'projects') and caller_kind = 'user' and caller_id = $2)
		order by id`, sweepTarget, rlsOwner)

	// Disable user triggers on every table that has one, re-enabling them before commit so no
	// strip statement moves a kept row or queues background work.
	triggerTables := queryTextSlice(t, ctx, tx, `
		select distinct tgrelid::regclass::text
		from pg_trigger
		where not tgisinternal and tgrelid::regclass::text not like 'pg_%'
		order by 1`)
	for _, tbl := range triggerTables {
		if _, err := tx.Exec(ctx, "alter table "+tbl+" disable trigger user"); err != nil {
			t.Fatalf("disable user triggers on %s: %v", tbl, err)
		}
	}

	exec := func(what, sql string, args ...any) {
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("strip %s: %v", what, err)
		}
	}

	// Null out cross-project links from kept rows into TGT rows before deleting TGT rows:
	// a readable issue's parent_key naming a TGT issue is a private link.
	exec("kept issues.parent_key naming TGT",
		`update issues set parent_key = null where project_key <> $1 and parent_key = any($2)`,
		sweepTarget, tgtIssues)
	// A kept near-copy record whose parent_key names a TGT issue holds the same link, the parent
	// its create named: the record stays, as the issue its create filed stays, so its parent is set
	// to null before the generic delete below, which takes every row whose parent_key names one.
	exec("kept near_copy_checks.parent_key naming TGT",
		`update near_copy_checks set parent_key = null where project_key <> $1 and parent_key = any($2)`,
		sweepTarget, tgtIssues)
	// Clear self-referential FKs among deleted rows so deletes need no recursive ordering.
	exec("deleted comments self-refs",
		`update comments set reply_to = null, answers = null where id::text = any($1)`, tgtComments)
	exec("deleted asks handed_back_reply_id",
		`update asks set handed_back_reply_id = null where id::text = any($1)`, tgtAsks)
	exec("deleted messages in_reply_to",
		`update messages set in_reply_to = null where id::text = any($1)`, tgtMessages)
	exec("deleted issues parent_key",
		`update issues set parent_key = null where key = any($1)`, tgtIssues)

	// Build the set of hidden graph_nodes so graph_tuples, refs, priority_tuples and
	// workflow_nodes/tuples pointing at any hidden node are removed cleanly.
	tgtNodeIDs := slices.Concat(
		tgtIssues, tgtArtifacts, tgtArtifactRefs, tgtComments, tgtAsks, tgtMessages, tgtSessions,
		[]string{sweepTarget},
	)
	var tgtGraphNodes [][2]string
	{
		rows, err := tx.Query(ctx, `
			select kind, id from graph_nodes
			where project_key = $1
			   or (parties is not null and parties && $2)
			   or id = any($3)
			   or (kind = 'session' and id = any($4))
			   or (kind = 'project' and id = $1)
			   or (kind = 'issue' and id = any($5))
			   or (kind = 'artifact' and (id = any($6) or id = any($7)))
			   or (kind = 'component' and id like $1 || '/%')
			   or (kind = 'block' and (id like $1 || '-%' or id like $1 || '/%'))`,
			sweepTarget, prefixAll("session:", tgtSessions), tgtNodeIDs, tgtSessions, tgtIssues, tgtArtifacts, tgtArtifactRefs)
		if err != nil {
			t.Fatalf("find hidden graph_nodes: %v", err)
		}
		for rows.Next() {
			var k, id string
			if err := rows.Scan(&k, &id); err != nil {
				rows.Close()
				t.Fatalf("scan hidden graph_node: %v", err)
			}
			tgtGraphNodes = append(tgtGraphNodes, [2]string{k, id})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate hidden graph_nodes: %v", err)
		}
	}
	tgtGraphKinds := make([]string, len(tgtGraphNodes))
	tgtGraphIDs := make([]string, len(tgtGraphNodes))
	for i, n := range tgtGraphNodes {
		tgtGraphKinds[i], tgtGraphIDs[i] = n[0], n[1]
	}

	// Walk every public table in FK-safe child-before-parent order and delete every hidden row
	// according to its catalog columns.
	for _, table := range fkOrder {
		cols := tableCols[table]
		ident := pgx.Identifier{table}.Sanitize()

		switch table {
		case "access_groups", "access_group_members":
			// Groups are deployment-wide; only TGT's project_access row that lists a group is stripped.
			continue
		case "delivery_settings", "people", "schema_migrations":
			// Deployment settings, identity and migration catalog stay fixed.
			continue
		case "agent_tokens":
			// Delete rlsOwner's personal token listing TGT alone (seeded by seedSweepHidden).
			exec(table, `delete from agent_tokens where $1 = any(projects)`, sweepTarget)
			continue
		case "request_keys":
			// Delete idempotency entries of requests targeting TGT or its hidden session.
			exec(table, `delete from request_keys where path ~ $1 or response::text ~ $1`, sweepTargetRows)
			continue
		case "events":
			// Delete TGT's project/issue/artifact events and no-owner events of TGT's hidden
			// sessions/messages. Keep LIST-4..LIST-7's own events.
			// LIST-8's own events, which name TGT-3 its parent, stay with them.
			exec(table, `
				delete from events
				where project_key = $1
				   or issue_key = any($2)
				   or artifact_id::text = any($3)
				   or (issue_key is null and artifact_id is null and project_key is null and (
					payload->>'id' = any($4)
					or payload->>'message_id' = any($4)
					or payload->>'target' = any($5)
					or payload->>'session_id' = any($6)
				   ))`,
				sweepTarget, tgtIssues, tgtArtifacts, tgtMessages, prefixAll("session:", tgtSessions), tgtSessions)
			continue
		case "graph_tuples":
			exec(table, `
				delete from graph_tuples
				where (from_kind, from_id) in (select * from unnest($1::text[], $2::text[]))
				   or (to_kind, to_id) in (select * from unnest($1::text[], $2::text[]))
				   or from_id = any($3) or to_id = any($3)`,
				tgtGraphKinds, tgtGraphIDs, tgtNodeIDs)
			continue
		case "graph_nodes":
			exec(table, `
				delete from graph_nodes
				where (kind, id) in (select * from unnest($1::text[], $2::text[]))`,
				tgtGraphKinds, tgtGraphIDs)
			continue
		case "priority_tuples":
			exec(table, `
				delete from priority_tuples
				where (from_kind = 'issue' and from_id = any($1))
				   or (to_kind = 'issue' and to_id = any($1))`, tgtIssues)
			continue
		case "refs":
			exec(table, `
				delete from refs
				where from_id = any($1) or to_id = any($1)`, tgtNodeIDs)
			continue
		case "embeddings":
			ownerKeys := slices.Concat(
				tgtIssues, tgtArtifacts,
				prefixAll("comment/", tgtComments),
				prefixAll("ask/", tgtAsks),
				prefixAll("message/", tgtMessages),
			)
			exec(table, `
				delete from embeddings
				where project_key = $1
				   or id = any($2)
				   or split_part(id, '#', 1) = any($3)`,
				sweepTarget, tgtNodeIDs, ownerKeys)
			continue
		case "embedding_window_states":
			ownerKeys := slices.Concat(
				tgtIssues, tgtArtifacts,
				prefixAll("comment/", tgtComments),
				prefixAll("ask/", tgtAsks),
				prefixAll("message/", tgtMessages),
			)
			exec(table, `delete from embedding_window_states where owner_key = any($1)`, ownerKeys)
			continue
		case "search_items":
			exec(table, `
				delete from search_items
				where project_key = $1 or issue_key = any($2) or id = any($3)`,
				sweepTarget, tgtIssues, tgtNodeIDs)
			continue
		case "search_items_queue":
			exec(table, `delete from search_items_queue where item_id = any($1)`, tgtNodeIDs)
			continue
		case "search_term_queue":
			exec(table, `
				delete from search_term_queue
				where issue_key = any($1) or artifact_id::text = any($2) or item_id::text = any($3)`,
				tgtIssues, tgtArtifacts, slices.Concat(tgtComments, tgtAsks, tgtMessages))
			continue
		case "block_grammar_owed", "refs_forms_owed", "refs_grammar_owed":
			exec(table, fmt.Sprintf(`delete from %s where id::text = any($1)`, ident),
				slices.Concat(tgtArtifacts, tgtComments, tgtAsks, tgtMessages))
			continue
		case "search_coverage_project_counts", "search_coverage_project_deltas":
			exec(table, fmt.Sprintf(`delete from %s where project_key = $1`, ident), sweepTarget)
			continue
		case "search_coverage_issues":
			exec(table, `delete from search_coverage_issues where project_key = $1 or key = any($2)`, sweepTarget, tgtIssues)
			continue
		case "workflow_tuples":
			exec(table, `delete from workflow_tuples where from_id = any($1) or to_id = any($1)`, tgtNodeIDs)
			continue
		case "workflow_nodes":
			exec(table, `delete from workflow_nodes where id = any($1) or attributes->>'issue' = any($2)`, tgtNodeIDs, tgtIssues)
			continue
		case "search_records":
			exec(table, `delete from search_records where id::text = any($1)`, tgtSearchRecords)
			continue
		case "search_opened_hits":
			exec(table, `delete from search_opened_hits where search_id::text = any($1)`, tgtSearchRecords)
			continue
		case "going_requests":
			exec(table, `delete from going_requests where id::text = any($1)`, tgtGoing)
			continue
		case "broadcasts":
			exec(table, `delete from broadcasts where id::text = any($1)`, tgtBroadcasts)
			continue
		case "projects":
			exec(table, `delete from projects where key = $1`, sweepTarget)
			continue
		case "issues":
			exec(table, `delete from issues where key = any($1)`, tgtIssues)
			continue
		case "artifacts":
			exec(table, `delete from artifacts where id::text = any($1)`, tgtArtifacts)
			continue
		case "comments":
			exec(table, `delete from comments where id::text = any($1)`, tgtComments)
			continue
		case "asks":
			exec(table, `delete from asks where id::text = any($1)`, tgtAsks)
			continue
		case "messages":
			exec(table, `delete from messages where id::text = any($1)`, tgtMessages)
			continue
		case "check_results":
			exec(table, `delete from check_results where id::text = any($1)`, tgtCheckResults)
			continue
		}

		// Generic catalog-driven predicates from information_schema.columns.
		var clauses []string
		var args []any
		add := func(cond string, arg any) {
			args = append(args, arg)
			clauses = append(clauses, fmt.Sprintf(cond, len(args)))
		}
		if cols["project_key"] {
			add("project_key = $%d", sweepTarget)
		}
		if cols["project"] {
			add("project = $%d", sweepTarget)
		}
		if cols["issue_key"] {
			add("issue_key = any($%d)", tgtIssues)
		}
		if cols["source_issue_key"] {
			add("source_issue_key = any($%d)", tgtIssues)
		}
		if cols["suggested_issue_key"] {
			add("suggested_issue_key = any($%d)", tgtIssues)
		}
		if cols["check_issue_key"] {
			add("check_issue_key = any($%d)", tgtIssues)
		}
		if cols["target_key"] {
			add("target_key = any($%d)", tgtIssues)
		}
		if cols["from_key"] {
			add("from_key = any($%d)", tgtIssues)
		}
		if cols["to_key"] {
			add("to_key = any($%d)", tgtIssues)
		}
		if cols["issue"] {
			add("issue = any($%d)", tgtIssues)
		}
		if cols["parent_key"] {
			add("parent_key = any($%d)", tgtIssues)
		}
		if cols["artifact_id"] {
			add("artifact_id::text = any($%d)", tgtArtifacts)
		}
		if cols["source_artifact_id"] {
			add("source_artifact_id::text = any($%d)", tgtArtifacts)
		}
		if cols["block_artifact_id"] {
			add("block_artifact_id::text = any($%d)", tgtArtifacts)
		}
		if cols["check_artifact_id"] {
			add("check_artifact_id::text = any($%d)", tgtArtifacts)
		}
		if cols["comment_id"] {
			add("comment_id::text = any($%d)", tgtComments)
		}
		if cols["ask_id"] {
			add("ask_id::text = any($%d)", tgtAsks)
		}
		if cols["source_ask_id"] {
			add("source_ask_id::text = any($%d)", tgtAsks)
		}
		if cols["message_id"] {
			add("message_id::text = any($%d)", tgtMessages)
		}
		if cols["result_id"] {
			add("result_id::text = any($%d)", tgtCheckResults)
		}
		if cols["request_id"] && (table == "going_events" || table == "going_request_posts") {
			add("request_id::text = any($%d)", tgtGoing)
		}
		if cols["session_id"] {
			add("session_id = any($%d)", tgtSessions)
		}
		if cols["session"] {
			add("session = any($%d)", tgtSessions)
		}
		if cols["repo"] {
			add("repo = any($%d)", tgtRepos)
		}
		if cols["repository"] {
			add("repository = any($%d)", tgtRepos)
		}
		if cols["key"] && table == "embedding_issue_sources" {
			add("key = any($%d)", tgtIssues)
		}
		if len(clauses) == 0 {
			continue
		}
		exec(table, fmt.Sprintf("delete from %s where %s", ident, strings.Join(clauses, " or ")), args...)
	}

	// Re-enable user triggers in the same transaction before commit.
	for _, tbl := range triggerTables {
		if _, err := tx.Exec(ctx, "alter table "+tbl+" enable trigger user"); err != nil {
			t.Fatalf("enable user triggers on %s: %v", tbl, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit strip transaction: %v", err)
	}

	// Recalculate search coverage counts from the kept rows so no deleted TGT item or hidden
	// session file remains counted in search_coverage_project_counts or deltas.
	fillCoverageCounts(t, database)

	// Verify kept issues kept their exact updated_at, last_seq and last_event_at.
	afterIssues := readKeptIssues()
	if len(afterIssues) != len(beforeIssues) {
		t.Fatalf("kept issue count changed across strip: before=%d after=%d", len(beforeIssues), len(afterIssues))
	}
	for i := range beforeIssues {
		b, a := beforeIssues[i], afterIssues[i]
		sameLastEvent := (b.lastEventAt == nil && a.lastEventAt == nil) ||
			(b.lastEventAt != nil && a.lastEventAt != nil && b.lastEventAt.Equal(*a.lastEventAt))
		if b.key != a.key || !b.updatedAt.Equal(a.updatedAt) || b.lastSeq != a.lastSeq || !sameLastEvent {
			t.Fatalf("kept issue %s moved across strip: before=(updated_at=%s last_seq=%d last_event_at=%v) after=(updated_at=%s last_seq=%d last_event_at=%v)",
				b.key, b.updatedAt, b.lastSeq, b.lastEventAt, a.updatedAt, a.lastSeq, a.lastEventAt)
		}
	}

	// Log, per table, how many rows still match sweepTargetRows (`\mTGT\M|wombat`) after the strip:
	// the rows that intentionally stay (the doc comment above lists them). The log asserts nothing.
	var residualTables []string
	for _, table := range slices.Sorted(maps.Keys(tableCols)) {
		var count int
		query := fmt.Sprintf(`select count(*) from %s t where t::text ~ $1`, pgx.Identifier{table}.Sanitize())
		if table == "going_requests" {
			query = `select count(*) from going_requests t where (to_jsonb(t) - 'asked_project')::text ~ $1`
		}
		if err := database.Pool.QueryRow(ctx, query, sweepTargetRows).Scan(&count); err != nil {
			t.Fatalf("count post-strip matches in %s: %v", table, err)
		}
		if count > 0 {
			residualTables = append(residualTables, fmt.Sprintf("%s=%d", table, count))
		}
	}
	t.Logf("sweep-stripped rows still matching %s: %s", sweepTargetRows, strings.Join(residualTables, ", "))
}

// catalogTableColumns returns every base table in schema public mapped to its set of column names.
func catalogTableColumns(t *testing.T, ctx context.Context, tx pgx.Tx) map[string]map[string]bool {
	t.Helper()
	rows, err := tx.Query(ctx, `
		select c.table_name, c.column_name
		from information_schema.columns c
		join information_schema.tables t
		  on t.table_schema = c.table_schema and t.table_name = c.table_name and t.table_type = 'BASE TABLE'
		where c.table_schema = 'public'
		order by c.table_name, c.ordinal_position`)
	if err != nil {
		t.Fatalf("read public schema columns: %v", err)
	}
	defer rows.Close()
	cols := map[string]map[string]bool{}
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatalf("scan public schema column: %v", err)
		}
		if cols[table] == nil {
			cols[table] = map[string]bool{}
		}
		cols[table][col] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate public schema columns: %v", err)
	}
	return cols
}

// catalogDeleteOrder orders tables so every referencing (child) table precedes every referenced
// (parent) table according to pg_constraint foreign keys in schema public. Self-references and
// cycles (such as asks <-> comments) are broken deterministically in alphabetical order.
func catalogDeleteOrder(t *testing.T, ctx context.Context, tx pgx.Tx, tables []string) []string {
	t.Helper()
	rows, err := tx.Query(ctx, `
		select distinct conrelid::regclass::text, confrelid::regclass::text
		from pg_constraint
		where contype = 'f' and connamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read foreign keys: %v", err)
	}
	defer rows.Close()
	childrenOf := map[string][]string{}
	inDegree := map[string]int{}
	for _, tbl := range tables {
		inDegree[tbl] = 0
	}
	for rows.Next() {
		var child, parent string
		if err := rows.Scan(&child, &parent); err != nil {
			t.Fatalf("scan foreign key: %v", err)
		}
		child = strings.TrimPrefix(child, "public.")
		parent = strings.TrimPrefix(parent, "public.")
		if child == parent {
			continue
		}
		if _, ok := inDegree[child]; !ok {
			continue
		}
		if _, ok := inDegree[parent]; !ok {
			continue
		}
		// Edge child -> parent (child must be deleted before parent).
		childrenOf[child] = append(childrenOf[child], parent)
		inDegree[parent]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate foreign keys: %v", err)
	}
	// Kahn's topological sort with alphabetical tie-breaking; break remaining cycles alphabetically.
	var order []string
	placed := map[string]bool{}
	for len(order) < len(tables) {
		var ready []string
		for _, tbl := range tables {
			if !placed[tbl] && inDegree[tbl] == 0 {
				ready = append(ready, tbl)
			}
		}
		if len(ready) == 0 {
			// Break any mutual FK cycle (asks <-> comments) by picking the first unplaced table.
			for _, tbl := range tables {
				if !placed[tbl] {
					ready = append(ready, tbl)
					break
				}
			}
		}
		for _, tbl := range ready {
			placed[tbl] = true
			order = append(order, tbl)
			for _, parent := range childrenOf[tbl] {
				inDegree[parent]--
			}
		}
	}
	return order
}

func queryTextSlice(t *testing.T, ctx context.Context, tx pgx.Tx, sql string, args ...any) []string {
	t.Helper()
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("query text slice (%s): %v", sql, err)
	}
	defer rows.Close()
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect text slice: %v", err)
	}
	return out
}

func prefixAll(prefix string, items []string) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = prefix + item
	}
	return out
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
	// These people and the group are deployment-wide. Only the grants in TGT's list are private.
	seedPeople(t, s.database, sweepGuest, sweepNewOwner)
	s.asOK(t, rlsOwner, http.MethodPut, "/api/v1/access-groups/"+sweepGroup, accessGroupInput{Members: []string{}}, http.StatusOK)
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
// are written and then made private with rlsOwner its owner, holding the person and group grants
// on its access list, an item of each kind the sweep hides (sweepItemKinds), and the rows each
// counted read counts for rlsOwner;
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
	// LIST-8, filed under TGT-3 by a create that names it, so the near-copy gate's answer to that
	// create is a row of LIST's whose parent is a TGT issue (listedNearCopy).
	filedUnder := rows.issues[2]
	filed := createdIssue(t, "file LIST's issue under "+filedUnder, s.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": sweepListed, "title": "The " + sweepListedWord + " issue filed under a hidden parent", "force": true, "parent": filedUnder,
	})).Key
	rows.listedNearCopy = s.text(t, `select id::text from near_copy_checks where issue_key = $1 and parent_key = $2`, filed, filedUnder)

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
	// to it, a going request about every project and the record of rlsOwner's search of TGT,
	// which the server stores once the search has answered (settle waits for it). While a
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
	// rlsOwner's two remarks on LIST-3 that cite a row of TGT's and a file of sweepTargetSession's,
	// each deleted once written (guideCite, fileCite). The comment.created each wrote names the cited
	// row's id in references_changed, or the rows prove nothing.
	citing := visible.listIssues[2]
	cite := func(ref, cited string) string {
		id := createThreadComment(t, s.handler, citing, map[string]any{"body": "The remark cites " + ref + "."}, rlsOwner).ID
		if named := s.int64Of(t, "the events of the remark on "+citing+" that name "+cited, `
			select count(*) from events
			where issue_key = $1 and type = 'comment.created' and payload->>'id' = $2
			  and payload->'`+model.ReferencesChangedKey+`' @> jsonb_build_array(jsonb_build_object('id', $3::text))`,
			citing, id, cited); named != 1 {
			t.Fatalf("the comment.created of the remark on %s citing %s names the cited row %s %d times, want once", citing, ref, cited, named)
		}
		s.asOK(t, rlsOwner, http.MethodDelete, "/api/v1/comments/"+id, nil, http.StatusOK)
		return id
	}
	rows.guideCite = cite("dispatch://"+sweepTarget+"/artifact/"+rows.guideSlug, rows.guide)
	rows.fileCite = cite("dispatch://agent/"+sweepTargetSession+"/artifact/"+rows.fileSlug, rows.conversationFile)

	makeRLSPrivate(t, s.database, s.deps.Events, sweepTarget)
	rows.accessPerson, rows.accessGroup = sweepGuest, sweepGroup
	listOnProject(t, s.database, sweepTarget, "person", rows.accessPerson)
	listOnProject(t, s.database, sweepTarget, "group", rows.accessGroup)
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
// waits for. The search names TGT, so its record is TGT's (searchRecordSeenSQL), where a record
// that names no project is of no project, which its own rule gives to its maker and to a reader who
// sees every project.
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
	logins := tourMachineLogins(rlsOwner)
	for i := range logins {
		logins[i].IssuedAt = sweepClockAt()
		logins[i].ExpiresAt = sweepClockAt().Add(time.Hour)
	}
	broker.answer(http.MethodGet, "/v1/launcher-credentials", http.StatusOK,
		wire.LauncherCredentialsResponse{Credentials: logins})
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
