// Package tsbridge is the carry's bridge to TypeScript: one Bun process that reads the relative
// specifiers of TypeScript and JavaScript files with TypeScript's own parser, and resolves each
// one with TypeScript's module resolution and Bun's against a skeleton of the tree written on
// disk. The TypeScript it runs is this directory's package.json and bun.lock, which pin the root
// bun.lock's typescript; it is installed once per lockfile into the user's cache directory.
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

// embedded holds the bridge script, and the Bun project that pins the TypeScript it loads.
//
//go:embed bridge.ts package.json bun.lock
var embedded embed.FS

// tailBytes and tailLines bound what an error keeps of a command's standard error: its end, where
// Bun prints the failure.
const (
	tailBytes = 16 << 10
	tailLines = 20
)

// File is a file the bridge parses: its path, from whose suffix TypeScript takes the file's
// script kind; its bytes; and At, the places its specifiers will be resolved from, at each of
// which the bridge gives each specifier its mode (Specifier.Modes).
type File struct {
	Path   string
	Source []byte
	At     []Place
}

// Place is a place a file's specifiers are resolved from: Root is a skeleton's root (Tree.Root),
// and Importer the file's tree-relative slash path in that skeleton.
type Place struct {
	Root     string `json:"root"`
	Importer string `json:"importer"`
}

// Parsed is the bridge's reading of one file: its relative specifiers in the order they start,
// and TypeScript's parse diagnostics. A file with any diagnostic is one TypeScript cannot parse.
// The bridge reads the file's text as TypeScript's ts.sys.readFile decodes it: its bytes after a
// UTF-8 byte order mark where it starts with one, with U+FFFD for each sequence that is not valid
// UTF-8. A specifier's Start and End still count the file's own bytes, and a literal that holds
// such a sequence holds U+FFFD in its Text and Value. TooDeep is set for a file nested too deep
// for TypeScript's parser, which runs out of stack on it: a file it cannot parse to its end, which
// has no specifier and no diagnostic, while the other files of the call get their answers.
type Parsed struct {
	Specifiers  []Specifier  `json:"specifiers"`
	Diagnostics []Diagnostic `json:"diagnostics"`
	TooDeep     bool         `json:"tooDeep"`
}

// Mode is a resolution mode, with the values TypeScript's ResolutionMode takes: the mode
// ts.getModeForUsageLocation gives a specifier's literal, and that ts.resolveModuleName resolves
// it in.
type Mode int

// The three values of a resolution mode.
const (
	ModeNone     Mode = 0  // TypeScript's undefined: no mode
	ModeCommonJS Mode = 1  // ModuleKind.CommonJS: require's resolution
	ModeESNext   Mode = 99 // ModuleKind.ESNext: an ECMAScript import's resolution
)

// Form is the form of a relative specifier, as the carry names it.
type Form string

// The eight forms of relative specifier the bridge reads.
const (
	FormImport       Form = "import"        // import x from "./a"
	FormExport       Form = "export"        // export * from "./a"
	FormImportCall   Form = "import-call"   // import("./a")
	FormImportType   Form = "import-type"   // typeof import("./a")
	FormImportEquals Form = "import-equals" // import a = require("./a")
	FormRequire      Form = "require"       // require("./a")
	FormNewURL       Form = "new-url"       // new URL("./a", import.meta.url)
	FormMockModule   Form = "mock-module"   // mock.module("./a", ...)
)

// Specifier is a relative specifier (its value is ".", "..", or starts "./" or "../") of one of
// the eight forms. Start and End are byte offsets into the file, from the literal's opening quote
// to just past its closing quote; Text is the literal's source text, quotes included; Quote its
// opening quote (', " or a backtick); and Value the string it stands for, escapes decoded. Modes
// are its resolution modes, one for each place of its file's At, in order: the mode
// ts.getModeForUsageLocation gives the literal with the file read at that place's path, under the
// options of the config that place's tree gives that path, with the module format TypeScript
// implies for it there (ts.getImpliedNodeFormatForFile). Every specifier has them, a new-url one
// and each one of a file with diagnostics too.
type Specifier struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Form  Form   `json:"form"`
	Text  string `json:"text"`
	Quote string `json:"quote"`
	Value string `json:"value"`
	Modes []Mode `json:"modes"`
}

