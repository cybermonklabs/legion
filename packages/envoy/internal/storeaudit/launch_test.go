package storeaudit_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	servingWait = 90 * time.Second
	stopSpare   = 5 * time.Second
	settleWait  = 5 * time.Second
	askAgain    = 65 * time.Second
	sampleEvery = 2 * time.Second
	tick        = 100 * time.Millisecond
)

type run struct {
	hub    string
	lacks  string
	grant  natsgrant.Permissions
	unset  bool
	starts int
	window time.Duration
}

func (r run) mayWait() bool { return r.hub == hubMissing && slices.Contains(startStores, r.lacks) }

func (r run) watched(now, began, active, named time.Time) bool {
	switch {
	case !active.IsZero():
		return now.Sub(active) >= r.window && now.Sub(named) >= r.window
	case r.mayWait() && !named.IsZero():
		return now.Sub(named) >= r.window
	}
	return now.Sub(began) >= servingWait
}

type launch struct {
	process  process
	binary   string
	tokens   string
	env      map[string]string
	listener *listenerAPI
	api      *started
}

func build(t testing.TB, binary, tags string) string {
	t.Helper()
	command := cmdtest.Command{Name: binary, Dir: moduleRoot, Target: map[string]string{listenerBinary: "./cmd/listener", dispatchBinary: "./cmd/dispatch"}[binary], Flags: []string{}}
	if tags != "" {
		command.Flags = []string{"-tags", tags}
	}
	return cmdtest.BuildCommand(t, command)
}

func (c *cluster) prepare(t testing.TB, p process) *launch {
	t.Helper()
	l := &launch{process: p, binary: build(t, p.binary, p.buildTags), tokens: t.TempDir(), env: maps.Clone(p.settings)}
	token := filepath.Join(l.tokens, p.account)
	if err := os.WriteFile(token, []byte(rand.Text()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.env["HOME"] = t.TempDir()
	l.env["NATS_URLS"], l.env["NATS_SERVICE_TOKEN_FILE"] = strings.Join(c.URLs, ","), token
	if p.binary == dispatchBinary {
		l.prepareDispatch(t, token)
		return l
	}
	l.env["ENVOY_API_TOKEN"] = rand.Text()
	for _, secret := range []string{"ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET"} {
		if l.env[secret] == perLaunch {
			l.env[secret] = rand.Text()
		}
	}
	return l
}

func (l *launch) prepareDispatch(t testing.TB, token string) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server, and Dispatch needs a database", storetest.DatabaseURLEnv)
	}
	key, pem := githubtest.Key(t)
	l.listener = newListenerAPI(t)
	maps.Copy(l.env, map[string]string{
		"DATABASE_URL":                     storetest.Open(t).Pool.Config().ConnString(),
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
	migrate(t, l.binary, l.env)
	if l.process.servesNoWrites() {
		l.startAPIProcess(t)
	}
}

func migrate(t testing.TB, binary string, env map[string]string) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary, "migrate")
	cmd.Dir, cmd.Env = env["HOME"], environ(env)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, out)
	}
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

func sha256Of(t testing.TB, path string) string {
	t.Helper()
	program, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(program)
	return hex.EncodeToString(sum[:])
}

func (c *cluster) startCallout(t testing.TB, l *launch, grants string) {
	t.Helper()
	args := []string{"-account", c.account, "-services", l.process.service(), "-service-tokens", l.tokens}
	if grants != "" {
		args = append(args, "-service-grants", grants)
	}
	if err := c.StartCallout(t, args...); err != nil {
		t.Fatalf("start calloutd: %v", err)
	}
}

type started struct {
	*cmdtest.Process
	port  int
	began time.Time
}

func (l *launch) start(t testing.TB, name string) *started {
	t.Helper()
	return startProgram(t, name, l.binary, l.env)
}

func startProgram(t testing.TB, name, binary string, env map[string]string) *started {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Dir, cmd.Env = env["HOME"], environ(env)
	socket := "ENVOY_LISTEN_FD"
	if _, dispatch := env["DISPATCH_ROLES"]; dispatch {
		socket = "DISPATCH_LISTEN_FD"
		cmd.Env = append(cmd.Env, "DISPATCH_PORT="+strconv.Itoa(held.Port))
	}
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
	if l.process.binary == listenerBinary {
		header = l.bearer()
	}
	status, _ := s.call(t, http.MethodGet, l.process.serving, "", header, 2*time.Second)
	return status == http.StatusOK
}

