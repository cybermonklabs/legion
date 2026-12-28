// Package apptest composes Dispatch's router over the module list of package app for a test: with
// no database, an in-memory people store, header identity and the test hooks on, mounted on a
// recording mux, so a test reads every route the server registers from the mounting itself.
package apptest

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Server is the router composed over a module list and mounted on Mux, with the routes the
// composition composed.
type Server struct {
	Mux      *routing.RecordingMux
	Modules  []app.Module
	Composed []app.ComposedRoute
}

// Option changes what New composes.
type Option func(*settings)

type settings struct {
	modules     []app.Module
	noTestHooks bool
}

// WithModule adds module to New's copy of the module list.
func WithModule(module app.Module) Option {
	return func(set *settings) { set.modules = append(set.modules, module) }
}

// WithoutTestHooks composes the server a deployment serves, with no test hook.
func WithoutTestHooks() Option {
	return func(set *settings) { set.noTestHooks = true }
}

// New composes the API over the module list as each option changes it, failing the test on a
// fault of the composition, then mounts the router on a recording mux and waits for the API's
// background work once the test's lifetime has ended.
func New(t testing.TB, options ...Option) Server {
	t.Helper()
	set := settings{modules: app.Modules()}
	for _, option := range options {
		option(&set)
	}
	composed, faults := app.Compose(set.modules, api.Deps{TestHooksEnabled: !set.noTestHooks})
	if len(faults) > 0 {
		t.Fatalf("the composition refused the module list: %s", strings.Join(faults, "; "))
	}
	mux := &routing.RecordingMux{}
	background := routes.MountOn(appContext(t, !set.noTestHooks), mux, app.MountModules(set.modules), roles.All)
	testcleanup.Add(t, background.Wait)
	return Server{Mux: mux, Modules: set.modules, Composed: composed}
}

func appContext(t testing.TB, testHooks bool) *routes.AppContext {
	t.Helper()
	people := &memoryPeople{people: map[string]auth.PersonMembership{}}
	who := identity.HeaderIdentity{People: people}
	documents := docs.New(docs.Deps{Events: events.NewBroker(), Identity: who})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	ctx, err := routes.BuildAppContext(routes.AppContextOptions{
		SigningKey:       auth.SingleSigningKey("apptest-signing-key"),
		People:           people,
		Identity:         who,
		Docs:             documents,
		Lifetime:         t.Context(),
		TestHooksEnabled: testHooks,
	})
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

func (s *memoryPeople) SignInSubject(_ context.Context, email, subject, refreshToken, _, _ string, _ auth.SignInOutlivingAsk) (bool, error) {
	return false, s.set(email, auth.PersonMembership{RefreshToken: refreshToken, Confirmed: true, Subject: subject})
}

func (s *memoryPeople) Membership(_ context.Context, email string) (auth.PersonMembership, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	membership, found := s.people[email]
	return membership, found, nil
}

func (s *memoryPeople) ConfirmJudged(_ context.Context, email string, judged auth.PersonMembership, refreshToken, _ string) (bool, error) {
	return s.replaceJudged(email, judged, auth.PersonMembership{RefreshToken: refreshToken, Confirmed: true, Subject: judged.Subject})
}

func (s *memoryPeople) EndJudged(_ context.Context, email string, judged auth.PersonMembership, mode auth.EndMode) (bool, error) {
	if mode == auth.EndKeep {
		return s.replaceJudged(email, judged, auth.PersonMembership{RefreshToken: judged.RefreshToken, Confirmed: true, Subject: judged.Subject, SignedOut: true})
	}
	return s.replaceJudged(email, judged, auth.PersonMembership{Subject: judged.Subject})
}

func (s *memoryPeople) KeepAfterSignOut(_ context.Context, email string, signedInAt time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, found := s.people[email]
	return found && stored.SignedInAt.Equal(signedInAt), nil
}

func (s *memoryPeople) ForgetAfterSignOut(_ context.Context, email string, signedInAt time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, found := s.people[email]
	if !found || !stored.SignedInAt.Equal(signedInAt) {
		return false, nil
	}
	s.people[email] = auth.PersonMembership{Subject: stored.Subject, SignedInAt: stored.SignedInAt}
	return true, nil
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
