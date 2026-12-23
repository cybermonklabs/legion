// Package tests3 runs an S3-compatible server for the tests that need a real one: the file store's
// own tests, which drive the AWS SDK's real client against it so what the store sends and how it
// reads the answers are exercised end to end, and the e2e harness when a run asks for one.
// SeaweedFS stands in for S3: MinIO's image left Docker Hub, and SeaweedFS answers the calls the
// store makes (HeadBucket, HeadObject, PutObject with a SHA-256 checksum, GetObject with checksum
// validation, and S3's own 404 and NoSuchKey shapes). A test that needs the fake's failure shapes
// uses files/filestest instead.
//
// The server is the target's seaweedfs service (TESTS3_ENDPOINT), or a process started from the
// pinned weed in runfiles (TESTS3_WEED). The package starts no container
// (docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md); with
// neither variable Start fails the test under Bazel and on GitHub Actions, and skips it elsewhere.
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

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testservicetiming"
)

// Image is the SeaweedFS image, ghcr.io/cybermonklabs/legion/ci's copy of seaweedfs:3.97
// (.github/ci-images.yaml). No test starts it: the server is the weed binary, the seaweedfs
// service's or the one Start runs. The test-arm64 legs of ci.yaml read this declaration and pull
// the image before Bazel runs a test; keep it a single-line string constant.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:bb05d66d2963b1cc48073190781c3dd29e2c4c88a2ae2986bf58e38c86d89c6e"

const (
	weedEnv            = "TESTS3_WEED"
	endpointEnv        = "TESTS3_ENDPOINT"
	masterEnv          = "TESTS3_MASTER"
	masterGetEnv       = "TESTS3_MASTER_GET"
	filerEnv           = "TESTS3_FILER"
	filerCollectionEnv = "TESTS3_FILER_COLLECTION"
	logEnv             = "TESTS3_LOG"
)

const collection = "tests3"

//go:embed one-collection.sh
var oneCollection string

// noServer is what Start says where a test is given no S3-compatible server.
const noServer = "neither " + endpointEnv + " nor " + weedEnv + " is set, so there is no S3-compatible server to run the test against: " +
	"run bazel test <the test's target>, whose seaweedfs service (services = [\"seaweedfs\"] in its BUILD.bazel) starts one and sets both."

const scriptDeadline = 6 * time.Minute

const requestDeadline = time.Minute

const portDeadline = 2 * time.Minute

const stopDeadline = 10 * time.Second

type server struct {
	endpoint, master, filer, log string
	weed, dir                    string
	masterGet                    string
	collection                   string
	ports                        []int
}

// Start runs an S3-compatible server holding the empty bucket, removed when t ends, points this
// process's AWS SDK at it for the rest of t (filestest.PointSDKAt), so files.NewS3(ctx, bucket)
// reaches it exactly as a deployment's reaches its bucket, and returns the endpoint for a caller
// that hands it to another process. The server is the one TESTS3_ENDPOINT names, or one this
// starts from TESTS3_WEED (serverFor). t.Setenv makes it unusable in a parallel test.
// A bucket named as the server's own collection fails prepare by name.
func Start(t testing.TB, bucket string) string {
	t.Helper()
	ctx := context.Background()
	s := serverFor(t)
	endpoint := s.endpoint
	path := s.script(t, "one-collection.sh", oneCollection)
	collections := s.collection + "," + bucket
	t.Log("tests3: the S3 port answers")
	if code, output := runServerScript(ctx, t, s, path, "prepare", collections); code != 0 {
		t.Fatalf("give the S3-compatible server the bucket and its collections: exit %d:\n%s", code, output)
	}
	t.Log("tests3: prepare ended")
	object := endpoint + "/" + bucket + "/tests3-readiness"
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
	if code, output := runServerScript(ctx, t, s, path, "check", collections); code != 0 {
		t.Fatalf("check the S3-compatible server after its first write: exit %d:\n%s", code, output)
	}
	t.Log("tests3: check ended")
	t.Cleanup(func() {
		if code, output := runServerScript(ctx, t, s, path, "check", collections); code != 0 {
			t.Errorf("check the S3-compatible server after the test: exit %d:\n%s", code, output)
		}
		t.Log("tests3: the check after the test ended")
	})
	filestest.PointSDKAt(t, endpoint)
	return endpoint
}

