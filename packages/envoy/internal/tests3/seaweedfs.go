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

// imageEnv names the tag a requires-docker target's Docker holds Image under (bazel/images/tags.bzl,
// //bazel/images:ci_seaweedfs): a loaded tarball records no registry digest, so Image would make
// that Docker pull, which it cannot.
const imageEnv = "TESTS3_IMAGE"

// imageFor is the image a container start runs where loaded is TESTS3_IMAGE's value: Image when it
// is "", else the tag it names. A loaded tag ends in the first eight hex of its row's digest
// (bazel/images/tags.bzl). One that does not end in Image's means the target loads another image
// than Image, so its cached pass says nothing of the image Start's other callers run, and it is
// refused.
func imageFor(loaded string) (string, error) {
	if loaded == "" {
		return Image, nil
	}
	if want := "-" + Image[strings.LastIndex(Image, ":")+1:][:8]; !strings.HasSuffix(loaded, want) {
		return "", fmt.Errorf("%s is %s, which does not end in %s, the start of Image's digest: the target loads another image than Image (%s)", imageEnv, loaded, want, Image)
	}
	return loaded, nil
}

// image is imageFor of TESTS3_IMAGE, failing t where it refuses the tag.
func image(t testing.TB) string {
	t.Helper()
	ref, err := imageFor(os.Getenv(imageEnv))
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// The variables an opted-in target gives this package. TESTS3_WEED is the runfiles path of
// SeaweedFS's weed, supplied as $(rlocationpath //bazel/seaweedfs:weed) with that label in data.
// The other five describe //bazel/seaweedfs:server for a target that opts into the seaweedfs
// service: its S3 endpoint, its master's and filer's weed addresses, its -filer.collection, and
// its log.
const (
	weedEnv            = "TESTS3_WEED"
	endpointEnv        = "TESTS3_ENDPOINT"
	masterEnv          = "TESTS3_MASTER"
	filerEnv           = "TESTS3_FILER"
	filerCollectionEnv = "TESTS3_FILER_COLLECTION"
	logEnv             = "TESTS3_LOG"
)

// collection is the -filer.collection of each server this package starts itself, in a container
// or from the runfiles weed: the collection the filer writes its own files into, and never a
// bucket's name. one-collection.sh grows it and the bucket's collection before anything is
// written, so no write grows a collection; that file says why a write must not.
const collection = "tests3"

// oneCollection is one-collection.sh, the one implementation of that rule, which
// .github/scripts/dispatch-browser-wait-for-store.sh runs for the browser suite's server too.
//
//go:embed one-collection.sh
var oneCollection string

// scriptPath is where the container holds one-collection.sh, and serverLog where its server
// writes the log that script reads.
const (
	scriptPath = "/one-collection.sh"
	serverLog  = "/tmp/weed.log"
)

// scriptDeadline bounds one run of a step of one-collection.sh. The script bounds each wait of its
// own and fails by name when one runs out, and the head of that file says how. A prepare whose
// waits each ran to the end of their bounds would take at most 233 s: 71 s for the volume server
// (its 60 s, a second's pause and one request's 10 s), 21 s for each of the two grows, and 60 s for
// each of two shells, the one that makes the bucket and the one that lists the collections; a
// check, 70 s. On a store that stops answering, the first wait that meets it fails by name within
// its own bound, 71 s at most. prepare ended within seconds of the S3 port answering in this
// script's runs on a dev box, and 11 to 12 s after it with the volume server held back 10 s. So a
// step still running at 6 minutes is one the script did not end, a stuck docker exec among them,
// and it fails the test by name, where the Go timeout that rules_go sets from the target's Bazel
// timeout would end the whole package with no name.
const scriptDeadline = 6 * time.Minute

// requestDeadline bounds one request to the server. Its answers come within a second, and a
// write that waits on storage being made gets its 500 when the filer gives up after 10 s, so a
// request still open at a minute is to a server that stopped answering.
const requestDeadline = time.Minute

// portDeadline bounds a start of this store until its S3 port answers, in both places that start
// it: startServer's wait strategy here, and the S3 port's wait of
// .github/scripts/dispatch-browser-wait-for-store.sh in the shard job. The wait ends when the
// port answers; its 2 minutes decide only a store that never does, and are the slowest store start
// read in CI, 66.2 s, plus 15 per cent, rounded up to the next whole minute.
const portDeadline = 2 * time.Minute

// stopDeadline bounds the wait for a server startWeedServer started to exit once it was killed,
// and for a step of one-collection.sh to give up its output once its deadline killed it.
const stopDeadline = 10 * time.Second

// server is a SeaweedFS server one-collection.sh runs against, and collection its
// -filer.collection. A container keeps the existing Docker script path and Exec route. A runfiles
// server has its master's and filer's addresses in weed's form, <host>:<port>.<gRPC port>, its
// log, its weed, and a directory for its scripts. A process start also records its ports in
// portFlags' order.
type server struct {
	endpoint, master, filer, log string
	weed, dir                    string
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
	// Each phase logs one line as it ends, so the Time of that line's go test -json event splits the
	// test's time into the server's start, its prepare, the first object and its checks.
	s := serverFor(t)
	endpoint := s.endpoint
	path := scriptPath
	if s.container == nil {
		path = s.script(t, "one-collection.sh", oneCollection)
	}
	// prepare makes the bucket and grows its collection and the server's own.
	collections := s.collection + "," + bucket
	t.Log("tests3: the S3 port answers")
	if code, output := runServerScript(ctx, t, s, path, "prepare", collections); code != 0 {
		t.Fatalf("give the S3-compatible server the bucket and its collections: exit %d:\n%s", code, output)
	}
	t.Log("tests3: prepare ended")
	// The first object, written, read back and deleted, which proves the server takes one.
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
	// The same check when the test is done with the server, so a write of the test's own that
	// grew storage fails it by name. A cleanup registered after the server's runs before it.
	t.Cleanup(func() {
		if code, output := runServerScript(ctx, t, s, path, "check", collections); code != 0 {
			t.Errorf("check the S3-compatible server after the test: exit %d:\n%s", code, output)
		}
		t.Log("tests3: the check after the test ended")
	})
	filestest.PointSDKAt(t, endpoint)
	return endpoint
}

// serverFor keeps the container route unless a target explicitly supplies TESTS3_ENDPOINT or
// TESTS3_WEED. A service endpoint is already ready before the test starts; a weed opt-in starts a
// process of the test's own. Configured runfiles inputs never fall back to the host or Docker.
func serverFor(t testing.TB) server {
	t.Helper()
	endpoint, configured := os.LookupEnv(endpointEnv)
	if !configured {
		if _, configured := os.LookupEnv(weedEnv); configured {
			return startWeedServer(t)
		}
		container, endpoint := startServer(context.Background(), t, oneCollection)
		return server{endpoint: endpoint, collection: collection, container: container}
	}
	if endpoint == "" {
		t.Fatalf("%s is set but names no S3-compatible server", endpointEnv)
	}
	s := server{endpoint: endpoint, weed: weedPath(t), dir: t.TempDir()}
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

// weedPath is the executable TESTS3_WEED names inside RUNFILES_DIR, else TEST_SRCDIR. An absent or
// invalid runfiles input fails the opted-in start; it never searches PATH or installs a program.
func weedPath(t testing.TB) string {
	t.Helper()
	rel, root := os.Getenv(weedEnv), cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	switch {
	case !filepath.IsLocal(filepath.FromSlash(rel)):
		t.Fatalf("%s must name a relative path inside the test's runfiles", weedEnv)
	case root == "":
		t.Fatalf("%s is set, but neither RUNFILES_DIR nor TEST_SRCDIR is set", weedEnv)
	}
	path := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Stat(path)
	switch {
	case err != nil:
		t.Fatalf("SeaweedFS's weed in the test's runfiles: %v", err)
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
		t.Fatalf("SeaweedFS's weed in the test's runfiles: %s is not an executable file", path)
	}
	return path
}

// portFlags are weed server's flags for the ports a process start listens on, each gRPC port
// among them: a weed shell reaches an unnamed gRPC port at the HTTP port plus 10000, which can
// pass 65535 for a port the kernel chose, so each address names it.
var portFlags = []string{
	"-master.port", "-master.port.grpc",
	"-volume.port", "-volume.port.grpc",
	"-filer.port", "-filer.port.grpc",
	"-s3.port", "-s3.port.grpc",
}

// startWeedServer starts a server of t's own from weedPath, with its own data directory and log,
// killed when t ends, and answers once GET / on its S3 port answers 200 within portDeadline.
// An early exit or a deadline fails t with the end of its log. Preparation through weed.Start's
// return is process-start in the timing file; then through GET / with 200 is process-ready.
//
// It listens on 127.0.0.1 alone, on ports the kernel chose and t holds for its whole life
// (testport.Reserve): each reservation binds with SO_REUSEADDR and never listens, so weed binds
// beside it and no other socket asking the kernel for a port gets one of them. The filer's and
// S3 gateway's unix sockets use a short directory of t's own (testtmp), so none is left behind.
// The rest of its flags are //bazel/seaweedfs:server's (bazel/seaweedfs/weed_server.sh).
func startWeedServer(t testing.TB) server {
	t.Helper()
	began := time.Now()
	s := server{weed: weedPath(t), dir: t.TempDir(), collection: collection, ports: make([]int, len(portFlags))}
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
	// Start registers its final check after this cleanup, so that check runs before the kill.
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

// script writes text beside s, under the fork lock because servers start commands beside other
// tests' writes (testexec.WriteFile). Only runfiles routes use this; Docker keeps scriptPath.
func (s server) script(t testing.TB, name, text string) string {
	t.Helper()
	path := filepath.Join(s.dir, name)
	if err := testexec.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatalf("write %s beside the S3-compatible server: %v", name, err)
	}
	return path
}

// runServerScript runs one step for any route, for collections, one-collection.sh's list. The
// container keeps runScriptWithin's Exec and output handling; a runfiles server runs sh beside
// it, with its own weed first on PATH.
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

// runWeedScriptWithin runs the script for collections and s's log, master and filer. At the
// deadline its whole process group is killed, including weed shell, timeout and wget, so no
// step the deadline ended is left running.
func runWeedScriptWithin(ctx context.Context, s server, path, step, collections string, deadline time.Duration) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	script := exec.CommandContext(ctx, "sh", path, step, collections, s.log, s.master, s.filer)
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

// startServer runs the server in a container of image(t) removed when t ends, with script at
// scriptPath, and answers the container and its S3 endpoint once that port answers.
func startServer(ctx context.Context, t testing.TB, script string) (testcontainers.Container, string) {
	t.Helper()
	container, err := testcontainers.Run(ctx, image(t),
		// The image's own entrypoint, which adds the server's volume flags, with the server's
		// output in serverLog, where one-collection.sh reads it, rather than the container's log.
		testcontainers.WithEntrypoint("sh", "-c", `exec /entrypoint.sh "$@" > `+serverLog+` 2>&1`, "sh"),
		testcontainers.WithCmd("server", "-s3", "-dir=/data", "-ip=0.0.0.0", "-s3.port=8333",
			// The one-node master bootstraps its own HashiCorp Raft at once instead of
			// waiting for the default Raft election.
			"-master.raftHashicorp", "-master.raftBootstrap",
			// The filer's own files, its log among them, go into collection, which
			// one-collection.sh grows before the filer stores its first entry.
			"-filer.collection="+collection,
		),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(script),
			ContainerFilePath: scriptPath,
			FileMode:          0o755,
		}),
		testcontainers.WithExposedPorts("8333/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/").WithPort("8333/tcp").WithStartupTimeout(portDeadline)),
		// One CPU and 1 GiB, as every container the repository's tests start is capped on a shared
		// host: one process runs the master, volume, filer and S3 servers for a few small objects.
		testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.NanoCPUs = 1_000_000_000
			hostConfig.Memory = 1 << 30
		}),
	)
	// Start registers its final check after this cleanup, so the check runs first.
	// The container holds nothing the test needs after its last check. A zero stop timeout
	// kills it immediately instead of allowing the default 10 seconds for a clean stop.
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

