package dispatchcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/spf13/cobra"
)

func TestDispatchIdentityConflict(t *testing.T) {
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "launcher"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var reads atomic.Int32
	launcher := "0183e845-86cc-7faa-83b9-e504d7fc995c"
	terminal := "768e5259-4959-4ccb-b495-4d8daa9f4c30"
	serverError := make(chan error, 1)
	go func() {
		for {
			connection, err := ln.Accept()
			if err != nil {
				return
			}
			reads.Add(1)
			line, err := bufio.NewReader(connection).ReadBytes('\n')
			if err == nil {
				var req launcherwire.AgentRequest
				err = json.Unmarshal(line, &req)
				if err == nil {
					err = json.NewEncoder(connection).Encode(launcherwire.AgentIdentity{ID: req.ID, Session: launcher, Role: "worker", Saved: "/tmp/example"})
				}
			}
			connection.Close()
			if err != nil {
				serverError <- err
				return
			}
		}
	}()
	env := map[string]string{"ENVOY_LAUNCHER_SOCKET": ln.Addr().String(), "DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": terminal}
	operations := 0
	group := func(r Registrar) {
		r.Add(r.Root(), &cobra.Command{Use: "read", Short: "Read something"}, Command{
			Declaration: clikit.Declaration{Right: clikit.NoRight},
			Run: func(ctx context.Context, x Exec, _ []string) error {
				_, first := x.Session(ctx)
				_, second := x.Session(ctx)
				if first != second {
					t.Error("The same invocation gave two different session results")
				}
				if first != nil {
					return first
				}
				operations++
				return nil
			},
		})
	}
	var stderr bytes.Buffer
	code := Main([]string{"read"}, func(k string) string { return env[k] }, Stdio{Stdout: io.Discard, Stderr: &stderr}, nil, group)
	select {
	case err := <-serverError:
		t.Fatal(err)
	default:
	}
	if code != 1 || reads.Load() != 1 || operations != 0 || !strings.Contains(stderr.String(), launcher) || !strings.Contains(stderr.String(), terminal) {
		t.Fatalf("Conflict exit %d, identity reads %d, operations %d, stderr %q", code, reads.Load(), operations, stderr.String())
	}
	code = Main([]string{"help"}, func(k string) string { return env[k] }, Stdio{Stdout: io.Discard, Stderr: &stderr}, nil, group)
	if code != 0 || reads.Load() != 1 {
		t.Errorf("Help exit %d, accumulated launcher calls %d", code, reads.Load())
	}
}

func TestDispatchTerminalIdentityOrder(t *testing.T) {
	const registered = "a51b17cc-aebc-4b9d-bab7-fba832afd484"
	const thread = "5bb6d241-b3b2-44b3-b1f3-a03cbad7eb78"
	tests := []struct {
		name      string
		env       map[string]string
		processes []agentsession.Process
		want      string
	}{
		{"omp binding", map[string]string{"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "terminal-session", "OMP_SESSION_ID": thread}, nil, "terminal-session"},
		{"registered codex thread", map[string]string{"CODEX_THREAD_ID": thread, "AGENT_SESSION_OMP_ID": registered}, nil, registered},
		{"inherited codex thread", map[string]string{"CODEX_THREAD_ID": thread, "AGENT_SESSION_OMP_ID": registered, "DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "local"}, []agentsession.Process{{PID: 5, Comm: "omp"}}, "local"},
		{"claude child", map[string]string{"CLAUDE_CODE_CHILD_SESSION": "1", "ENVOY_SESSION_ID": registered, "CLAUDE_CODE_SESSION_ID": thread}, nil, registered},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			getenv := func(k string) string { return test.env[k] }
			got, err := terminalIdentity(getenv, func() ([]agentsession.Process, error) { return slices.Clone(test.processes), nil })
			if err != nil || got != test.want {
				t.Errorf("Terminal identity = %q, %v. Want %q", got, err, test.want)
			}
		})
	}
}
