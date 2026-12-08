package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testInventory is what census -tests printed of the test files: its TEST lines, as sites, the
// run each READ line names, by file, and the rest of each UNREAD line, by file.
type testInventory struct {
	sites  []censusSite
	read   map[string]string
	unread map[string]string
}

// inventoryOf runs census -tests with args on root and reads its lines; it fails the test unless
// the census exits 0.
func inventoryOf(t *testing.T, root string, args ...string) testInventory {
	t.Helper()
	census, stderr, code := censusOf(append(append([]string{"-tests"}, args...), root)...)
	if code != 0 {
		t.Fatalf("census -tests %s %s exited %d, want 0:\n%s\nits standard error:\n%s", strings.Join(args, " "), root, code, census, stderr)
	}
	t.Logf("census -tests %s wrote to its standard error: %s", strings.Join(args, " "), stderr)
	lines := strings.Split(strings.TrimSuffix(census, "\n"), "\n")
	inventory := testInventory{read: map[string]string{}, unread: map[string]string{}}
	for _, site := range sitesOf(t, root, lines) {
		if site.prefix == "TEST" {
			inventory.sites = append(inventory.sites, site)
		}
	}
	for _, line := range lines {
		kind, rest, _ := strings.Cut(line, " ")
		file, rest, _ := strings.Cut(rest, " ")
		switch kind {
		case "READ":
			inventory.read[file] = rest
		case "UNREAD":
			inventory.unread[file] = rest
		}
	}
	return inventory
}

// has reports whether the inventory holds a TEST line of kind for a call of callee in function of
// file.
func (inventory testInventory) has(kind, file, function, callee string) bool {
	return slices.ContainsFunc(inventory.sites, func(s censusSite) bool {
		return s.kind == kind && s.file == file && s.function == function && s.callee == callee
	})
}

// runTags are the tags a READ line's run names after -tags.
func runTags(run string) []string {
	_, tags, ok := strings.Cut(run, "-tags ")
	if !ok {
		return nil
	}
	return strings.Split(strings.Fields(tags)[0], ",")
}

// TestTheCensusListsATestsJetStreamRequest holds census -tests to three requests of the module's
// test files, each by its file and the function that holds it, not by its line: a JetStream
// request that a pattern of nats.go's core request names misses, a core request, and a request of
// a file only a feature tag's run builds. It passes no -base-tags: go_legs.py's BASE_TAGS names
// none for packages/envoy at this tree, and a tree whose BASE_TAGS names some (#6852's testhooks)
// passes them as its CI does.
func TestTheCensusListsATestsJetStreamRequest(t *testing.T) {
	root := censusRoot(t)
	inventory := inventoryOf(t, root)
	if file, function := "internal/bus/clock_options_test.go", "TestAShortRequestWaitGivesUpAnUnansweredRequestWithNatsGosTimeout"; !inventory.has("REQ", file, function, "nats.JetStreamManager.StreamInfo") {
		t.Errorf("census -tests printed no TEST REQ line of client.JS().StreamInfo(Stream) in %s of %s", function, file)
	}
	if !slices.ContainsFunc(inventory.sites, func(s censusSite) bool { return s.kind == "REQ" && s.callee == "nats.Conn.Request" }) {
		t.Error("census -tests printed no TEST REQ line of a core nats.Conn.Request in any test file")
	}
	file, function := "natsgrant/natsgrant_jsapi_live_test.go", "edgePushConsumerOnTheAPI"
	if !inventory.has("REQ", file, function, "nats.Conn.RequestWithContext") {
		t.Errorf("census -tests printed no TEST REQ line of edgeConn.RequestWithContext in %s of %s", function, file)
	}
	if run, ok := inventory.read[file]; !ok || !slices.Contains(runTags(run), "natslive") {
		t.Errorf("census -tests read %s, a natslive file, in the run %q, want a run whose tags hold natslive", file, run)
	}
}

// buildsModule is the small module of TestTheCensusReadsEachBuildOfATestFile, by file: each test
// file makes one request, under the build line its name says, and the files under testdata, a
// nested module, _skip and .skip are no files of the module's ./... at all.
var buildsModule = map[string]string{
	"p/p.go":                  "package p\n",
	"p/feature1_test.go":      requestTest("//go:build feature1", "p", "Feature1"),
	"p/notlinux_test.go":      requestTest("//go:build !linux", "p", "NotLinux"),
	"p/notunix_test.go":       requestTest("//go:build !unix", "p", "NotUnix"),
	"p/race_test.go":          requestTest("//go:build race", "p", "Race"),
	"p/norace_test.go":        requestTest("//go:build !race", "p", "NoRace"),
	"p/linuxamd64_test.go":    requestTest("//go:build linux && amd64", "p", "LinuxAmd64"),
	"p/featurebase_test.go":   requestTest("//go:build feature1 && base1", "p", "FeatureBase"),
	"p/nobase_test.go":        requestTest("//go:build !base1", "p", "NoBase"),
	"p/twofeatures_test.go":   requestTest("//go:build feature1 && feature2", "p", "TwoFeatures"),
	"f1only/f1only.go":        "//go:build feature1\n\npackage f1only\n",
	"f1only/f1only_test.go":   requestTest("//go:build feature1", "f1only", "Feature1Only"),
	"testdata/td/td_test.go":  requestTest("", "td", "Testdata"),
	"nested/go.mod":           "module example.com/nested\n\ngo 1.27\n",
	"nested/nested_test.go":   requestTest("", "nested", "Nested"),
	"_skip/skip_test.go":      requestTest("", "skip", "Underscore"),
	".skip/skip_test.go":      requestTest("", "skip", "Dot"),
	"testdata/td/td_other.go": "package td\n",
}

