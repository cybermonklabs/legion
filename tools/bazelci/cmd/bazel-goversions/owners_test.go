package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type goCall struct {
	Args                           []string
	GOOS, GOARCH, Cgo, Work, Flags string
}

const (
	goStubMarker = "GOVERSIONS_STUB_GO"
	goStubHelp   = "bazel-goversions Go stub\n"
)

var releaseGo string

// The stub is this compiled Go test binary, never another executable test script.
func TestMain(m *testing.M) {
	if log, marked := os.LookupEnv(goStubMarker); marked {
		if len(os.Args) == 2 && os.Args[1] == "-h" {
			fmt.Fprint(os.Stdout, goStubHelp)
			os.Exit(0)
		}
		f, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			err = json.NewEncoder(f).Encode(goCall{
				Args: os.Args[1:], GOOS: os.Getenv("GOOS"), GOARCH: os.Getenv("GOARCH"),
				Cgo: os.Getenv("CGO_ENABLED"), Work: os.Getenv("GOWORK"), Flags: os.Getenv("GOFLAGS"),
			})
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Print(os.Getenv("GOVERSIONS_STUB_STDOUT"))
		os.Exit(0)
	}
	root, err := filepath.Abs("../../../..")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	scratch, err := os.MkdirTemp("", "release-go-tests-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if os.Getenv("TEST_TMPDIR") != "" {
		err = os.Setenv("GOCACHE", filepath.Join(scratch, "gocache"))
	}
	releaseGo = os.Getenv("RELEASE_GO_TEST_BIN")
	if err == nil && releaseGo == "" {
		releaseGo, err = buildReleaseOwner(root, scratch)
	} else if releaseGo != "" && !filepath.IsAbs(releaseGo) {
		releaseGo = filepath.Join(root, releaseGo)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.RemoveAll(scratch)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(scratch); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

// stubCopyRefusal is shared by every path that prepares a copy of this test binary.
// A marked process reaching a test has no TestMain interception and must start no copy.
func stubCopyRefusal() error {
	if marker, marked := os.LookupEnv(goStubMarker); marked {
		return fmt.Errorf("a Go stub copy marked by %s=%q cannot start another copy", goStubMarker, marker)
	}
	return nil
}

func stubTestBinary(t *testing.T) string {
	t.Helper()
	if err := stubCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

func TestGoStubCopyRefusesRecursiveStarts(t *testing.T) {
	t.Setenv(goStubMarker, "")
	if err := os.Unsetenv(goStubMarker); err != nil {
		t.Fatal(err)
	}
	if err := stubCopyRefusal(); err != nil {
		t.Fatalf("unmarked process was refused: %v", err)
	}
	for _, marker := range []string{"fixture-copy", ""} {
		t.Setenv(goStubMarker, marker)
		if err := stubCopyRefusal(); err == nil {
			t.Fatalf("marked process %q could start another copy", marker)
		}
	}
}

func TestGoStubCopyRunsAsStub(t *testing.T) {
	self := stubTestBinary(t)
	cmd := exec.Command(self, "-h")
	cmd.Env = append(cleanEnvironment(), goStubMarker+"="+filepath.Join(t.TempDir(), "calls.jsonl"))
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != goStubHelp {
		t.Fatalf("marked copy with -h: %v, stdout/stderr %q; want the Go stub's help %q", err, out, goStubHelp)
	}
}

func sourceRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func copyOwner(t *testing.T, root, name string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sourceRoot(t), name))
	if err != nil {
		t.Fatal(err)
	}
	architectureWrite(t, filepath.Join(root, name), raw)
}

func stubGo(t *testing.T) func() []goCall {
	t.Helper()
	dir := t.TempDir()
	self := stubTestBinary(t)
	if err := os.Symlink(self, filepath.Join(dir, "go")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls.jsonl")
	t.Setenv(goStubMarker, log)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []goCall {
		t.Helper()
		raw, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var result []goCall
		decoder := json.NewDecoder(bytes.NewReader(raw))
		for decoder.More() {
			var call goCall
			if err := decoder.Decode(&call); err != nil {
				t.Fatal(err)
			}
			result = append(result, call)
		}
		return result
	}
}

func TestReleaseGoBuildAndListUseTheSameConstruction(t *testing.T) {
	root := sourceRoot(t)
	for _, unit := range []struct {
		name, dir, work, cgo string
		flags, commands      []string
	}{
		{"listener", "packages/envoy", "root", "1", []string{"-buildvcs=false"}, []string{"listener"}},
		{"agent-secrets", "packages/envoy", "root", "0", []string{"-buildvcs=false"}, []string{"cipher", "cipher-helper"}},
		{"agent-secrets-client", "packages/envoy", "root", "0", []string{"-buildvcs=false"}, []string{"cipher"}},
		{"infra-plugin", "packages/envoy/infra", "root", "0", []string{"-trimpath", "-buildvcs=false"}, []string{"pulumi-resource-envoy-infra"}},
		{"infra-cli", "packages/envoy/infra", "root", "0", []string{"-trimpath", "-buildvcs=false"}, []string{"envoy-infra"}},
		{"server-image", "packages/envoy", "off", "0", nil, []string{"listener", "dispatch", "cipherd", "cipher"}},
		{"merge-window-image", "packages/envoy", "off", "0", []string{"-trimpath"}, []string{"merge-window"}},
		{"worker-legion", "packages/daemon", "worker", "0", nil, []string{"legion"}},
		{"worker-agent-secrets", "packages/envoy", "worker", "0", nil, []string{"cipher"}},
	} {
		t.Run(unit.name, func(t *testing.T) {
			calls := stubGo(t)
			env := append(cleanEnvironment(), "GOWORK=/fixture/go.work", "CGO_ENABLED=1")
			work, err := ownerCommand(root, env, releaseGo, "workspace", unit.name)
			if err != nil || strings.TrimSpace(work) != unit.work {
				t.Fatalf("workspace = %q, %v; want %s", work, err, unit.work)
			}
			target := "linux/arm64"
			if unit.name == "listener" || unit.name == "agent-secrets" {
				target = "arm64"
			}
			platform, err := ownerCommand(root, env, releaseGo, "platform", unit.name, target)
			if err != nil || strings.TrimSpace(platform) != "linux/arm64" {
				t.Fatalf("platform = %q, %v", platform, err)
			}
			var packages []string
			for _, command := range unit.commands {
				packages = append(packages, "./cmd/"+command)
				if _, err := ownerCommand(root, env, releaseGo, "build", unit.name, target, command, "/out/binary", "-X main.version=fixture"); err != nil {
					t.Fatal(err)
				}
				args := append([]string{"-C", unit.dir, "build"}, unit.flags...)
				args = append(args, "-ldflags", "-X main.version=fixture", "-o", "/out/binary", "./cmd/"+command)
				got := calls()
				assertGoCall(t, got[len(got)-1], args, unit.cgo, unit.work)
				if _, err := ownerCommand(root, env, releaseGo, "build", unit.name, target, command, "/out/binary"); err != nil {
					t.Fatal(err)
				}
				args = append([]string{"-C", unit.dir, "build"}, unit.flags...)
				args = append(args, "-o", "/out/binary", "./cmd/"+command)
				got = calls()
				assertGoCall(t, got[len(got)-1], args, unit.cgo, unit.work)
			}
			if _, err := ownerCommand(root, env, releaseGo, "list", unit.name, target, "-deps", "-f", listFormat); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"-C", unit.dir, "list"}, unit.flags...)
			args = append(args, "-deps", "-f", listFormat)
			args = append(args, packages...)
			got := calls()
			assertGoCall(t, got[len(got)-1], args, unit.cgo, unit.work)
			if _, err := ownerCommand(root, env, releaseGo, "env", unit.name, target, "GOARCH"); err != nil {
				t.Fatal(err)
			}
			got = calls()
			assertGoCall(t, got[len(got)-1], []string{"-C", unit.dir, "env", "GOARCH"}, unit.cgo, unit.work)
		})
	}
}