// Diagnostic is a parse diagnostic: its 1-based line and TypeScript's message.
type Diagnostic struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// Query asks for the resolution of one specifier: Place is where it is resolved from, a skeleton's
// root and the tree-relative slash path of the file that holds the specifier (its path in the
// tree, which a move may have given it); Specifier the value to resolve, with any "?..." or
// "#..." suffix of a module specifier already cut; Form its form; and Mode the resolution mode a
// module specifier resolves in: its mode at that place (Specifier.Modes). A new-url specifier's
// Mode is ModeNone.
type Query struct {
	Place
	Specifier string `json:"specifier"`
	Form      Form   `json:"form"`
	Mode      Mode   `json:"mode"`
}

// Resolution is where a specifier resolves in the tree: exactly one of Module, for a module
// specifier (every form but new-url), and URL, for a new-url one. Targets are the paths of the
// tree it resolves to, sorted: for a module, the union of TypeScript's and Bun's; for a URL, the
// file or directory it names. A specifier with no target is unresolved. Every path is
// tree-relative with "/", and the root itself is ".".
type Resolution struct {
	Module  *ModuleAnswer `json:"module,omitempty"`
	URL     *URLAnswer    `json:"url,omitempty"`
	Targets []Target      `json:"targets"`
}

// ModuleAnswer is how a module specifier resolves: TypeScript and Bun are the paths
// ts.resolveModuleName and Bun.resolveSync each resolve it to, Tsconfig the importer's own
// tsconfig.json whose options TypeScript resolved it with ("" for none, and TypeScript's default
// options), and ConfigErrors the errors TypeScript gave for each config read to choose that one.
type ModuleAnswer struct {
	Tsconfig     string   `json:"tsconfig"`
	ConfigErrors []string `json:"configErrors"`
	TypeScript   []string `json:"typescript"`
	Bun          []string `json:"bun"`
}

// URLAnswer is how a new-url specifier resolves, as WHATWG URLs do against the importer's file
// URL: URL is the URL it resolves to, its percent-encoded path written relative to the tree's root
// as the tree's paths are, with its "/" at the end, its query and its fragment kept
// ("src/shell/roving.ts#top", "src/shell/" for a directory, "./" for the root itself, "../x"
// above it), and "" where it resolves to none.
type URLAnswer struct {
	URL string `json:"url"`
}

// Target is a path a specifier resolves to, and whether it is a directory, as a new URL with a
// trailing "/" may name.
type Target struct {
	Path      string `json:"path"`
	Directory bool   `json:"directory"`
}

// Bridge is one running bridge process: Bun running bridge.ts, in a temporary directory of its own
// that also holds every skeleton written through it. Its calls are serialized: one call's
// requests and answers at a time.
type Bridge struct {
	dir    string
	cmd    *exec.Cmd
	stdin  io.Closer
	in     *bufio.Writer
	enc    *json.Encoder
	dec    *json.Decoder
	stderr *tail
	trees  atomic.Uint64

	mu sync.Mutex
	// err is why the bridge answers no more: it failed, or it was stopped. Every later call
	// returns it.
	err error
}

// errStopped is the error of a call to a bridge that was stopped.
var errStopped = errors.New("tsbridge: the bridge was stopped")

// contextKey keys the bridge With puts in a context.
type contextKey struct{}

// shared is the bridge of a context made by With: started by the first Acquire under it. It has
// started once bridge or err is set, since start gives one of them and never neither.
type shared struct {
	mu      sync.Mutex
	stopped bool
	bridge  *Bridge
	err     error
}

// With returns a context under which every Acquire shares one bridge, started by the first of
// them, and the function that stops that bridge, if it started, and removes its temporary
// directory. An Acquire under the context after the stop fails.
func With(ctx context.Context) (context.Context, func() error) {
	s := &shared{}
	return context.WithValue(ctx, contextKey{}, s), s.stop
}

// Acquire returns a bridge and the function that releases it. Under a context made by With it is
// that context's bridge, started on the first Acquire, whose start's error every caller gets, and
// the release does nothing; under any other context it is a new bridge, which the release stops.
// Starting a bridge installs its TypeScript when the cache does not hold it yet; with no bun on
// PATH it is a *refuse.Refusal of kind no-bun.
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

// releaseShared is the release of a context's bridge, which its context's stop ends instead.
func releaseShared() error { return nil }

// stop is the function With returns: it stops the context's bridge if one started, and makes
// every later Acquire under the context fail.
func (s *shared) stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	if s.bridge == nil {
		return nil
	}
	return s.bridge.stop()
}

// start installs the bridge's TypeScript where the cache lacks it, and starts a bridge in a new
// temporary directory.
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
	modules, err := install(ctx, bun)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "legion-carry-ts-")
	if err != nil {
		return nil, err
	}
	b, err := launch(bun, dir, modules)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return b, nil
}

