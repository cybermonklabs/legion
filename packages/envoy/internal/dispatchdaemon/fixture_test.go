package dispatchdaemon

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/sjawhar/envoy/requestproof"
)

const testArtifact = "0b9a6a0e-6c5b-4b6b-9a51-2f6f0b6f7d11"
const testNonce = "nonce-of-this-daemon"
const fileBound = 1_048_576

var testNow = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

type testClock struct{ after <-chan time.Time }

func (c testClock) Now() time.Time                       { return testNow }
func (c testClock) After(time.Duration) <-chan time.Time { return c.after }

type daemonCall struct {
	method, path string
	body         []byte
	proof        requestproof.Proof
	proofErr     error
}

type daemonFixture struct {
	server   *httptest.Server
	mu       sync.Mutex
	calls    []daemonCall
	accepted int
}

type daemonAnswer func(*daemonFixture, http.ResponseWriter, *http.Request, int)

func fakeDaemon(t *testing.T, thumbprint string, answer daemonAnswer) *daemonFixture {
	t.Helper()
	d := &daemonFixture{}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read daemon request: %v", err)
		}
		proof, proofErr := requestproof.Read(r.Header.Get("DPoP"), r.Method, "http://"+r.Host+r.URL.EscapedPath())
		if proofErr == nil && (proof.Thumbprint != thumbprint || !proof.IssuedAt.Equal(testNow) || r.Header.Get("Authorization") != "" || r.Header.Get("Content-Type") != "application/json") {
			proofErr = errors.New("wrong process key, time, or HTTP headers")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.calls = append(d.calls, daemonCall{r.Method, r.URL.Path, body, proof, proofErr})
		if proofErr != nil {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"code":"AGENT_PROOF_REFUSED","error":"the process proof is invalid"}`)
			return
		}
		if answer != nil {
			answer(d, w, r, len(d.calls))
			return
		}
		d.accept(w, r)
	}))
	t.Cleanup(d.server.Close)
	return d
}

func (d *daemonFixture) accept(w http.ResponseWriter, r *http.Request) {
	var body string
	switch r.URL.Path {
	case "/legion/v1/plans/register":
		body = `{"plan":{"version":3,"tasks":[]}}`
	case "/legion/v1/tasks/take":
		body = `{"issue":"DSP-2","task":"build","attempt":"attempt-7"}`
	case "/legion/v1/roots/close":
		body = `{}`
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	d.accepted++
	_, _ = io.WriteString(w, body)
}

func (d *daemonFixture) check(t *testing.T, attempts, accepted int) []daemonCall {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) != attempts || d.accepted != accepted {
		t.Errorf("daemon attempts=%d accepted=%d, want %d and %d", len(d.calls), d.accepted, attempts, accepted)
	}
	return d.calls
}

func testKey(t *testing.T, name string) (path, thumbprint string) {
	t.Helper()
	return testPEMKey(t, name, "PRIVATE KEY")
}

func testPEMKey(t *testing.T, name, format string) (path, thumbprint string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var der []byte
	if format == "EC PRIVATE KEY" {
		der, err = x509.MarshalECPrivateKey(key)
	} else {
		der, err = x509.MarshalPKCS8PrivateKey(key)
	}
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: format, Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	jwk := jose.JSONWebKey{Key: &key.PublicKey}
	print, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return path, base64.RawURLEncoding.EncodeToString(print)
}

func setupClient(t *testing.T, answer daemonAnswer) (Client, map[string]string, *daemonFixture, *dispatchFixture) {
	t.Helper()
	key, thumbprint := testKey(t, "key.pem")
	d := fakeDaemon(t, thumbprint, answer)
	env := map[string]string{
		"LEGION_DAEMON_URL": d.server.URL, "AGENT_SECRETS_KEY_DIR": filepath.Dir(key),
	}
	lookup := &dispatchFixture{}
	return Client{
		Getenv: func(name string) string { return env[name] }, Clock: testClock{}, UserAgent: "dispatch/test test-command",
		DispatchURL: "https://dispatch.example.test", Dispatch: lookup, CheckOperation: lookup.check,
	}, env, d, lookup
}

type dispatchFixture struct {
	checked, read []string
	checkErr      error
	answer        func(*http.Request) (int, string)
}

func (d *dispatchFixture) Do(r *http.Request) (*http.Response, error) {
	d.read = append(d.read, r.Method+" "+r.URL.String())
	route := "/api/v2/issues/DSP-1"
	if r.Method != http.MethodGet || r.URL.Host != "dispatch.example.test" || r.Body != nil {
		return nil, errors.New("unexpected Dispatch exchange")
	}
	status, body := http.StatusOK, `{"key":"DSP-1","artifacts":[{"id":"`+testArtifact+`","slug":"plan-md","name":"plan.md"}]}`
	if d.answer != nil {
		status, body = d.answer(r)
	} else if r.URL.Path != route || r.URL.RawQuery != "" {
		return nil, errors.New("unexpected Dispatch route or query")
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (d *dispatchFixture) check(method, path string, queryKeys ...string) error {
	d.checked = append(d.checked, strings.Join(append([]string{method, path}, queryKeys...), " "))
	return d.checkErr
}

func (d *dispatchFixture) noCalls(t *testing.T) {
	t.Helper()
	if len(d.read)+len(d.checked) != 0 {
		t.Errorf("Dispatch checked %v and read %v, want neither", d.checked, d.read)
	}
}

func wantError(t *testing.T, err error, exit int, code, detail string) {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) || failure.ExitCode != exit || failure.Code != code || !strings.Contains(failure.Detail, detail) {
		t.Errorf("error = %v, want exit %d, code %s, detail containing %q", err, exit, code, detail)
	}
}

func wantJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, got); err != nil || compact.String() != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
}

func wantCall(t *testing.T, d *daemonFixture, path, body string) {
	t.Helper()
	calls := d.check(t, 1, 1)
	if len(calls) != 1 {
		return
	}
	got := calls[0]
	if got.method != http.MethodPost || got.path != path || got.proofErr != nil {
		t.Errorf("daemon got %s %s, proof error %v. Want signed POST %s", got.method, got.path, got.proofErr, path)
	}
	wantJSON(t, got.body, body)
}

type boundedReader struct {
	stdin io.Reader
}

func (f boundedReader) ReadFile(path string, limit int64) ([]byte, error) {
	input := f.stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		input = file
	}
	return io.ReadAll(io.LimitReader(input, limit+1))
}

func textFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "value")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func checkLauncher(t *testing.T, invoke func(string)) {
	t.Helper()
	file, err := os.CreateTemp("", "launcher-sock-")
	if err != nil {
		t.Fatal(err)
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("ENVOY_LAUNCHER_SOCKET", path)
	connections := make(chan int, 1)
	go func() {
		count := 0
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				connections <- count
				return
			}
			count++
			if _, err := conn.Write([]byte("{\"state\":\"ok\",\"session\":\"session-1\"}\n")); err != nil {
				t.Logf("launcher reply: %v", err)
			}
			_ = conn.Close()
		}
	}()
	invoke(path)
	marker, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(marker)
	_ = marker.Close()
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
	if count := <-connections; count != 1 {
		t.Errorf("launcher received %d command connections, want 0", count-1)
	}
}