// runScript runs step of one-collection.sh inside c, for collections and serverLog, and answers
// its exit code and its output; a step that has not ended within scriptDeadline fails t.
func runScript(ctx context.Context, t testing.TB, c testcontainers.Container, step, collections string) (int, string) {
	t.Helper()
	code, output, err := runScriptWithin(ctx, c, scriptPath, step, collections, scriptDeadline)
	if err != nil {
		t.Fatal(err)
	}
	return code, output
}

// runScriptWithin is runScript with the script's path in c and the deadline given, which answers
// an error naming the step when it could not run or had not ended by then.
func runScriptWithin(ctx context.Context, c testcontainers.Container, path, step, collections string, deadline time.Duration) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	type result struct {
		code   int
		output []byte
		err    error
	}
	// c.Exec reads the step's output to its end before it returns, and that read does not stop
	// with ctx (the docker client's hijacked connection has no deadline of its own), so the run
	// goes on apart while this waits for it or for the deadline. A run the deadline left ends
	// when the container is removed with t.
	done := make(chan result, 1)
	go func() {
		code, reader, err := c.Exec(ctx, []string{path, step, collections, serverLog}, tcexec.Multiplexed())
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
			return r.code, string(r.output), nil
		case ctx.Err() == nil:
			return 0, "", fmt.Errorf("run one-collection.sh %s in the S3-compatible server's container: %w", step, r.err)
		}
	case <-ctx.Done():
	}
	// The deadline passed, with the run still going or with its read ended by ctx.
	return 0, "", fmt.Errorf("one-collection.sh %s did not end within %s", step, deadline)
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
