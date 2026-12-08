// Package tests3 runs an S3-compatible server for the tests that need a real one: the file store's
// own tests, which drive the AWS SDK's real client against it so what the store sends and how it
// reads the answers are exercised end to end, and the e2e harness when a run asks for one.
// SeaweedFS stands in for S3: MinIO's image left Docker Hub, and SeaweedFS answers the calls the
// store makes (HeadBucket, HeadObject, PutObject with a SHA-256 checksum, GetObject with checksum
// validation, and S3's own 404 and NoSuchKey shapes). A test that needs the fake's failure shapes
// uses files/filestest instead.
//
// The server is SeaweedFS 3.97's weed from the test's runfiles, the release archive MODULE.bazel
// checks by its sha256 (//bazel/seaweedfs:weed): the target's own server, //bazel/seaweedfs:server,
// where the target's go_test names bazel/go/defs.bzl's seaweedfs service, and otherwise one the test
// starts itself on ports of its own (startServer). No container runs.
package tests3

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
	"github.com/cybermonklabs/legion/packages/envoy/testservicetiming"
)

// The variables a test target gives this package. TESTS3_WEED is the runfiles path of SeaweedFS's
// weed, which a target's BUILD.bazel gives as $(rlocationpath //bazel/seaweedfs:weed), with that
// label in its data. The other four are what bazel/go/defs.bzl's seaweedfs service gives a target
// that names it, with TESTS3_WEED: the S3 endpoint of //bazel/seaweedfs:server, its master's and its
// filer's addresses in weed's own form (one-collection.sh's arguments), and the file it logs to.
const (
	weedEnv     = "TESTS3_WEED"
	endpointEnv = "TESTS3_ENDPOINT"
	masterEnv   = "TESTS3_MASTER"
	filerEnv    = "TESTS3_FILER"
	logEnv      = "TESTS3_LOG"
)

// collection holds every object the server stores. one-collection.sh gives the server one rule,
// every path into this collection, and grows its volumes before anything is written, so no write
// grows a collection; that file says why a write must not.
const collection = "tests3"

// oneCollection is one-collection.sh, the one implementation of that rule, which the shard job of
// .github/workflows/dispatch-browser.yaml runs for the browser suite's server too.
//
//go:embed one-collection.sh
var oneCollection string

// scriptDeadline bounds one run of a step of one-collection.sh. The script bounds each wait of its
// own and fails by name when one runs out, and the head of that file says how. A prepare whose
// waits each ran to the end of their bounds would take at most 333 s: 71 s for the volume server
// (its 60 s, a second's pause and one request's 10 s), 21 s for the grow, three shells of 60 s and
// 61 s for the rule in force; a check, 70 s. On a store that stops answering, the first wait that
// meets it fails by name within its own bound, 71 s at most. prepare ended within seconds of the S3
// port answering in this script's runs on a dev box, and 11 to 12 s after it with the volume
// server held back 10 s. So a step still running at 6 minutes is one the script did not end, and
// it fails the test by name 14 minutes before go test's -timeout in the envoy-go job
// (.github/workflows/ci-job-envoy-go.yaml) ends the whole package with no name.
const scriptDeadline = 6 * time.Minute

// requestDeadline bounds one request to the server. Its answers come within a second, and a
// write that waits on storage being made gets its 500 when the filer gives up after 10 s, so a
// request still open at a minute is to a server that stopped answering.
const requestDeadline = time.Minute

// portDeadline bounds a start of this store until its S3 port answers, in each place that starts
// it: startServer's wait here, the health check of //bazel/seaweedfs:server (its
// health_check_timeout), and the S3 port's wait of .github/scripts/dispatch-browser-wait-for-store.sh
// in the shard job, whose seconds TestTheStoreStepsRunTheRuleWholeUnderTheirBounds holds to this.
// The wait ends when the port answers; its 2 minutes decide only a store that never does, and come
// from the shard job's budget rule over the slowest store start read in CI, 66.2 s
// (.github/ci-notes/dispatch-browser.md#why-the-stores-readiness-wait-writes-reads-and-deletes-an-object).
const portDeadline = 2 * time.Minute

// stopDeadline bounds the wait for a server startServer started to exit once it was killed, and for
// a step of one-collection.sh to give up its output once its deadline killed it.
const stopDeadline = 10 * time.Second

