//go:build headadds

package headadds

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The daemon run's credentials: the operator's bearer, the bearer its panes present to Dispatch,
// the bearer Dispatch presents at the broker's introspection, and the person every token the broker
// mints names.
const (
	daemonOperatorToken = "headadds-operator-token"
	daemonPaneToken     = "headadds-pane-token"
	brokerAccount       = "headadds-broker-account"
	brokerPerson        = "headadds-operator@example.test"
)

// daemonWakes is the subject of the listener's wake reports, which the daemon's wake durable
// takes; a report of a kind the daemon does not know is no fact, and the daemon acknowledges it.
const daemonWakes = "notifications.legion.wake"

// daemonRunAtLeast is how long each daemon run holds the daemon once it serves, so the work it does
// on timers of its own falls into each run alike.
const daemonRunAtLeast = 30 * time.Second

// daemonTools are what every run of the daemon shares, built once from the head: the Dispatch it
// writes, which keeps no NATS of its own, and the Oh My Pi stand-in its tmux panes run.
type daemonTools struct {
	dispatch, standin string
}

func daemonProgram() program {
	tools := &daemonTools{}
	return program{
		name: "daemon", binary: "legion", module: "packages/daemon", pkg: "./cmd/legion", siblings: []string{"./cmd/legiond"},
		setup: func(t *testing.T, root string) {
			dir := t.TempDir()
			tools.dispatch = filepath.Join(dir, "dispatch")
			build(t, filepath.Join(root, "packages/envoy"), "./cmd/dispatch", tools.dispatch)
			tools.standin = filepath.Join(dir, "omp-standin")
			build(t, filepath.Join(root, "packages/daemon"), "./internal/runtime/tmux/testdata/omp-standin.go", tools.standin)
		},
		provision: func(t *testing.T, r *run) {
			bustest.ProvisionStream(t, []string{r.uri}, testnatsstream.Settings{})
		},
		drive: func(t *testing.T, r *run, binary string) (*process, string) { return tools.drive(t, r, binary) },
	}
}

