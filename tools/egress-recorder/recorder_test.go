package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type rig struct {
	url    *url.URL
	record string
	trust  *x509.CertPool
	github *httptest.Server
}

func startRig(t *testing.T, pidFile string, wait time.Duration) rig {
	t.Helper()
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"ARTIFACT_NOT_FOUND"}`)
	}))
	t.Cleanup(dispatch.Close)
	github := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer planted-token" || r.Host != "api.github.com" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"number":7}`)
	}))
	t.Cleanup(github.Close)
	dir := t.TempDir()
	record := filepath.Join(dir, "record.jsonl")
	lines, err := openLog(record)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lines.close() })
	authority, err := newAuthority(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	dispatchURL, err := url.Parse(dispatch.URL)
	if err != nil {
		t.Fatal(err)
	}
	rec := newRecorder(dispatchURL, lines, authority, clients{proc: "/proc", pidFile: pidFile, wait: wait})
	rec.failed = func(err error) { t.Errorf("the record was not written: %v", err) }
	toGitHub := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, github.Listener.Addr().String())
	}
	upstream := github.Client().Transport.(*http.Transport).Clone()
	upstream.DialContext = toGitHub
	upstream.TLSClientConfig.ServerName = "example.com"
	rec.upstream = upstream
	rec.dial = toGitHub
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := rec.server()
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	trust := x509.NewCertPool()
	trust.AddCert(authority.cert)
	return rig{url: &url.URL{Scheme: "http", Host: listener.Addr().String()}, record: record, trust: trust, github: github}
}

func (r rig) throughProxy(roots *x509.CertPool, serverName string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(r.url),
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: serverName},
	}}
}

func direct() *http.Client { return &http.Client{Transport: &http.Transport{}} }

func send(t *testing.T, client *http.Client, method, target, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer planted-token")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = response.Body.Close() }()
	read, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(read)
}

func recorded(t *testing.T, record string) ([]line, string) {
	t.Helper()
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var lines []line
	for text := range strings.Lines(string(raw)) {
		var entry line
		if err := json.Unmarshal([]byte(text), &entry); err != nil {
			t.Fatalf("the record holds a line that is no JSON record: %q: %v", text, err)
		}
		if entry.At.IsZero() {
			t.Fatalf("the record holds a line with no time: %q", text)
		}
		entry.At = time.Time{}
		lines = append(lines, entry)
	}
	return lines, string(raw)
}

func expectLines(t *testing.T, got, want []line) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("the record holds %d lines, not %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d is %+v, not %+v", i+1, got[i], want[i])
		}
	}
}

