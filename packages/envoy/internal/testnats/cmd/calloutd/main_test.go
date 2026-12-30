//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	measureAccount  = "system:serviceaccount:envoy:measure"
	measureToken    = "token-of-the-measure-account"
	operatorAccount = "system:serviceaccount:envoy:operator"
	operatorToken   = "token-of-the-operator-account"
)

type hub struct {
	url, keys string
}

func startHub(t *testing.T) hub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	dir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(dir))
	return hub{url: testnats.StartWithCallout(t, keys), keys: dir}
}

func (h hub) startCalloutd(t *testing.T, binary string, args ...string) *cmdtest.Process {
	t.Helper()
	process := cmdtest.Start(t, "calloutd", exec.Command(binary, append([]string{"-keys", h.keys, "-nats", h.url}, args...)...))
	process.WaitForOutput(t, "calloutd: ready")
	return process
}

func writeTokens(t *testing.T, tokens map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for account, token := range tokens {
		require.NoError(t, os.WriteFile(filepath.Join(dir, account), []byte(token+"\n"), 0o600))
	}
	return dir
}

func connectService(url string, entry config.NATSService, token, inbox string) (*nats.Conn, error) {
	return nats.Connect(url, nats.UserInfo(entry.User(), token), nats.CustomInboxPrefix(inbox),
		nats.Timeout(10*time.Second), nats.NoReconnect())
}

func stopped(t *testing.T, calloutd *cmdtest.Process) string {
	t.Helper()
	calloutd.Terminate(t)
	calloutd.WaitExit(t, "SIGTERM")
	return calloutd.Output.String()
}

// calloutd -hold-phase signs a hold row in that phase with a key of its own and serves it to the
// auth service's hold view, so the operator entry's held-only users are admitted as Cipher admits
// them under that row: with held, the hold census user is placed in $SYS; with prepare, released
// or no -hold-phase, it is refused. A phase the hold row cannot hold stops calloutd at its start,
// naming the flag.
func TestHoldPhase(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "calloutd")
	services := "operator/-/*=" + operatorAccount
	tokens := writeTokens(t, map[string]string{operatorAccount: operatorToken})
	census := func(url string) (*nats.Conn, error) {
		return nats.Connect(url, nats.UserInfo(natscred.HoldCensusUser, operatorToken), nats.CustomInboxPrefix(natsgrant.HoldCensusInbox),
			nats.Timeout(10*time.Second), nats.NoReconnect())
	}
	for _, row := range []struct {
		name     string
		args     []string
		admitted bool
	}{
		{"held", []string{"-hold-phase", "held"}, true},
		{"prepare", []string{"-hold-phase", "prepare"}, false},
		{"released", []string{"-hold-phase", "released"}, false},
		{"unset", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			calloutd := h.startCalloutd(t, binary, append([]string{"-services", services, "-service-tokens", tokens}, row.args...)...)
			conn, err := census(h.url)
			if !row.admitted {
				if err == nil {
					conn.Close()
				}
				require.ErrorIs(t, err, nats.ErrAuthorization, "the hold census user was admitted under -hold-phase %q", row.args)
				stopped(t, calloutd)
				return
			}
			require.NoError(t, err, "the hold census user was refused under a held row")
			t.Cleanup(conn.Close)
			require.Equal(t, natslayout.SystemAccount, testnats.ConnAccount(t, conn))
		})
	}
	t.Run("a phase the row cannot hold", func(t *testing.T) {
		t.Parallel()
		calloutd := cmdtest.Start(t, "calloutd", exec.Command(binary, "-keys", t.TempDir(), "-nats", "nats://127.0.0.1:1",
			"-services", services, "-service-tokens", tokens, "-hold-phase", "paused"))
		calloutd.WaitExit(t, "its start with -hold-phase paused")
		require.Equal(t, 1, calloutd.Cmd.ProcessState.ExitCode(), calloutd.Output.String())
		require.Contains(t, calloutd.Output.String(), `-hold-phase "paused"`)
	})
}

// calloutd reads each request's layout step from the server tags nats-server copies into it, as
// Cipher does, and keeps -account for the account a request with no step tag is placed in: a
// listed measure service is placed in CLIENTS by a server whose render names the step session once
// -own-account-kinds names its kind and in the global account before that, in the configured account by
// an untagged one, and refused by a server whose tag names no step.
func TestStepFromServerTags(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "calloutd")
	services := "measure/-/*=" + measureAccount
	listed, err := config.ParseNATSServices(services, boot.Settings{})
	require.NoError(t, err)
	tokens := writeTokens(t, map[string]string{measureAccount: measureToken})
	for _, row := range []struct {
		name, tag string
		kinds     string
		want      string
	}{
		{"session", natslayout.StepTag(natslayout.StepSession), natsgrant.KindMeasure, natslayout.ClientsAccount},
		{"session-with-no-kind-changed", natslayout.StepTag(natslayout.StepSession), "", "$G"},
		{"no-tag", "", natsgrant.KindMeasure, "$G"},
		{"unknown-step", natslayout.StepTagPrefix + "serving", natsgrant.KindMeasure, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			dir := t.TempDir()
			require.NoError(t, keys.WriteSeeds(dir))
			text := testnats.CalloutAccountsConfig(keys, testnats.CalloutAccounts{JetStream: natslayout.StoreAccount, Clients: natslayout.ClientsAccount})
			if row.tag != "" {
				text += "server_tags: [\"" + row.tag + "\"]\n"
			}
			_, url := testnats.StartConfig(t, text, []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
			h := hub{url: url, keys: dir}
			calloutd := h.startCalloutd(t, binary, "-services", services, "-service-tokens", tokens, "-account", "$G", "-own-account-kinds", row.kinds)
			conn, err := connectService(h.url, listed[0], measureToken, natsgrant.MeasureInbox)
			if row.want == "" {
				if err == nil {
					conn.Close()
				}
				require.ErrorIs(t, err, nats.ErrAuthorization, "a request whose tag names no step was admitted")
				require.Contains(t, stopped(t, calloutd), "layout_unknown")
				return
			}
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			require.Equal(t, row.want, testnats.ConnAccount(t, conn))
		})
	}
}