// server is a SeaweedFS server one-collection.sh runs against: its S3 endpoint; its master's and its
// filer's addresses in weed's own form, <host>:<port>.<gRPC port>; the file it logs to; the weed of
// the test's runfiles, whose directory goes first on the script's PATH, so the script's weed shell is
// the server's own release; a directory of the test's own beside it, where a run writes the script
// it runs; and, for a server startServer started, the ports it listens on, in portFlags' order.
type server struct {
	endpoint, master, filer, log string
	weed, dir                    string
	ports                        []int
}

// Start runs an S3-compatible server holding the empty bucket, removed when t ends, points this
// process's AWS SDK at it for the rest of t (filestest.PointSDKAt), so files.NewS3(ctx, bucket)
// reaches it exactly as a deployment's reaches its bucket, and returns the endpoint for a caller
// that hands it to another process. The server is the target's own where TESTS3_ENDPOINT names it,
// and one t starts otherwise (serverFor). t.Setenv makes it unusable in a parallel test.
func Start(t testing.TB, bucket string) string {
	t.Helper()
	ctx := context.Background()
	// Each phase logs one line as it ends, so the Time of that line's go test -json event splits the
	// test's time into the server's start, its prepare, the first object and its checks.
	s := serverFor(t)
	t.Log("tests3: the S3 port answers")
	script := s.script(t, "one-collection.sh", oneCollection)
	if code, output := runScript(ctx, t, s, script, "prepare"); code != 0 {
		t.Fatalf("give the S3-compatible server its one collection: exit %d:\n%s", code, output)
	}
	t.Log("tests3: prepare ended")
	// The server creates a bucket on an anonymous PUT of its name.
	if status, body := call(ctx, t, http.MethodPut, s.endpoint+"/"+bucket, ""); status != http.StatusOK {
		t.Fatalf("create bucket %s: %d %s", bucket, status, body)
	}
	// The first object, written, read back and deleted, which proves the server takes one.
	object := s.endpoint + "/" + bucket + "/tests3-readiness"
	if status, body := call(ctx, t, http.MethodPut, object, "ready"); status != http.StatusOK {
		t.Fatalf("write the first object: %d %s", status, body)
	}
	if status, body := call(ctx, t, http.MethodGet, object, ""); status != http.StatusOK || body != "ready" {
		t.Fatalf("read back the first object: %d %q, want 200 %q", status, body, "ready")
	}
	if status, body := call(ctx, t, http.MethodDelete, object, ""); status != http.StatusNoContent {
		t.Fatalf("delete the first object: %d %s", status, body)
	}
	t.Log("tests3: the first object written, read back and deleted")
	if code, output := runScript(ctx, t, s, script, "check"); code != 0 {
		t.Fatalf("check the S3-compatible server after its first write: exit %d:\n%s", code, output)
	}
	t.Log("tests3: check ended")
	// The same check when the test is done with the server, so a write of the test's own that
	// grew storage fails it by name. A cleanup registered after startServer's runs before it.
	t.Cleanup(func() {
		if code, output := runScript(ctx, t, s, script, "check"); code != 0 {
			t.Errorf("check the S3-compatible server after the test: exit %d:\n%s", code, output)
		}
		t.Log("tests3: the check after the test ended")
	})
	filestest.PointSDKAt(t, s.endpoint)
	return s.endpoint
}

// serverFor is the server Start runs on: the target's own, //bazel/seaweedfs:server, which svcinit
// started and found answering before the test began, where the target's go_test names
// bazel/go/defs.bzl's seaweedfs service and so TESTS3_ENDPOINT is set; and otherwise one t starts
// from the weed of its runfiles (startServer).
func serverFor(t testing.TB) server {
	t.Helper()
	endpoint := os.Getenv(endpointEnv)
	if endpoint == "" {
		return startServer(t)
	}
	s := server{endpoint: endpoint, weed: weedPath(t), dir: t.TempDir()}
	for _, given := range []struct {
		name string
		into *string
	}{{masterEnv, &s.master}, {filerEnv, &s.filer}, {logEnv, &s.log}} {
		if *given.into = os.Getenv(given.name); *given.into == "" {
			t.Fatalf("%s names the target's S3-compatible server, and %s is unset, which bazel/go/defs.bzl's seaweedfs service gives with it",
				endpointEnv, given.name)
		}
	}
	return s
}

