package pins

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// BuildArg is one build argument of the worker image.
type BuildArg struct {
	Name  string
	Value string
}

// String is the argument as docker buildx takes it, which is the line `bazel-pins build-args`
// prints.
func (a BuildArg) String() string {
	return "--build-arg " + a.Name + "=" + a.Value
}

// Inputs are the texts BuildArgs reads, each the file of the tree it names.
type Inputs struct {
	// CITools is .github/ci-tools.yaml.
	CITools string
	// GoWork is go.work, whose `go` line is the Go every module builds with.
	GoWork string
	// ModuleLock is MODULE.bazel.lock, whose go_sdk entry holds the SHA-256 of each archive of
	// that Go release.
	ModuleLock []byte
	// BunVersion is .bun-version.
	BunVersion string
}

// ReadInputs reads the inputs of BuildArgs from the tree at root.
func ReadInputs(root string) (Inputs, error) {
	read := func(path string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, path))
	}
	var in Inputs
	for _, file := range []struct {
		path string
		set  func([]byte)
	}{
		{CIToolsPath, func(b []byte) { in.CITools = string(b) }},
		{GoWorkPath, func(b []byte) { in.GoWork = string(b) }},
		{ModuleLockPath, func(b []byte) { in.ModuleLock = b }},
		{BunVersionPath, func(b []byte) { in.BunVersion = string(b) }},
	} {
		data, err := read(file.path)
		if err != nil {
			return Inputs{}, err
		}
		file.set(data)
	}
	return in, nil
}

