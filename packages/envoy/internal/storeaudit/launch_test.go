package storeaudit_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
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
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
)

// build is a build of the two programs: the untagged one the audit judges, or the storeaudit one,
// whose hooks record the site of each stream request (internal/siterecord).
type build = audit.Build

const (
	untagged   = audit.Untagged
	storeaudit = audit.Tagged
)

// buildFlags are the flags by which ENVOY_TEST_BINARIES names the binary of a build.
func buildFlags(b build) []string {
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
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Dir: moduleRoot, Target: target, Flags: buildFlags(b)})
}

// buildManifest is the manifest of the build that made the target's binaries, a declared input of the
// Bazel target as they are.
var buildManifest = sync.OnceValues(func() (*audit.BuildManifest, error) {
	root, path := os.Getenv("TEST_SRCDIR"), filepath.FromSlash(os.Getenv("ENVOY_STOREAUDIT_MANIFEST"))
	if root == "" || os.Getenv("ENVOY_TEST_BINARIES") == "" || !filepath.IsLocal(path) {
		return nil, fmt.Errorf("an audit run requires its Bazel target's build manifest, which ENVOY_STOREAUDIT_MANIFEST names, and prebuilt binaries")
	}
	return audit.ReadBuildManifest(filepath.Join(root, path))
})

// builtAs is the identity of binary, the file that a run of p in build b executes, or would have
// executed: it fails t where the build manifest records other bytes for that build of p's program.
func builtAs(t testing.TB, p storesites.Process, b build, binary string) audit.BuildIdentity {
	t.Helper()
	manifest, err := buildManifest()
	if err != nil {
		t.Fatal(err)
	}
	root, err := audit.CommandRoot(p.Command)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := manifest.Identity(root, b, binary)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

// keepRecord writes record in the target's test outputs, where the comparison of the two builds
// (cmd/compare) reads it. It fails t, and does not end it, so a report's defer can call it.
func keepRecord(t testing.TB, record audit.ReportRecord) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		t.Errorf("the run %s keeps no record: Bazel names no directory of test outputs", record.Run.ID)
		return
	}
	if err := audit.WriteRecord(dir, record); err != nil {
		t.Errorf("keep the record of the run %s: %v", record.Run.ID, err)
	}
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
	return identity{kind: p.Identity, machineID: audit.MachineID(p, run), serviceAccount: "system:serviceaccount:" + namespace + ":" + name}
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
	// timing is the rig's timing setting in env (audit.TimingSettings), as the register adds it; nil for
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
	timing, ok := audit.TimingSettings[p.Command[0]]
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
		l.fd = "DISPATCH_LISTEN_FD"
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
	value, ok := env[timing]
	if !ok {
		t.Fatalf("the register adds no %s for %s, so its periodic loops would keep production's periods, longer than a run's windows", timing, p.Name)
	}
	l.timing = map[string]string{timing: value}
	return l
}

// periodCap is the value of the rig's timing setting (audit.TimingSettings) in every launch: under it
// each periodic loop of the process whose period is longer runs at periodCap, and the relay's
// redelivery delay and the outbox's retry delay are at most periodCap.
const periodCap = 3 * time.Second

func periodCapLine(output string, timing map[string]string) string {
	for line := range strings.Lines(output) {
		for setting, value := range timing {
			if warnsOfCap(line, setting, value) {
				return strings.TrimSpace(line)
			}
		}
	}
	return ""
}

func warnsOfCap(line, setting, value string) bool {
	if !strings.Contains(line, setting+" is set") {
		return false
	}
	var entry struct{ Level, Cap string }
	if json.Unmarshal([]byte(line), &entry) == nil {
		return entry.Level == "WARN" && entry.Cap == value
	}
	fields := strings.Fields(line)
	return slices.Contains(fields, "level=WARN") && slices.Contains(fields, "cap="+value)
}