func assertGoCall(t *testing.T, got goCall, args []string, cgo, workspace string) {
	t.Helper()
	work := "/fixture/go.work"
	if workspace == "off" {
		work = "off"
	}
	want := goCall{Args: args, GOOS: "linux", GOARCH: "arm64", Cgo: cgo, Work: work}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("go call = %#v, want %#v", got, want)
	}
}

func TestReleaseGoRefusesUnownedPackagesAndCommands(t *testing.T) {
	calls := stubGo(t)
	for _, args := range [][]string{
		{"build", "listener", "linux/amd64", "./cmd/listener", "/out"},
		{"build", "agent-secrets-client", "darwin/arm64", "cipher-helper", "/out"},
		{"build", "unknown", "linux/amd64", "cipher", "/out"},
		{"list", "listener", "linux/amd64", "./cmd/cipher"},
		{"list", "listener", "linux/amd64", "-tags=other"},
		{"list", "listener", "linux/", "-deps"},
		{"workspace", "listener", "extra"},
	} {
		_, err := ownerCommand(sourceRoot(t), cleanEnvironment(), releaseGo, args...)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("%v: want exit 2, got %v", args, err)
		}
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("refused request executed Go: %v", got)
	}
}

func TestOwnerListsScrubInheritedGoConfiguration(t *testing.T) {
	calls := stubGo(t)
	contaminants := map[string]string{
		"GOFLAGS": "-tags=not-shipped", "GOWORK": "/wrong/go.work", "GOOS": "freebsd",
		"GOARCH": "386", "CGO_ENABLED": "1", "RELEASE_GO_DIR": "/wrong/module",
	}
	for key, value := range contaminants {
		t.Setenv(key, value)
	}
	for _, entry := range cleanEnvironment() {
		key, value, _ := strings.Cut(entry, "=")
		if _, contaminated := contaminants[key]; contaminated && (key != "GOFLAGS" || value != "") {
			t.Fatalf("owner environment retained %s", entry)
		}
	}
	root := sourceRoot(t)
	if _, err := ownerList(root, t.TempDir(), releaseGo, recipe{Name: "server-image"}, "linux/arm64"); err != nil {
		t.Fatal(err)
	}
	assertGoCall(t, calls()[0], []string{"-C", "packages/envoy", "list", "-deps", "-f", listFormat,
		"./cmd/listener", "./cmd/dispatch", "./cmd/cipherd", "./cmd/cipher"}, "0", "off")
	if _, err := ownerList(root, t.TempDir(), releaseGo, recipe{Name: "listener"}, "linux/arm64"); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 3 || got[1].Cgo != "0" || got[2].Cgo != "1" {
		t.Fatalf("unset-cgo listener did not cover both defaults: %#v", got)
	}
	for _, call := range got[1:] {
		if call.GOOS != "linux" || call.GOARCH != "arm64" || call.Flags != "" || call.Work != filepath.Join(root, "go.work") {
			t.Fatalf("listener inherited comparator configuration: %#v", call)
		}
	}
}

