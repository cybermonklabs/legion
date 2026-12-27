//go:build unix

package testnats

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

const shardHelperEnv = "TESTNATS_SHARD_HELPER"

var shardVariables = []string{"TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE"}

func TestShardHelperProcess(t *testing.T) {
	if os.Getenv(shardHelperEnv) == "" {
		return
	}
	var seen []string
	for _, key := range shardVariables {
		if value, ok := os.LookupEnv(key); ok {
			seen = append(seen, key+"="+value)
		}
	}
	fmt.Println(ProcessReady + strings.Join(seen, " "))
	AwaitStop()
}

// A helper process that a sharded test starts gets none of the variables that hand rules_go's
// test main its shard, so it runs its named test whichever shard holds it, while the test that
// started it keeps them.
func TestAHelperProcessRunsOutsideItsParentsShard(t *testing.T) {
	parent := map[string]string{
		"TEST_TOTAL_SHARDS":      "2",
		"TEST_SHARD_INDEX":       "1",
		"TEST_SHARD_STATUS_FILE": filepath.Join(t.TempDir(), "shard-status"),
	}
	for key, value := range parent {
		t.Setenv(key, value)
	}
	_, ready := StartProcess(t, os.Args[0], "TestShardHelperProcess", shardHelperEnv+"=1")
	if ready != "" {
		t.Fatalf("the helper process got its parent's shard: %s", ready)
	}
	for _, key := range shardVariables {
		if got := os.Getenv(key); got != parent[key] {
			t.Errorf("the parent's %s = %q after it started the helper, want %q", key, got, parent[key])
		}
	}
}

func TestAServerStopReportsItsBlockedShutdownAndContinuesCleanup(t *testing.T) {
	var failures strings.Builder
	held := &sharedTB{TB: t, report: &failures}
	recorder := &shutdownDiagnosticTB{sharedTB: held}
	cleanup := sync.OnceFunc(held.run)
	t.Cleanup(cleanup)
	server := start(recorder, "", nil)
	srv := server.natsServer()
	log := &shutdownLogHold{
		Logger:  srv.Logger(),
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	srv.SetLoggerV2(log, false, false, false)
	down := make(chan struct{})
	go func() {
		defer close(down)
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	release := sync.OnceFunc(func() { close(log.release) })
	defer func() {
		release()
		testwait.Receive(t, "the held NATS shutdown to finish", down)
	}()
	testwait.Receive(t, "the NATS shutdown to reach its held log call", log.entered)
	recorder.deadline = time.Now().Add(testwait.CleanupShare() + 100*time.Millisecond)
	cleanup()
	if !held.failed {
		t.Fatal("the blocked shutdown did not record a failure")
	}
	for _, want := range []string{server.URL(), server.StoreDir()} {
		if !strings.Contains(failures.String(), want) {
			t.Errorf("the shutdown failure does not contain %q:\n%s", want, &failures)
		}
	}
	for _, want := range []string{
		"github.com/sjawhar/envoy/internal/testnats.(*shutdownLogHold).Noticef(",
		"github.com/nats-io/nats-server/v2/server.(*Server).Shutdown(",
	} {
		if !strings.Contains(recorder.output.String(), want) {
			t.Errorf("the shutdown diagnostics do not contain %q:\n%s", want, &recorder.output)
		}
	}
	if _, err := os.Stat(filepath.Dir(server.StoreDir())); !os.IsNotExist(err) {
		t.Errorf("the server's directory remains after the blocked shutdown's cleanup: %v", err)
	}
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(testwait.Context(t), "tcp", strings.TrimPrefix(server.URL(), "nats://"))
	if err == nil {
		_ = conn.Close()
		t.Error("the server's relay still accepts connections after the blocked shutdown's cleanup")
	}
	release()
	testwait.Receive(t, "the NATS server to finish after its log call is released", down)
	if srv.Running() {
		t.Error("the NATS server still runs after its shutdown returned")
	}
}

func TestACleanupWaitsPastOneCleanupShareWhenTheTestHasTimeLeft(t *testing.T) {
	t.Parallel()
	var failures strings.Builder
	held := &sharedTB{TB: t, report: &failures}
	recorder := &shutdownDiagnosticTB{sharedTB: held}
	cleanup := sync.OnceFunc(held.run)
	server := start(recorder, "", nil)
	srv := server.natsServer()
	log := &shutdownLogHold{
		Logger:  srv.Logger(),
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	srv.SetLoggerV2(log, false, false, false)
	release := sync.OnceFunc(func() { close(log.release) })
	hold := max(6*time.Second, testwait.CleanupShare()+time.Second)
	recorder.deadline = time.Now().Add(hold + testwait.CleanupShare() + 5*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cleanup()
	}()
	defer func() {
		release()
		testwait.Receive(t, "the held cleanup to finish", done)
	}()
	testwait.Receive(t, "the cleanup shutdown to reach its held log call", log.entered)
	timer := time.AfterFunc(hold, release)
	defer timer.Stop()
	testwait.Receive(t, "the cleanup to finish once shutdown resumes", done)
	if held.failed {
		t.Fatalf("the cleanup failed a shutdown held %s while the test still had time left:\n%s\n%s", hold, &failures, &recorder.output)
	}
	if failures.Len() != 0 || recorder.output.Len() != 0 {
		t.Errorf("the passing cleanup logged failures %q and diagnostics %q, want neither", failures.String(), recorder.output.String())
	}
	if srv.Running() {
		t.Error("the NATS server still runs after its cleanup returned")
	}
	if _, err := os.Stat(filepath.Dir(server.StoreDir())); !os.IsNotExist(err) {
		t.Errorf("the server's directory remains after cleanup: %v", err)
	}
}

type shutdownDiagnosticTB struct {
	*sharedTB
	deadline time.Time
	output   strings.Builder
}

func (r *shutdownDiagnosticTB) Deadline() (time.Time, bool) {
	if !r.deadline.IsZero() {
		return r.deadline, true
	}
	return r.sharedTB.Deadline()
}

func (r *shutdownDiagnosticTB) Output() io.Writer { return &r.output }

type shutdownLogHold struct {
	natsserver.Logger
	entered chan struct{}
	release chan struct{}
}

func (l *shutdownLogHold) Noticef(format string, args ...any) {
	if format == "Initiating Shutdown..." {
		close(l.entered)
		<-l.release
	}
	l.Logger.Noticef(format, args...)
}
