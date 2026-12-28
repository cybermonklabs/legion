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
	api      *started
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
		"DISPATCH_SIGNING_KEY":             rand.Text(),
		"DISPATCH_WEB_DIST":                dashboard(t),
		"ENVOY_ACCOUNT_TOKEN_FILE":         token,
		"ENVOY_URL":                        l.listener.server.URL,
	})
	l.migrate(t)
	if p.besideAPI {
		l.startAPI(t)
	}
	return l
}

func dashboard(t testing.TB) string {
	t.Helper()
	dist := t.TempDir()
	if err := os.Mkdir(filepath.Join(dist, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"index.html":       `<script type="module" src="/assets/main.js"></script>`,
		"assets/main.js":   "console.log('storeaudit');",
		"assets/style.css": "body {margin: 0}",
	} {
		if err := os.WriteFile(filepath.Join(dist, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dist
}

func environ(env map[string]string) []string {
	var vars []string
	for _, key := range slices.Sorted(maps.Keys(env)) {
		vars = append(vars, key+"="+env[key])
	}
	return vars
}

func (l *launch) migrate(t testing.TB) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), l.binary, "migrate")
	cmd.Dir, cmd.Env = l.env["HOME"], environ(l.env)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, out)
	}
}

func (l *launch) startAPI(t testing.TB) {
	t.Helper()
	env := maps.Clone(l.env)
	for _, setting := range []string{
		"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_WINDOW_WORKER_URL", "DISPATCH_TEST_CI_RECONCILE_AT_START",
		"DISPATCH_TEST_RECONCILE_AT_START", "DISPATCH_TEST_REDELIVERY_INTERVAL", "NATS_URLS",
	} {
		delete(env, setting)
	}
	env["DISPATCH_NATS_DISABLED"], env["DISPATCH_ROLES"], env["HOME"] = "1", "api", t.TempDir()
	l.api = startProgram(t, l.process.name+"'s API process", l.binary, "DISPATCH_LISTEN_FD", env)
	testwait.UntilPolling(t, poll, "the API process beside "+l.process.name+" to serve", func() (string, bool) {
		if l.api.exited() {
			t.Fatalf("the API process beside %s ended before it served:\n%s", l.process.name, l.api.Output.String())
		}
		status, answer := l.api.call(t, http.MethodGet, "/readyz", "", nil, 2*time.Second)
		return answer, status == http.StatusOK
	})
}

func (l *launch) front(s *started) *started {
	if l.api != nil {
		return l.api
	}
	return s
}

func (c *cluster) startCallout(t testing.TB, grants string, launches ...*launch) {
	t.Helper()
	var services []string
	for _, l := range launches {
		services = append(services, l.process.service())
	}
	args := []string{"-account", runAccount, "-services", strings.Join(services, " "), "-service-tokens", launches[0].tokens}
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
	socket := "ENVOY_LISTEN_FD"
	if l.process.program == dispatchProgram {
		socket = "DISPATCH_LISTEN_FD"
	}
	return startProgram(t, name, l.binary, socket, l.env)
}

func startProgram(t testing.TB, name, binary, socket string, env map[string]string) *started {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Dir, cmd.Env = env["HOME"], append(environ(env), "DISPATCH_PORT="+strconv.Itoa(held.Port))
	held.Pass(cmd, socket)
	t.Logf("$ %s\n  %s", binary, strings.Join(cmd.Env, "\n  "))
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
