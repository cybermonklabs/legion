//go:build linux && !android

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNatsdConfiguredListenersUseItsClaimedHost(t *testing.T) {
	t.Parallel()
	inventory := []struct {
		name, hostField, report, scheme string
	}{
		{"client", "Host", "Listening for client connections on ", ""},
		{"monitor", "HTTPHost", "Starting http monitor on ", ""},
		{"route", "Cluster.Host", "Listening for route connections on ", ""},
		{"gateway", "Gateway.Host", "Listening for gateways connections on ", ""},
		{"leafnode", "LeafNode.Host", "Listening for leafnode connections on ", ""},
		{"websocket", "Websocket.Host", "Listening for websocket clients on ", "ws"},
		{"MQTT", "MQTT.Host", "Listening for MQTT clients on ", "mqtt"},
		{"profiler", "Host", "profiling port: ", ""},
	}
	store := t.TempDir()
	config := filepath.Join(t.TempDir(), "nats.conf")
	// The cluster needs a route, and gateway plus leafnode need an explicit system account.
	text := fmt.Sprintf(`port: -1
server_name: configured-listeners
http: "127.0.0.1:-1"
prof_port: -1
accounts { SYS: {} }
system_account: SYS
cluster { name: configured-listeners, listen: "127.0.0.1:-1", routes: ["nats-route://%s"] }
gateway { name: configured-listeners, listen: "127.0.0.1:-1" }
leafnodes { listen: "127.0.0.1:-1" }
websocket { listen: "127.0.0.1:-1", no_tls: true }
mqtt { listen: "127.0.0.1:-1" }
`, testport.Refused(t))
	require.NoError(t, os.WriteFile(config, []byte(text), 0o600), "write the configured native listeners")

	output := &logtest.Buffer{}
	cmd := exec.Command(natsdCopy(t))
	cmd.Env = append(os.Environ(), natsdArgsEnv+"="+strings.Join([]string{"-c", config, "-p", "-1", "-store_dir", store}, "\n"))
	cmd.Stdout, cmd.Stderr = output, output
	require.NoError(t, cmd.Start(), "start natsd with all eight configured listeners")
	var host string
	var waitErr error
	exited := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Kill()
		}
		<-exited
		if host != "" {
			if err := testport.Release(testport.ClaimDir(), host, cmd.Process.Pid); err != nil {
				t.Errorf("release natsd's claim on %s after reaping it: %v", host, err)
			}
		}
		if t.Failed() {
			t.Logf("natsd output:\n%s", output.String())
		}
	})
	// This goroutine alone owns Wait; cleanup joins it rather than waiting a second time.
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()

	reports := make(map[string]string, len(inventory))
	// Monitor and profiler can precede client, and route can follow it.
	testwait.Next(t, "native client, monitor, route, gateway, leafnode, websocket, MQTT and profiler reports", output.Stream(), func(line string) bool {
		if strings.Contains(line, "[FTL]") {
			t.Fatalf("natsd could not bind its configured native listeners:\n%s", output.String())
		}
		for _, listener := range inventory {
			if _, endpoint, ok := strings.Cut(line, listener.report); ok {
				reports[listener.name] = strings.TrimSpace(endpoint)
			}
		}
		return len(reports) == len(inventory)
	})
	host = natsdOwnedHost(t, cmd.Process.Pid)
	addresses := make(map[string]string, len(inventory))
	profilerPort := 0
	for _, listener := range inventory {
		address := reports[listener.name]
		if listener.name == "profiler" {
			port, err := strconv.Atoi(address)
			require.NoError(t, err, "profiler (%s) reported no port: %q", listener.hostField, address)
			require.Greater(t, port, 0, "profiler reported a nonpositive port")
			require.LessOrEqual(t, port, 65535, "profiler reported an invalid port")
			profilerPort = port
			addresses[listener.name] = net.JoinHostPort(host, address)
			continue
		}
		if listener.scheme != "" {
			endpoint, err := url.Parse(address)
			require.NoError(t, err, "%s (%s) reported an invalid URL: %q", listener.name, listener.hostField, address)
			require.Equal(t, listener.scheme, endpoint.Scheme, "%s reported the wrong scheme", listener.name)
			address = endpoint.Host
		}
		gotHost, port, err := net.SplitHostPort(address)
		require.NoError(t, err, "%s (%s) reported an invalid address: %q", listener.name, listener.hostField, address)
		require.Equal(t, host, gotHost, "%s listener (%s) reported %s instead of natsd's claimed host %s", listener.name, listener.hostField, address, host)
		number, err := strconv.Atoi(port)
		require.NoError(t, err, "%s reported an invalid port: %q", listener.name, port)
		require.Greater(t, number, 0, "%s reported a nonpositive port", listener.name)
		require.LessOrEqual(t, number, 65535, "%s reported an invalid port", listener.name)
		addresses[listener.name] = address
	}

	peerHost, err := testport.Claim(testport.ClaimDir(), os.Getpid())
	require.NoError(t, err, "claim the profiler peer's second host")
	t.Cleanup(func() {
		if err := testport.Release(testport.ClaimDir(), peerHost, os.Getpid()); err != nil {
			t.Errorf("release the profiler peer's claim on %s: %v", peerHost, err)
		}
	})
	require.NotEqual(t, host, peerHost, "the profiler peer needs a second claimed host")
	peer := configuredProfilerPeer(t, peerHost, profilerPort)
	const sentinel = "not natsd: the peer on a second claimed profiler host\n"
	peerServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, sentinel)
	})}
	served := make(chan error, 1)
	t.Cleanup(func() {
		_ = peerServer.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve the profiler peer: %v", err)
		}
	})
	go func() { served <- peerServer.Serve(peer) }()

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	// Native profiler reports no host; both live endpoints plus the non-sharing bind prove it.
	profile := configuredListenerGET(t, client, "profiler (Host)", addresses["profiler"], "/debug/pprof/")
	require.Contains(t, string(profile), "<title>/debug/pprof/</title>", "the claimed-host profiler did not serve its pprof index")
	peerAddress := net.JoinHostPort(peerHost, strconv.Itoa(profilerPort))
	peerBody := configuredListenerGET(t, client, "second claimed profiler host", peerAddress, "/debug/pprof/")
	require.Equal(t, sentinel, string(peerBody), "the second claimed host reached natsd instead of its controlled profiler peer")

	serverID := ""
	for _, name := range []string{"client", "route", "gateway", "leafnode"} {
		var id string
		var infoErr error
		testwait.Returns(t, fmt.Sprintf("the native %s listener at %s to send INFO", name, addresses[name]), func() {
			id, infoErr = natsInfoAt(addresses[name])
		})
		require.NoError(t, infoErr, "%s listener at its reported claimed-host address %s did not send INFO", name, addresses[name])
		if name == "client" {
			serverID = id
		} else {
			require.Equal(t, serverID, id, "%s listener answered for a different native server", name)
		}
	}
	monitor := configuredListenerGET(t, client, "monitor (HTTPHost)", addresses["monitor"], "/varz")
	var varz struct {
		ServerID string `json:"server_id"`
	}
	require.NoError(t, json.Unmarshal(monitor, &varz), "decode the native monitor's /varz")
	require.Equal(t, serverID, varz.ServerID, "monitor answered for a different native server")

	websocket, err := testnats.ConnectSeed(t, reports["websocket"], "")
	require.NoError(t, err, "websocket (Websocket.Host) did not accept a connection at %s", reports["websocket"])
	t.Cleanup(websocket.Close)
	require.Equal(t, serverID, websocket.ConnectedServerId(), "websocket answered for a different native server")
	websocket.Close()

	// A TCP connection proves MQTT's binding without waiting for a JetStream metadata leader.
	mqtt, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", addresses["MQTT"])
	require.NoError(t, err, "MQTT (MQTT.Host) did not accept a connection at %s", addresses["MQTT"])
	t.Cleanup(func() { _ = mqtt.Close() })
	require.NoError(t, mqtt.Close(), "close the MQTT listener probe")
	transport.CloseIdleConnections()

	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM), "stop the configured native server")
	testwait.Receive(t, "configured natsd to exit after SIGTERM", exited)
	require.NoError(t, waitErr, "configured natsd must exit 0")
	_, err = os.Stat(filepath.Join(testport.ClaimDir(), host))
	require.ErrorIs(t, err, os.ErrNotExist, "configured natsd left its owned claim on %s", host)
}

