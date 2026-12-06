package pins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fixtureLock is a MODULE.bazel.lock whose go_sdk fact holds the release fixtureGoWork names.
const fixtureLock = `{
  "lockFileVersion": 26,
  "facts": {
    "@@rules_go+//go:extensions.bzl%go_sdk": {
      "1.27.3": {
        "linux_amd64": ["go1.27.3.linux-amd64.tar.gz", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"],
        "linux_arm64": ["go1.27.3.linux-arm64.tar.gz", "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"]
      }
    }
  }
}`

const fixtureGoWork = "go 1.27.3\n\nuse (\n\t./tools\n)\n"

func fixtureInputs(t *testing.T) Inputs {
	t.Helper()
	rows, err := os.ReadFile(filepath.Join("testdata", "rows.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return Inputs{CITools: string(rows), GoWork: fixtureGoWork, ModuleLock: []byte(fixtureLock), BunVersion: "1.4.4\n"}
}

// The worker image's build arguments, each from its pin's one place: the rows of
// testdata/rows.yaml (the fixture TestRowsGolden reads), go.work's go line with the lock's Go SDK
// archive, and .bun-version.
func TestBuildArgsFromRows(t *testing.T) {
	args, err := BuildArgs(fixtureInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--build-arg BUN_VERSION=1.4.4",
		"--build-arg MISE_VERSION=v2026.1.2",
		"--build-arg MISE_SHA256=1111111111111111111111111111111111111111111111111111111111111111",
		"--build-arg JJ_TOOL=github:example/jj@0.1.0-fork.1",
		"--build-arg GH_TOOL=gh@2.0.0",
		"--build-arg GH_STACK_TOOL=github:github/gh-stack@0.1.0",
		"--build-arg OMP_TOOL=github:example/oh-my-pi@1.2.3-fork.4",
		"--build-arg OMP_SHA256=4444444444444444444444444444444444444444444444444444444444444444",
		"--build-arg JJ_SHA256=3333333333333333333333333333333333333333333333333333333333333333",
		"--build-arg GH_SHA256=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"--build-arg GH_STACK_SHA256=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"--build-arg BAZELISK_VERSION=1.0.0",
		"--build-arg BAZELISK_SHA256=7777777777777777777777777777777777777777777777777777777777777777",
		"--build-arg BAZEL_VERSION=8.0.0",
		"--build-arg BAZEL_SHA256=8888888888888888888888888888888888888888888888888888888888888888",
		"--build-arg LEAK_CHECK_TAG=leak-check-v1",
		"--build-arg GO_VERSION=1.27.3",
		"--build-arg GO_SHA256=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"--build-arg UV_VERSION=0.1.0",
		"--build-arg UV_SHA256=6666666666666666666666666666666666666666666666666666666666666666",
		"--build-arg NODE_VERSION=24.0.0",
		"--build-arg NODE_SHA256=cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		"--build-arg PGDG_KEY_SHA256=dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
		"--build-arg TAR_VERSION=1.35+dfsg-1",
		"--build-arg TAR_ORIG_SHA256=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		"--build-arg TAR_DEBIAN_SHA256=ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
	}
	got := make([]string, len(args))
	for i, arg := range args {
		got[i] = arg.String()
	}
	if !slices.Equal(got, want) {
		t.Errorf("BuildArgs =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A pin BuildArgs cannot read refuses the build arguments by the row, the field or the file.
func TestBuildArgsRefusesAPinItCannotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Inputs)
		want string
	}{
		"no row": {func(in *Inputs) {
			in.CITools = strings.Replace(in.CITools, "  - name: leak-check\n", "  - name: leak-check-old\n", 1)
		}, "holds no leak-check row"},
		"no field": {func(in *Inputs) {
			in.CITools = strings.Replace(in.CITools, "    debian_digest: ", "    debian_digests: ", 1)
		}, "the tar row carries no debian_digest"},
		"a digest of another shape": {func(in *Inputs) {
			in.CITools = strings.Replace(in.CITools, "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd", "sha256:dd", 1)
		}, `the pgdg-key row's digest is "sha256:dd"`},
		"a release address of another tag": {func(in *Inputs) {
			in.CITools = strings.Replace(in.CITools, "download/v1.2.3-fork.4/", "download/v1.2.3-fork.3/", 1)
		}, "names the tag v1.2.3-fork.3, and the row's version is 1.2.3-fork.4"},
		"a first release address of another tag": {func(in *Inputs) {
			in.CITools = strings.Replace(in.CITools, "    primary: \"\"\n    primary_digest: 3333", "    primary: https://github.com/example/jj/releases/download/v0.1.0-fork.0/jj.tar.gz\n    primary_digest: 3333", 1)
		}, "the jj row's primary names the tag v0.1.0-fork.0, and the row's version is 0.1.0-fork.1"},
		"no address that is a release asset": {func(in *Inputs) {
			in.CITools = strings.Replace(in.CITools, "https://github.com/github/gh-stack/releases/download/v0.1.0/linux-amd64", "https://example.com/gh-stack", 1)
		}, "the gh-stack row names no GitHub release asset in its primary, mirror_from or url"},
		"a value of two words": {func(in *Inputs) {
			in.CITools = strings.Replace(in.CITools, "version: leak-check-v1", "version: leak check", 1)
		}, `LEAK_CHECK_TAG would be "leak check"`},
		"no go line": {func(in *Inputs) {
			in.GoWork = "use ./tools\n"
		}, "go.work has no `go X.Y.Z` line"},
		"a lock without that release": {func(in *Inputs) {
			in.GoWork = "go 1.27.4\n"
		}, "holds no linux_amd64 archive go1.27.4.linux-amd64.tar.gz"},
		"no bun version": {func(in *Inputs) {
			in.BunVersion = "\n"
		}, ".bun-version is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			in := fixtureInputs(t)
			tc.edit(&in)
			args, err := BuildArgs(in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("BuildArgs = %v, %v; want an error holding %q", args, err, tc.want)
			}
		})
	}
}

// A github:<owner>/<repo>@<version> pin is read from the first GitHub release-asset address among
// the row's primary, mirror_from and url, in that order, which is the rule ci_tools_github_pin of
// .github/scripts/ci-tools.sh reads it by: a jj row whose primary names a fork's asset builds that
// fork, as .github/actions/install-jj installs it, whatever its mirror_from names.
func TestBuildArgsReadAGithubPinFromTheFirstReleaseAsset(t *testing.T) {
	in := fixtureInputs(t)
	in.CITools = strings.Replace(in.CITools, "    primary: \"\"\n    primary_digest: 3333", "    primary: https://github.com/fork/jj/releases/download/v0.1.0-fork.1/jj.tar.gz\n    primary_digest: 3333", 1)
	args, err := BuildArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range args {
		if arg.Name == "JJ_TOOL" && arg.Value != "github:fork/jj@0.1.0-fork.1" {
			t.Errorf("JJ_TOOL = %s, want github:fork/jj@0.1.0-fork.1, the repository of the row's primary", arg.Value)
		}
	}
}

// The tree's own pins make the build arguments, one for each ARG of worker.Dockerfile that comes
// before its first FROM and has no default or is one of OutsideReadArgs, and for no other name:
// every build that passes them sets each pin the image shares with CI, and none the Dockerfile
// does not declare.
func TestBuildArgsOfTheTreeAreTheDockerfilesPins(t *testing.T) {
	in, err := ReadInputs(root)
	if err != nil {
		t.Fatal(err)
	}
	args, err := BuildArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	var passed []string
	for _, arg := range args {
		passed = append(passed, arg.Name)
	}
	var declared []string
	for _, arg := range DockerfileArgs(readTree(t, DockerfilePath)) {
		if arg.Global && (!arg.HasDefault || slices.Contains(OutsideReadArgs, arg.Name)) {
			declared = append(declared, arg.Name)
		}
	}
	slices.Sort(passed)
	slices.Sort(declared)
	if !slices.Equal(passed, declared) {
		t.Errorf("bazel-pins build-args passes %v, and %s declares %v above its first FROM with no default or as one of %v", passed, DockerfilePath, declared, OutsideReadArgs)
	}
}

// The worker image's Claude Code pin, packages/daemon/docker/claude-code, is written from the
// claude-code row: its package.json pins the row's version exactly, and its lock records that
// version with the row's integrity. A bump of the row runs `npm install --package-lock-only
// --ignore-scripts` there, and a lock left at the old release fails here.
func TestClaudeCodePinIsWrittenFromTheRow(t *testing.T) {
	found, ok := rowNamed(ParseRows(readTree(t, CIToolsPath)), "claude-code")
	row := found.Fields
	if !ok || row["version"] == "" || row["integrity"] == "" {
		t.Fatalf("%s holds no claude-code row with a version and an integrity: %v", CIToolsPath, row)
	}
	const pin = "packages/daemon/docker/claude-code"
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal([]byte(readTree(t, pin+"/package.json")), &manifest); err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Packages map[string]struct {
			Version   string `json:"version"`
			Resolved  string `json:"resolved"`
			Integrity string `json:"integrity"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(readTree(t, pin+"/package-lock.json")), &lock); err != nil {
		t.Fatal(err)
	}
	const name = "@anthropic-ai/claude-code"
	if got := manifest.Dependencies[name]; got != row["version"] {
		t.Errorf("%s/package.json pins %s at %q, and the claude-code row's version is %s", pin, name, got, row["version"])
	}
	locked := lock.Packages["node_modules/"+name]
	if locked.Version != row["version"] || locked.Integrity != row["integrity"] || locked.Resolved != row["url"] {
		t.Errorf("%s/package-lock.json locks %s at %s (%s, %s), and the claude-code row holds %s (%s, %s)",
			pin, name, locked.Version, locked.Resolved, locked.Integrity, row["version"], row["url"], row["integrity"])
	}
}

// ompPinPath is the file that repeats the omp row's pin, from the repository's root.
const ompPinPath = ".omp-pin"

// .omp-pin repeats the omp row of .github/ci-tools.yaml for the readers of the Oh My Pi pin outside
// this repository (the deployment repository's pin checks, its pin bump and two of its scripts),
// which read the file at a Legion commit, until they read the row; no reader in this repository
// reads it. Its one line is the pin the worker image's OMP_TOOL is, the row's
// github:<owner>/<repo>@<version> as githubTool reads it, so a bump of the row that leaves the file
// at the old build fails here.
func TestOmpPinFileNamesTheOmpRow(t *testing.T) {
	r := reader{rows: ParseRows(readTree(t, CIToolsPath))}
	pin := r.githubTool("omp")
	if r.err != nil {
		t.Fatal(r.err)
	}
	if got := readTree(t, ompPinPath); got != pin+"\n" {
		t.Errorf("%s holds %q, and the omp row of %s pins %s: write github:<owner>/oh-my-pi@<version> from the row (the owner of its primary address, and its version) as the file's one line:\n%s",
			ompPinPath, got, CIToolsPath, pin, pin)
	}
}
