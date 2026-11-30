package fetch

//ci:reads packages/daemon/docker/worker.Dockerfile TestIntegrationFetchesPinnedTools installs the Node it pins, under ../../../..
//ci:reads packages/daemon/go.mod TestIntegrationFetchesPinnedTools installs the Go it names, under ../../../..
//ci:reads .bun-version TestIntegrationFetchesPinnedTools installs the Bun it pins, under ../../../..
//ci:reads .github/ci-tools.yaml TestIntegrationFetchesPinnedTools verifies that Bun against its row, under ../../../..

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// repoRoot is the repository's root, relative to this package's directory.
var repoRoot = filepath.Join("..", "..", "..", "..")

// requireTools skips an integration test unless QUALITY_REQUIRE_TOOLS=1.
func requireTools(t *testing.T) {
	t.Helper()
	if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
		t.Skip("an integration test: set QUALITY_REQUIRE_TOOLS=1 to run it against the real publishers")
	}
}

// useTransport points every HTTP request of the package at rt for the rest of the test.
func useTransport(t *testing.T, rt http.RoundTripper) {
	t.Helper()
	old := httpTransport
	httpTransport = rt
	t.Cleanup(func() { httpTransport = old })
}

// serveTLS starts an HTTPS server with handler h and makes the package trust it.
func serveTLS(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	useTransport(t, srv.Client().Transport)
	return srv
}

// setVar sets *v to value for the rest of the test.
func setVar[T any](t *testing.T, v *T, value T) {
	t.Helper()
	old := *v
	*v = value
	t.Cleanup(func() { *v = old })
}

// noNetwork is a transport that fails the test on any request.
type noNetwork struct{ t *testing.T }

// RoundTrip fails the test and the request.
func (n noNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	n.t.Errorf("unexpected request to %s", r.URL)
	return nil, fmt.Errorf("no network in this test")
}

// countingTransport counts the requests it passes to base.
type countingTransport struct {
	base http.RoundTripper
	n    atomic.Int64
}

// RoundTrip counts r and sends it through base.
func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.base.RoundTrip(r)
}