func TestWorkerWorkspaceUsesSurvivingPathsNotADropTable(t *testing.T) {
	if err := stubCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	copyOwner(t, root, releaseGoSource)
	original := "go 1.22\n\nuse (\n ./packages/daemon\n ./packages/envoy\n ./packages/envoy/infra\n ./tools\n ./extra\n)\n\nreplace example.com/a => example.com/a v1.2.0\n"
	architectureWrite(t, filepath.Join(root, "go.work"), []byte(original))
	architectureWrite(t, filepath.Join(root, "go.work.sum"), []byte("fixture sum\n"))
	for _, name := range []string{"packages/daemon", "packages/envoy", "packages/envoy/infra", "tools", "extra"} {
		architectureWrite(t, filepath.Join(root, name, "go.mod"), []byte("module example.com/"+filepath.Base(name)+"\n\ngo 1.22\n"))
	}
	t.Setenv("GOENV", "off")
	canonical, err := workerWorkspace(root, t.TempDir(), releaseGo)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), filepath.Join(root, "packages/envoy/infra")) ||
		strings.Contains(string(raw), filepath.Join(root, "tools")) ||
		!strings.Contains(string(raw), filepath.Join(root, "extra")) {
		t.Fatalf("canonical workspace transformation: %s", raw)
	}
	// Change the executed definition: a copied drop table would still drop tools and keep extra.
	file := filepath.Join(root, releaseGoSource)
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(source), `"-dropuse=./packages/envoy/infra", "-dropuse=./tools"`, `"-dropuse=./extra"`, 1)
	if changed == string(source) {
		t.Fatal("control could not change the execution owner's workspace edit")
	}
	architectureWrite(t, file, []byte(changed))
	mutatedOwner, err := buildReleaseOwner(root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, err := workerWorkspace(root, t.TempDir(), mutatedOwner)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(work)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"packages/daemon", "packages/envoy", "packages/envoy/infra", "tools"} {
		if !strings.Contains(string(raw), filepath.Join(root, name)) {
			t.Errorf("surviving path %s was not relocated: %s", name, raw)
		}
	}
	if strings.Contains(string(raw), "/extra") || !strings.Contains(string(raw), "replace example.com/a => example.com/a v1.2.0") {
		t.Fatalf("workspace did not preserve the executed transformation and replaces: %s", raw)
	}
	if got, _ := os.ReadFile(work + ".sum"); string(got) != "fixture sum\n" {
		t.Fatalf("scratch sum = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "go.work")); string(got) != original {
		t.Fatalf("original workspace changed: %s", got)
	}
}

