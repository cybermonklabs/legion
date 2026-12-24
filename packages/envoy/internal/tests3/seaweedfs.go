// Package tests3 runs an S3-compatible server for the tests that need a real one: the file store's
// own tests, which drive the AWS SDK's real client against it so what the store sends and how it
// reads the answers are exercised end to end, and the e2e harness when a run asks for one.
// SeaweedFS stands in for S3: MinIO's image left Docker Hub, and SeaweedFS answers the calls the
// store makes (HeadBucket, HeadObject, PutObject with a SHA-256 checksum, GetObject with checksum
// validation, and S3's own 404 and NoSuchKey shapes). A test that needs the fake's failure shapes
// uses files/filestest instead.
//
// The default server is the existing SeaweedFS container. A target can opt into its own service
// with TESTS3_ENDPOINT, or into a process started from the pinned weed in runfiles with
// TESTS3_WEED. Neither opt-in changes a caller that supplies neither variable.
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
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testservicetiming"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Image is the SeaweedFS image every S3-compatible test container runs: ghcr.io/cybermonklabs/legion/ci,
// the copy of seaweedfs:3.97 (.github/ci-images.yaml). The test-arm64 legs of ci.yaml read this
// declaration (the pull-test-images step) and pull the image before Bazel runs a test, so no test
// reaches the registry mid-run; keep it a single-line string constant.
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

const (
	scriptPath = "/one-collection.sh"
	serverLog  = "/tmp/weed.log"
)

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
	container                    testcontainers.Container
}

// Start runs an S3-compatible server holding the empty bucket, removed when t ends, points this
// process's AWS SDK at it for the rest of t (filestest.PointSDKAt), so files.NewS3(ctx, bucket)
// reaches it exactly as a deployment's reaches its bucket, and returns the endpoint for a caller
// that hands it to another process. The default is the container; TESTS3_ENDPOINT or TESTS3_WEED
// explicitly opts into a runfiles route (serverFor). t.Setenv makes it unusable in a parallel test.
// A bucket named as the server's own collection fails prepare by name.
func Start(t testing.TB, bucket string) string {
	t.Helper()
	ctx := context.Background()
	s := serverFor(t)
	endpoint := s.endpoint
	path := scriptPath
	if s.container == nil {
		path = s.script(t, "one-collection.sh", oneCollection)
	}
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
		container, endpoint := startServer(context.Background(), t)
		return server{endpoint: endpoint, collection: collection, container: container}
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
	if s.container != nil {
		return runScript(ctx, t, s.container, step, collections)
	}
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

func startServer(ctx context.Context, t testing.TB) (testcontainers.Container, string) {
	t.Helper()
	container, err := testcontainers.Run(ctx, Image,
		testcontainers.WithEntrypoint("sh", "-c", `exec /entrypoint.sh "$@" > `+serverLog+` 2>&1`, "sh"),
		testcontainers.WithCmd("server", "-s3", "-dir=/data", "-ip=0.0.0.0", "-s3.port=8333",
			"-master.raftHashicorp", "-master.raftBootstrap",
			"-filer.collection="+collection,
		),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(oneCollection),
			ContainerFilePath: scriptPath,
			FileMode:          0o755,
		}),
		testcontainers.WithExposedPorts("8333/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/").WithPort("8333/tcp").WithStartupTimeout(portDeadline)),
		testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.NanoCPUs = 1_000_000_000
			hostConfig.Memory = 1 << 30
		}),
	)
	testcontainers.CleanupContainer(t, container, testcontainers.StopTimeout(0))
	if err != nil {
		t.Fatalf("start the S3-compatible server: %v", err)
	}
	endpoint, err := container.PortEndpoint(ctx, "8333/tcp", "http")
	if err != nil {
		t.Fatalf("S3-compatible server endpoint: %v", err)
	}
	return container, endpoint
}

func runScript(ctx context.Context, t testing.TB, c testcontainers.Container, step, collections string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, scriptDeadline)
	defer cancel()
	type result struct {
		code   int
		output []byte
		err    error
	}
	done := make(chan result, 1)
	go func() {
		code, reader, err := c.Exec(ctx, []string{scriptPath, step, collections, serverLog}, tcexec.Multiplexed())
		if err != nil {
			done <- result{err: err}
			return
		}
		output, err := io.ReadAll(reader)
		done <- result{code: code, output: output, err: err}
	}()
	select {
	case r := <-done:
		switch {
		case r.err == nil:
			return r.code, string(r.output)
		case ctx.Err() == nil:
			t.Fatalf("run one-collection.sh %s in the S3-compatible server's container: %v", step, r.err)
		}
	case <-ctx.Done():
	}
	t.Fatalf("one-collection.sh %s did not end within %s", step, scriptDeadline)
	return 0, ""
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
