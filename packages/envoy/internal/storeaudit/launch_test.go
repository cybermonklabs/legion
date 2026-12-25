package storeaudit_test

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
)

// build is a build of the two programs: the untagged one the audit judges, or the storeaudit one,
// whose hooks record the site of each stream request (internal/siterecord).
type build string

const (
	untagged   build = "untagged"
	storeaudit build = "storeaudit"
)

func (b build) flags() []string {
	if b == storeaudit {
		return []string{"-tags", "storeaudit"}
	}
	return []string{}
}

// program is the binary of the program a register command names, in build b: the build Bazel
// declares (ENVOY_TEST_BINARIES), else a host go build of the module's own command.
func program(t testing.TB, name string, b build) string {
	t.Helper()
	targets := map[string]string{"envoy-listener": "./cmd/listener", "envoy-dispatch": "./cmd/dispatch"}
	target, known := targets[name]
	if !known {
		t.Fatalf("the register names the program %q, which the rig does not build", name)
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Dir: moduleRoot, Target: target, Flags: b.flags()})
}

// envoyInfra is the envoy-infra binary: Bazel's, else a host go build of the infra module's own.
func envoyInfra(t testing.TB) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join(moduleRoot, "infra"), Target: "./cmd/envoy-infra"})
}

// identity is how the auth callout admits a process: its kind, machine id and service account,
// from the register's identity and machine (namespace/name) and the process's ENVOY_MACHINE_ID.
type identity struct {
	kind, machineID, serviceAccount string
}

func identityOf(p storesites.Process, run storesites.Settings) identity {
	namespace, name, _ := strings.Cut(p.Machine, "/")
	machineID := name
	if id := run["ENVOY_MACHINE_ID"]; id != "" && id != storesites.Set {
		machineID = id
	}
	return identity{kind: p.Identity, machineID: machineID, serviceAccount: "system:serviceaccount:" + namespace + ":" + name}
}

// entry is calloutd's -services entry of the identity.
func (id identity) entry() string { return id.kind + "/" + id.machineID + "/*=" + id.serviceAccount }

// user is the user the auth callout answers the identity's connections with, which /connz names.
func (id identity) user() string { return id.kind + "/" + id.machineID }