// launch writes bridge.ts into dir and runs it there, loading the TypeScript installed in
// modules. The directory's path is resolved through any symbolic link first: Bun resolves a
// specifier to its real path, which must lie under the skeletons' roots.
func launch(bun, dir, modules string) (*Bridge, error) {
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
	cmd := exec.Command(bun, "--no-install", scriptPath, typescriptJS(modules))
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

// install returns the directory that holds the bridge's TypeScript under node_modules: the
// user's cache directory's legion-carry/typescript-<hash of bun.lock>, installed there with
// `bun install --frozen-lockfile` where it lacks the typescript.js the bridge loads (place).
func install(ctx context.Context, bun string) (string, error) {
	manifest, err := embedded.ReadFile("package.json")
	if err != nil {
		return "", err
	}
	lock, err := embedded.ReadFile("bun.lock")
	if err != nil {
		return "", err
	}
	dir, err := cacheDir(lock)
	if err != nil {
		return "", err
	}
	err = place(dir, func(staging string) error {
		if err := os.WriteFile(filepath.Join(staging, "package.json"), manifest, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(staging, "bun.lock"), lock, 0o644); err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, bun, "install", "--frozen-lockfile")
		cmd.Dir = staging
		stderr := &tail{}
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("tsbridge: bun install --frozen-lockfile of the bridge's TypeScript: %w", ctx.Err())
			}
			return fmt.Errorf("tsbridge: bun install --frozen-lockfile of the bridge's TypeScript in %s %s: %s", staging, exitText(err), stderr)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return dir, nil
}

// place makes dir, a cache directory of the bridge's TypeScript, hold an install where it lacks the
// typescript.js the bridge loads: fill writes the install into a staging directory beside dir,
// renamed into place once fill finished, so dir is there only once an install finished. A dir
// that lacks the file is removed first: one something emptied since, or one whose link names an
// install that lost the file or is gone. Where a concurrent place renamed its own first, that one
// is kept.
func place(dir string, fill func(staging string) error) error {
	if installed(dir) {
		return nil
	}
	// The rename below cannot replace a directory that holds anything. A concurrent place may
	// rename its own into place at any time, so only a directory that is there and still lacks
	// the file is removed. os.RemoveAll removes a link and not what it names, so the install a
	// link names is left alone.
	switch _, err := os.Lstat(dir); {
	case errors.Is(err, os.ErrNotExist):
		// No install is there, so nothing is removed.
	case err != nil:
		return err
	case installed(dir):
		return nil
	default:
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("tsbridge: remove the broken install of the bridge's TypeScript: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+".staging-")
	if err != nil {
		return err
	}
	// After the rename, staging is gone and this removes nothing.
	defer func() { _ = os.RemoveAll(staging) }()
	if err := fill(staging); err != nil {
		return err
	}
	if err := os.Rename(staging, dir); err != nil && !installed(dir) {
		return fmt.Errorf("tsbridge: put the installed TypeScript in place: %w", err)
	}
	return nil
}

// typescriptJS is the path of the TypeScript module the bridge loads from the install in dir.
func typescriptJS(dir string) string {
	return filepath.Join(dir, "node_modules", "typescript", "lib", "typescript.js")
}

// installed reports whether dir holds a finished install: the file the bridge loads is there.
func installed(dir string) bool {
	_, err := os.Stat(typescriptJS(dir))
	return err == nil
}

// cacheDir is the directory that holds the install of the bridge's TypeScript for the lockfile
// lock: the user's cache directory's legion-carry/typescript-<hash of lock>.
func cacheDir(lock []byte) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("tsbridge: the cache directory for the bridge's TypeScript: %w", err)
	}
	sum := sha256.Sum256(lock)
	return filepath.Join(cache, "legion-carry", "typescript-"+hex.EncodeToString(sum[:8])), nil
}

// Provide gives the bridge the TypeScript of an install that already exists: modules is a
// node_modules directory whose typescript is the version this directory's package.json pins. It
// links that typescript into the cache directory the bridge loads its TypeScript from (place), so
// no bridge started afterwards runs `bun install` from npm's registry. A cache that already holds
// an install keeps it; one whose link names an install that lost the typescript.js the bridge
// loads, or is gone, gets the new link. A test that runs without the network gives it the
// workspace's declared install (testrepo.RequireBun).
func Provide(modules string) error {
	manifest, err := embedded.ReadFile("package.json")
	if err != nil {
		return err
	}
	var pin struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(manifest, &pin); err != nil {
		return fmt.Errorf("tsbridge: read the bridge's package.json: %w", err)
	}
	want := pin.Dependencies["typescript"]
	typescript, err := filepath.Abs(filepath.Join(modules, "typescript"))
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(typescript, "package.json"))
	if err != nil {
		return fmt.Errorf("tsbridge: the TypeScript of the install %s: %w", modules, err)
	}
	var got struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return fmt.Errorf("tsbridge: read the package.json of %s: %w", typescript, err)
	}
	if want == "" || got.Version != want {
		return fmt.Errorf("tsbridge: the install %s holds typescript %q, and the bridge's package.json pins %q", modules, got.Version, want)
	}
	lock, err := embedded.ReadFile("bun.lock")
	if err != nil {
		return err
	}
	dir, err := cacheDir(lock)
	if err != nil {
		return err
	}
	return place(dir, func(staging string) error {
		js := filepath.Join(typescript, "lib", "typescript.js")
		if _, err := os.Stat(js); err != nil {
			return fmt.Errorf("tsbridge: the install %s holds no %s: %w", modules, js, err)
		}
		if err := os.Mkdir(filepath.Join(staging, "node_modules"), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(typescript, filepath.Join(staging, "node_modules", "typescript")); err != nil {
			return fmt.Errorf("tsbridge: link the install's TypeScript into the cache: %w", err)
		}
		return nil
	})
}

