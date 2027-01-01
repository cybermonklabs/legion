//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheServerDialsASessionOverTheRelayOnlyWhenItAnswersACP(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		capability string
		dialed     []string
	}{
		"an agent of the launcher": {"acp", []string{"s1"}},
		"a terminal":               {"steer", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var dialed []string
			deps, err := api.NewDeps(testserver.WithDocumentService(t, api.DepsInput{
				EnvoyURL:        apitest.ItemRowSessionListener(t, row.capability).URL,
				AgentsDepsInput: access.AgentsDepsInput{AgentStream: agentstream.NewMemory()},
				AgentRelay: func(_ context.Context, sessionID string) (io.ReadWriteCloser, error) {
					mu.Lock()
					defer mu.Unlock()
					dialed = append(dialed, sessionID)
					return nil, acprelay.ErrNobody
				},
			}))
			if err != nil {
				t.Fatalf("new API dependencies: %v", err)
			}
			stop, err := deps.AgentStream.Subscribe("s1", func(agentstream.Frame) {})
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			if _, err := deps.AgentStream.Replay(t.Context(), "s1"); !errors.Is(err, agentstream.ErrNoResponder) {
				t.Errorf("the view answered %v, want %v", err, agentstream.ErrNoResponder)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(dialed, row.dialed) {
				t.Errorf("the server dialed %q, want %q", dialed, row.dialed)
			}
		})
	}
}
