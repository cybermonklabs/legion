package main

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// The build cache is the memory of the go command and of the tools that it starts, and it is another one after each link and on
// each machine. They look there by a digest of all that an entry was made from, so what is there changes how long a test takes
// and not what it finds. What any other program uses there counts.
//
// The result of a test is there too, and go test finds it by what that test told Go's logger. The test does not run then, and
// nobody sees what else it would use. So all of the cache counts where anything of a test looked at this file. Each go test does
// before it takes a result from the cache. Else only go clean -testcache uses it, which writes there from when on a result counts.
const expiry = "testexpire.txt"

// cachesOf gives the build cache of a go command with these settings, and nothing where looks does not know of a go command that
// it looks at expiry.
func cachesOf(settings map[string]string, looks func(command string) bool) []part {
	cache, tools := settings["GOCACHE"], settings["GOTOOLDIR"]
	if !filepath.IsAbs(cache) || !filepath.IsAbs(tools) || !filepath.IsAbs(settings["GOROOT"]) {
		return nil
	}
	// A file there has two names in a record where a link is on the way.
	files := []string{cache}
	if real, err := filepath.EvalSymlinks(cache); err == nil && real != cache {
		files = append(files, real)
	}
	unless := make([]string, len(files))
	for i, file := range files {
		unless[i] = filepath.Join(file, expiry)
	}
	// Where a script has the name of the go command, that lies beside it under another one. Who built it knows what it is.
	by, _ := filepath.Glob(filepath.Join(tools, "*"))
	commands, _ := filepath.Glob(filepath.Join(settings["GOROOT"], "bin", "*"))
	is := func(file, path string) bool {
		info, err := buildinfo.ReadFile(file)
		return err == nil && strings.HasPrefix(info.Path+"/", path)
	}
	by = slices.DeleteFunc(by, func(file string) bool { return !is(file, "cmd/") })
	commands = slices.DeleteFunc(commands, func(file string) bool { return !is(file, "cmd/go/") })
	if len(commands) == 0 || slices.ContainsFunc(commands, func(command string) bool { return !looks(command) }) {
		return nil
	}
	return []part{{Files: files, Asked: []any{}, By: append(by, commands...), Unless: unless}}
}

// proof is what one go command did in a cache that is only for this.
type proof struct {
	// Results says that it looked at expiry while it took the result of a test from there, and Builds that go build looks too.
	Results bool `json:"results"`
	Builds  bool `json:"builds"`
}

// proofs holds that of each go command, by the content of its program.
type proofs struct {
	mu   sync.Mutex
	held map[string]bool
}

// looks says whether this go command looks at expiry, and where it does not, it tells the user once what that costs. What was
// found stays in keep.
func (p *proofs) looks(ctx context.Context, command, goroot, keep string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	name, err := proofOf(command)
	if err != nil {
		name = command
	}
	if does, known := p.held[name]; known {
		return does
	}
	var one proof
	file := filepath.Join(keep, name)
	if data, readErr := os.ReadFile(file); err == nil && (keep == "" || readErr != nil || json.Unmarshal(data, &one) != nil) {
		if one, err = prove(ctx, command, goroot, name); err == nil && keep != "" {
			data, _ = json.Marshal(one)
			err = writeWhole(file, data)
		}
	}
	switch {
	case ctx.Err() != nil:
	case err != nil:
		fmt.Fprintf(os.Stderr, "gotests: all of the build cache counts for each test, since nobody knows when %s takes the result of a test from there: %v\n", command, err)
	case !one.Results:
		fmt.Fprintf(os.Stderr, "gotests: all of the build cache counts for each test, since %s took the result of a test from there and did not look at %s\n", command, expiry)
	case one.Builds:
		fmt.Fprintf(os.Stderr, "gotests: all of the build cache counts for each test that builds, since %s build looks at %s too\n", command, expiry)
	}
	if p.held == nil {
		p.held = map[string]bool{}
	}
	p.held[name] = err == nil && one.Results
	return p.held[name]
}

// proofOf names what is found of a go command by its content, and by that of this program, which finds it.
func proofOf(command string) (string, error) {
	data, err := os.ReadFile(command)
	if err != nil {
		return "", err
	}
	program, err := analysis.Version()
	return "looks-" + digest(program, fmt.Sprintf("%x", sha256.Sum256(data))) + ".json", err
}

// prove runs go test twice, so that the second one takes its result from the cache, and go build between them.
func prove(ctx context.Context, command, goroot, name string) (found proof, err error) {
	at, leave, err := claim([]string{name})
	if err != nil {
		return found, err
	}
	defer leave()
	file, module := filepath.Join(string(at), "cache", expiry), filepath.Join(string(at), "module")
	if err := errors.Join(put(file, ""), put(filepath.Join(module, "go.mod"), "module m\n"), put(filepath.Join(module, "m.go"), "package m\n"),
		put(filepath.Join(module, "m_test.go"), "package m\n\nimport \"testing\"\n\nfunc Test(t *testing.T) {}\n")); err != nil {
		return found, err
	}
	// The recorder tells only the engine what a program looked at, so the kernel is asked here.
	events, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		return found, fmt.Errorf("inotify: %w", err)
	}
	defer func() { _ = syscall.Close(events) }()
	if _, err := syscall.InotifyAddWatch(events, file, syscall.IN_OPEN); err != nil {
		return found, fmt.Errorf("inotify: %w", err)
	}
	env := []string{"GOCACHE=" + filepath.Dir(file), "GOROOT=" + goroot, "GOTOOLCHAIN=local", "GOENV=off", "GOFLAGS=", "GOWORK=off", "GO111MODULE=on", "GOCACHEPROG=", "CGO_ENABLED=0"}
	does := func(args ...string) (said string, looked bool, err error) {
		if said, err = commandWith(ctx, env, module, command, args...); err != nil {
			return "", false, err
		}
		for {
			var some [4096]byte
			if n, err := syscall.Read(events, some[:]); err != nil || n <= 0 {
				return said, looked, nil
			}
			looked = true
		}
	}
	if _, _, err := does("test", "-vet=off", "."); err != nil {
		return found, err
	}
	if _, found.Builds, err = does("build", "."); err != nil {
		return found, err
	}
	said, looked, err := does("test", "-vet=off", ".")
	if err == nil && !strings.Contains(said, "(cached)") {
		err = fmt.Errorf("the second go test took nothing from its cache: %s", said)
	}
	found.Results = looked
	return found, err
}