func pidFileNaming(t *testing.T, pid int) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "daemon.pid")
	if err := os.WriteFile(file, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestTheRecorderReadsInsideTheDaemonsGitHubConnectionsAndRecordsEachRequestByRoute(t *testing.T) {
	t.Parallel()
	rig := startRig(t, pidFileNaming(t, os.Getpid()), time.Second)
	status, body := send(t, rig.throughProxy(rig.trust, ""), http.MethodGet, "https://api.github.com/repos/o/r/pulls/7", "")
	if status != http.StatusOK || body != `{"number":7}` {
		t.Fatalf("GitHub through the recorder answered %d %q, not 200 with the pull request", status, body)
	}
	if status, _ := send(t, direct(), http.MethodGet, rig.url.String()+"/api/v1/artifacts/plan-1/versions/2?blocks=true", ""); status != http.StatusNotFound {
		t.Fatalf("Dispatch through the recorder answered %d, not its 404", status)
	}
	if status, _ := send(t, direct(), http.MethodPost, rig.url.String()+"/api/v1/issues/K-1/messages", "planted-body"); status != http.StatusNotFound {
		t.Fatalf("Dispatch through the recorder answered %d, not its 404", status)
	}
	if status, _ := send(t, direct(), http.MethodGet, rig.url.String()+"/api/v1/issues/K-1/events?after=1&omit_diffs=true&q=planted-search", ""); status != http.StatusNotFound {
		t.Fatalf("Dispatch through the recorder answered %d, not its 404", status)
	}
	lines, raw := recorded(t, rig.record)
	expectLines(t, lines, []line{
		{Side: sideGitHub, Client: clientDaemon, Method: http.MethodGet, Host: "api.github.com", Path: "/repos/o/r/pulls/7", Status: http.StatusOK},
		{Side: sideDispatch, Client: clientDaemon, Method: http.MethodGet, Host: rig.url.Host, Path: "/api/v1/artifacts/plan-1/versions/2", Status: http.StatusNotFound},
		{Side: sideDispatch, Client: clientDaemon, Method: http.MethodPost, Host: rig.url.Host, Path: "/api/v1/issues/K-1/messages", Status: http.StatusNotFound},
		{Side: sideDispatch, Client: clientDaemon, Method: http.MethodGet, Host: rig.url.Host, Path: "/api/v1/issues/K-1/events", OmitDiffs: true, Status: http.StatusNotFound},
	})
	for _, secret := range []string{"planted-token", "planted-body", "planted-search", "blocks=true", "after=1", "ARTIFACT_NOT_FOUND", "number"} {
		if strings.Contains(raw, secret) {
			t.Errorf("the record holds %q, a header, a query or a body: %s", secret, raw)
		}
	}
}

// recordFixture holds the bytes this recorder writes for an event feed read asked each way. The
// counter that reads a record, scripts/e2e/daemon-inputs.ts, reads this same file in its own test,
// so a field renamed on one side and not the other fails here or there.
const recordFixture = "testdata/record.jsonl"

func TestTheRecordedBytesAreTheOnesTheCounterReads(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
	file := filepath.Join(t.TempDir(), "record.jsonl")
	lines, err := openLog(file)
	if err != nil {
		t.Fatal(err)
	}
	lines.now = func() time.Time { return at }
	for _, entry := range []line{
		{Side: sideDispatch, Client: clientDaemon, Method: http.MethodGet, Host: "dispatch.example",
			Path: "/api/v1/events/log", Status: http.StatusOK},
		{Side: sideDispatch, Client: clientDaemon, Method: http.MethodGet, Host: "dispatch.example",
			Path: "/api/v1/events/log", OmitDiffs: true, Status: http.StatusOK},
		{Side: sideDispatch, Client: clientDaemon, Method: http.MethodGet, Host: "dispatch.example",
			Path: "/api/v1/issues/LEGION-208/events", Status: http.StatusOK},
		{Side: sideDispatch, Client: clientDaemon, Method: http.MethodGet, Host: "dispatch.example",
			Path: "/api/v1/issues/LEGION-208/events", OmitDiffs: true, Status: http.StatusOK},
	} {
		if err := lines.write(entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := lines.close(); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadFile(recordFixture)
	if err != nil {
		t.Fatalf("read %s, the record the counter's test reads: %v", recordFixture, err)
	}
	if string(written) != string(kept) {
		t.Fatalf("this recorder writes\n%s\nand %s holds\n%s\nwrite the first into that file and read the counter's test: it reads each field by the name above",
			written, recordFixture, kept)
	}
}

func TestTheRecorderPassesAnotherProcessConnectionThroughUnread(t *testing.T) {
	t.Parallel()
	rig := startRig(t, pidFileNaming(t, os.Getppid()), time.Second)
	githubRoots := rig.github.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	status, body := send(t, rig.throughProxy(githubRoots, "example.com"), http.MethodGet, "https://api.github.com/repos/o/r/pulls/7", "")
	if status != http.StatusOK || body != `{"number":7}` {
		t.Fatalf("GitHub through the recorder's tunnel answered %d %q, not 200 with the pull request", status, body)
	}
	if status, _ := send(t, direct(), http.MethodGet, rig.url.String()+"/api/v1/artifacts/plan-1/text", ""); status != http.StatusNotFound {
		t.Fatalf("Dispatch through the recorder answered %d, not its 404", status)
	}
	lines, _ := recorded(t, rig.record)
	expectLines(t, lines, []line{
		{Side: sideGitHub, Client: clientOther, Method: http.MethodConnect, Host: "api.github.com", Status: http.StatusOK},
		{Side: sideDispatch, Client: clientOther, Method: http.MethodGet, Host: rig.url.Host, Path: "/api/v1/artifacts/plan-1/text", Status: http.StatusNotFound},
	})
}

func TestTheRecorderNamesNoClientWhenNoFileNamesTheDaemon(t *testing.T) {
	t.Parallel()
	rig := startRig(t, filepath.Join(t.TempDir(), "absent.pid"), 100*time.Millisecond)
	if status, _ := send(t, direct(), http.MethodGet, rig.url.String()+"/api/v1/whoami", ""); status != http.StatusNotFound {
		t.Fatalf("Dispatch through the recorder answered %d, not its 404", status)
	}
	lines, _ := recorded(t, rig.record)
	expectLines(t, lines, []line{
		{Side: sideDispatch, Client: clientUnknown, Method: http.MethodGet, Host: rig.url.Host, Path: "/api/v1/whoami", Status: http.StatusNotFound},
	})
}

func TestTheTrustFileHoldsTheSystemRootsAndTheRecordersCertificate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	system := filepath.Join(dir, "system.pem")
	if err := os.WriteFile(system, []byte("SYSTEM ROOTS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	authority, err := newAuthority(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "ca")
	if err := authority.write(out, func(name string) string {
		if name == "SSL_CERT_FILE" {
			return system
		}
		return ""
	}); err != nil {
		t.Fatal(err)
	}
	trust, err := os.ReadFile(filepath.Join(out, "trust.pem"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(filepath.Join(out, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(trust, []byte("SYSTEM ROOTS\n")) || !bytes.HasSuffix(trust, ca) {
		t.Fatalf("trust.pem is not the system roots followed by ca.pem:\n%s", trust)
	}
	if !bytes.Equal(ca, authority.pem()) {
		t.Fatal("ca.pem is not the recorder's certificate")
	}
}
