//go:build natslive

package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

//nolint:paralleltest // The isolated subprocess rewrites os.Args and installs the program's default logger.
func TestCatchupHealthProcess(t *testing.T) {
	if os.Getenv("ENVOY_CATCHUP_HEALTH_TEST_PROCESS") != "1" {
		return
	}
	os.Args = os.Args[:1]
	main()
}

func TestCatchupHealthUsesInheritedSocket(t *testing.T) {
	t.Parallel()
	const waitingForMailbox = "waiting for stream ENVOY_MAILBOXES, which does not exist"
	for _, inherit := range []bool{true, false} {
		name := "inherited"
		if !inherit {
			name = "missing_descriptor"
		}
		t.Run(name, func(t *testing.T) {
			held := cmdtest.HoldPort(t)
			_, natsURL := testnats.Start(t)
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte(testnats.CatchupToken(t, time.Now().Add(time.Hour))), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCatchupHealthProcess$", "-test.timeout=15s")
			cmd.Env = []string{
				"ENVOY_CATCHUP_HEALTH_TEST_PROCESS=1",
				"GO_TEST_WRAP=0",
				catchup.NATSURLsSetting + "=" + natsURL,
				catchup.IdentitySetting + "=health-socket-test",
				catchup.NATSTokenFileSetting + "=" + token,
				catchup.HealthPortSetting + "=" + strconv.Itoa(held.Port),
				catchup.ContextCapSetting + "=2",
			}
			if inherit {
				held.Pass(cmd, healthListenFDEnv)
				guard, err := net.FileListener(cmd.ExtraFiles[0])
				if err != nil {
					t.Fatalf("retain the parent's listening socket: %v", err)
				}
				t.Cleanup(func() { _ = guard.Close() })
			}
			process := cmdtest.Start(t, "catch-up health child", cmd)
			if !inherit {
				process.WaitExit(t, "a missing inherited health descriptor")
				if got := cmd.ProcessState.ExitCode(); got != 1 {
					t.Fatalf("exit = %d, want 1:\n%s", got, process.Output.String())
				}
				if output := process.Output.String(); !strings.Contains(output, healthListenFDEnv) || !strings.Contains(output, "catch-up health listen failed") {
					t.Fatalf("missing descriptor refusal did not name %s:\n%s", healthListenFDEnv, output)
				}
				return
			}
			process.WaitForOutput(t, `"msg":"catch-up started"`)
			process.WaitForOutput(t, `"msg":"catch-up start waits for a store"`, `"reason":"`+waitingForMailbox+`"`)
			transport := &http.Transport{DisableKeepAlives: true}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+held.Addr+"/healthz", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatalf("GET health on the inherited socket: %v\n%s", err, process.Output.String())
			}
			var health listenerwire.Health
			decodeErr := json.NewDecoder(response.Body).Decode(&health)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK || decodeErr != nil || health.Status != listenerwire.HealthStarting || health.Error != waitingForMailbox {
				t.Fatalf("health = HTTP %d, %+v, decode error %v; want HTTP 200 starting with error %q:\n%s", response.StatusCode, health, decodeErr, waitingForMailbox, process.Output.String())
			}
			process.Terminate(t)
			process.WaitExit(t, "SIGTERM")
			if got := cmd.ProcessState.ExitCode(); got != 0 {
				t.Fatalf("exit after SIGTERM = %d, want 0:\n%s", got, process.Output.String())
			}
		})
	}
}