// exitText says how a command that failed with err ended: "exited N", or err itself where it
// did not exit on its own.
func exitText(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.Exited() {
		return fmt.Sprintf("exited %d", exit.ExitCode())
	}
	return err.Error()
}

// Parse reads each file's relative specifiers and parse diagnostics, each specifier with its mode
// at each place of its file's At: one answer per file, in order. A file nested too deep for
// TypeScript's parser gets TooDeep, and the other files of the call their answers; any other throw
// in the bridge's parse of a file fails the call.
func (b *Bridge) Parse(ctx context.Context, files []File) ([]Parsed, error) {
	parsed := make([]Parsed, len(files))
	err := b.exchange(ctx, len(files), func(i int) error {
		f := files[i]
		// JSON writes a nil slice as null, which is no base64 text and no list; an empty one is ""
		// or [].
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

// Resolve resolves each query's specifier: one answer per query, in order. Every string of a
// query must be valid UTF-8, as the bridge's JSON carries it.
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

// exchange sends n requests and reads their n answers, in order: a goroutine writes every request
// while the caller reads, so neither pipe fills while the other side waits. request writes request
// i; answer reads answer i and returns the bridge's error text for it, "" where it has none; and
// asked says what request i asked. The call fails with the first answer's error text, and the
// bridge goes on. An answer that does not come, or does not read, fails the bridge: it is
// stopped, and this call and every later one return the error, with the end of the bridge's
// standard error. A context that ends while the call waits ends the bridge too, and this call and
// every later one return the context's error; a context that ended before the call sends nothing.
func (b *Bridge) exchange(ctx context.Context, n int, request func(i int) error, answer func(i int) (string, error), asked func(i int) string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("tsbridge: %w", err)
	}
	// Ending the process ends a read or a write that waits on it.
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
			// The answers of the requests not sent never come: ending the process ends the
			// caller's read.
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

// fail ends the bridge after it broke the protocol, as cause says, and records the error, which
// adds how the process ended and the end of its standard error: every later call returns it.
func (b *Bridge) fail(cause error) error {
	ended := b.kill()
	b.err = fmt.Errorf("%w (the bridge %s; its standard error: %s)", cause, ended, b.stderr)
	return b.err
}

// contextEnded records that the end of the call's context ctx ended the bridge, which every later
// call returns the context's error for.
func (b *Bridge) contextEnded(ctx context.Context) error {
	b.kill()
	b.err = fmt.Errorf("tsbridge: the call's context ended, and the bridge with it: %w", ctx.Err())
	return b.err
}

// kill ends the bridge's process and waits for it, and says how it ended. Waiting for the process
// closes its pipes, which ends a write of exchange's that is still blocked.
func (b *Bridge) kill() string {
	_ = b.cmd.Process.Kill()
	if err := b.cmd.Wait(); err != nil {
		return exitText(err)
	}
	return "ended"
}

// stop ends the bridge: closing its input ends its loop, and it exits. Then the bridge's
// temporary directory goes, with every skeleton in it.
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

// tail keeps the end of a command's standard error: its last tailBytes bytes.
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

// String is the last tailLines lines kept, trimmed.
func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(string(t.buf)), "\n")
	return strings.Join(lines[max(0, len(lines)-tailLines):], "\n")
}
