//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func (g *completionGate) executionsFor(publication string) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.executions[publication]
}

func (s *scenario) roleExecutionProxy(t *testing.T) *completionGate {
	t.Helper()
	gateway := strings.TrimSpace(mustDocker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", s.network()))
	require.NotEmpty(t, gateway)
	listener, err := net.Listen("tcp", net.JoinHostPort(gateway, "0"))
	require.NoError(t, err)
	gate := &completionGate{listener: listener, captured: make(chan []byte, 1), executions: map[string]uint64{}}
	backend := "127.0.0.1:" + s.published(t, "nats", "4222/tcp")
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go gate.forward(connection, backend)
		}
	}()
	original := s.override
	raw, err := os.ReadFile(original)
	require.NoError(t, err)
	var override map[string]any
	require.NoError(t, json.Unmarshal(raw, &override))
	services := override["services"].(map[string]any)
	service := services["role-service"].(map[string]any)
	service["environment"] = map[string]string{"NATS_URLS": "nats://" + listener.Addr().String()}
	raw, err = json.Marshal(override)
	require.NoError(t, err)
	stage := filepath.Join(t.TempDir(), "execution-proxy.json")
	require.NoError(t, os.WriteFile(stage, raw, 0o600))
	s.override = stage
	stdout, stderr, err := s.composeRun(commandBound, "up", "-d", "--no-deps", "--force-recreate", "role-service")
	require.NoError(t, err, "route real role execution through observer: %s%s", stdout, stderr)
	s.ids["role-service"] = s.containers(t)["role-service"].ID
	t.Cleanup(func() {
		s.override = original
		stdout, stderr, err := s.composeRun(commandBound, "up", "-d", "--no-deps", "--force-recreate", "role-service")
		if err != nil {
			t.Errorf("restore role service direct NATS: %v\n%s%s", err, stdout, stderr)
		} else {
			s.ids["role-service"] = s.containers(t)["role-service"].ID
		}
		_ = listener.Close()
		gate.mu.Lock()
		for _, connection := range gate.connections {
			_ = connection.Close()
		}
		gate.mu.Unlock()
		s.roleReady(t, 5*time.Minute)
	})
	s.roleReady(t, readyBound)
	return gate
}