func (c *cluster) execute(t testing.TB, p process, r run) record {
	t.Helper()
	began := time.Now()
	if r.unset {
		p.settings = maps.Clone(p.settings)
		delete(p.settings, bus.StreamsOperatorMadeEnvVar)
	}
	l := c.prepare(t, p)
	t.Logf("store audit probe: %s prepared in %s", c.account, time.Since(began))
	conn := c.connect(t, 0)
	got := record{
		Account: c.account, ServerSHA256: c.server, ProgramSHA256: sha256Of(t, l.binary), BuildTags: p.buildTags, Settings: p.settings,
		FillWrites: c.fillWrites, Held: c.stores(t, conn),
	}
	rec := c.listen(t)
	callout := time.Now()
	c.startCallout(t, l, writeGrant(t, p, r.grant))
	t.Logf("store audit probe: %s callout ready in %s", c.account, time.Since(callout))
	for i := range r.starts {
		observing := time.Now()
		s, events, faults := c.observe(t, l, r, i, conn, got.Held)
		t.Logf("store audit probe: %s observed and stopped process in %s", c.account, time.Since(observing))
		heard := rec.read(t, p.user())
		s.Asked, s.Writes, s.Connections = heard.asked, heard.writes, heard.connections
		got.Starts = append(got.Starts, s)
		got.Events = append(got.Events, events...)
		got.Faults = slices.Concat(got.Faults, faults, heard.faults)
		if r.unset && i == 0 {
			c.remove(t, p.makes)
			rec.next()
		}
	}
	stopping := time.Now()
	c.StopCallout(t)
	if l.api != nil {
		if exited, output := l.api.stop(t); exited {
			got.Faults = append(got.Faults, "the API process beside "+p.name+" ended by itself; its last lines:\n"+processhub.LastLines(output, 20))
		}
	}
	t.Logf("store audit probe: %s stopped companion processes in %s", c.account, time.Since(stopping))
	got.Fill, got.Took = c.fill, span(time.Since(began))
	return got
}

func (c *cluster) observe(t testing.TB, l *launch, r run, i int, conn *nats.Conn, held []string) (start, []sent, []string) {
	t.Helper()
	p := l.process
	name := fmt.Sprintf("%s in %s, start %d", p.name, c.account, i+1)
	s := l.start(t, name)
	got := start{Began: s.began}
	var served, active, named, sampled time.Time
	var servedAt, cutAt, answeredAt, read int
	var events []sent
	var faults []string
	asked := false
	subscribed := map[string]bool{}
	settled := func() bool {
		bound := true
		for _, d := range p.durables {
			switch {
			case !slices.Contains(held, d.stream) || subscribed[d.String()]:
			case c.hasSubscriber(t, conn, d):
				subscribed[d.String()] = true
			default:
				bound = false
			}
		}
		output := s.Output.String()
		_, logged := readOutput(output, len(output), len(output), len(output), p)
		return s.exited() || bound && (r.hub != hubFull || !slices.ContainsFunc(p.success, func(message string) bool { return logged[message] == 0 }))
	}
	sample := func() {
		sampled = time.Now()
		for _, durable := range c.subscribed(t, conn, held) {
			subscribed[durable] = true
		}
		if status, answer := s.call(t, http.MethodGet, p.ready.path, "", nil, p.ready.timeout); (status < 200 || status > 299) && !s.exited() {
			got.Unready = append(got.Unready, fmt.Sprintf("%s after the serving point: %d %s", span(time.Since(served)), status, answer))
		}
	}
	giveUp, bounded := testwait.GiveUpAt(t)
	over := func() bool {
		now := time.Now()
		switch {
		case s.exited():
			return true
		case bounded && (!now.Before(giveUp) || served.IsZero() && !now.Before(giveUp.Add(-stopSpare))):
			faults = append(faults, fmt.Sprintf("the test's time ended before the window of start %d", i+1))
			return true
		}
		return r.watched(now, s.began, active, named)
	}
	ticks := time.NewTicker(tick)
	defer ticks.Stop()
	for ; !over(); <-ticks.C {
		if served.IsZero() && l.serves(t, s) {
			served, servedAt = time.Now(), len(s.Output.String())
			cutAt = servedAt
			if i == 0 {
				if r.hub != hubMissing {
					testwait.Holds(settleWait, eventPoll, settled)
				}
				cutAt = len(s.Output.String())
				events = c.send(t, l, s, p.events)
			}
			active, answeredAt = time.Now(), len(s.Output.String())
		}
		if r.lacks != "" && named.IsZero() {
			output := s.Output.String()
			whole := output[read : strings.LastIndexByte(output, '\n')+1]
			read += len(whole)
			if namesMissing(whole, r.lacks) {
				named = time.Now()
			}
		}
		if r.lacks != "" && i == 0 && !asked && !served.IsZero() && time.Since(active) >= askAgain {
			asked = true
			events = append(events, c.send(t, l, s, slices.DeleteFunc(slices.Clone(p.events), func(e event) bool { return !e.again }))...)
		}
		if !served.IsZero() && !s.exited() && time.Since(sampled) >= sampleEvery {
			sample()
		}
	}
	if !served.IsZero() {
		got.Served, got.ServedAfter, got.RanOn = true, span(served.Sub(s.began)), span(time.Since(served))
	}
	for _, fault := range faults {
		t.Logf("%s: %s", name, fault)
	}
	exited, output := s.stop(t)
	got.Exited, got.ExitCode = exited, s.Cmd.ProcessState.ExitCode()
	if !got.Served {
		servedAt, cutAt, answeredAt = len(output), len(output), len(output)
	}
	got.Named, got.Logged = readOutput(output, servedAt, cutAt, answeredAt, p)
	got.Subscribed = slices.Sorted(maps.Keys(subscribed))
	processhub.KeepOutput(t, name+".log", []byte(s.Output.String()))
	t.Logf("%s, its output's last lines:\n%s", name, processhub.LastLines(s.Output.String(), 60))
	return got, events, faults
}