// weedPath is SeaweedFS's weed in the test's runfiles, which TESTS3_WEED names; the runfiles are
// $RUNFILES_DIR's, else $TEST_SRCDIR's, as Bazel sets them for a test. Where it is missing, as under
// a plain go test, t skips outside CI and fails on GitHub Actions, where bazel test always gives it,
// naming what is missing.
func weedPath(t testing.TB) string {
	t.Helper()
	missing := func(why string) string {
		message := "SeaweedFS's weed is not in the test's runfiles (" + why + "), so the test cannot start the S3-compatible server " +
			"it needs: run it with bazel test, whose target names weed in " + weedEnv + " ($(rlocationpath //bazel/seaweedfs:weed))"
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(message)
		}
		t.Skip(message)
		return ""
	}
	rel, root := os.Getenv(weedEnv), cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	switch {
	case rel == "":
		return missing(weedEnv + " names no runfiles path")
	case root == "":
		return missing("neither RUNFILES_DIR nor TEST_SRCDIR is set")
	}
	path := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Stat(path)
	switch {
	case err != nil:
		return missing(err.Error())
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
		return missing(path + " is not an executable file")
	}
	return path
}

// portFlags are weed server's flags for the ports a server startServer starts listens on, each
// gRPC port among them: a weed shell reaches a gRPC port its address does not name at the HTTP port
// plus 10000, which can pass 65535 for a port the kernel chose, so each address names it.
var portFlags = []string{
	"-master.port", "-master.port.grpc",
	"-volume.port", "-volume.port.grpc",
	"-filer.port", "-filer.port.grpc",
	"-s3.port", "-s3.port.grpc",
}

// startServer starts a server of t's own from the weed of its runfiles (weedPath), with a data
// directory and a log of its own, killed when t ends, and answers it once its S3 port answers GET /,
// within portDeadline; a server that exits first fails t at once, and so does the deadline, each
// with the end of its log.
// Its preparation through weed.Start's return is process-start in the timing file, and that
// return through the first GET / with 200 is process-ready, both with weed's own pid.
//
// It listens on 127.0.0.1 alone, on ports the kernel chose and t holds for its whole life
// (testport.Reserve): a reservation binds its port with SO_REUSEADDR and never listens, so weed,
// whose listeners set SO_REUSEADDR as Go's do, binds beside it, and no other socket that asks the
// kernel for a port is given one of them, so two servers started at once never share one. The
// filer's and the S3 gateway's unix sockets are in a short directory of t's own (testtmp), not weed's
// default /tmp/seaweedfs-<name>-<port>.sock, so no run leaves one behind. The rest of its flags are
// //bazel/seaweedfs:server's (bazel/seaweedfs/weed_server.sh says why each is set).
func startServer(t testing.TB) server {
	t.Helper()
	began := time.Now()
	s := server{weed: weedPath(t), dir: t.TempDir()}
	for range portFlags {
		fd, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
		if err != nil {
			t.Fatalf("reserve a port for the S3-compatible server: %v", err)
		}
		t.Cleanup(func() { _ = syscall.Close(fd) })
		s.ports = append(s.ports, port)
	}
	address := func(port, grpc int) string { return "127.0.0.1:" + strconv.Itoa(port) + "." + strconv.Itoa(grpc) }
	s.master, s.filer = address(s.ports[0], s.ports[1]), address(s.ports[4], s.ports[5])
	s.endpoint = "http://127.0.0.1:" + strconv.Itoa(s.ports[6])
	data := filepath.Join(s.dir, "data")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	sockets := testtmp.Dir(t, "seaweedfs-filer.sock")
	args := []string{"server", "-dir=" + data, "-ip=127.0.0.1", "-s3",
		"-volume.max=0", "-master.volumePreallocate", "-master.volumeSizeLimitMB=1024",
		"-master.raftHashicorp", "-master.raftBootstrap",
		"-filer.localSocket=" + filepath.Join(sockets, "seaweedfs-filer.sock"), "-s3.localSocket=" + filepath.Join(sockets, "seaweedfs-s3.sock"),
	}
	for i, flag := range portFlags {
		args = append(args, flag+"="+strconv.Itoa(s.ports[i]))
	}
	s.log = filepath.Join(s.dir, "weed.log")
	log, err := os.Create(s.log)
	if err != nil {
		t.Fatal(err)
	}
	weed := exec.Command(s.weed, args...)
	weed.Stdout, weed.Stderr = log, log
	if err := weed.Start(); err != nil {
		_ = log.Close()
		t.Fatalf("start the S3-compatible server (%s): %v", s.weed, err)
	}
	started := time.Now()
	// exited is closed once weed has exited, with exit its Wait's answer.
	exited := make(chan struct{})
	var exit error
	go func() {
		exit = weed.Wait()
		close(exited)
	}()
	// Start registers its final check after this cleanup, so the check runs first. The server holds
	// nothing the test needs after its last check, so it is killed rather than stopped cleanly.
	t.Cleanup(func() {
		defer func() { _ = log.Close() }()
		_ = weed.Process.Kill()
		select {
		case <-exited:
		case <-time.After(stopDeadline):
			t.Errorf("the S3-compatible server had not exited %s after it was killed", stopDeadline)
		}
	})
	deadline := time.Now().Add(portDeadline)
	for {
		status, _, err := request(context.Background(), http.MethodGet, s.endpoint+"/", "", 5*time.Second)
		if err == nil && status == http.StatusOK {
			if err := testservicetiming.Process("seaweedfs", weed.Process.Pid, began, started, time.Now()); err != nil {
				t.Fatal(err)
			}
			return s
		}
		select {
		case <-exited:
			t.Fatalf("the S3-compatible server exited (%v) before its S3 port answered; its log:\n%s", exit, tail(s.log))
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the S3-compatible server's S3 port answered no GET / with 200 within %s (last: %d, %v); its log:\n%s",
				portDeadline, status, err, tail(s.log))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// tail is the last 200 lines of the file at path, as one-collection.sh prints a server's log.
func tail(path string) string {
	text, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("(no log at %s: %v)", path, err)
	}
	lines := bytes.Split(bytes.TrimRight(text, "\n"), []byte("\n"))
	return string(bytes.Join(lines[max(0, len(lines)-200):], []byte("\n")))
}

// script writes text as the script name in the directory beside s, where every run of a step of
// that script runs it (runScriptWithin), and answers its path. The tests that start servers run
// in parallel, each starting commands beside another's write, so it writes under the fork lock
// (testexec.WriteFile).
func (s server) script(t testing.TB, name, text string) string {
	t.Helper()
	path := filepath.Join(s.dir, name)
	if err := testexec.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatalf("write %s beside the S3-compatible server: %v", name, err)
	}
	return path
}

