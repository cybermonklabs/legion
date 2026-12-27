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

type build = audit.Build

const (
	untagged   = audit.Untagged
	storeaudit = audit.Tagged
)

func buildFlags(b build) []string {
	if b == storeaudit {
		return []string{"-tags", "storeaudit"}
	}
	return []string{}
}

func program(t testing.TB, name string, b build) string {
	t.Helper()
	targets := map[string]string{"envoy-listener": "./cmd/listener", "envoy-dispatch": "./cmd/dispatch"}
	target, known := targets[name]
	if !known {
		t.Fatalf("the register names the program %q, which the rig does not build", name)
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Dir: moduleRoot, Target: target, Flags: buildFlags(b)})
}

var verifiedRoots sync.Map

func verifyRoot(files audit.AttributionFiles, root string) (*audit.BuildManifest, error) {
	manifest, err := audit.ReadBuildManifest(files.Manifest)
	if err != nil {
		return nil, err
	}
	if err := manifest.VerifyArtifacts(root, files.Index, files.Map, files.Original, files.Tagged); err != nil {
		return nil, err
	}
	return manifest, nil
}

func verifiedRoot(files audit.AttributionFiles, root string) (*audit.BuildManifest, error) {
	load, _ := verifiedRoots.LoadOrStore(root, sync.OnceValues(func() (*audit.BuildManifest, error) {
		return verifyRoot(files, root)
	}))
	return load.(func() (*audit.BuildManifest, error))()
}

func verifyBuildIdentity(files audit.AttributionFiles, root string, b build, binary string) (audit.BuildIdentity, error) {
	manifest, err := verifyRoot(files, root)
	if err != nil {
		return audit.BuildIdentity{}, err
	}
	return manifest.Identity(root, b, binary)
}

func buildIdentity(t testing.TB, command string, b build, binary string) (audit.BuildIdentity, error) {
	t.Helper()
	root, files, err := attributionFiles(t, command)
	if err != nil {
		return audit.BuildIdentity{}, err
	}
	manifest, err := verifiedRoot(files, root)
	if err != nil {
		return audit.BuildIdentity{}, err
	}
	return manifest.Identity(root, b, binary)
}

func builtAs(t testing.TB, p storesites.Process, b build, binary string) audit.BuildIdentity {
	t.Helper()
	identity, err := buildIdentity(t, p.Command[0], b, binary)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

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

func envoyInfra(t testing.TB) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join(moduleRoot, "infra"), Target: "./cmd/envoy-infra"})
}

type identity struct {
	kind, machineID, serviceAccount string
}

func identityOf(p storesites.Process, run storesites.Settings) identity {
	namespace, name, _ := strings.Cut(p.Machine, "/")
	return identity{kind: p.Identity, machineID: audit.MachineID(p, run), serviceAccount: "system:serviceaccount:" + namespace + ":" + name}
}

func (id identity) entry() string { return id.kind + "/" + id.machineID + "/*=" + id.serviceAccount }

func (id identity) user() string { return id.kind + "/" + id.machineID }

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

func appPEM(t testing.TB) string {
	t.Helper()
	_, pem := githubtest.Key(t)
	return pem
}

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

const appClientID = "Iv1.storeaudit"

type launch struct {
	name     string
	process  storesites.Process
	id       identity
	binary   string
	args     []string
	env      map[string]string
	fd       string
	apiToken string
	timing   map[string]string
}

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

const periodCap = audit.PeriodCap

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

func soonerSetting(key string) bool {
	switch key {
	case "DISPATCH_TEST_HOOKS", "DISPATCH_TEST_REDELIVERY_INTERVAL", "DISPATCH_TEST_CI_RECONCILE_AT_START":
		return true
	}
	return false
}

type started struct {
	*cmdtest.Process
	port      int
	began     time.Time
	ended     time.Time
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

func (s *started) exited() bool {
	select {
	case <-s.Exited:
		return true
	default:
		return false
	}
}

func (s *started) stop(t testing.TB) bool {
	t.Helper()
	exited := s.terminate(t)
	s.WaitExit(t, "SIGTERM at the end of its run")
	return exited
}

func (s *started) terminate(t testing.TB) bool {
	t.Helper()
	s.ended = time.Now()
	exited := s.exited()
	if !exited {
		s.signalled, s.atSignal = true, len(s.Output.String())
		s.Terminate(t)
	}
	return exited
}

func (s *started) stopRecorded(t testing.TB, path string, bound time.Duration) (exited bool, held audit.RecorderGate, open []siteRecord) {
	t.Helper()
	if s.exited() {
		return s.stop(t), held, nil
	}
	signalled := false
	held, open = gatedKick(t, path, bound, func() {
		signalled, exited = true, s.terminate(t)
		select {
		case <-s.Exited:
		case <-time.After(killSettle):
		}
	})
	if !signalled {
		exited = s.terminate(t)
	}
	s.WaitExit(t, "SIGTERM at the end of its run")
	return exited, held, open
}

const (
	stopDrain  = 5 * time.Second
	killSettle = 100 * time.Millisecond
)

func (s *started) beforeStop() string {
	out := s.Output.String()
	if s.signalled {
		return out[:min(s.atSignal, len(out))]
	}
	return out
}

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

func (l *launch) servingPoint(t testing.TB, s *started, bound time.Duration, stop func() bool) (time.Duration, bool) {
	t.Helper()
	end := time.Now().Add(bound)
	if giveUp, bounded := testwait.GiveUpAt(t); bounded && giveUp.Before(end) {
		end = giveUp
	}
	var after time.Duration
	served := false
	testwait.Holds(time.Until(end), 100*time.Millisecond, func() bool {
		if !time.Now().Before(end) || s.exited() {
			return true
		}
		if l.servesWithin(s, min(2*time.Second, time.Until(end))) {
			after, served = time.Since(s.began), true
		}
		return served || stop != nil && stop()
	})
	return after, served
}

func (l *launch) serves(s *started) bool {
	return l.servesWithin(s, 2*time.Second)
}

func (l *launch) servesWithin(s *started, timeout time.Duration) bool {
	if timeout <= 0 {
		return false
	}
	bearer := ""
	if l.process.ServingPoint == "/v1/sessions" {
		bearer = l.apiToken
	}
	status, err := s.probe(l.process.ServingPoint, bearer, timeout)
	return err == nil && status == http.StatusOK
}

type readinessReads struct {
	failed      []string
	count       int
	first, last time.Time
}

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

func dispatchDatabase(t testing.TB) string {
	t.Helper()
	if databaseLeftOut {
		t.Fatal("TestMain left Dispatch's test database out, as topLevels marks no test it runs as starting Dispatch's program (topLevel.dispatch), yet this one does")
	}
	return storetest.Open(t).Pool.Config().ConnString()
}

func homeDir(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