func TestArchitectureOnlyDependencyControl(t *testing.T) {
	if err := stubCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	root := architectureFixture(t)
	t.Setenv("GOARCH", "386")
	t.Setenv("GOOS", "freebsd")
	r := recipe{Name: "listener", Platforms: []string{"linux/amd64", "linux/arm64"}}
	scratch := t.TempDir()
	src := sources{
		goList: func(r recipe, platform string) (string, error) {
			return ownerList(root, scratch, releaseGo, r, platform)
		},
		showRepo: func([]string) (string, error) { return architectureBazel(), nil },
	}
	var out, errs bytes.Buffer
	// The amd64 build agrees; only the arm64 file imports the older module.
	amd64 := r
	amd64.Platforms = r.Platforms[:1]
	if code := runWith(nil, &out, &errs, []recipe{amd64}, src); code != 0 || out.Len() != 0 {
		t.Fatalf("amd64 control: exit %d, stdout %s, stderr %s", code, &out, &errs)
	}
	out.Reset()
	errs.Reset()
	code := runWith(nil, &out, &errs, []recipe{r}, src)
	want := "listener\texample.com/arm-only\texample.com/arm-only@v1.0.0\texample.com/arm-only@v1.1.0\n"
	if code != 1 || out.String() != want {
		t.Fatalf("architecture control: exit %d, stdout %q, stderr %s; want 1 and %q", code, out.String(), &errs, want)
	}
	t.Logf("stdout:\n%sstderr:\n%sexit %d", &out, &errs, code)
}

func TestCompareRetainsEveryPlatformVersion(t *testing.T) {
	r := recipe{Name: "fixture", Platforms: []string{"linux/amd64", "linux/arm64"}}
	src := sources{
		goList: func(_ recipe, platform string) (string, error) {
			if platform == "linux/amd64" {
				return "example.com/arm-only v1.0.0\n", nil
			}
			return "example.com/arm-only v1.1.0\n", nil
		},
		showRepo: func([]string) (string, error) { return architectureBazel(), nil },
	}
	var out, errs bytes.Buffer
	if code := runWith(nil, &out, &errs, []recipe{r}, src); code != 1 || !strings.Contains(out.String(), "@v1.0.0") {
		t.Fatalf("later agreeing platform hid drift: exit %d, %s", code, &out)
	}
}