var (
	// A value goes into a `--build-arg NAME=value` word unquoted, so it holds none of a shell's
	// separators or patterns.
	plainValue = regexp.MustCompile(`^[A-Za-z0-9._+~@:/-]+$`)
	hexDigest  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	goLine     = regexp.MustCompile(`(?m)^go[ \t]+(\S+)[ \t]*$`)
	goRelease  = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	// The address GitHub serves a release asset at: the owner, the repository and the tag.
	releaseAsset = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)/releases/download/([^/]+)/[^/]+$`)
)

// ValidSHA256 reports whether digest is exactly 64 lower-case hexadecimal characters.
func ValidSHA256(digest string) bool {
	return hexDigest.MatchString(digest)
}

// goSDKFact is the key of rules_go's go_sdk extension among MODULE.bazel.lock's facts.
const goSDKFact = "@@rules_go+//go:extensions.bzl%go_sdk"

// BuildArgs returns the worker image's build arguments, in the order the Dockerfile declares
// them, each read from the one place its pin lives:
//
//   - BUN_VERSION: .bun-version.
//   - MISE_VERSION and MISE_SHA256: the mise row's version, with the `v` of the release tag the
//     Dockerfile's address takes, and its digest.
//   - JJ_TOOL and JJ_SHA256: github:<owner>/<repo>@<version> of the jj row (githubTool says which
//     address names the repository) and its primary_digest, the archive's.
//   - GH_TOOL and GH_SHA256: gh@<version> of the gh row, and its digest.
//   - GH_STACK_TOOL and GH_STACK_SHA256: github:<owner>/<repo>@<version> of the gh-stack row, and
//     its digest.
//   - OMP_TOOL and OMP_SHA256: github:<owner>/<repo>@<version> of the omp row, and its digest.
//   - BAZELISK_VERSION, BAZELISK_SHA256, BAZEL_VERSION and BAZEL_SHA256: the bazelisk and bazel
//     rows.
//   - LEAK_CHECK_TAG: the leak-check row's version.
//   - GO_VERSION and GO_SHA256: go.work's `go` line, and the SHA-256 of that release's
//     linux-amd64 archive in MODULE.bazel.lock, the archive Bazel's Go SDK is.
//   - UV_VERSION and UV_SHA256: the uv row's version and primary_digest, the archive's.
//   - NODE_VERSION and NODE_SHA256: the node row.
//   - PGDG_KEY_SHA256: the pgdg-key row's digest.
//   - TAR_VERSION, TAR_ORIG_SHA256 and TAR_DEBIAN_SHA256: the tar row's version, digest and
//     debian_digest.
func BuildArgs(in Inputs) ([]BuildArg, error) {
	r := reader{rows: ParseRows(in.CITools)}
	goVersion, goSHA256, err := goPin(in.GoWork, in.ModuleLock)
	if err != nil {
		return nil, err
	}
	bun := strings.TrimSpace(in.BunVersion)
	if bun == "" {
		return nil, fmt.Errorf("%s is empty, and it pins the Bun the image builds with", BunVersionPath)
	}
	args := []BuildArg{
		{"BUN_VERSION", bun},
		{"MISE_VERSION", "v" + r.field("mise", "version")},
		{"MISE_SHA256", r.digest("mise", "digest")},
		{"JJ_TOOL", r.githubTool("jj")},
		{"GH_TOOL", "gh@" + r.field("gh", "version")},
		{"GH_STACK_TOOL", r.githubTool("gh-stack")},
		{"OMP_TOOL", r.githubTool("omp")},
		{"OMP_SHA256", r.digest("omp", "digest")},
		{"JJ_SHA256", r.digest("jj", "primary_digest")},
		{"GH_SHA256", r.digest("gh", "digest")},
		{"GH_STACK_SHA256", r.digest("gh-stack", "digest")},
		{"BAZELISK_VERSION", r.field("bazelisk", "version")},
		{"BAZELISK_SHA256", r.digest("bazelisk", "digest")},
		{"BAZEL_VERSION", r.field("bazel", "version")},
		{"BAZEL_SHA256", r.digest("bazel", "digest")},
		{"LEAK_CHECK_TAG", r.field("leak-check", "version")},
		{"GO_VERSION", goVersion},
		{"GO_SHA256", goSHA256},
		{"UV_VERSION", r.field("uv", "version")},
		{"UV_SHA256", r.digest("uv", "primary_digest")},
		{"NODE_VERSION", r.field("node", "version")},
		{"NODE_SHA256", r.digest("node", "digest")},
		{"PGDG_KEY_SHA256", r.digest("pgdg-key", "digest")},
		{"TAR_VERSION", r.field("tar", "version")},
		{"TAR_ORIG_SHA256", r.digest("tar", "digest")},
		{"TAR_DEBIAN_SHA256", r.digest("tar", "debian_digest")},
	}
	if r.err != nil {
		return nil, r.err
	}
	for _, arg := range args {
		if !plainValue.MatchString(arg.Value) {
			return nil, fmt.Errorf("the build argument %s would be %q, which is not one word of [A-Za-z0-9._+~@:/-]", arg.Name, arg.Value)
		}
	}
	return args, nil
}

// reader reads the fields BuildArgs takes, keeping the first problem.
type reader struct {
	rows []Row
	err  error
}

func (r *reader) fail(format string, args ...any) string {
	if r.err == nil {
		r.err = fmt.Errorf(format, args...)
	}
	return ""
}

func (r *reader) field(row, field string) string {
	found, ok := RowNamed(r.rows, row)
	if !ok {
		return r.fail("%s holds no %s row, which the worker image's build takes its pin from", CIToolsPath, row)
	}
	value := found.Fields[field]
	if value == "" {
		return r.fail("%s:%d: the %s row carries no %s, which the worker image's build takes", CIToolsPath, found.Line, row, field)
	}
	return value
}

func (r *reader) digest(row, field string) string {
	value := r.field(row, field)
	if value != "" && !ValidSHA256(value) {
		return r.fail("%s: the %s row's %s is %q, which is not 64 lower-case hex characters", CIToolsPath, row, field, value)
	}
	return value
}

// githubAddressFields are the fields of a row that githubTool reads a release asset's address
// from, in the order it reads them.
var githubAddressFields = []string{"primary", "mirror_from", "url"}

// githubTool is a row's github:<owner>/<repo>@<version> pin, the shape the Dockerfile's tools
// stage reads its pins in, as mise's github backend does: the repository of the first of the row's
// primary, mirror_from and url that is a GitHub release-asset address, at the row's version. That
// address's tag must be `v` and the version. ci_tools_github_pin of .github/scripts/ci-tools.sh
// reads a row by this same rule, through YAML; rule 6 of rules/conftest/ci-tools/ci_tools.rego, the
// manifest gate's line reader, refuses a row value that YAML reads as other text than ParseRows
// does, so the two name one build.
func (r *reader) githubTool(row string) string {
	version := r.field(row, "version")
	if version == "" {
		return ""
	}
	found, _ := RowNamed(r.rows, row)
	for _, field := range githubAddressFields {
		match := releaseAsset.FindStringSubmatch(found.Fields[field])
		if match == nil {
			continue
		}
		if match[3] != "v"+version {
			return r.fail("%s:%d: the %s row's %s names the tag %s, and the row's version is %s, whose tag is v%s", CIToolsPath, found.Line, row, field, match[3], version, version)
		}
		return "github:" + match[1] + "/" + match[2] + "@" + version
	}
	return r.fail("%s:%d: the %s row names no GitHub release asset in its primary, mirror_from or url, so it has no github:<owner>/<repo>@<version> pin", CIToolsPath, found.Line, row)
}

// goPin reads go.work's Go release and the SHA-256 of its linux-amd64 archive from the lock.
func goPin(goWork string, lock []byte) (version, sha256 string, err error) {
	match := goLine.FindStringSubmatch(goWork)
	if match == nil || !goRelease.MatchString(match[1]) {
		return "", "", fmt.Errorf("%s has no `go X.Y.Z` line, which names the Go every module and the worker image build with", GoWorkPath)
	}
	version = match[1]
	var document struct {
		Facts map[string]json.RawMessage `json:"facts"`
	}
	if err := json.Unmarshal(lock, &document); err != nil {
		return "", "", fmt.Errorf("%s is not the JSON Bazel writes: %v", ModuleLockPath, err)
	}
	var sdks map[string]map[string][]string
	if fact, ok := document.Facts[goSDKFact]; ok {
		if err := json.Unmarshal(fact, &sdks); err != nil {
			return "", "", fmt.Errorf("%s: the %s fact is not a map of releases to archives: %v", ModuleLockPath, goSDKFact, err)
		}
	}
	archive := sdks[version]["linux_amd64"]
	want := "go" + version + ".linux-amd64.tar.gz"
	if len(archive) != 2 || archive[0] != want {
		return "", "", fmt.Errorf("%s holds no linux_amd64 archive %s under %s %s, the Go release %s names: a Bazel command run after %s moved writes it there", ModuleLockPath, want, goSDKFact, version, GoWorkPath, GoWorkPath)
	}
	if !ValidSHA256(archive[1]) {
		return "", "", fmt.Errorf("%s: the SHA-256 of %s is %q, which is not 64 lower-case hex characters", ModuleLockPath, want, archive[1])
	}
	return version, archive[1], nil
}