// drive starts `legion start` on a loopback port the test holds, on an empty database of its own,
// which it migrates at its start, writing a Dispatch of its own through the broker's token, its
// GitHub Apps' calls answered by a loopback GitHub and its panes run by tmux and the Oh My Pi
// stand-in. It then drives the run's traffic: a wake report of a kind the daemon does not know,
// which its wake durable takes and acknowledges.
func (d *daemonTools) drive(t *testing.T, r *run, binary string) (*process, string) {
	t.Helper()
	requireDatabase(t)
	home := shortDir(t, "ha-home-")
	state := shortDir(t, "ha-state-")
	broker := startBroker(t, home)
	dispatch := d.startDispatch(t, broker, runProject)
	proxy, ca := startGitHub(t, home)
	contract := legionContract(t, binary)
	wrapper := standinOMP(t, home, contract, d.standin)
	tmuxDir, tmux := hosttool.LinkDir(t, "tmux")
	t.Cleanup(func() {
		cleanup := exec.Command(tmux, "-L", "legion-"+strings.ToLower(runProject), "kill-server")
		cleanup.Env = []string{"TMUX_TMPDIR=" + home, "HOME=" + home}
		_ = cleanup.Run()
	})

	held := cmdtest.HoldPort(t)
	base := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	write := func(name, value string) string {
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	app := func(role string) string {
		answer := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return "printf '%s\\n' " + shellQuote(answer)
	}
	config, err := json.Marshal(map[string]any{
		"project": runProject, "bind": "127.0.0.1", "port": held.Port, "daemon_url": base,
		"postgres_dsn": storetest.Empty(t), "state_dir": state,
		"operator_token_file": write("operator-token", daemonOperatorToken),
		"dispatch_url":        dispatch, "dispatch_token_file": write("pane-token", daemonPaneToken), "dispatch_token_broker": true,
		"envoy_url": "http://" + testport.Refused(t), "nats_urls": []string{r.proxy.URL()},
		"admission_cap": 1, "worker_wakes_per_minute": 0,
		"projects":       map[string]any{runProject: map[string]any{}},
		"omp_invocation": wrapper,
		"github_apps": map[string]any{
			"implement": map[string]any{"app_id": "1", "token_command": app("implement")},
			"review":    map[string]any{"app_id": "2", "token_command": app("review")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	configPath := write("legion.yaml", string(config))
	path := strings.Join([]string{filepath.Join(state, "bin"), tmuxDir, filepath.Dir(binary), os.Getenv("PATH")}, string(os.PathListSeparator))
	cmd := exec.Command(binary, "start", "--config", configPath)
	cmd.Dir = home
	cmd.Env = r.env(
		"PATH="+path, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		"JJ_CONFIG="+filepath.Join(home, "no-jj-config.toml"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"LEGION_GH_PATH="+os.Getenv("LEGION_GH_PATH"), "LEGION_OMP_PATH="+wrapper,
		"TMUX_TMPDIR="+home, "TMUX=", "OMP_PROFILE=", "PI_PROFILE=",
		"HTTPS_PROXY="+proxy, "https_proxy="+proxy, "NO_PROXY=127.0.0.0/8,localhost,::1", "SSL_CERT_FILE="+ca,
		"AGENT_SECRETS_URL="+broker.url, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE="+broker.machineTokenFile,
	)
	held.Pass(cmd, "LEGION_LISTEN_FD")
	p := startProcess(t, "the daemon", cmd)
	p.awaitHealthy(t, base+"/healthz", "")
	started := time.Now()

	ack, err := r.js.Publish(daemonWakes, []byte(fmt.Sprintf(`{"kind":"headadds","at":%d}`, time.Now().UnixMilli())), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the wake report: %v", err)
	}
	durable := "legion-go-" + runProject + "-wake"
	testwait.Until(t, "the daemon's wake durable to acknowledge the wake report", func() (string, bool) {
		p.running(t)
		info, err := r.js.ConsumerInfo(bus.Stream, durable, natsgo.Context(testwait.Context(t)))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("acknowledged through %d, pending %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= ack.Sequence
	})

	p.holdUntil(t, started.Add(daemonRunAtLeast))
	return p, base + "/metrics"
}

// shortDir is a new directory under $TMPDIR named by prefix, removed when the test ends: short
// enough that a tmux socket under it fits a Unix socket's path, which a test's own TempDir, named
// by the test's whole name, does not.
func shortDir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// legionContract is the daemon API contract the legion at binary speaks, as `legion version
// --contracts` prints it on its first line, which its plugins must declare.
func legionContract(t *testing.T, binary string) string {
	t.Helper()
	out, err := exec.Command(binary, "version", "--contracts").Output()
	if err != nil {
		t.Fatalf("%s version --contracts: %v", binary, err)
	}
	first, _, _ := strings.Cut(string(out), "\n")
	contract, ok := strings.CutPrefix(first, "contract ")
	if _, err := strconv.Atoi(contract); !ok || err != nil {
		t.Fatalf("%s version --contracts printed %q, which names no contract on its first line", binary, out)
	}
	return contract
}

// startDispatch starts the head's Dispatch on an empty database of its own, with no NATS, reading
// the broker's tokens back, and creates project in it; it answers Dispatch's URL.
func (d *daemonTools) startDispatch(t *testing.T, broker *broker, project string) string {
	t.Helper()
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	base := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	cmd := exec.Command(d.dispatch)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + storetest.Empty(t),
		"DISPATCH_AGENT_TOKEN=" + dispatchAgentToken,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST=" + home,
		"DISPATCH_SERVER_URL=" + base,
		"DISPATCH_NATS_DISABLED=1",
		"DISPATCH_AGENT_SECRETS_URL=" + broker.url,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + broker.accountFile,
	}
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	p := startProcess(t, "the daemon's Dispatch", cmd)
	p.awaitHealthy(t, base+"/healthz", "")
	dispatchCall(t, base, http.MethodPost, "/api/v1/projects", `{"key":"`+project+`","name":"Head adds"}`, http.StatusCreated)
	return base
}

// broker is a stand-in of the secrets broker: POST /v1/oauth/token trades any subject token for an
// access token of the form's session, bound to the key of the DPoP proof beside it, naming the one
// project P and holding legion-status for the session legion-daemon:<P>, as the broker mints the
// daemon's own; POST /v1/oauth/introspect answers what it minted, to a caller that presents
// brokerAccount.
type broker struct {
	url, accountFile, machineTokenFile string
	mu                                 sync.Mutex
	tokens                             map[string]ciphertest.Introspection
}

func startBroker(t *testing.T, home string) *broker {
	t.Helper()
	b := &broker{accountFile: filepath.Join(home, "broker-account"), machineTokenFile: filepath.Join(home, "machine-token"), tokens: map[string]ciphertest.Introspection{}}
	for path, value := range map[string]string{b.accountFile: brokerAccount, b.machineTokenFile: "headadds-machine-token"} {
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/token" && r.ParseForm() == nil:
			jkt, session := proofThumbprint(r.Header.Get("DPoP")), r.PostForm.Get("session")
			if jkt == "" || session == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_request","error_description":"the trade needs a DPoP proof of a key and a session"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": b.mint(session, jkt), "token_type": "DPoP", "expires_in": 3600,
				"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/introspect" && r.Header.Get("Authorization") == "Bearer "+brokerAccount && r.ParseForm() == nil:
			b.mu.Lock()
			answer := b.tokens[r.PostForm.Get("token")]
			b.mu.Unlock()
			_ = json.NewEncoder(w).Encode(answer)
		default:
			http.Error(w, "unexpected broker request", http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	b.url = server.URL
	return b
}

// mint stores and answers a live token of session bound to the key whose thumbprint is jkt; a
// token it never minted introspects as not live, the zero answer.
func (b *broker) mint(session, jkt string) string {
	validFor := int64(oauthwire.MaxValidFor / time.Second)
	answer := ciphertest.Introspection{
		Active: true, Session: session, Person: brokerPerson, ProjectScope: "named",
		ClientID: "dispatch-token-exchange", Thumbprint: jkt, ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ValidFor: &validFor,
	}
	if project, daemon := strings.CutPrefix(session, "legion-daemon:"); daemon {
		answer.Projects, answer.Scope = []string{project}, "legion-status"
	}
	token := "headadds-broker-token-" + rand.Text()
	b.mu.Lock()
	b.tokens[token] = answer
	b.mu.Unlock()
	return token
}

// proofThumbprint is the RFC 7638 thumbprint of the key a DPoP proof's header carries, "" for a
// proof that does not parse or carries none. Dispatch checks the proof's signature at each call.
func proofThumbprint(proof string) string {
	signed, err := jose.ParseSigned(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 || signed.Signatures[0].Header.JSONWebKey == nil {
		return ""
	}
	sum, err := signed.Signatures[0].Header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(sum)
}

// startGitHub gives the daemon's api.github.com client a loopback HTTPS stand-in behind a CONNECT
// proxy that admits that address alone and reaches no network: it answers the reads the GitHub
// Apps' boot makes. It answers the proxy's URL and the file of the certificate its stand-in
// presents, for the daemon to trust.
func startGitHub(t *testing.T, home string) (proxy, ca string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"api.github.com", "github.com"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca = filepath.Join(home, "github.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/graphql":
			role := "implement"
			if strings.Contains(r.Header.Get("Authorization"), "ghs_review") {
				role = "review"
			}
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"},"repository":null}}`, role)
		case "/apps/legion-implement":
			_, _ = io.WriteString(w, `{"id":1,"slug":"legion-implement"}`)
		case "/apps/legion-review":
			_, _ = io.WriteString(w, `{"id":2,"slug":"legion-review"}`)
		case "/users/legion-implement[bot]", "/users/legion-review[bot]":
			_, _ = io.WriteString(w, `{"id":42}`)
		case "/installation/repositories":
			_, _ = io.WriteString(w, `{"total_count":0,"repositories":[]}`)
		case "/rate_limit":
			_, _ = io.WriteString(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
		default:
			http.Error(w, "the stand-in serves no "+r.URL.Path, http.StatusNotFound)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	connect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || (r.Host != "api.github.com:443" && r.Host != "github.com:443") {
			http.Error(w, "only the stand-in GitHub's address is served", http.StatusBadGateway)
			return
		}
		relayConnect(w, server.Listener.Addr().String())
	}))
	t.Cleanup(connect.Close)
	return connect.URL, ca
}

// relayConnect joins a CONNECT to the stand-in at address.
func relayConnect(w http.ResponseWriter, address string) {
	upstream, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		http.Error(w, "the stand-in GitHub did not answer", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	downstream, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer downstream.Close()
	if _, err = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || rw.Flush() != nil {
		return
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(upstream, rw); _ = upstream.Close(); close(done) }()
	_, _ = io.Copy(downstream, upstream)
	_ = downstream.Close()
	<-done
}

// standinOMP is the `omp` the daemon's tmux runtime launches under home: the repository's Oh My Pi
// stand-in at standin, declaring contract, behind the installed plugin manifests and the
// loaded-extension markers the boot's probe checks. It answers --version as the fork's 18.18.6 line
// does and --help with the --resume-in-cwd line the tmux boot gate reads.
func standinOMP(t *testing.T, home, contract, standin string) string {
	t.Helper()
	plugins := filepath.Join(home, ".omp/plugins/node_modules/@sjawhar")
	for _, pkg := range []string{"pi-legion", "pi-envoy"} {
		dir := filepath.Join(plugins, pkg)
		if err := os.MkdirAll(filepath.Join(dir, "dist"), 0o700); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"name":%q,"version":"1.0.0","legion":{"daemonApiVersion":%s}}`, "@sjawhar/"+pkg, contract)
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wrapper := filepath.Join(home, "omp")
	if err := testexec.WriteFile(wrapper, []byte(`#!/bin/sh
case "$1" in
--version)
  echo omp/18.18.6
  exit 0
  ;;
--help)
  printf '%s\n' '      --resume-in-cwd  Resume in the current working directory'
  exit 0
  ;;
esac
if [ "$1" = models ]; then
  printf '%s\n' LEGION_PLUGIN_LOADED=yes "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" LEGION_PLUGIN_ENVOY_INTERFACE=1 LEGION_ENVOY_INTERFACE=1 "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" LEGION_PROMPT_AGENTS=resolved LEGION_AGENT_MODELS=resolved LEGION_PROMPT_SKILLS=resolved >&2
  exit 0
fi
export LEGION_STANDIN_PLUGIN_CONTRACT=`+contract+`
exec `+shellQuote(standin)+` "$@" 2>>`+shellQuote(filepath.Join(home, "omp-standin.log"))+`
`), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

// shellQuote is value as one word of a POSIX shell.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
