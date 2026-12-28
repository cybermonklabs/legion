package storeaudit_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type launch struct {
	process  process
	binary   string
	settings map[string]string
	env      map[string]string
	tokens   string
	listener *listenerAPI
}

func (c *cluster) launch(t testing.TB, p process, tokens string, paced bool) *launch {
	t.Helper()
	target := map[string]string{listenerProgram: "./cmd/listener", dispatchProgram: "./cmd/dispatch"}[p.program]
	l := &launch{process: p, tokens: tokens, settings: maps.Clone(p.settings)}
	l.binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: p.program, Dir: moduleRoot, Target: target})
	if paced {
		maps.Copy(l.settings, p.testSettings)
	}
	token := filepath.Join(tokens, p.serviceAccount)
	if err := os.WriteFile(token, []byte(rand.Text()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.env = maps.Clone(l.settings)
	l.env["HOME"] = t.TempDir()
	l.env["NATS_URLS"], l.env["NATS_SERVICE_TOKEN_FILE"] = strings.Join(c.URLs, ","), token
	if p.program == listenerProgram {
		l.env["ENVOY_API_TOKEN"] = rand.Text()
		for _, secret := range []string{"ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET"} {
			if l.env[secret] == perLaunch {
				l.env[secret] = rand.Text()
			}
		}
		return l
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server, and Dispatch needs a database", storetest.DatabaseURLEnv)
	}
	key, pem := githubtest.Key(t)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(testwait.Context(t), `select setval('events_id_seq', $1)`, time.Now().UnixMilli()); err != nil {
		t.Fatalf("start the event ids where no earlier launch's reach, since the hub drops a repeated one as a duplicate: %v", err)
	}
	l.listener = newListenerAPI(t)
	maps.Copy(l.env, map[string]string{
		"DATABASE_URL":                     database.Pool.Config().ConnString(),
		"DISPATCH_APP_PEM_B64":             base64.StdEncoding.EncodeToString([]byte(pem)),
		"DISPATCH_GITHUB_API_BASE":         githubtest.NewWebhook(t, &key.PublicKey, appClientID, nil).URL(),
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		"DISPATCH_LISTEN_HOST":             "127.0.0.1",
		"ENVOY_ACCOUNT_TOKEN_FILE":         token,
		"ENVOY_URL":                        l.listener.server.URL,
	})
	return l
}

func (c *cluster) startCallout(t testing.TB, grants string, launches ...*launch) {
	t.Helper()
	var services []string
	for _, l := range launches {
		services = append(services, l.process.service())
	}
	account := runAccount
	if c.elsewhere {
		account = "OTHER"
	}
	args := []string{"-account", account, "-services", strings.Join(services, " "), "-service-tokens", launches[0].tokens}
	if grants != "" {
		args = append(args, "-service-grants", grants)
	}
	if err := c.StartCallout(t, args...); err != nil {
		t.Fatalf("start calloutd: %v", err)
	}
}

func (l *launch) sha256(t testing.TB) string {
	t.Helper()
	program, err := os.ReadFile(l.binary)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(program)
	return hex.EncodeToString(sum[:])
}

type started struct {
	*cmdtest.Process
	port  int
	began time.Time
}

func (l *launch) start(t testing.TB, name string) *started {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(l.binary)
	socket := "ENVOY_LISTEN_FD"
	if l.process.program == dispatchProgram {
		socket = "DISPATCH_LISTEN_FD"
		cmd.Env = append(cmd.Env, "DISPATCH_PORT="+strconv.Itoa(held.Port))
	}
	for _, key := range slices.Sorted(maps.Keys(l.env)) {
		cmd.Env = append(cmd.Env, key+"="+l.env[key])
	}
	cmd.Dir = l.env["HOME"]
	held.Pass(cmd, socket)
	t.Logf("$ %s\n  %s", l.binary, strings.Join(cmd.Env, "\n  "))
	s := &started{port: held.Port, began: time.Now()}
	s.Process = cmdtest.Start(t, name, cmd)
	return s
}

func (s *started) exited() bool {
	select {
	case <-s.Exited:
		return true
	default:
		return false
	}
}

func (s *started) stop(t testing.TB) (exited bool, output string) {
	t.Helper()
	exited, output = s.exited(), s.Output.String()
	if !exited {
		s.Terminate(t)
		s.WaitExit(t, "SIGTERM at the end of its run")
	}
	return exited, output
}

func (s *started) call(t testing.TB, method, path, body string, header map[string]string, timeout time.Duration) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(s.port)+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range header {
		request.Header.Set(name, value)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	var answer bytes.Buffer
	if _, err := answer.ReadFrom(response.Body); err != nil {
		return 0, "read the body of the " + response.Status + " answer: " + err.Error()
	}
	return response.StatusCode, strings.TrimSpace(answer.String())
}

func (l *launch) bearer() map[string]string {
	return map[string]string{"Authorization": "Bearer " + l.env["ENVOY_API_TOKEN"]}
}

func (l *launch) serves(t testing.TB, s *started) bool {
	t.Helper()
	header := map[string]string{}
	if l.process.program == listenerProgram {
		header = l.bearer()
	}
	status, _ := s.call(t, http.MethodGet, l.process.servingPoint, "", header, 2*time.Second)
	return status == http.StatusOK
}
