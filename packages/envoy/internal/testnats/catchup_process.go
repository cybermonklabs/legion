//go:build unix

package testnats

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testport"
)

const catchupMemberDirectory = "TESTNATS_CATCHUP_MEMBER_DIRECTORY"

// CatchupMemberProcess keeps the endpoints beside the PID so CPU samples cannot be attributed to
// another member or to the process driving the load.
type CatchupMemberProcess struct {
	Name       string `json:"name"`
	PID        int    `json:"pid"`
	StoreDir   string `json:"store_dir"`
	URL        string `json:"url"`
	MonitorURL string `json:"monitor_url"`
	MetricsURL string `json:"metrics_url"`
	RouteURL   string `json:"route_url"`
	process    *Process
}

// MemberProcessInfo is every member that KillMemberProcess has not killed.
func (c *CatchupCluster) MemberProcessInfo() []CatchupMemberProcess {
	return slices.Clone(c.processMembers)
}

func IsCatchupMemberProcess() bool {
	return os.Getenv(catchupMemberDirectory) != ""
}

func (c *CatchupCluster) startMemberProcesses(t testing.TB, authorization string) {
	t.Helper()
	if IsCatchupMemberProcess() {
		t.Fatal("a catch-up member process cannot start another test-binary copy")
	}
	const members = 3
	routes := make([]string, members)
	targets := make([]atomic.Pointer[string], members)
	hosts := make([]string, members)
	for i := range members {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		tcp, ok := listener.(*net.TCPListener)
		if !ok {
			_ = listener.Close()
			t.Fatalf("member route listener is %T, want *net.TCPListener", listener)
		}
		routes[i], hosts[i] = listener.Addr().String(), tcp.Addr().(*net.TCPAddr).IP.String()
		target := &targets[i]
		relay := newRelay(tcp, func() (string, error) {
			if address := target.Load(); address != nil {
				return *address, nil
			}
			return "", errors.New("the member process has not started")
		}, false, "")
		t.Cleanup(func() { relay.Close(t) })
	}
	c.images = make([]catchupImage, members)
	for i := range members {
		dir, err := os.MkdirTemp(memoryRoot, "catchup-member-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Errorf("remove member directory: %v", err)
			}
		})
		config := clusterConfig(i, routes, hosts[i], noFileStoreLimit) + authorization
		if err := os.WriteFile(filepath.Join(dir, "nats.conf"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		process, ready := StartProcess(t, os.Args[0], "TestCatchupMemberProcess", catchupMemberDirectory+"="+dir)
		var member CatchupMemberProcess
		if err := json.Unmarshal([]byte(ready), &member); err != nil {
			t.Fatalf("decode member readiness %q: %v", ready, err)
		}
		if member.Name != memberName(i) || member.PID == os.Getpid() || member.PID <= 0 {
			t.Fatalf("invalid member identity: %+v", member)
		}
		member.process = process
		targets[i].Store(&member.RouteURL)
		c.images[i] = catchupImage{url: member.URL, monitor: member.MonitorURL}
		c.processMembers = append(c.processMembers, member)
	}
}

func (c *CatchupCluster) memberProcess(t testing.TB, member int) *Process {
	t.Helper()
	i := slices.IndexFunc(c.processMembers, func(m CatchupMemberProcess) bool { return m.Name == memberName(member) })
	if i < 0 {
		t.Fatalf("member %d is not a running member process", member)
	}
	return c.processMembers[i].process
}

// KillMemberProcess ends member with SIGKILL, so it hands over the leadership of no group it leads,
// and returns once the process is gone. The cluster runs without it until the test ends.
func (c *CatchupCluster) KillMemberProcess(t testing.TB, member int) {
	t.Helper()
	process := c.memberProcess(t, member)
	if err := process.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill member %d: %v", member, err)
	}
	bound := boundOf(t)
	if !receivedBy(process.reaped, bound) {
		t.Fatalf("member %d had not ended by %s after its kill", member, bound)
	}
	if status, ok := process.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
		t.Fatalf("member %d ended with %v, want SIGKILL's end", member, process.cmd.ProcessState)
	}
	_, _ = process.shutdown(t, bound)
	c.processMembers = slices.DeleteFunc(c.processMembers, func(m CatchupMemberProcess) bool { return m.Name == memberName(member) })
}

func (c *CatchupCluster) PauseMemberProcess(t testing.TB, member int) func() {
	t.Helper()
	process := c.memberProcess(t, member).cmd.Process
	if err := process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatalf("pause member %d: %v", member, err)
	}
	var once sync.Once
	resume := func() {
		once.Do(func() {
			if err := process.Signal(syscall.SIGCONT); err != nil {
				t.Errorf("resume member %d: %v", member, err)
			}
		})
	}
	t.Cleanup(resume)
	return resume
}

func ServeCatchupMemberProcess() error {
	dir := os.Getenv(catchupMemberDirectory)
	if dir == "" {
		return fmt.Errorf("%s names no member directory", catchupMemberDirectory)
	}
	if err := memoryFilesystem(dir); err != nil {
		return fmt.Errorf("member store: %w", err)
	}
	opts, err := serverOptions(filepath.Join(dir, "nats.conf"), []string{"-js"}, filepath.Join(dir, "store"), "127.0.0.1", nil)
	if err != nil {
		return err
	}
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		return err
	}
	log := &logCapture{}
	srv.SetLoggerV2(log, opts.Debug, opts.Trace, false)
	defer func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	go srv.Start()
	for !srv.ReadyForConnections(hubReadyProbe) {
		if log.fatalLogged() {
			return fmt.Errorf("member startup: %s", log.String())
		}
	}
	metricsListener, err := testport.ListenLoopback()
	if err != nil {
		return err
	}
	metrics := &http.Server{Handler: http.HandlerFunc(serveProcessCPU)}
	metricsDone := make(chan error, 1)
	go func() { metricsDone <- metrics.Serve(metricsListener) }()
	defer func() { _ = metrics.Close(); <-metricsDone }()
	monitor, route := srv.MonitorAddr(), srv.ClusterAddr()
	if monitor == nil || route == nil {
		return errors.New("member has no monitoring or route listener")
	}
	ready, err := json.Marshal(CatchupMemberProcess{
		Name: srv.Name(), PID: os.Getpid(), StoreDir: opts.StoreDir,
		URL: srv.ClientURL(), MonitorURL: "http://" + monitor.String(),
		MetricsURL: "http://" + metricsListener.Addr().String() + "/metrics", RouteURL: route.String(),
	})
	if err != nil {
		return err
	}
	fmt.Println(ProcessReady + string(ready))
	AwaitStop()
	return nil
}

// serveProcessCPU answers process_cpu_seconds_total in Prometheus' text form: the user and system
// CPU seconds of this process, the quantity Prometheus' process collector reads from /proc.
func serveProcessCPU(w http.ResponseWriter, _ *http.Request) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	seconds := float64(usage.Utime.Nano()+usage.Stime.Nano()) / 1e9
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = fmt.Fprintf(w, "# HELP process_cpu_seconds_total Total user and system CPU time spent in seconds.\n"+
		"# TYPE process_cpu_seconds_total counter\nprocess_cpu_seconds_total %s\n", strconv.FormatFloat(seconds, 'g', -1, 64))
}
