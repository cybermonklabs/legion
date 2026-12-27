//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func (s *scenario) socketTransport(t *testing.T) {
	require.True(t, s.host)
	client := s.startSession(t)
	session := "transport-" + word(t)
	gate := s.roleExecutionProxy(t)
	roleOverride := s.override
	raw, err := os.ReadFile(roleOverride)
	require.NoError(t, err)
	var override map[string]any
	require.NoError(t, json.Unmarshal(raw, &override))
	services := override["services"].(map[string]any)
	service := services["role-service"].(map[string]any)
	environment := service["environment"].(map[string]any)
	var proxies atomic.Int64
	gateway := strings.TrimSpace(mustDocker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", s.network()))
	listener, err := net.Listen("tcp", net.JoinHostPort(gateway, "0"))
	require.NoError(t, err)
	proxy := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxies.Add(1)
		http.Error(w, "proxy must not receive authority traffic", http.StatusBadGateway)
	})}
	go func() { _ = proxy.Serve(listener) }()
	t.Cleanup(func() { _ = proxy.Close() })
	environment["ENVOY_ROLE_PROJECT_ACCESS_URL"] = s.dispatchURL
	environment["HTTP_PROXY"] = "http://" + listener.Addr().String()
	environment["HTTPS_PROXY"] = "http://" + listener.Addr().String()
	environment["ALL_PROXY"] = "http://" + listener.Addr().String()
	environment["NO_PROXY"] = ""
	raw, err = json.Marshal(override)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "transport.json")
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	s.override = path
	recreate := func() {
		stdout, stderr, err := s.composeRun(commandBound, "up", "-d", "--no-deps", "--force-recreate", "role-service")
		require.NoError(t, err, "%s%s", stdout, stderr)
		s.ids["role-service"] = s.containers(t)["role-service"].ID
		s.roleReady(t, readyBound)
	}
	recreate()
	t.Cleanup(func() { s.override = roleOverride; recreate() })
	status, _, body := s.classifierTCPRequest(t, http.MethodGet, "/api/v2/projects/SETUP/public-visibility", s.roleDispatchToken(t))
	require.Equal(t, http.StatusOK, status, "working actual TCP alternative: %s", body)
	s.delivery(t, client, session, proofProject, "socket-before-"+word(t), "socket-route")
	socket := filepath.Join(s.settings["DISPATCH_PROJECT_VISIBILITY_SOCKET_DIR"], "dispatch.sock")
	moved := socket + ".held"
	mustSudo(t, "mv", socket, moved)
	t.Cleanup(func() {
		if _, _, err := command(nil, commandBound, "sudo", "-n", "test", "-S", moved); err == nil {
			mustSudo(t, "rm", "-f", socket)
			mustSudo(t, "mv", moved, socket)
		}
	})
	unavailable := s.unavailablePublicRole(t, client, session, proofProject, "socket-missing-live-tcp", gate)
	require.Zero(t, proxies.Load(), "socket authority used an inherited environment proxy")
	mustSudo(t, "mv", moved, socket)
	s.delivery(t, client, session, proofProject, "socket-resumed-"+word(t), "socket-resumed")
	mustSudo(t, "mv", socket, moved)
	directory := s.stateDir + "/proof-socket-" + word(t)
	mustSudo(t, "install", "-d", "-o", strconv.Itoa(os.Getuid()), "-g", strconv.Itoa(os.Getgid()), "-m", "0700", directory)
	t.Cleanup(func() { mustSudo(t, "rm", "-rf", directory) })
	redirect, err := net.Listen("unix", directory+"/redirect.sock")
	require.NoError(t, err)
	mustSudo(t, "mv", directory+"/redirect.sock", socket)
	mustSudo(t, "chown", s.settings["ENVOY_DISPATCH_UID"]+":"+s.settings["ENVOY_PROJECT_AUTHORITY_GID"], socket)
	mustSudo(t, "chmod", "0660", socket)
	var redirects atomic.Int64
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirects.Add(1)
		http.Redirect(w, r, s.dispatchURL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	})}
	go func() { _ = server.Serve(redirect) }()
	refused := s.unavailablePublicRole(t, client, session, proofProject, "socket-authority-redirect", gate)
	require.Positive(t, redirects.Load(), "redirect control never reached configured socket")
	require.Zero(t, proxies.Load())
	require.NoError(t, server.Close())
	mustSudo(t, "rm", "-f", socket)
	mustSudo(t, "mv", moved, socket)
	s.evidence(t, "socket-transport.json", map[string]any{"live_tcp_status": status, "socket_outage": unavailable, "authority_redirect": refused, "proxy_requests": proxies.Load(), "redirect_requests": redirects.Load()})
}

func (s *scenario) classifierTCPRequest(t *testing.T, method, route, token string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, s.dispatchURL+route, nil)
	require.NoError(t, err)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	require.NoError(t, err)
	return response.StatusCode, response.Header, body
}
