package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The settings the writes' server takes where the api package's tests' server takes them too
// (buildTestServer in server_test.go): its URL, its signing key, its agent token, its people and the
// document service's settle.
const (
	serverURL      = "https://dispatch.example"
	signingKey     = "signing-key"
	agentToken     = "agent-token"
	documentSettle = 20 * time.Millisecond
)

var people = []string{"alice", "bob"}

// shutdownBound bounds the document service's shutdown at a server's Stop.
const shutdownBound = time.Minute

// apiServer is a Dispatch API server registered on its own lifetime.
type apiServer struct {
	http.Handler
	end        context.CancelFunc
	background api.Background
	documents  *docs.Service
}

// Settle awaits the server's own event horizon (api.Background's EventHorizon), as the tests'
// safeHorizon does. The work the writes start beside their answers ends at Stop, which waits for it.
func (s apiServer) Settle(ctx context.Context) error {
	if _, err := s.background.EventHorizon().Await(ctx); err != nil {
		return fmt.Errorf("await the server's event horizon: %w", err)
	}
	return nil
}

func (s apiServer) Stop() error {
	s.end()
	s.background.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), shutdownBound)
	defer cancel()
	if err := s.documents.Shutdown(ctx); err != nil {
		return fmt.Errorf("shut down the document service: %w", err)
	}
	return nil
}

// startServer starts a Dispatch API server on database as the api package's tests' server starts
// one: header identity for the people it records, the document service on the store, and the
// production settings for the rest. Its log is discarded.
func startServer(ctx context.Context, database *store.Store) (searchcorpus.API, error) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	keys := auth.SingleSigningKey(signingKey)
	peopleStore := peoplestore.NewPgPeopleStore(database.Pool, keys, nil)
	for _, login := range people {
		if err := peopleStore.Record(ctx, login); err != nil {
			return nil, fmt.Errorf("record %s: %w", login, err)
		}
	}
	tokens, err := auth.ParseSharedAgentTokens(agentToken)
	if err != nil {
		return nil, err
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Settle: documentSettle, Origins: text.NewOrigins(serverURL), Logger: logger,
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store:               database,
		Identity:            identity.HeaderIdentity{People: peopleStore},
		AgentTokens:         tokens,
		ServerURL:           serverURL,
		Docs:                documents,
		Events:              broker,
		GitHubTokenKeys:     keys,
		Embedder:            searchcorpus.Embedder{},
		QuestionMapETagKeys: keys.Derive(api.QuestionMapETagKeyInfo),
		AgentPublisher:      api.NewAgentPublishRecorder(),
		Logger:              logger,
	})
	if err != nil {
		return nil, fmt.Errorf("new API dependencies: %w", err)
	}
	lifetime, end := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	return apiServer{Handler: mux, end: end, background: api.Register(mux, lifetime, deps), documents: documents}, nil
}