func TestCacheInstallIsWholeUnderConcurrentCallers(t *testing.T) {
	cache := Cache{Dir: t.TempDir()}
	parent := filepath.Join(cache.Dir, "tool")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	// A temporary directory a killed install left a day ago goes, and one an install running now
	// keeps.
	stale, fresh := filepath.Join(parent, ".tmp-1.0-stale"), filepath.Join(parent, ".tmp-1.0-fresh")
	for _, d := range []string{stale, fresh} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	const callers = 16
	dirs := make([]string, callers)
	errs := make([]error, callers)
	var fills atomic.Int64
	start := make(chan struct{})
	done := make(chan int)
	for i := range callers {
		go func() {
			<-start
			dirs[i], errs[i] = cache.install("tool/1.0", func(dir string) error {
				fills.Add(1)
				if err := os.WriteFile(filepath.Join(dir, "a"), []byte(strconv.Itoa(i)), 0o644); err != nil {
					return err
				}
				time.Sleep(20 * time.Millisecond)
				return os.WriteFile(filepath.Join(dir, "b"), []byte(strconv.Itoa(i)), 0o644)
			})
			done <- i
		}()
	}
	close(start)
	for range callers {
		<-done
	}
	want := filepath.Join(parent, "1.0")
	for i := range callers {
		if errs[i] != nil || dirs[i] != want {
			t.Fatalf("caller %d: install = %q, %v; want %q", i, dirs[i], errs[i], want)
		}
	}
	a, errA := os.ReadFile(filepath.Join(want, "a"))
	b, errB := os.ReadFile(filepath.Join(want, "b"))
	if errA != nil || errB != nil || string(a) != string(b) {
		t.Fatalf("the installed directory mixes two fills: a=%q (%v), b=%q (%v)", a, errA, b, errB)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != ".tmp-1.0-fresh 1.0" {
		t.Fatalf("after %d fills the cache holds %q, want the one install and the running one's directory", fills.Load(), got)
	}

	if _, err := cache.install("tool/2.0", func(string) error { return fmt.Errorf("refused") }); err == nil {
		t.Fatal("a fill that failed was installed")
	}
	if _, err := os.Lstat(filepath.Join(parent, "2.0")); err == nil {
		t.Fatal("a fill that failed left its directory")
	}
}

// replyStub is a program that prints reply and exits 0, whatever its arguments.
const replyStub = `package main

import "fmt"

var reply string

func main() { fmt.Println(reply) }
`

// buildStub compiles the Go program src into dir/name, with -X main.<k>=<v> for each of vars,
// and returns its path.
func buildStub(t *testing.T, dir, name, src string, vars map[string]string) string {
	t.Helper()
	mod := t.TempDir()
	files := map[string]string{"go.mod": "module stub\n\ngo 1.21\n", "main.go": src}
	for f, body := range files {
		if err := os.WriteFile(filepath.Join(mod, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Each -X value is quoted, for the go command's -ldflags parser, so a value may hold a space.
	var ldflags []string
	for k, v := range vars {
		ldflags = append(ldflags, "-X", strconv.Quote("main."+k+"="+v))
	}
	out := filepath.Join(dir, name)
	env := append(os.Environ(), "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0", "GOTOOLCHAIN=local")
	r, err := proc.RunCommand(context.Background(), proc.Command{
		ID: "build-stub", Dir: mod, Env: env,
		Args: []string{"go", "build", "-ldflags=" + strings.Join(ldflags, " "), "-o", out, "."},
	})
	if err != nil || r.Incomplete != "" || r.ExitCode != 0 {
		t.Fatalf("build stub %s: %v %s %s", name, err, r.Incomplete, r.Stderr)
	}
	return out
}

// runTool runs args and returns its standard output; anything but exit 0 fails the test.
func runTool(t *testing.T, args ...string) string {
	t.Helper()
	return runToolEnv(t, nil, args...)
}

// runToolEnv is runTool with env added to this process's environment.
func runToolEnv(t *testing.T, env []string, args ...string) string {
	t.Helper()
	r, err := proc.RunCommand(context.Background(), proc.Command{ID: "tool", Args: args, Env: append(os.Environ(), env...), Timeout: time.Minute})
	if err != nil || r.Incomplete != "" || r.ExitCode != 0 {
		t.Fatalf("%s: %v %s exit %d %s", strings.Join(args, " "), err, r.Incomplete, r.ExitCode, r.Stderr)
	}
	return r.Stdout
}

// readRepo reads a file of the repository by its slash path.
func readRepo(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(p)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// regularFiles lists every regular file under dir.
func regularFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// dockerCalls names each string literal of src, Go source, that names a program called docker:
// the literal "docker", or one that starts with "docker ".
func dockerCalls(t *testing.T, filename string, src any) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, err := strconv.Unquote(lit.Value)
		if err == nil && (s == "docker" || strings.HasPrefix(s, "docker ") || strings.HasSuffix(s, "/docker")) {
			found = append(found, fset.Position(lit.Pos()).String())
		}
		return true
	})
	return found
}

// markerStub is a program that creates the file at main.marker and exits 1.
const markerStub = `package main

import "os"

var marker string

func main() {
	_ = os.WriteFile(marker, []byte("ran\n"), 0o644)
	os.Exit(1)
}
`

// previousGo is the Go release before version: its patch release one lower, or the first release
// of the minor before it.
func previousGo(t *testing.T, version string) string {
	t.Helper()
	var minor, patch int
	if _, err := fmt.Sscanf(version, "1.%d.%d", &minor, &patch); err != nil {
		t.Fatalf("read Go release %s: %v", version, err)
	}
	if patch > 0 {
		return fmt.Sprintf("1.%d.%d", minor, patch-1)
	}
	return fmt.Sprintf("1.%d.0", minor-1)
}

func TestIntegrationFetchesPinnedTools(t *testing.T) {
	requireTools(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	// No program named docker runs: none is named in the package's source, and a docker first on
	// PATH that marks a file when it runs is never run. Both checks are shown to fire first.
	if got := dockerCalls(t, "control.go", `package x; var _ = []string{"docker", "run"}`); len(got) != 1 {
		t.Fatalf("control: the source scan found %q in a call of docker, want one", got)
	}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range sources {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		if got := dockerCalls(t, f, nil); len(got) != 0 {
			t.Fatalf("the package names a program called docker at %q", got)
		}
	}
	stubs := t.TempDir()
	marker := filepath.Join(t.TempDir(), "docker-ran")
	buildStub(t, stubs, "docker", markerStub, map[string]string{"marker": marker})
	path := os.Getenv("PATH")
	t.Setenv("PATH", stubs+string(os.PathListSeparator)+path)
	if _, err := proc.RunCommand(ctx, proc.Command{ID: "docker-control", Args: []string{"docker", "version"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("control: the docker stub left no mark (%v), so it could not see a docker call", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	counter := &countingTransport{base: http.DefaultTransport}
	useTransport(t, counter)
	cache := Cache{Dir: t.TempDir()}

	nodeVersion, nodeSHA, err := NodePin(readRepo(t, "packages/daemon/docker/worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	goVersion, err := GoVersionFromMod(readRepo(t, "packages/daemon/go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	bunVersion := strings.TrimSpace(string(readRepo(t, ".bun-version")))
	ciTools := readRepo(t, ".github/ci-tools.yaml")
	const (
		filterRepo = "dorny/paths-filter"
		filterSHA  = "ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d"
		lintImage  = "ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667"
	)

	// fetchAll fetches every tool once and checks each runs as the version it is pinned at.
	fetchAll := func(pass string) {
		t.Helper()
		node, err := cache.Node(ctx, nodeVersion, nodeSHA)
		if err != nil {
			t.Fatalf("%s: Node: %v", pass, err)
		}
		if got := strings.TrimSpace(runTool(t, filepath.Join(node.Bin, "node"), "--version")); got != "v"+nodeVersion {
			t.Fatalf("%s: node --version is %q, want v%s", pass, got, nodeVersion)
		}

		action, err := cache.Action(ctx, filterRepo, filterSHA)
		if err != nil {
			t.Fatalf("%s: Action: %v", pass, err)
		}
		for _, f := range []string{"action.yml", "dist/index.js"} {
			if _, err := os.Stat(filepath.Join(action, f)); err != nil {
				t.Fatalf("%s: %s of %s: %v", pass, f, filterRepo, err)
			}
		}
		if _, err := os.Lstat(filepath.Join(action, ".git")); err == nil {
			t.Fatalf("%s: the export of %s holds a .git", pass, filterRepo)
		}

		bun, err := cache.Bun(ctx, bunVersion, ciTools)
		if err != nil {
			t.Fatalf("%s: Bun: %v", pass, err)
		}
		if got := strings.TrimSpace(runTool(t, filepath.Join(bun.Bin, "bun"), "--version")); got != bunVersion {
			t.Fatalf("%s: bun --version is %q, want %s", pass, got, bunVersion)
		}
		if got := strings.TrimSpace(runTool(t, filepath.Join(bun.Bin, "bunx"), "--version")); got != bunVersion {
			t.Fatalf("%s: bunx --version is %q, want %s", pass, got, bunVersion)
		}

		rootfs, cfg, err := cache.Image(ctx, lintImage, "linux/amd64")
		if err != nil {
			t.Fatalf("%s: Image: %v", pass, err)
		}
		if got := runTool(t, filepath.Join(rootfs, "usr/local/bin/actionlint"), "-version"); !strings.Contains(got, "1.7.12") {
			t.Fatalf("%s: actionlint -version printed %q, want 1.7.12", pass, got)
		}
		if got := runTool(t, filepath.Join(rootfs, "usr/local/bin/shellcheck"), "--version"); !strings.Contains(got, "version: 0.11.0") {
			t.Fatalf("%s: shellcheck --version printed %q, want version: 0.11.0", pass, got)
		}
		t.Logf("%s: image config %+v", pass, cfg)
	}

	fetchAll("first fetch")

	// The arm64 digest comes from Node's signed manifest, checked against the release keys.
	arm64, err := nodeArchiveDigest(ctx, nodeVersion, nodeSHA, "arm64", cache.nodeReleaseKeys)
	if err != nil {
		t.Fatalf("Node's arm64 digest: %v", err)
	}
	if want := "dbabf7a1cbf947e6059ffad2c27b80041db97dea1e553b62afdee7f13fca336e"; nodeVersion == "24.22.1" && arm64 != want {
		t.Fatalf("Node 24.22.1's arm64 digest is %s, want %s (gpg --verify of SHASUMS256.txt.asc)", arm64, want)
	}

	goTool, err := cache.Go(ctx, goVersion)
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	if got := strings.TrimSpace(runToolEnv(t, goTool.Env, filepath.Join(goTool.Bin, "go"), "env", "GOVERSION")); got != "go"+goVersion {
		t.Fatalf("go env GOVERSION is %q, want go%s", got, goVersion)
	}

	// The second fetch reads the cache alone: no request, no git (PATH holds only the docker stub)
	// and, for Go, no proxy.
	requests := counter.n.Load()
	if requests == 0 {
		t.Fatal("control: the first fetch sent no request through the counter, so it could not see one")
	}
	t.Logf("the first fetch sent %d requests", requests)
	t.Setenv("GOPROXY", "off")
	if _, err := cache.Go(ctx, goVersion); err != nil {
		t.Fatalf("Go from the module cache: %v", err)
	}
	t.Setenv("PATH", stubs)
	fetchAll("second fetch")
	if got := counter.n.Load(); got != requests {
		t.Fatalf("the second fetch made %d requests, want none", got-requests)
	}
	t.Setenv("PATH", stubs+string(os.PathListSeparator)+path)
	t.Setenv("GOPROXY", "")

	// The toolchain download itself, which the Go on PATH already being the pinned one skips: an
	// earlier release into an empty module cache, fetched and checked by the go command.
	modcache := t.TempDir()
	t.Setenv("GOMODCACHE", modcache)
	t.Cleanup(func() {
		_, _ = proc.RunCommand(context.Background(), proc.Command{ID: "clean-modcache", Args: []string{"go", "clean", "-modcache"}})
	})
	previous := previousGo(t, goVersion)
	downloaded, err := cache.Go(ctx, previous)
	if err != nil {
		t.Fatalf("Go %s: %v", previous, err)
	}
	if !strings.HasPrefix(downloaded.Bin, modcache) {
		t.Fatalf("Go %s is at %s, outside the module cache %s it was fetched into", previous, downloaded.Bin, modcache)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a program named docker ran")
	}
}
