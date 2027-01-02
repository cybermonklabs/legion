//go:build testhooks

// Package apptest composes Dispatch's router over the module list of package app for a test. New
// mounts it on a recording mux, with no database and an in-memory people store unless an option
// gives a database, header identity and the test hooks on, so a test reads every route the server
// registers from the mounting itself.
// RegisterModules mounts a test's own server over the list, Table is the composed routes, and
// VisitsOf holds a walk to each route of its class.
package apptest

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Server is the router composed over a module list and mounted on Mux, with the routes the
// composition composed.
type Server struct {
	Mux      *routing.RecordingMux
	Composed []app.ComposedRoute
}

// Option changes what New composes.
type Option func(*settings)

type settings struct {
	modules     []app.Module
	sets        []*routing.Set
	noTestHooks bool
	database    *store.Store
	tokens      *ciphertoken.Verifier
	router      func(*routes.AppContextOptions)
}

// WithModule adds module to New's copy of the module list.
func WithModule(module app.Module) Option {
	return func(set *settings) { set.modules = append(set.modules, module) }
}

// WithSet adds set, the operations that a module of WithModule declares, to New's copy of the list of
// sets, so that the served document states them and an unbound one is refused.
func WithSet(set *routing.Set) Option {
	return func(chosen *settings) { chosen.sets = append(chosen.sets, set) }
}

// WithoutTestHooks composes the server a deployment serves, with no test hook.
func WithoutTestHooks() Option {
	return func(set *settings) { set.noTestHooks = true }
}

// WithDatabase serves New's router over database, which keeps its people too.
func WithDatabase(database *store.Store) Option {
	return func(set *settings) { set.database = database }
}

// WithBrokerTokens lets the credentials that tokens verifies call New's router.
func WithBrokerTokens(tokens *ciphertoken.Verifier) Option {
	return func(set *settings) { set.tokens = tokens }
}

// WithRouter changes the options of New's router.
func WithRouter(change func(*routes.AppContextOptions)) Option {
	return func(set *settings) { set.router = change }
}

// New composes the API once over the module list as each option changes it, for the router's own
// dependencies, failing the test on a fault of the composition, then mounts the router on a
// recording mux and waits for the API's background work once the test's lifetime has ended.
func New(t testing.TB, options ...Option) Server {
	t.Helper()
	set := settingsOf(options)
	var composition app.Composition
	mux := &routing.RecordingMux{}
	background := routes.MountOn(appContext(t, set), mux, set.mount(t, &composition), roles.All)
	testcleanup.Add(t, background.Wait)
	return Server{Mux: mux, Composed: composition.Routes}
}

// NewHandler is the whole handler of the router that New composes, with the layers in front of its mux,
// such as the check of a cookie's origin.
func NewHandler(t testing.TB, options ...Option) http.Handler {
	t.Helper()
	set := settingsOf(options)
	handler, background := routes.New(appContext(t, set), set.mount(t, new(app.Composition)), roles.All)
	testcleanup.Add(t, background.Wait)
	return handler
}

func settingsOf(options []Option) settings {
	set := settings{modules: app.Modules(), sets: humadoc.Sets()}
	for _, option := range options {
		option(&set)
	}
	return set
}

func (set settings) mount(t testing.TB, composition *app.Composition) routes.APIMount {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
		*composition = app.BuildSets(set.modules, set.sets, deps)
		if len(composition.Faults) > 0 {
			t.Fatalf("the composition refused the module list: %s", strings.Join(composition.Faults, "; "))
		}
		return composition.Mount(mux, lifetime)
	}
}

// StartRefusal is what a server composed over modules with deps refuses to start with, and "" where
// it starts.
func StartRefusal(t testing.TB, modules []app.Module, deps core.Deps) (refusal string) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			words, worded := recovered.(string)
			if !worded {
				t.Fatalf("the server's start panicked with %v, want a refusal in words", recovered)
			}
			refusal = words
		}
	}()
	background := app.MountModules(modules)(http.NewServeMux(), t.Context(), deps)
	testcleanup.Add(t, background.Wait)
	return ""
}

func appContext(t testing.TB, set settings) *routes.AppContext {
	t.Helper()
	signingKey := auth.SingleSigningKey("apptest-signing-key")
	var people auth.PeopleStore = &memoryPeople{people: map[string]auth.PersonMembership{}}
	if set.database != nil {
		people = peoplestore.NewPgPeopleStore(set.database.Pool, signingKey, nil)
	}
	who := identity.HeaderIdentity{People: people}
	documents := docs.New(docs.Deps{Store: set.database, Events: events.NewBroker(), Identity: who})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	options := routes.AppContextOptions{
		SigningKey:   signingKey,
		People:       people,
		Identity:     who,
		Store:        set.database,
		BrokerTokens: set.tokens,
		Docs:         documents,
		Lifetime:     t.Context(),
		TestHooks:    core.TestHooks{Enabled: !set.noTestHooks},
	}
	if set.router != nil {
		set.router(&options)
	}
	ctx, err := routes.BuildAppContext(options)
	if err != nil {
		t.Fatalf("build the application context: %v", err)
	}
	return ctx
}

type memoryPeople struct {
	mu     sync.Mutex
	people map[string]auth.PersonMembership
}

func (s *memoryPeople) Record(_ context.Context, email string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, known := s.people[email]; !known {
		s.people[email] = auth.PersonMembership{}
	}
	return nil
}

func (s *memoryPeople) SignIn(_ context.Context, email, refreshToken, _ string) error {
	return s.set(email, auth.PersonMembership{RefreshToken: refreshToken, Confirmed: true})
}

func (s *memoryPeople) SignInSubject(_ context.Context, email, subject, refreshToken, _ string) error {
	return s.set(email, auth.PersonMembership{RefreshToken: refreshToken, Confirmed: true, Subject: subject})
}

func (s *memoryPeople) Membership(_ context.Context, email string) (auth.PersonMembership, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	membership, found := s.people[email]
	return membership, found, nil
}

func (s *memoryPeople) ConfirmJudged(_ context.Context, email string, judged auth.PersonMembership, refreshToken string) (bool, error) {
	return s.replaceJudged(email, judged, auth.PersonMembership{RefreshToken: refreshToken, Confirmed: true, Subject: judged.Subject})
}

func (s *memoryPeople) EndJudged(_ context.Context, email string, judged auth.PersonMembership) (bool, error) {
	return s.replaceJudged(email, judged, auth.PersonMembership{Subject: judged.Subject})
}

func (s *memoryPeople) replaceJudged(email string, judged, replacement auth.PersonMembership) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored := s.people[email]
	if stored.RefreshToken == "" || stored.RefreshToken != judged.RefreshToken || stored.Subject != judged.Subject {
		return false, nil
	}
	s.people[email] = replacement
	return true, nil
}

func (s *memoryPeople) End(_ context.Context, email string) error {
	return s.set(email, auth.PersonMembership{})
}

func (s *memoryPeople) set(email string, membership auth.PersonMembership) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.people[email] = membership
	return nil
}
