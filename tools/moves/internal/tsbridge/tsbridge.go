package tsbridge

import (
	"bufio"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

//go:embed bridge.ts package.json bun.lock
var embedded embed.FS

const (
	tailBytes = 16 << 10
	tailLines = 20
)

type File struct {
	Path   string
	Source []byte
	At     []Place
}

type Place struct {
	Root     string `json:"root"`
	Importer string `json:"importer"`
}

type Parsed struct {
	Specifiers  []Specifier  `json:"specifiers"`
	Diagnostics []Diagnostic `json:"diagnostics"`
	TooDeep     bool         `json:"tooDeep"`
}

type Mode int

const (
	ModeNone     Mode = 0
	ModeCommonJS Mode = 1
	ModeESNext   Mode = 99
)

type Form string

const (
	FormImport       Form = "import"
	FormExport       Form = "export"
	FormImportCall   Form = "import-call"
	FormImportType   Form = "import-type"
	FormImportEquals Form = "import-equals"
	FormRequire      Form = "require"
	FormNewURL       Form = "new-url"
	FormMockModule   Form = "mock-module"
)

type Specifier struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Form  Form   `json:"form"`
	Text  string `json:"text"`
	Quote string `json:"quote"`
	Value string `json:"value"`
	Modes []Mode `json:"modes"`
}

type Diagnostic struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

type Query struct {
	Place
	Specifier string `json:"specifier"`
	Form      Form   `json:"form"`
	Mode      Mode   `json:"mode"`
}

type Resolution struct {
	Module  *ModuleAnswer `json:"module,omitempty"`
	URL     *URLAnswer    `json:"url,omitempty"`
	Targets []Target      `json:"targets"`
}

type ModuleAnswer struct {
	Tsconfig     string   `json:"tsconfig"`
	ConfigErrors []string `json:"configErrors"`
	TypeScript   []string `json:"typescript"`
	Bun          []string `json:"bun"`
}

type URLAnswer struct {
	URL string `json:"url"`
}

type Target struct {
	Path      string `json:"path"`
	Directory bool   `json:"directory"`
}

type Bridge struct {
	dir    string
	cmd    *exec.Cmd
	stdin  io.Closer
	in     *bufio.Writer
	enc    *json.Encoder
	dec    *json.Decoder
	stderr *tail
	trees  atomic.Uint64

	mu  sync.Mutex
	err error
}

var errStopped = errors.New("tsbridge: the bridge was stopped")

type contextKey struct{}

type typescriptKey struct{}

func WithTypeScript(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, typescriptKey{}, path)
}

type shared struct {
	mu      sync.Mutex
	stopped bool
	bridge  *Bridge
	err     error
}

func With(ctx context.Context) (context.Context, func() error) {
	s := &shared{}
	return context.WithValue(ctx, contextKey{}, s), s.stop
}

func Acquire(ctx context.Context) (*Bridge, func() error, error) {
	s, ok := ctx.Value(contextKey{}).(*shared)
	if !ok {
		b, err := start(ctx)
		if err != nil {
			return nil, nil, err
		}
		return b, b.stop, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil, nil, errors.New("tsbridge: Acquire under a context whose bridge was stopped")
	}
	if s.bridge == nil && s.err == nil {
		s.bridge, s.err = start(ctx)
	}
	if s.err != nil {
		return nil, nil, s.err
	}
	return s.bridge, releaseShared, nil
}

func releaseShared() error { return nil }

func (s *shared) stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	if s.bridge == nil {
		return nil
	}
	return s.bridge.stop()
}

func start(ctx context.Context) (*Bridge, error) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		return nil, &refuse.Refusal{
			Kind:    "no-bun",
			Subject: "bun",
			Reason:  "the specifier pass reads TypeScript and JavaScript files with TypeScript's parser, which runs in Bun, and no bun is on PATH",
			Next:    "install Bun (https://bun.sh) and " + refuse.Retry(ctx),
		}
	}
	tsPath, _ := ctx.Value(typescriptKey{}).(string)
	if tsPath == "" {
		modules, err := install(ctx, bun)
		if err != nil {
			return nil, err
		}
		tsPath = typescriptJS(modules)
	}
	dir, err := runDir()
	if err != nil {
		return nil, err
	}
	b, err := launch(bun, dir, tsPath)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return b, nil
}

func runDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return os.MkdirTemp("", "legion-carry-ts-")
	}
	runs := filepath.Join(cache, "legion-carry", "run")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(runs, "legion-carry-ts-")
}

func launch(bun, dir, tsPath string) (*Bridge, error) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	script, err := embedded.ReadFile("bridge.ts")
	if err != nil {
		return nil, err
	}
	scriptPath := filepath.Join(dir, "bridge.ts")
	if err := os.WriteFile(scriptPath, script, 0o644); err != nil {
		return nil, err
	}
	cmd := exec.Command(bun, "--no-install", scriptPath, tsPath)
	cmd.Dir = dir
	b := &Bridge{dir: dir, cmd: cmd, stderr: &tail{}}
	cmd.Stderr = b.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("tsbridge: start %s: %w", strings.Join(cmd.Args, " "), err)
	}
	b.stdin = stdin
	b.in = bufio.NewWriterSize(stdin, 64<<10)
	b.enc = json.NewEncoder(b.in)
	b.enc.SetEscapeHTML(false)
	b.dec = json.NewDecoder(stdout)
	return b, nil
}

func install(ctx context.Context, bun string) (string, error) {
	manifest, err := embedded.ReadFile("package.json")
	if err != nil {
		return "", err
	}
	lock, err := embedded.ReadFile("bun.lock")
	if err != nil {
		return "", err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("tsbridge: the cache directory for the bridge's TypeScript: %w", err)
	}
	sum := sha256.Sum256(lock)
	dir := filepath.Join(cache, "legion-carry", "typescript-"+hex.EncodeToString(sum[:8]))
	if installed(dir) {
		return dir, nil
	}
	switch _, err := os.Lstat(dir); {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return "", err
	case installed(dir):
		return dir, nil
	default:
		if err := os.RemoveAll(dir); err != nil {
			return "", fmt.Errorf("tsbridge: remove the broken install of the bridge's TypeScript: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+".staging-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	if err := os.WriteFile(filepath.Join(staging, "package.json"), manifest, 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(staging, "bun.lock"), lock, 0o644); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, bun, "install", "--frozen-lockfile")
	cmd.Dir = staging
	stderr := &tail{}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("tsbridge: bun install --frozen-lockfile of the bridge's TypeScript: %w", ctx.Err())
		}
		return "", fmt.Errorf("tsbridge: bun install --frozen-lockfile of the bridge's TypeScript in %s %s: %s", staging, exitText(err), stderr)
	}
	if err := os.Rename(staging, dir); err != nil {
		if installed(dir) {
			return dir, nil
		}
		return "", fmt.Errorf("tsbridge: put the installed TypeScript in place: %w", err)
	}
	return dir, nil
}

func typescriptJS(dir string) string {
	return filepath.Join(dir, "node_modules", "typescript", "lib", "typescript.js")
}

func installed(dir string) bool {
	_, err := os.Stat(typescriptJS(dir))
	return err == nil
}

func exitText(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.Exited() {
		return fmt.Sprintf("exited %d", exit.ExitCode())
	}
	return err.Error()
}

func (b *Bridge) Parse(ctx context.Context, files []File) ([]Parsed, error) {
	parsed := make([]Parsed, len(files))
	err := b.exchange(ctx, len(files), func(i int) error {
		f := files[i]
		if f.Source == nil {
			f.Source = []byte{}
		}
		if f.At == nil {
			f.At = []Place{}
		}
		return b.enc.Encode(parseRequest{Op: "parse", Path: f.Path, Source: f.Source, At: f.At})
	}, func(i int) (string, error) {
		answer := parseAnswer{Parsed: &parsed[i]}
		if err := b.dec.Decode(&answer); err != nil {
			return "", err
		}
		for j, sp := range parsed[i].Specifiers {
			if len(sp.Modes) != len(files[i].At) {
				return "", fmt.Errorf("the answer to the parse of %s gives its specifier %d %d modes, and it needs %d", files[i].Path, j, len(sp.Modes), len(files[i].At))
			}
		}
		return answer.Error, nil
	}, func(i int) string {
		return "parse of " + files[i].Path
	})
	if err != nil {
		return nil, err
	}
	return parsed, nil
}