// processNamed is the register's process of that name.
func processNamed(t testing.TB, list storesites.List, name string) storesites.Process {
	t.Helper()
	for _, p := range list.Processes {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("the register lists no process %s", name)
	return storesites.Process{}
}

// appPEM is the GitHub App key Dispatch's runs present, which the stand-in for GitHub checks.
func appPEM(t testing.TB) string {
	t.Helper()
	_, pem := githubtest.Key(t)
	return pem
}

// setValue is the value the rig gives a setting production sets to a value this repository does
// not hold (storesites.Set).
func setValue(t testing.TB, key string, id identity) string {
	t.Helper()
	switch key {
	case "ENVOY_MACHINE_ID":
		return id.machineID
	case "DISPATCH_APP_PEM_B64":
		return base64.StdEncoding.EncodeToString([]byte(appPEM(t)))
	case "DISPATCH_APP_CLIENT_ID":
		return appClientID
	case "DISPATCH_MERGE_WINDOW_REPOS":
		return "storeaudit/merge-window"
	case "DISPATCH_MERGE_WINDOW_WORKER_URL":
		return "http://127.0.0.1:9"
	case "ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET":
		return rand.Text()
	case "ENVOY_VERDICT_APP_ID":
		return "1"
	case "ENVOY_STREAM_MAX_BYTES":
		return "1073741824"
	}
	t.Fatalf("the register sets %s to a value of the deployment's own, and the rig has none for it", key)
	return ""
}

// appClientID is the client id of the App Dispatch's runs present.
const appClientID = "Iv1.storeaudit"

// launch is one process of a run as the register gives it: its program and arguments, and its
// environment, built from the register alone (environment).
type launch struct {
	name     string
	process  storesites.Process
	id       identity
	binary   string
	args     []string
	env      map[string]string
	fd       string
	apiToken string
	// timing is the rig's timing setting in env (timingSettings), as the register adds it; nil for
	// a process the register adds none for.
	timing map[string]string
}

// connectionSettings is what the rig gives a launch: the run's servers and token file, and
// Dispatch's database and stand-in GitHub.
type connectionSettings struct {
	natsURLs   string
	tokenFile  string
	database   string
	github     string
	home       string
	sitesFile  string
	withAdded  bool
	redelivery string
}

// newLaunch builds p's launch under run, the run's settings, in build b.
func newLaunch(t testing.TB, p storesites.Process, run storesites.Settings, b build, conn connectionSettings) *launch {
	t.Helper()
	l := &launch{name: p.Name, process: p, id: identityOf(p, run), apiToken: rand.Text()}
	l.binary = program(t, p.Command[0], b)
	l.args = p.Command[1:]
	var sites string
	if b == storeaudit {
		sites = conn.sitesFile
	}
	timing, ok := timingSettings[p.Command[0]]
	if !ok {
		t.Fatalf("the rig has no timing setting of %s", p.Command[0])
	}
	rig := map[string]string{
		"NATS_URLS":                         conn.natsURLs,
		"NATS_SERVICE_TOKEN_FILE":           conn.tokenFile,
		"ENVOY_API_TOKEN":                   l.apiToken,
		"ENVOY_STOREAUDIT_SITES":            sites,
		"DATABASE_URL":                      conn.database,
		"DISPATCH_GITHUB_API_BASE":          conn.github,
		"DISPATCH_LISTEN_HOST":              "127.0.0.1",
		"DISPATCH_IDENTITY":                 "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":  "1",
		"DISPATCH_TEST_REDELIVERY_INTERVAL": conn.redelivery,
		timing:                              periodCap.String(),
	}
	switch p.Command[0] {
	case "envoy-listener":
		l.fd = "ENVOY_LISTEN_FD"
	case "envoy-dispatch":
		if p.ServingPoint != "" {
			l.fd = "DISPATCH_LISTEN_FD"
		}
	}
	set := func(key string) string {
		// Production's HOME is the image user's home directory, which the container runtime sets;
		// the rig's is a directory of the test's.
		if key == "HOME" {
			return conn.home
		}
		return setValue(t, key, l.id)
	}
	env, err := environment(p, run, set, rig, conn.withAdded, l.fd)
	if err != nil {
		t.Fatal(err)
	}
	l.env = env
	if value, ok := env[timing]; ok {
		l.timing = map[string]string{timing: value}
	} else if p.ServingPoint != "" {
		t.Fatalf("the register adds no %s for %s, so its periodic loops would keep production's periods, longer than a run's windows", timing, p.Name)
	}
	return l
}

// periodCap is the value of the rig's timing setting in every launch: under it each periodic loop of
// the process whose period is longer runs at periodCap, and the relay's redelivery delay and the
// outbox's retry delay are at most periodCap.
const periodCap = 3 * time.Second

// timingSettings are the settings by which each program takes periodCap. Each changes when a loop
// runs, never which store it touches, so a run under it is still a run under production's
// settings: the register adds it, with no value, for each process whose program reads it, the rig
// sets it to periodCap, and a run without the added settings keeps it (keptSetting).
var timingSettings = map[string]string{
	"envoy-listener": "ENVOY_PERIOD_CAP",
	"envoy-dispatch": "DISPATCH_PERIOD_CAP",
}

// timingSetting is whether key is a program's timing setting (timingSettings).
func timingSetting(key string) bool {
	for _, setting := range timingSettings {
		if setting == key {
			return true
		}
	}
	return false
}

// environment is p's environment under run, from the register alone: each setting of run, a
// value of storesites.Set made by set; each setting a requirement of a value of run needs; and
// each added setting, its value the register's or the rig's (rig), left out where the rig has none
// for this launch: without added, only those a run without the added settings keeps
// (keptSetting). fd, the setting the rig's held socket is passed in, is set as the socket is
// passed. It refuses a setting none of the three names, an added setting that is a setting of p,
// and a timing setting the register gives a value, which the rig sets.
func environment(p storesites.Process, run storesites.Settings, set func(string) string, rig map[string]string, added bool, fd string) (map[string]string, error) {
	env := map[string]string{}
	allowed := map[string]bool{}
	value := func(v, key string) string {
		if v == storesites.Set {
			return set(key)
		}
		return v
	}
	for key, v := range run {
		allowed[key] = true
		if v != "" {
			env[key] = value(v, key)
		}
	}
	for key := range p.Settings {
		allowed[key] = true
	}
	for _, req := range p.Requires {
		if run[req.Setting] != req.Value {
			continue
		}
		for key, v := range req.Needs {
			allowed[key] = true
			if v != "" {
				env[key] = value(v, key)
			}
		}
	}
	for _, a := range p.Added {
		if _, setting := p.Settings[a.Setting]; setting {
			return nil, fmt.Errorf("the register's %s adds %s, a setting of the process itself", p.Name, a.Setting)
		}
		if !keptSetting(a.Setting) && !soonerSetting(a.Setting) {
			return nil, fmt.Errorf("the register's %s adds %s, which is neither a setting of the rig's connection, nor the rig's timing setting, nor one that only brings periodic work sooner", p.Name, a.Setting)
		}
		if timingSetting(a.Setting) && a.Value != "" {
			return nil, fmt.Errorf("the register's %s adds %s with the value %q, where the rig sets its timing setting to %s", p.Name, a.Setting, a.Value, periodCap)
		}
		allowed[a.Setting] = true
		if !added && !keptSetting(a.Setting) {
			continue
		}
		v := a.Value
		if v == "" {
			v = rig[a.Setting]
		}
		if v != "" && a.Setting != fd {
			env[a.Setting] = v
		}
	}
	if fd != "" && !allowed[fd] {
		return nil, fmt.Errorf("the rig hands %s its socket in %s, which the register's settings, requires and added do not name", p.Name, fd)
	}
	for key := range env {
		if !allowed[key] {
			return nil, fmt.Errorf("%s's environment holds %s, which the register's settings, requires and added do not name", p.Name, key)
		}
	}
	return env, nil
}

// keptSetting is an added setting that a run without the added settings keeps: a setting of the
// rig's connection, or the rig's timing setting.
func keptSetting(key string) bool {
	return connectionSetting(key) || timingSetting(key)
}

// connectionSetting is a setting of the rig's connection: the servers, the token, the ports and
// sockets, the database, the stand-in GitHub, the rig's sign-in to Dispatch's API and the
// listeners', in place of production's, and the storeaudit build's record file, which the untagged
// build has none of.
func connectionSetting(key string) bool {
	switch key {
	case "NATS_URLS", "NATS_SERVICE_TOKEN_FILE", "PORT", "ENVOY_LISTEN_FD", "ENVOY_API_TOKEN", "ENVOY_STOREAUDIT_SITES",
		"DATABASE_URL", "DISPATCH_GITHUB_API_BASE", "DISPATCH_LISTEN_FD", "DISPATCH_PORT", "DISPATCH_LISTEN_HOST",
		"DISPATCH_IDENTITY", "DISPATCH_IDENTITY_HEADER_TRUSTED":
		return true
	}
	return false
}

// soonerSetting is an added setting that only brings periodic work sooner: Dispatch's test hooks,
// which a run without the added settings leaves out. The rig's timing setting (timingSettings) also
// brings periodic work sooner, and every run keeps it (keptSetting).
func soonerSetting(key string) bool {
	switch key {
	case "DISPATCH_TEST_HOOKS", "DISPATCH_TEST_REDELIVERY_INTERVAL", "DISPATCH_TEST_CI_RECONCILE_AT_START":
		return true
	}
	return false
}

// started is one start of a launch.
type started struct {
	*cmdtest.Process
	port  int
	began time.Time
	// ended is when the rig ended the start: when it sent the stop signal, or found the process
	// exited by itself.
	ended time.Time
	// signalled is whether the rig sent the process its stop signal, and atSignal the length of its
	// output then.
	signalled bool
	atSignal  int
}

// start starts l's process, with the rig's held socket where it serves.
func (l *launch) start(t testing.TB, name string) *started {
	t.Helper()
	cmd := exec.Command(l.binary, l.args...)
	env := maps.Clone(l.env)
	var held *cmdtest.HeldPort
	if l.fd != "" {
		held = cmdtest.HoldPort(t)
		if l.fd == "DISPATCH_LISTEN_FD" {
			env["DISPATCH_PORT"] = strconv.Itoa(held.Port)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(env)) {
		cmd.Env = append(cmd.Env, key+"="+env[key])
	}
	if home := env["HOME"]; home != "" {
		cmd.Dir = home
	}
	s := &started{}
	if held != nil {
		held.Pass(cmd, l.fd)
		s.port = held.Port
	}
	t.Logf("$ %s %s\n  %s", l.binary, strings.Join(l.args, " "), strings.Join(cmd.Env, "\n  "))
	s.began = time.Now()
	s.Process = cmdtest.Start(t, name, cmd)
	return s
}

// exited is whether the process has exited.
func (s *started) exited() bool {
	select {
	case <-s.Exited:
		return true
	default:
		return false
	}
}

// stop sends the process SIGTERM, as a deploy stops it, unless it has exited, waits for it to exit,
// and says whether it had exited before the stop.
func (s *started) stop(t testing.TB) bool {
	t.Helper()
	s.ended = time.Now()
	exited := s.exited()
	if !exited {
		s.signalled, s.atSignal = true, len(s.Output.String())
		s.Terminate(t)
	}
	s.WaitExit(t, "SIGTERM at the end of its run")
	return exited
}

// beforeStop is the output the process wrote before the rig's stop signal, or the whole of it where
// the process exited by itself: what it writes as it stops, such as a read the signal cut off,
// says nothing of how it ran.
func (s *started) beforeStop() string {
	out := s.Output.String()
	if s.signalled {
		return out[:min(s.atSignal, len(out))]
	}
	return out
}

// probe is one HTTP read of a started process's own port.
func (s *started) probe(path, bearer string, timeout time.Duration) (int, error) {
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	request, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(s.port)+path, nil)
	if err != nil {
		return 0, err
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	response.Body.Close()
	return response.StatusCode, nil
}

// servingPoint waits up to bound for l's serving point to answer 200 (the listeners' /v1/sessions
// with the bearer, Dispatch's /healthz), and answers how long after the start it did, or false
// where it did not, the process exited first, or stop, where set, answered true first.
func (l *launch) servingPoint(s *started, bound time.Duration, stop func() bool) (time.Duration, bool) {
	if l.process.ServingPoint == "" {
		return 0, false
	}
	bearer := ""
	if l.process.ServingPoint == "/v1/sessions" {
		bearer = l.apiToken
	}
	end := time.Now().Add(bound)
	var after time.Duration
	served := false
	testwait.Holds(bound, 100*time.Millisecond, func() bool {
		if !time.Now().Before(end) || s.exited() || (stop != nil && stop()) {
			return true
		}
		if status, err := s.probe(l.process.ServingPoint, bearer, 2*time.Second); err == nil && status == http.StatusOK {
			after, served = time.Since(s.began), true
		}
		return served
	})
	return after, served
}

// readinessReads is what a start's readiness reads showed: each read that failed, and how many
// reads there were and when the first and the last began, so the report shows the span they cover.
type readinessReads struct {
	failed      []string
	count       int
	first, last time.Time
}

// readiness reads l's production readiness probe, as the register records it, every 100 ms until
// stop is closed, each read on a goroutine of its own, so a read that waits for its answer delays
// none after it, as production's prober keeps its period; once the reads in flight have ended, it
// sends what they showed, each read that does not pass as production's probe passes it within the
// probe's timeout, any answer or a 2xx answer, as failed.
func (l *launch) readiness(t testing.TB, s *started, stop <-chan struct{}) <-chan readinessReads {
	t.Helper()
	reads := make(chan readinessReads, 1)
	r := l.process.Readiness
	if r == nil {
		reads <- readinessReads{}
		return reads
	}
	timeout, err := time.ParseDuration(r.Timeout)
	if err != nil {
		t.Fatalf("the register's readiness timeout of %s, %q: %v", l.name, r.Timeout, err)
	}
	go func() {
		var (
			mu       sync.Mutex
			read     readinessReads
			inFlight sync.WaitGroup
		)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				inFlight.Wait()
				reads <- read
				return
			case <-tick.C:
			}
			began := time.Now()
			mu.Lock()
			if read.count == 0 {
				read.first = began
			}
			read.count, read.last = read.count+1, began
			mu.Unlock()
			at := began.Sub(s.began).Round(time.Millisecond)
			inFlight.Go(func() {
				status, err := s.probe(r.Path, "", timeout)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err != nil:
					read.failed = append(read.failed, fmt.Sprintf("%s at %s: %v", r.Path, at, err))
				case r.Pass == "2xx" && (status < 200 || status > 299):
					read.failed = append(read.failed, fmt.Sprintf("%s at %s: %d", r.Path, at, status))
				}
			})
		}
	}()
	return reads
}

// dispatchDatabase is a new database for one Dispatch process: a clone of the server's template of
// this tree's migrations (storetest.Open), so the process starts with nothing left to migrate. It
// fails t where runShard left the database out (databaseLeftOut), where storetest would skip t.
func dispatchDatabase(t testing.TB) string {
	t.Helper()
	if databaseLeftOut {
		t.Fatal("TestMain left Dispatch's test database out, as topLevels marks no test it runs as starting Dispatch's program (topLevel.dispatch), yet this one does")
	}
	return storetest.Open(t).Pool.Config().ConnString()
}

// homeDir is a directory of the run's own, for a process that keeps files under HOME.
func homeDir(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