func namesMissing(output, store string) bool {
	for line := range strings.Lines(output) {
		if slices.Contains(missingStores(line), store) {
			return true
		}
	}
	return false
}

func TestAWatchEndsOneWindowAfterWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	const never = -1
	full, start := run{hub: hubFull, window: mergeWindow}, run{hub: hubStart, window: mergeWindow}
	without := func(store string) run { return run{hub: hubMissing, lacks: store, window: mergeWindow} }
	for _, row := range []struct {
		name                string
		run                 run
		active, named, ends time.Duration
	}{
		{"a process that serves", full, 5 * time.Second, never, 15 * time.Second},
		{"one that serves and names its missing store later", without("KV_a"), 5 * time.Second, 9 * time.Second, 19 * time.Second},
		{"one that names a store that may hold up a start, and then serves", without("ENVOY_CI_EVENTS"), 5 * time.Second, time.Second, 15 * time.Second},
		{"one that names such a store and never serves", without("ENVOY_CI_EVENTS"), never, time.Second, 11 * time.Second},
		{"one that names no such store and never serves", without("ENVOY_CI_EVENTS"), never, never, servingWait},
		{"one that names another store and never serves", without("KV_a"), never, time.Second, servingWait},
		{"one that never serves on the full hub", full, never, never, servingWait},
		{"one that never serves on the start hub", start, never, never, servingWait},
	} {
		t.Run(row.name, func(t *testing.T) {
			began := time.Now()
			at := func(after time.Duration) time.Time {
				if after == never {
					return time.Time{}
				}
				return began.Add(after)
			}
			for _, now := range []time.Duration{row.ends - time.Millisecond, row.ends} {
				if watched := row.run.watched(at(now), began, at(row.active), at(row.named)); watched != (now == row.ends) {
					t.Errorf("%s after the start, the watch is over: %t; want its end at %s", now, watched, row.ends)
				}
			}
		})
	}
}

func TestTheDispatchListenerAuditStartsOnlyAfterItsRoutesOpen(t *testing.T) {
	t.Parallel()
	for _, noConsumerGrant := range []bool{false, true} {
		t.Run(fmt.Sprintf("no_consumer_grant_%t", noConsumerGrant), func(t *testing.T) {
			var open atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					w.WriteHeader(http.StatusOK)
					return
				}
				if r.URL.Path == "/readyz" {
					if open.Load() {
						w.WriteHeader(http.StatusOK)
					} else {
						http.Error(w, "service starting", http.StatusServiceUnavailable)
					}
					return
				}
				http.NotFound(w, r)
			}))
			defer server.Close()
			_, portText, err := net.SplitHostPort(server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(portText)
			if err != nil {
				t.Fatal(err)
			}
			p := dispatchListenerProcess("starting-listener", noConsumerGrant)
			l := &launch{process: p}
			s := &started{port: port}
			if l.serves(t, s) {
				t.Fatal("audit counted a healthy listener whose routes were still starting as serving")
			}
			open.Store(true)
			if !l.serves(t, s) {
				t.Fatal("audit did not count the listener after its routes opened")
			}
			open.Store(false)
			status, answer := s.call(t, http.MethodGet, p.ready.path, "", nil, p.ready.timeout)
			if status != http.StatusOK {
				t.Fatalf("ongoing audit health gained a route-readiness requirement: %d %s", status, answer)
			}
		})
	}
}