func (b *Bridge) Resolve(ctx context.Context, queries []Query) ([]Resolution, error) {
	for i, q := range queries {
		if !utf8.ValidString(q.Root) || !utf8.ValidString(q.Importer) || !utf8.ValidString(q.Specifier) {
			return nil, fmt.Errorf("tsbridge: query %d (%q of %q) is not valid UTF-8, which the bridge cannot carry", i, q.Specifier, q.Importer)
		}
	}
	resolutions := make([]Resolution, len(queries))
	err := b.exchange(ctx, len(queries), func(i int) error {
		return b.enc.Encode(resolveRequest{Op: "resolve", Query: queries[i]})
	}, func(i int) (string, error) {
		answer := resolveAnswer{Resolution: &resolutions[i]}
		if err := b.dec.Decode(&answer); err != nil {
			return "", err
		}
		isURL := queries[i].Form == FormNewURL
		if answer.Error == "" && ((answer.URL != nil) != isURL || (answer.Module != nil) == isURL) {
			return "", fmt.Errorf("the answer to a %s query has a module answer (%t) and a url answer (%t), and it needs the one answer its form gets", queries[i].Form, answer.Module != nil, answer.URL != nil)
		}
		return answer.Error, nil
	}, func(i int) string {
		return fmt.Sprintf("resolve %s of %s", queries[i].Specifier, queries[i].Importer)
	})
	if err != nil {
		return nil, err
	}
	return resolutions, nil
}

type parseRequest struct {
	Op     string  `json:"op"`
	Path   string  `json:"path"`
	Source []byte  `json:"source"`
	At     []Place `json:"at"`
}

type parseAnswer struct {
	Error string `json:"error"`
	*Parsed
}

type resolveRequest struct {
	Op string `json:"op"`
	Query
}

type resolveAnswer struct {
	Error string `json:"error"`
	*Resolution
}

func (b *Bridge) exchange(ctx context.Context, n int, request func(i int) error, answer func(i int) (string, error), asked func(i int) string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("tsbridge: %w", err)
	}
	unwatch := context.AfterFunc(ctx, func() { _ = b.cmd.Process.Kill() })
	written := make(chan error, 1)
	go func() {
		var err error
		for i := 0; i < n && err == nil; i++ {
			err = request(i)
		}
		if err == nil {
			err = b.in.Flush()
		}
		if err != nil {
			_ = b.cmd.Process.Kill()
		}
		written <- err
	}()
	var answered error
	for i := range n {
		text, err := answer(i)
		if err != nil {
			if unwatch() {
				err = b.fail(fmt.Errorf("tsbridge: answer %d of %d: %w", i+1, n, err))
			} else {
				err = b.contextEnded(ctx)
			}
			<-written
			return err
		}
		if text != "" && answered == nil {
			answered = fmt.Errorf("tsbridge: %s: %s", asked(i), text)
		}
	}
	err := <-written
	if !unwatch() {
		return b.contextEnded(ctx)
	}
	if err != nil {
		return b.fail(fmt.Errorf("tsbridge: send requests: %w", err))
	}
	return answered
}

func (b *Bridge) fail(cause error) error {
	ended := b.kill()
	b.err = fmt.Errorf("%w (the bridge %s; its standard error: %s)", cause, ended, b.stderr)
	return b.err
}

func (b *Bridge) contextEnded(ctx context.Context) error {
	b.kill()
	b.err = fmt.Errorf("tsbridge: the call's context ended, and the bridge with it: %w", ctx.Err())
	return b.err
}

func (b *Bridge) kill() string {
	_ = b.cmd.Process.Kill()
	if err := b.cmd.Wait(); err != nil {
		return exitText(err)
	}
	return "ended"
}

func (b *Bridge) stop() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var err error
	if b.err == nil {
		b.err = errStopped
		_ = b.stdin.Close()
		if waitErr := b.cmd.Wait(); waitErr != nil {
			err = fmt.Errorf("tsbridge: the bridge %s at its stop: %s", exitText(waitErr), b.stderr)
		}
	}
	return errors.Join(err, os.RemoveAll(b.dir))
}

type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - tailBytes; over > 0 {
		t.buf = t.buf[:copy(t.buf, t.buf[over:])]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(string(t.buf)), "\n")
	return strings.Join(lines[max(0, len(lines)-tailLines):], "\n")
}