func TestReleaseGoUsesTheImageModuleDirectory(t *testing.T) {
	calls := stubGo(t)
	env := append(cleanEnvironment(), "RELEASE_GO_DIR=/src")
	if _, err := ownerCommand(sourceRoot(t), env, releaseGo, "build", "merge-window-image", "linux/arm64", "merge-window", "/out/binary"); err != nil {
		t.Fatal(err)
	}
	assertGoCall(t, calls()[0], []string{"-C", "/src", "build", "-trimpath", "-o", "/out/binary", "./cmd/merge-window"}, "0", "off")
}

func TestListenerListsBothCgoModesWithoutACompiler(t *testing.T) {
	if err := stubCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	root := architectureFixture(t)
	architectureWrite(t, filepath.Join(root, "packages/envoy/cmd/listener/main_cgo.go"),
		[]byte("//go:build cgo\n\npackage main\n\nimport \"C\"\n\nimport _ \""+architectureModule+"\"\n"))
	t.Setenv("CC", filepath.Join(root, "no-c-compiler"))
	t.Setenv("CXX", filepath.Join(root, "no-cxx-compiler"))
	disabled, err := ownerCommand(root,
		append(cleanEnvironment(), "GOWORK="+filepath.Join(root, "go.work"), "CGO_ENABLED=0"),
		releaseGo, "list", "listener", "linux/amd64", "-deps", "-f", listFormat)
	if err != nil {
		t.Fatal(err)
	}
	withoutCgo, err := parseList(disabled)
	if err != nil {
		t.Fatal(err)
	}
	if _, linked := withoutCgo[architectureModule]; linked {
		t.Fatal("the cgo-disabled amd64 control selected the cgo-only dependency")
	}
	out, err := ownerList(root, t.TempDir(), releaseGo, recipe{Name: "listener"}, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	modules, err := parseList(out)
	if err != nil {
		t.Fatal(err)
	}
	want := version{Path: architectureModule, Version: "v1.0.0"}
	if got := modules[architectureModule]; got != want {
		t.Fatalf("cgo-enabled dependency = %v, want %v; returned module list:\n%s", got, want, out)
	}
	t.Logf("go list -deps for linux/amd64 with CGO_ENABLED=0 and 1, CC and CXX naming absent executables:\n%s", out)
}

func TestExecutionOwnerBuildIsNativeWithoutWorkspaceModules(t *testing.T) {
	if err := stubCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	copyOwner(t, root, releaseGoSource)
	architectureWrite(t, filepath.Join(root, "go.work"),
		[]byte("go 1.22\n\nuse (\n ./packages/daemon\n ./packages/envoy\n ./packages/envoy/infra\n ./tools\n)\n"))
	for _, dir := range []string{"packages/daemon", "packages/envoy"} {
		architectureWrite(t, filepath.Join(root, dir, "go.mod"), []byte("module example.com/"+filepath.Base(dir)+"\n\ngo 1.22\n"))
	}
	t.Setenv("GOWORK", filepath.Join(root, "go.work"))
	t.Setenv("GOOS", "windows")
	t.Setenv("GOARCH", "386")
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOFLAGS", "-not-a-build-flag")
	t.Setenv("CC", filepath.Join(root, "no-c-compiler"))
	binary, err := buildReleaseOwner(root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ownerCommand(root, cleanEnvironment(), binary, "workspace-edit", filepath.Join(root, "go.work")); err != nil {
		t.Fatal(err)
	}
	out, err := ownerCommand(root,
		append(cleanEnvironment(), "GOWORK=off", "RELEASE_GO_DIR="+root),
		binary, "env", "agent-secrets-client", "darwin/arm64", "GOOS", "GOARCH", "CGO_ENABLED")
	if err != nil || out != "darwin\narm64\n0\n" {
		t.Fatalf("native owner selecting a cross target: %q, %v", out, err)
	}
}
