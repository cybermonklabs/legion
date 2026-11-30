package fetch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

var (
	// toolchainDirective and goDirective are the two expressions actions/setup-go reads a go.mod
	// with, in its parseGoVersionFile, at the commit CI pins (b7ad1dad31e06c5925ef5d2fc7ad053ef454303e,
	// v7.0.0): https://github.com/actions/setup-go/blob/b7ad1dad31e06c5925ef5d2fc7ad053ef454303e/src/installer.ts#L645-L673.
	toolchainDirective = regexp.MustCompile(`(?m)^toolchain go(1\.\d+(?:\.\d+|rc\d+)?)`)
	goDirective        = regexp.MustCompile(`(?m)^go (\d+(\.\d+)*)`)
	// goRelease is one Go release, as a toolchain is named after it: 1.N.P or 1.NrcK.
	goRelease = regexp.MustCompile(`^1\.[0-9]+(\.[0-9]+|rc[0-9]+)$`)
)

// GoVersionFromMod is the Go version actions/setup-go's go-version-file reads from gomod: the
// version of its toolchain directive where it has one, else of its go directive. That is setup-go's
// reading where the job's GOTOOLCHAIN is not `local` when it runs; under GOTOOLCHAIN=local, which
// an earlier setup-go of the same job exports, it reads the go directive alone. It returns the
// version as setup-go reads it, a go directive's `1.27` too; Go refuses what is not one release.
func GoVersionFromMod(gomod []byte) (string, error) {
	if m := toolchainDirective.FindSubmatch(gomod); m != nil {
		return string(m[1]), nil
	}
	if m := goDirective.FindSubmatch(gomod); m != nil {
		return string(m[1]), nil
	}
	return "", errors.New("the go.mod has no toolchain or go line that actions/setup-go reads")
}

// Go returns exactly Go release version (1.27.3, say) through the go command's own toolchain
// switch: the go on PATH, any release from 1.21, runs `go env GOROOT` with GOTOOLCHAIN=go<version>,
// which downloads golang.org/toolchain into GOMODCACHE, checked against the checksum database,
// where the go on PATH is another release. The returned Go must report go<version> for `go env
// GOVERSION`, so a newer or a patched local Go is never taken for it. Its Env holds
// GOTOOLCHAIN=local, as setup-go sets, and its own GOROOT, so an exported one cannot point its
// go at another release's tools.
//
// The toolchain lives in the module cache, not in c: it is immutable there, and checked by the
// go command. A version that is no single release (a go directive's 1.27, which setup-go
// resolves to go.dev's newest 1.27 patch) is refused, and so is a machine with no go to start
// from.
func (c Cache) Go(ctx context.Context, version string) (Tool, error) {
	if !goRelease.MatchString(version) {
		return Tool{}, fmt.Errorf("go version %q is not one release (1.N.P or 1.NrcK), so no toolchain is exactly it", version)
	}
	want := "go" + version
	if c.Dir == "" {
		return Tool{}, errors.New("the tool cache names no directory")
	}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return Tool{}, fmt.Errorf("make the tool cache at %s: %w", c.Dir, err)
	}
	r, err := proc.RunCommand(ctx, proc.Command{
		ID: "fetch-go", Dir: c.Dir, Args: []string{"go", "env", "GOROOT"},
		Env: goEnv("GOTOOLCHAIN=" + want), Timeout: 15 * time.Minute,
	})
	if err != nil {
		return Tool{}, err
	}
	switch {
	case strings.HasPrefix(r.Incomplete, "could not start"):
		return Tool{}, fmt.Errorf("no go on PATH to fetch %s with: %s", want, r.Incomplete)
	case r.Incomplete != "":
		return Tool{}, fmt.Errorf("GOTOOLCHAIN=%s go env GOROOT: %s", want, r.Incomplete)
	case r.ExitCode != 0:
		return Tool{}, fmt.Errorf("GOTOOLCHAIN=%s go env GOROOT exited %d: %s", want, r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	goroot := strings.TrimSpace(r.Stdout)
	if !filepath.IsAbs(goroot) {
		return Tool{}, fmt.Errorf("GOTOOLCHAIN=%s go env GOROOT printed %q, not a directory", want, goroot)
	}
	env := []string{"GOTOOLCHAIN=local", "GOROOT=" + goroot}
	bin := filepath.Join(goroot, "bin")
	got, err := toolVersion(ctx, goEnv(env...), filepath.Join(bin, "go"), "env", "GOVERSION")
	if err != nil {
		return Tool{}, err
	}
	if got != want {
		return Tool{}, fmt.Errorf("the Go at %s reports %s, not %s: refused", bin, got, want)
	}
	return Tool{Name: "go", Version: version, Bin: bin, Env: env}, nil
}

// goEnv is this process's environment with set added, and with every variable that could move
// which Go runs or let a toolchain skip the checksum database taken out or reset: GOROOT,
// GOFLAGS, GOWORK, GOSUMDB and the patterns that exempt a module from it. GOENV=off keeps the go
// command from reading its go env file, where `go env -w` may have written any of them, so an
// empty value here means empty.
func goEnv(set ...string) []string {
	reset := map[string]string{
		"GOENV": "off", "GOFLAGS": "", "GOWORK": "off", "GOSUMDB": "sum.golang.org",
		"GONOSUMDB": "", "GOPRIVATE": "", "GONOPROXY": "", "GOINSECURE": "",
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := reset[k]; ok || k == "GOROOT" || k == "GOTOOLCHAIN" {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range reset {
		env = append(env, k+"="+v)
	}
	return append(env, set...)
}
