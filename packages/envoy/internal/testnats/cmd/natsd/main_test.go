package main

import (
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// -callout-keys makes the auth callout's three keys once, writes each seed readable by its owner
// alone and the server's configuration beside them, and a restart on the same directory keeps the
// keys a running broker already read.
func TestCalloutKeysAreMadeOnceAndKeptAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	config, err := calloutConfig(dir)
	require.NoError(t, err)
	seeds := map[string]nkeys.PrefixByte{
		"service.seed": nkeys.PrefixByteUser,
		"issuer.seed":  nkeys.PrefixByteAccount,
		"xkey.seed":    nkeys.PrefixByteCurve,
	}
	first := map[string]string{}
	for name, prefix := range seeds {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		got, _, err := nkeys.DecodeSeed(raw)
		require.NoError(t, err, name)
		require.Equal(t, prefix, got, name)
		first[name] = string(raw)
	}
	text, err := os.ReadFile(config)
	require.NoError(t, err)
	require.Contains(t, string(text), "auth_callout")

	again, err := calloutConfig(dir)
	require.NoError(t, err)
	require.Equal(t, config, again)
	for name := range seeds {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		require.Equal(t, first[name], string(raw), "%s changed across a restart", name)
	}

	require.NoError(t, os.Remove(filepath.Join(dir, "issuer.seed")))
	_, err = calloutConfig(dir)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "issuer.seed"), "the refusal names the missing seed: %v", err)
}

func TestDefaultHostRemainsLoopback(t *testing.T) {
	dir := t.TempDir()
	readyFile := filepath.Join(dir, "ready.json")
	srv := startNATSD(t, "-p", "-1", "-store_dir", filepath.Join(dir, "store"), "-ready-file", readyFile)
	addr := srv.Addr().(*net.TCPAddr)
	require.True(t, addr.IP.Equal(net.ParseIP("127.0.0.1")), "default client address: %s", addr)
	require.Positive(t, addr.Port)
	require.Equal(t, map[string]string{"client_url": "nats://" + addr.String()}, readReadyAddresses(t, readyFile))
}

func TestBoundAddressReportingUsesActualClientAndMonitorPorts(t *testing.T) {
	for _, test := range []struct {
		name     string
		hostFlag string
		portFlag string
		port     string
	}{
		{"port_zero", "-a", "-p", "0"},
		{"random_port", "-addr", "-p", "-1"},
		{"net_host_alias", "-net", "-p", "-1"},
		{"long_port_zero", "-a", "-port", "0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			readyFile := filepath.Join(dir, "ready.json")
			require.NoError(t, os.WriteFile(readyFile, []byte("{\"client_url\":\"stale\"}\n"), 0o600))
			old, err := os.Open(readyFile)
			require.NoError(t, err)
			t.Cleanup(func() { old.Close() })
			oldInfo, err := old.Stat()
			require.NoError(t, err)

			host := testport.LoopbackIP()
			srv := startNATSD(t, test.hostFlag, host.String(), test.portFlag, test.port, "-m", "-1",
				"-store_dir", filepath.Join(dir, "store"), "-ready-file", readyFile)
			client := srv.Addr().(*net.TCPAddr)
			monitor := srv.MonitorAddr()
			require.NotNil(t, monitor)
			require.True(t, client.IP.Equal(host), "client address: %s", client)
			require.True(t, monitor.IP.Equal(host), "monitor address: %s", monitor)
			require.Positive(t, client.Port)
			require.Positive(t, monitor.Port)
			addresses := readReadyAddresses(t, readyFile)
			require.Equal(t, map[string]string{
				"client_url":  "nats://" + client.String(),
				"monitor_url": "http://" + monitor.String(),
			}, addresses)
			info, err := os.Stat(readyFile)
			require.NoError(t, err)
			require.False(t, os.SameFile(oldInfo, info), "the ready file must be replaced, not truncated in place")
			require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

			conn, err := testnats.ConnectSeed(t, addresses["client_url"], "")
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			require.Equal(t, srv.ID(), conn.ConnectedServerId())
		})
	}
}

func TestRestartAddressConfigurationKeepsReportedHostAndPorts(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	keys := filepath.Join(dir, "keys")
	readyFile := filepath.Join(dir, "ready.json")
	host := testport.LoopbackIP().String()
	first := startNATSD(t, "-a", host, "-p", "0", "-m", "-1",
		"-store_dir", store, "-callout-keys", keys, "-ready-file", readyFile)
	addresses := readReadyAddresses(t, readyFile)
	client, err := url.Parse(addresses["client_url"])
	require.NoError(t, err)
	monitor, err := url.Parse(addresses["monitor_url"])
	require.NoError(t, err)
	require.Equal(t, host, client.Hostname())
	require.Equal(t, host, monitor.Hostname())
	seed, err := os.ReadFile(filepath.Join(keys, "service.seed"))
	require.NoError(t, err)
	first.Shutdown()
	first.WaitForShutdown()

	second := startNATSD(t, "-a", client.Hostname(), "-p", client.Port(), "-m", monitor.Port(),
		"-store_dir", store, "-callout-keys", keys, "-ready-file", readyFile)
	require.NotEqual(t, first.ID(), second.ID())
	require.Equal(t, addresses, readReadyAddresses(t, readyFile))
	conn, err := testnats.ConnectSeed(t, addresses["client_url"], strings.TrimSpace(string(seed)))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	require.Equal(t, second.ID(), conn.ConnectedServerId())
}

func startNATSD(t *testing.T, args ...string) *natsserver.Server {
	t.Helper()
	var srv *natsserver.Server
	var err error
	testwait.Returns(t, "natsd to bind its listeners and publish readiness", func() {
		srv, err = start(args)
	})
	require.NoError(t, err)
	require.NotNil(t, srv)
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	return srv
}

func readReadyAddresses(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var addresses map[string]string
	require.NoError(t, json.Unmarshal(raw, &addresses))
	return addresses
}
