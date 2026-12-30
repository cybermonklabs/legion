package api

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const testServerURL = "https://dispatch.example"

var testSigningKey = auth.SingleSigningKey("signing-key")

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

func newS1TestServer(t testing.TB, input DepsInput) (http.Handler, *store.Store, *server) {
	return newS1TestServerWithDeps(t, input, nil)
}

func newS1TestServerWithDeps(t testing.TB, input DepsInput, prepare func(*core.Deps)) (http.Handler, *store.Store, *server) {
	t.Helper()
	database := input.Store
	if database == nil {
		database = storetest.Open(t)
		input.Store = database
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	seedPeople(t, database, "alice", "bob")
	if input.Identity == nil {
		input.Identity = identity.HeaderIdentity{People: people}
	}
	if input.People == nil {
		input.People = people
	}
	if input.AgentTokens == nil {
		input.AgentTokens = sharedAgentTokens(t, "agent-token")
	}
	if input.ServerURL == "" {
		input.ServerURL = testServerURL
	}
	if input.Events == nil {
		input.Events = events.NewBroker()
	}
	if input.Docs == nil {
		service := docs.New(docs.Deps{
			Store: database, Events: input.Events,
			Origins: text.ServerOrigins(input.ServerURL, input.ServedOrigins, input.FormerOrigins),
		})
		input.Docs = service
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := service.Shutdown(ctx); err != nil {
				t.Errorf("shut down the document service: %v", err)
			}
		})
	}
	deps, err := NewDeps(input)
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	if prepare != nil {
		prepare(&deps)
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	t.Cleanup(served.waitBackground)
	return mux, database, served
}

func seedPeople(t testing.TB, database *store.Store, emails ...string) {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	for _, email := range emails {
		if err := people.Record(t.Context(), email); err != nil {
			t.Fatalf("seed person %q: %v", email, err)
		}
	}
}

func sharedAgentTokens(t testing.TB, setting string) *auth.SharedAgentTokens {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(setting)
	if err != nil {
		t.Fatalf("parse shared agent tokens: %v", err)
	}
	return tokens
}