// runScript runs step of the one-collection.sh at path for s, and answers its exit code and its
// output; a step that has not ended within scriptDeadline fails t.
func runScript(ctx context.Context, t testing.TB, s server, path, step string) (int, string) {
	t.Helper()
	code, output, err := runScriptWithin(ctx, s, path, step, scriptDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return code, output
}

// runScriptWithin is runScript with the deadline given, which answers an error naming the step when
// it could not run or had not ended by then. The script runs with sh in a process group of its own,
// for collection and s's log, master and filer, with the weed of the runfiles first on its PATH. At
// the deadline the whole group is killed, the script's weed shell, timeout and wget with it, so a
// step the deadline ended leaves nothing running.
func runScriptWithin(ctx context.Context, s server, path, step string, deadline time.Duration) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	script := exec.CommandContext(ctx, "sh", path, step, collection, s.log, s.master, s.filer)
	script.Env = append(os.Environ(), "PATH="+filepath.Dir(s.weed)+string(os.PathListSeparator)+os.Getenv("PATH"))
	var output bytes.Buffer
	script.Stdout, script.Stderr = &output, &output
	script.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	script.Cancel = func() error { return syscall.Kill(-script.Process.Pid, syscall.SIGKILL) }
	script.WaitDelay = stopDeadline
	err := script.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return 0, "", fmt.Errorf("one-collection.sh %s did not end within %s", step, deadline)
	case errors.As(err, &exit):
		return exit.ExitCode(), output.String(), nil
	case err != nil:
		return 0, "", fmt.Errorf("run one-collection.sh %s beside the S3-compatible server: %w", step, err)
	}
	return 0, output.String(), nil
}

// call sends one anonymous request with body and answers the status and the body of the answer;
// a request with no answer within requestDeadline fails t.
func call(ctx context.Context, t testing.TB, method, url, body string) (int, string) {
	t.Helper()
	status, answer, err := request(ctx, method, url, body, requestDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return status, answer
}

// request is call with its deadline given, which answers an error naming the request when it
// could not be sent or had no whole answer by then.
func request(ctx context.Context, method, url, body string, deadline time.Duration) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	sent, err := http.NewRequestWithContext(ctx, method, url, bytes.NewBufferString(body))
	if err != nil {
		return 0, "", fmt.Errorf("build %s %s: %w", method, url, err)
	}
	response, err := http.DefaultClient.Do(sent)
	if err != nil {
		return 0, "", fmt.Errorf("%s %s: %w", method, url, err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, "", fmt.Errorf("read the answer to %s %s: %w", method, url, err)
	}
	return response.StatusCode, string(answer), nil
}
