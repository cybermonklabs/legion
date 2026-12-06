package pins

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// root is the repository's root, from this package's directory: go test runs a test there, and
// Bazel runs it in the same directory of its runfiles tree, which holds the files the go_test's
// data names.
const root = "../../.."

func readTree(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// No ARG of the worker image's Dockerfile defaults a pin of a tool whose pin lives in a row of
// .github/ci-tools.yaml or in MODULE.bazel, but the ARGs of OutsideReadArgs. Each such ARG takes
// its value from the build, which reads it from that place (`bazel-pins build-args`), so a pin
// moves in one place.
func TestNoWorkerArgHoldsAPinOfARow(t *testing.T) {
	var lines []string
	for _, finding := range Inventory(readTree(t, DockerfilePath), readTree(t, CIToolsPath), readTree(t, ModulePath)) {
		if !slices.Contains(OutsideReadArgs, finding.Arg.Name) {
			lines = append(lines, finding.String())
		}
	}
	if len(lines) > 0 {
		t.Errorf("%d ARG defaults of %s hold a pin that a pin source holds; drop each default, and pass the value with bazel-pins build-args:\n%s",
			len(lines), DockerfilePath, strings.Join(lines, "\n"))
	}
}

// Each ARG of OutsideReadArgs keeps a default above the Dockerfile's first FROM, and that default
// is the value `bazel-pins build-args` passes for it: a bump of its row that leaves the default at
// the old value fails here, naming the row.
func TestOutsideReadDefaultsAreTheirBuildArgs(t *testing.T) {
	in, err := ReadInputs(root)
	if err != nil {
		t.Fatal(err)
	}
	args, err := BuildArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	passed := map[string]string{}
	for _, arg := range args {
		passed[arg.Name] = arg.Value
	}
	declared := map[string]Arg{}
	for _, arg := range DockerfileArgs(readTree(t, DockerfilePath)) {
		if arg.Global {
			declared[arg.Name] = arg
		}
	}
	rows := ParseRows(in.CITools)
	module := readTree(t, ModulePath)
	for _, name := range OutsideReadArgs {
		_, source, _ := pinSource(name, rows, module)
		value, ok := passed[name]
		if !ok {
			t.Errorf("bazel-pins build-args passes no %s, which readers outside this repository parse out of %s", name, DockerfilePath)
			continue
		}
		arg, ok := declared[name]
		switch {
		case !ok:
			t.Errorf("%s declares no ARG %s above its first FROM, which readers outside this repository parse: declare it with the default %s, from %s",
				DockerfilePath, name, value, source)
		case !arg.HasDefault || arg.Default != value:
			t.Errorf("%s:%d: ARG %s defaults to %q, and bazel-pins build-args passes %s=%s from %s: write that value as the default, which readers outside this repository parse",
				DockerfilePath, arg.Line, name, arg.Default, name, value, source)
		}
	}
}

// browserDockerfilePath is the browser image's Dockerfile, from the repository's root.
const browserDockerfilePath = ".github/docker/browser.Dockerfile"

// The browser image checks the apt.postgresql.org key the worker image checks, against the
// default of its own ARG PGDG_KEY_SHA256, and that default is the pgdg-key row's digest. It is no
// build argument: .github/workflows/browser-image.yaml builds and pushes only when the hash of
// the recipe (.github/scripts/ci_images.py's recipe_sha256: the Dockerfile, its context directory
// and the workflow) moves, so a value passed in from the row would leave that hash, and the image
// the row's consumers pin, as they were.
func TestBrowserImageKeyIsThePgdgKeyRow(t *testing.T) {
	row, ok := rowNamed(ParseRows(readTree(t, CIToolsPath)), "pgdg-key")
	if !ok || row.Fields["digest"] == "" {
		t.Fatalf("%s holds no pgdg-key row with a digest", CIToolsPath)
	}
	var found []Arg
	for _, arg := range DockerfileArgs(readTree(t, browserDockerfilePath)) {
		if arg.Name == "PGDG_KEY_SHA256" {
			found = append(found, arg)
		}
	}
	if len(found) != 1 || found[0].Default != row.Fields["digest"] {
		t.Errorf("%s declares ARG PGDG_KEY_SHA256 as %+v, and the pgdg-key row of %s (line %d) holds the digest %s: write that digest as the one ARG's default",
			browserDockerfilePath, found, CIToolsPath, row.Line, row.Fields["digest"])
	}
}

// The inventory reads a tool from an ARG's name, and a row or MODULE.bazel names it.
func TestInventoryNamesTheToolOfEachArg(t *testing.T) {
	dockerfile := strings.Join([]string{
		"ARG GH_STACK_SHA256=1",
		"ARG GH_TOOL=gh@1",
		"ARG TAR_ORIG_SHA256=2",
		"ARG BUN_VERSION=1.0.0",
		"ARG GO_VERSION=1.0.0",
		"ARG GOPLS_VERSION=0.1.0",
		"ARG YQ_VERSION=4.0.0",
		"ARG LEAK_CHECK_TAG",
		"FROM scratch AS stage",
		"ARG GH_TOOL",
		"ARG JJ_TOOL=github:o/jj@1",
	}, "\n")
	rows := strings.Join([]string{
		"tools:",
		"  - name: jj-aarch64",
		"    version: 1",
		"pins:",
		"  - name: gh-stack",
		"  - name: tar",
		"  - name: bun-linux-x64",
		"  - name: leak-check",
	}, "\n")
	module := `go_sdk.from_file(go_work = "//:go.work")`
	got := map[string]string{}
	for _, finding := range Inventory(dockerfile, rows, module) {
		got[finding.Arg.Name] = finding.Tool
	}
	want := map[string]string{
		"GH_STACK_SHA256": "gh-stack",
		// No gh row: the gh-stack row starts with gh-, which is a name the gh row would hold too.
		"GH_TOOL":         "gh",
		"TAR_ORIG_SHA256": "tar",
		"BUN_VERSION":     "bun",
		"GO_VERSION":      "go",
		"JJ_TOOL":         "jj",
	}
	if len(got) != len(want) {
		t.Errorf("Inventory found %v, want %v", got, want)
	}
	for name, tool := range want {
		if got[name] != tool {
			t.Errorf("ARG %s: tool %q, want %q", name, got[name], tool)
		}
	}
	if findings := Inventory(dockerfile, rows, ""); len(findings) != len(want)-1 {
		t.Errorf("without MODULE.bazel's go_sdk, Inventory found %d ARGs, want %d (GO_VERSION is then no row's): %v", len(findings), len(want)-1, findings)
	}
}

func TestDockerfileArgs(t *testing.T) {
	args := DockerfileArgs("ARG A=1\nARG B\n# ARG C=3\nFROM x AS y\n  ARG A\nARG D=\"q\" \n")
	want := []Arg{
		{Name: "A", Default: "1", HasDefault: true, Line: 1, Global: true},
		{Name: "B", Line: 2, Global: true},
		{Name: "A", Line: 5},
		{Name: "D", Default: `"q"`, HasDefault: true, Line: 6},
	}
	if len(args) != len(want) {
		t.Fatalf("DockerfileArgs = %+v, want %+v", args, want)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Errorf("arg %d = %+v, want %+v", i, args[i], want[i])
		}
	}
}
