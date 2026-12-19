package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/procgroup"
)

const (
	crDispatchA = "ci-requested-dispatch-a"
	crDispatchB = "ci-requested-dispatch-b"
)

// Children are never rediscovered by name. Wait reaps only processes started here; signals use
// their *os.Process while Wait is pending. Each process gets a private environment and a group
// of its own (Setpgid). On Linux its parent-death signal (procgroup.EndWithParent) also stops it
// if the driver is killed before its cleanup can run; other platforms have none.
type crChild struct {
	cmd      *exec.Cmd
	done     chan struct{}
	expected atomic.Bool
	mu       sync.Mutex
	record   crProcessRecord
}

type crProcessRecord struct {
	Name       string    `json:"name"`
	PID        int       `json:"pid"`
	Binary     string    `json:"binary"`
	Started    time.Time `json:"started"`
	Exited     time.Time `json:"exited"`
	Exit       string    `json:"exit,omitempty"`
	Unexpected bool      `json:"unexpected"`
}

type crSupervisor struct {
	children []*crChild
	failed   chan error
	out      string
	env      []string
}

func newCrSupervisor(out string) (*crSupervisor, error) {
	home := filepath.Join(out, "runtime", "home")
	tmp := filepath.Join(out, "runtime", "tmp")
	for _, dir := range []string{home, tmp, filepath.Join(out, "logs"), filepath.Join(out, "runtime", "webdist")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	return &crSupervisor{
		out: out, failed: make(chan error, 1),
		env: []string{
			"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + tmp,
			"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
			"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
			"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
			"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
			"LEGION_E2E_RUN=" + out,
		},
	}, nil
}

func (s *crSupervisor) start(name, binary string, env []string, expected bool, args ...string) (*crChild, error) {
	logfile, err := os.OpenFile(filepath.Join(s.out, "logs", name+".log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(binary, args...)
	cmd.Dir = filepath.Join(s.out, "runtime")
	cmd.Env = append(slices.Clone(s.env), env...)
	cmd.Stdout, cmd.Stderr = logfile, logfile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	procgroup.EndWithParent(cmd)
	child := &crChild{cmd: cmd, done: make(chan struct{})}
	child.expected.Store(expected)
	child.record = crProcessRecord{Name: name, Binary: binary, Started: time.Now().UTC()}
	if err := cmd.Start(); err != nil {
		_ = logfile.Close()
		return nil, fmt.Errorf("start %s (see logs/%s.log): %w", name, name, err)
	}
	child.record.PID = cmd.Process.Pid
	s.children = append(s.children, child)
	fmt.Fprintf(os.Stderr, "ci-requested: started %s pid=%d\n", name, cmd.Process.Pid)
	go func() {
		err := cmd.Wait()
		_ = logfile.Close()
		child.mu.Lock()
		child.record.Exited = time.Now().UTC()
		child.record.Unexpected = !child.expected.Load()
		if err != nil {
			child.record.Exit = err.Error()
		} else {
			child.record.Exit = "exit status 0"
		}
		unexpected := child.record.Unexpected
		exit := child.record.Exit
		child.mu.Unlock()
		close(child.done)
		if unexpected {
			select {
			case s.failed <- fmt.Errorf("child %s pid=%d exited early: %s (logs/%s.log)", name, cmd.Process.Pid, exit, name):
			default:
			}
		}
	}()
	return child, nil
}

func (c *crChild) signal(sig syscall.Signal) error {
	select {
	case <-c.done:
		return fmt.Errorf("%s pid=%d already exited", c.record.Name, c.cmd.Process.Pid)
	default:
		return c.cmd.Process.Signal(sig)
	}
}

func (s *crSupervisor) stop(names ...string) {
	for i := len(s.children) - 1; i >= 0; i-- {
		child := s.children[i]
		if len(names) > 0 && !slices.Contains(names, child.record.Name) {
			continue
		}
		child.expected.Store(true)
		select {
		case <-child.done:
			continue
		default:
		}
		sig := syscall.SIGTERM
		if child.record.Name == "postgres" {
			sig = syscall.SIGINT // PostgreSQL's fast, checkpointing shutdown.
		}
		_ = child.signal(sig)
		select {
		case <-child.done:
		case <-time.After(30 * time.Second):
			_ = child.signal(syscall.SIGKILL)
			<-child.done
		}
	}
}

func (s *crSupervisor) records() []crProcessRecord {
	out := make([]crProcessRecord, 0, len(s.children))
	for _, child := range s.children {
		child.mu.Lock()
		out = append(out, child.record)
		child.mu.Unlock()
	}
	return out
}

// The binaries and dependency installation from stack.sh setup are reused, not its persistent
// processes: this command needs all children attached to Wait, two Dispatch PIDs, and a distinct
// tested listener binary. It never calls setup or builds or patches a tested binary.
type crBinaries struct {
	Dispatch string `json:"dispatch"`
	Listener string `json:"listener"`
	NATS     string `json:"nats"`
	PGBin    string `json:"pg_bin"`
}

type crPorts struct {
	Postgres  int `json:"postgres"`
	NATS      int `json:"nats"`
	Monitor   int `json:"nats_monitor"`
	Listener  int `json:"listener"`
	DispatchA int `json:"dispatch_a"`
	DispatchB int `json:"dispatch_b"`
	GitHub    int `json:"github"`
}

// crRecordedPGBin is the PostgreSQL bin directory that stack.sh setup selected and recorded in the
// stack root's stack.json (pg_bindir), the default of -pg-bin.
func crRecordedPGBin(root string) (string, error) {
	var stack struct {
		PGBin string `json:"pg_bindir"`
	}
	b, err := os.ReadFile(filepath.Join(root, "stack.json"))
	if err != nil {
		return "", fmt.Errorf("stack.sh setup must prepare -stack-root first: %w", err)
	}
	if err := json.Unmarshal(b, &stack); err != nil {
		return "", err
	}
	if stack.PGBin == "" {
		return "", errors.New("stack.json records no pg_bindir; run stack.sh setup on -stack-root, or give -pg-bin")
	}
	return stack.PGBin, nil
}

func crLoadPorts(root string) (crPorts, error) {
	var stack struct {
		Ports map[string]int `json:"ports"`
	}
	b, err := os.ReadFile(filepath.Join(root, "stack.json"))
	if err != nil {
		return crPorts{}, fmt.Errorf("stack.sh setup must prepare -stack-root first: %w", err)
	}
	if err := json.Unmarshal(b, &stack); err != nil {
		return crPorts{}, err
	}
	// All seven come from the stack's ten-port block below the ephemeral range. The proxy,
	// proxy_stats and pprof listeners are not run; two of those slots serve B and GitHub.
	p := crPorts{Postgres: stack.Ports["postgres"], NATS: stack.Ports["nats"], Monitor: stack.Ports["nats_monitor"],
		Listener: stack.Ports["listener"], DispatchA: stack.Ports["dispatch"], DispatchB: stack.Ports["proxy"], GitHub: stack.Ports["proxy_stats"]}
	seen := map[int]bool{}
	var held []net.Listener
	defer func() {
		for _, ln := range held {
			_ = ln.Close()
		}
	}()
	for _, port := range []int{p.Postgres, p.NATS, p.Monitor, p.Listener, p.DispatchA, p.DispatchB, p.GitHub} {
		if port < 1024 || port > 65535 || seen[port] {
			return p, fmt.Errorf("stack.json has missing, repeated or invalid scenario port %d", port)
		}
		seen[port] = true
		ln, err := net.Listen("tcp", crAddr(port))
		if err != nil {
			return p, fmt.Errorf("scenario port %d is not free; use another stack root, and do not start stack.sh start: %w", port, err)
		}
		held = append(held, ln)
	}
	return p, nil
}

func crAddr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
func crURL(port int) string  { return "http://" + crAddr(port) }
func crDSN(port int, name string) string {
	return "postgres://postgres@" + crAddr(port) + "/postgres?sslmode=disable&application_name=" + name
}

func (b crBinaries) check() error {
	for name, path := range map[string]string{"Dispatch": b.Dispatch, "listener": b.Listener, "NATS": b.NATS,
		"postgres": filepath.Join(b.PGBin, "postgres"), "initdb": filepath.Join(b.PGBin, "initdb")} {
		stat, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("%s binary: %w", name, err)
		}
		if !stat.Mode().IsRegular() || stat.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("%s is not an executable regular file: %s", name, path)
		}
	}
	return nil
}

func (s *crSupervisor) initPostgres(ctx context.Context, b crBinaries, p crPorts) error {
	data := filepath.Join(s.out, "runtime", "postgres")
	init, err := s.start("initdb", filepath.Join(b.PGBin, "initdb"), nil, true, "-D", data, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--locale=C")
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Minute):
		return errors.New("initdb did not finish within 2m")
	case <-init.done:
	}
	init.mu.Lock()
	exit := init.record.Exit
	init.mu.Unlock()
	if exit != "exit status 0" {
		return fmt.Errorf("initdb: %s (logs/initdb.log)", exit)
	}
	// The fresh cluster's own postgres database is disposable. No existing database is opened,
	// cloned or dropped. Keep the stack's connection capacity, fsync, and application-name logs.
	// Dispatch's migrations create pg_textsearch, whose library the server must preload; its
	// segment compression is off, as production's Cloud SQL flag and stack.sh start set it.
	conf := "\nlisten_addresses = '127.0.0.1'\nunix_socket_directories = ''\nmax_connections = 800\nshared_buffers = 256MB\nfsync = on\njit = off\nlog_line_prefix = '%m [%p] %a '\nshared_preload_libraries = 'pg_textsearch'\npg_textsearch.compress_segments = off\n"
	f, err := os.OpenFile(filepath.Join(data, "postgresql.conf"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(conf)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if _, err := s.start("postgres", filepath.Join(b.PGBin, "postgres"), nil, false, "-D", data, "-p", strconv.Itoa(p.Postgres)); err != nil {
		return err
	}
	return crEventually(ctx, time.Minute, func(ctx context.Context) error {
		conn, err := pgx.Connect(ctx, crDSN(p.Postgres, "ci-requested-startup"))
		if err != nil {
			return err
		}
		defer conn.Close(context.Background())
		var extensions int
		if err := conn.QueryRow(ctx, "select count(*) from pg_available_extensions where name in ('vector','btree_gin','pg_textsearch')").Scan(&extensions); err != nil {
			return err
		}
		if extensions != 3 {
			return errors.New("Postgres lacks vector, btree_gin or pg_textsearch; use the PostgreSQL installation stack.sh setup records in stack.json (pg_bindir)")
		}
		return nil
	})
}

// crProvisionBuckets creates each bucket a listener copies (bus.CopiedBuckets), at one copy, on
// the fixture's own NATS server through conn, before the listener starts: no listener creates
// one, and a listener that finds one missing answers each write that needs it 503. stack.sh start
// gives the stack's NATS the same buckets with fixturebuckets.
func crProvisionBuckets(ctx context.Context, conn *nats.Conn) error {
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	for _, bucket := range bus.CopiedBuckets() {
		if _, err := bus.CreateCopiedBucket(ctx, conn, js, bucket, 1); err != nil {
			return fmt.Errorf("provision the bucket %s a listener copies: %w", bucket, err)
		}
	}
	return nil
}

func crEventually(ctx context.Context, timeout time.Duration, fact func(context.Context) error) error {
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for bounded.Err() == nil {
		one, end := context.WithTimeout(bounded, 5*time.Second)
		last = fact(one)
		end()
		if last == nil {
			return nil
		}
		if !sleepUntil(bounded, time.Now().Add(250*time.Millisecond)) {
			break
		}
	}
	return fmt.Errorf("prerequisite did not become ready within %s: %v: %w", timeout, last, bounded.Err())
}

func crHTTPReady(ctx context.Context, url, token string, dispatch bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	if dispatch {
		var health struct {
			OK   bool `json:"ok"`
			NATS bool `json:"nats"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
			return err
		}
		if !health.OK || !health.NATS {
			return errors.New("Dispatch healthz does not report both ok and nats")
		}
	}
	return nil
}

func (s *crSupervisor) dispatch(name string, port int, b crBinaries, p crPorts, appPEM, apiToken, agentToken, signingKey string) (*crChild, error) {
	return s.start(name, b.Dispatch, []string{
		"DATABASE_URL=" + crDSN(p.Postgres, name),
		"DISPATCH_AGENT_TOKEN=" + agentToken, "DISPATCH_SIGNING_KEY=" + signingKey,
		"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + strconv.Itoa(port),
		"DISPATCH_SERVER_URL=" + crURL(port), "DISPATCH_WEB_DIST=" + filepath.Join(s.out, "runtime", "webdist"),
		"GOMAXPROCS=" + strconv.Itoa(runtime.GOMAXPROCS(0)),
		"NATS_URLS=nats://" + crAddr(p.NATS), "ENVOY_URL=" + crURL(p.Listener), "ENVOY_TOKEN=" + apiToken,
		"DISPATCH_APP_CLIENT_ID=" + crAppClientID, "DISPATCH_APP_ID=" + strconv.Itoa(crAppID),
		"DISPATCH_APP_PEM_B64=" + appPEM, "DISPATCH_GITHUB_API_BASE=" + crURL(p.GitHub),
		"DISPATCH_VERDICT_APP_ID=" + crVerdictAppID,
	}, false)
}

// crResources records the driver's actual resource limits and free disk. Missing /proc, cgroup
// readings or disk space are prerequisites, not zeros silently substituted for missing evidence.
func crResources(out string) (map[string]string, error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("ci-requested needs Linux /proc and cgroups")
	}
	if _, err := os.ReadFile("/proc/self/status"); err != nil {
		return nil, err
	}
	r := map[string]string{"gomaxprocs": strconv.Itoa(runtime.GOMAXPROCS(0)), "go_version": runtime.Version()}
	for _, pair := range []struct{ label, v2, v1 string }{
		{"memory_limit", "/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"},
		{"cpu_limit", "/sys/fs/cgroup/cpu.max", "/sys/fs/cgroup/cpu/cpu.cfs_quota_us"},
	} {
		b, err := os.ReadFile(pair.v2)
		if err != nil {
			b, err = os.ReadFile(pair.v1)
		}
		if err != nil {
			return nil, fmt.Errorf("missing %s resource reading: %w", pair.label, err)
		}
		r[pair.label] = strings.TrimSpace(string(b))
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(out, &disk); err != nil {
		return nil, err
	}
	free := disk.Bavail * uint64(disk.Bsize)
	r["disk_free_bytes"] = strconv.FormatUint(free, 10)
	if free < 1<<30 {
		return nil, fmt.Errorf("scratch has only %d bytes free; need at least 1 GiB before boot", free)
	}
	return r, nil
}