// environment is p's environment under run, from the register alone: each setting of run, a
// value of storesites.Set made by set; each setting a requirement of a value of run needs; and
// each added setting, its value the register's or the rig's (rig), left out where the rig has none
// for this launch: without added, only those a run without the added settings keeps
// (audit.KeptSetting). fd, the setting the rig's held socket is passed in, is set as the socket is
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
		if !audit.KeptSetting(a.Setting) && !soonerSetting(a.Setting) {
			return nil, fmt.Errorf("the register's %s adds %s, which is neither a setting of the rig's connection, nor the rig's timing setting, nor one that only brings periodic work sooner", p.Name, a.Setting)
		}
		if audit.TimingSetting(a.Setting) && a.Value != "" {
			return nil, fmt.Errorf("the register's %s adds %s with the value %q, where the rig sets its timing setting to %s", p.Name, a.Setting, a.Value, periodCap)
		}
		allowed[a.Setting] = true
		if !added && !audit.KeptSetting(a.Setting) {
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
	if !allowed[fd] {
		return nil, fmt.Errorf("the rig hands %s its socket in %s, which the register's settings, requires and added do not name", p.Name, fd)
	}
	for key := range env {
		if !allowed[key] {
			return nil, fmt.Errorf("%s's environment holds %s, which the register's settings, requires and added do not name", p.Name, key)
		}
	}
	return env, nil
}

// soonerSetting is an added setting that only brings periodic work sooner: Dispatch's test hooks,
// which a run without the added settings leaves out. The rig's timing setting (audit.TimingSettings)
// also brings periodic work sooner, and every run keeps it (audit.KeptSetting).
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

func (l *launch) start(t testing.TB, name string) *started {
	t.Helper()
	cmd := exec.Command(l.binary, l.args...)
	env := maps.Clone(l.env)
	held := cmdtest.HoldPort(t)
	if l.fd == "DISPATCH_LISTEN_FD" {
		env["DISPATCH_PORT"] = strconv.Itoa(held.Port)
	}
	for _, key := range slices.Sorted(maps.Keys(env)) {
		cmd.Env = append(cmd.Env, key+"="+env[key])
	}
	if home := env["HOME"]; home != "" {
		cmd.Dir = home
	}
	s := &started{port: held.Port}
	held.Pass(cmd, l.fd)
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

// probe is one HTTP read of a started process's own port, its body to the end within timeout, as
// production's probe reads it.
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
	defer response.Body.Close()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		return 0, fmt.Errorf("read the body of the %d answer: %w", response.StatusCode, err)
	}
	return response.StatusCode, nil
}

// servingPoint waits for l's serving point to answer 200 (the listeners' /v1/sessions with the
// bearer, Dispatch's /healthz), up to bound and no later than t's waits give up, so a process that
// never serves is named before the test binary's alarm. It answers how long after the start it did,
// or false where it did not, the process exited first, or stop, where set, answered true first.
func (l *launch) servingPoint(t testing.TB, s *started, bound time.Duration, stop func() bool) (time.Duration, bool) {
	t.Helper()
	end := time.Now().Add(bound)
	if giveUp, bounded := testwait.GiveUpAt(t); bounded && giveUp.Before(end) {
		end = giveUp
	}
	var after time.Duration
	served := false
	testwait.Holds(time.Until(end), 100*time.Millisecond, func() bool {
		if !time.Now().Before(end) || s.exited() || (stop != nil && stop()) {
			return true
		}
		if l.serves(s) {
			after, served = time.Since(s.began), true
		}
		return served
	})
	return after, served
}

// serves is whether l's serving point answers 200 now.
func (l *launch) serves(s *started) bool {
	bearer := ""
	if l.process.ServingPoint == "/v1/sessions" {
		bearer = l.apiToken
	}
	status, err := s.probe(l.process.ServingPoint, bearer, 2*time.Second)
	return err == nil && status == http.StatusOK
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