// requestTest is a test file of pkg under the build line line ("" for none) that makes one
// request, in a function named for name.
func requestTest(line, pkg, name string) string {
	if line != "" {
		line += "\n\n"
	}
	return line + "package " + pkg + "\n\nimport \"github.com/nats-io/nats.go\"\n\nfunc request" + name + "(conn *nats.Conn) {\n\t_, _ = conn.Request(\"" + name + "\", nil, 0)\n}\n"
}

// TestTheCensusReadsEachBuildOfATestFile holds census -tests' runs to the build lines of a small
// module's test files (dispatch://INFRA-8447/comment/cc32878e-6002-435d-8e5e-6adad0220be2, A):
// each file a run builds is read once, by the run its constraint needs, and a file no run builds
// is listed, with its build line, as not read. Its module needs nats.go and that module's own
// dependencies, at the versions this package's module selects, with that module's go.sum, so it
// builds from the module cache this package builds from.
func TestTheCensusReadsEachBuildOfATestFile(t *testing.T) {
	censusRoot(t)
	// The small module belongs to no workspace: a GOWORK of the caller's would make go list refuse it.
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	for name, content := range buildsModule {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	modules := goIn(t, ".", "list", "-deps", "-f", "{{with .Module}}{{.Path}} {{.Version}}{{end}}", "github.com/nats-io/nats.go")
	var requires []string
	for _, module := range strings.Split(strings.TrimSpace(modules), "\n") {
		if module = strings.TrimSpace(module); module != "" && !slices.Contains(requires, module) {
			requires = append(requires, module)
		}
	}
	goMod := "module example.com/builds\n\ngo 1.27\n\nrequire (\n\t" + strings.Join(requires, "\n\t") + "\n)\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(filepath.Dir(strings.TrimSpace(goIn(t, ".", "list", "-f", "{{.Module.GoMod}}", "."))), "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.sum"), sums, 0o644); err != nil {
		t.Fatal(err)
	}

	inventory := inventoryOf(t, root, "-base-tags", "base1")
	requests := map[string]int{}
	for _, s := range inventory.sites {
		if s.kind == "REQ" {
			requests[s.file]++
		}
	}
	for _, file := range []string{
		"p/feature1_test.go", "p/notlinux_test.go", "p/notunix_test.go", "p/race_test.go", "p/norace_test.go",
		"p/linuxamd64_test.go", "p/featurebase_test.go", "p/nobase_test.go", "f1only/f1only_test.go",
	} {
		if requests[file] != 1 {
			t.Errorf("census -tests printed %d TEST REQ lines of %s, want its one request once", requests[file], file)
		}
	}
	for file, want := range map[string]func(run string) bool{
		"p/notlinux_test.go": func(run string) bool { return strings.HasPrefix(run, "darwin/arm64") },
		"p/notunix_test.go":  func(run string) bool { return strings.HasPrefix(run, "windows/amd64") },
		"p/race_test.go":     func(run string) bool { return slices.Contains(strings.Fields(run), "-race") },
		"p/nobase_test.go":   func(run string) bool { return run == "linux/amd64" },
		"p/featurebase_test.go": func(run string) bool {
			tags := runTags(run)
			return slices.Contains(tags, "feature1") && slices.Contains(tags, "base1")
		},
	} {
		if run, ok := inventory.read[file]; !ok || !want(run) {
			t.Errorf("census -tests read %s in the run %q (read: %t), which is not the run its build line needs", file, run, ok)
		}
	}
	if file, want := "p/twofeatures_test.go", "//go:build feature1 && feature2"; !strings.HasPrefix(inventory.unread[file], want) {
		t.Errorf("census -tests printed %s as %q, want UNREAD with its build line %q", file, inventory.unread[file], want)
	}
	for _, file := range []string{"testdata/td/td_test.go", "nested/nested_test.go", "_skip/skip_test.go", ".skip/skip_test.go"} {
		_, read := inventory.read[file]
		_, unread := inventory.unread[file]
		if read || unread || requests[file] > 0 {
			t.Errorf("census -tests listed %s, which go's ./... does not reach (READ %t, UNREAD %t, %d TEST REQ lines)", file, read, unread, requests[file])
		}
	}
	t.Logf("READ: %v", inventory.read)
	t.Logf("UNREAD: %v", inventory.unread)
}

// goIn runs go with args in dir and returns its output; it fails the test unless go exits 0.
func goIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("go", args...)
	command.Dir = dir
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go %s in %s: %v\n%s", strings.Join(args, " "), dir, err, stderr.String())
		}
		t.Fatalf("go %s in %s: %v", strings.Join(args, " "), dir, err)
	}
	return string(output)
}