func serverFor(t testing.TB) server {
	t.Helper()
	endpoint, configured := os.LookupEnv(endpointEnv)
	if !configured {
		if _, configured := os.LookupEnv(weedEnv); configured {
			return startWeedServer(t)
		}
		if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(noServer)
		}
		t.Skip(noServer)
	}
	if endpoint == "" {
		t.Fatalf("%s is set but names no S3-compatible server", endpointEnv)
	}
	s := server{endpoint: endpoint, weed: toolPath(t, weedEnv), masterGet: toolPath(t, masterGetEnv), dir: t.TempDir()}
	for _, given := range []struct {
		name string
		into *string
	}{{masterEnv, &s.master}, {filerEnv, &s.filer}, {filerCollectionEnv, &s.collection}, {logEnv, &s.log}} {
		if *given.into = os.Getenv(given.name); *given.into == "" {
			t.Fatalf("%s names the target's S3-compatible server, and %s is unset, which bazel/go/services.bzl's seaweedfs service gives with it",
				endpointEnv, given.name)
		}
	}
	return s
}

func toolPath(t testing.TB, name string) string {
	t.Helper()
	rel, root := os.Getenv(name), cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	switch {
	case !filepath.IsLocal(filepath.FromSlash(rel)):
		t.Fatalf("%s must name a relative path inside the test's runfiles", name)
	case root == "":
		t.Fatalf("%s is set, but neither RUNFILES_DIR nor TEST_SRCDIR is set", name)
	}
	path := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Stat(path)
	switch {
	case err != nil:
		t.Fatalf("%s in the test's runfiles: %v", name, err)
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
		t.Fatalf("%s in the test's runfiles: %s is not an executable file", name, path)
	}
	return path
}

var portFlags = []string{
	"-master.port", "-master.port.grpc",
	"-volume.port", "-volume.port.grpc",
	"-filer.port", "-filer.port.grpc",
	"-s3.port", "-s3.port.grpc",
}

func startWeedServer(t testing.TB) server {
	t.Helper()
	began := time.Now()
	s := server{weed: toolPath(t, weedEnv), masterGet: toolPath(t, masterGetEnv), dir: t.TempDir(), collection: collection, ports: make([]int, len(portFlags))}
	for i := range portFlags {
		fd, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
		if err != nil {
			t.Fatalf("reserve a port for the S3-compatible server: %v", err)
		}
		t.Cleanup(func() { _ = syscall.Close(fd) })
		s.ports[i] = port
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
		"-master.raftHashicorp", "-master.raftBootstrap", "-filer.collection=" + s.collection,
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
	exited := make(chan struct{})
	var exit error
	go func() {
		exit = weed.Wait()
		close(exited)
	}()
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

func tail(path string) string {
	text, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("(no log at %s: %v)", path, err)
	}
	lines := bytes.Split(bytes.TrimRight(text, "\n"), []byte("\n"))
	return string(bytes.Join(lines[max(0, len(lines)-200):], []byte("\n")))
}

func (s server) script(t testing.TB, name, text string) string {
	t.Helper()
	path := filepath.Join(s.dir, name)
	if err := testexec.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatalf("write %s beside the S3-compatible server: %v", name, err)
	}
	return path
}

func runServerScript(ctx context.Context, t testing.TB, s server, path, step, collections string) (int, string) {
	t.Helper()
	code, output, err := runWeedScriptWithin(ctx, s, path, step, collections, scriptDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return code, output
}

func runWeedScriptWithin(ctx context.Context, s server, path, step, collections string, deadline time.Duration) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	script := exec.CommandContext(ctx, "sh", path, step, collections, s.log, s.master, s.filer)
	script.Env = append(os.Environ(),
		"PATH="+filepath.Dir(s.weed)+string(os.PathListSeparator)+os.Getenv("PATH"),
		masterGetEnv+"="+s.masterGet,
	)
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

func call(ctx context.Context, t testing.TB, method, url, body string) (int, string) {
	t.Helper()
	status, answer, err := request(ctx, method, url, body, requestDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return status, answer
}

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