func configuredProfilerPeer(t *testing.T, host string, port int) net.Listener {
	t.Helper()
	// net.Listen enables reuse, which permits wildcard sharing under gVisor.
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, unix.IPPROTO_TCP)
	require.NoError(t, err, "make the profiler peer's non-sharing socket")
	file := os.NewFile(uintptr(fd), "configured-profiler-peer")
	defer file.Close()
	for _, option := range []int{unix.SO_REUSEADDR, unix.SO_REUSEPORT} {
		require.NoError(t, unix.SetsockoptInt(fd, unix.SOL_SOCKET, option, 0), "disable profiler peer socket reuse option %d", option)
	}
	ip := net.ParseIP(host).To4()
	require.NotNil(t, ip, "the profiler peer's claimed host is not IPv4: %s", host)
	address := &unix.SockaddrInet4{Port: port}
	copy(address.Addr[:], ip)
	require.NoError(t, unix.Bind(fd, address), "profiler host isolation: cannot bind a non-sharing peer on second claimed host %s:%d; the native profiler must not occupy other hosts", host, port)
	require.NoError(t, unix.Listen(fd, unix.SOMAXCONN), "listen on the profiler peer's second claimed host")
	listener, err := net.FileListener(file)
	require.NoError(t, err, "adopt the profiler peer's non-sharing socket")
	t.Cleanup(func() { _ = listener.Close() })
	for _, option := range []int{unix.SO_REUSEADDR, unix.SO_REUSEPORT} {
		value, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, option)
		require.NoError(t, err, "read profiler peer socket reuse option %d", option)
		require.Zero(t, value, "profiler peer socket reuse option %d must remain disabled", option)
	}
	return listener
}

func configuredListenerGET(t *testing.T, client *http.Client, name, address, path string) []byte {
	t.Helper()
	uri := "http://" + address + path
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, uri, nil)
	require.NoError(t, err, "make the %s request to %s", name, uri)
	response, err := client.Do(request)
	require.NoError(t, err, "%s did not answer at %s", name, uri)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err, "read %s at %s", name, uri)
	require.Equal(t, http.StatusOK, response.StatusCode, "%s at %s answered %s: %s", name, uri, response.Status, body)
	return body
}
