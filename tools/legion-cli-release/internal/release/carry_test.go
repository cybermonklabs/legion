package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type fakeRunner func(dir string, env []string, name string, args ...string) ([]byte, error)

func (r fakeRunner) Run(_ context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	return r(dir, env, name, args...)
}

func runCommand(t *testing.T, repo string, runner Runner, status int, message string, args ...string) string {
	t.Helper()
	if runner == nil {
		runner = fakeRunner(func(_ string, _ []string, name string, args ...string) ([]byte, error) {
			t.Fatalf("unexpected process %s %q", name, args)
			return nil, nil
		})
	}
	var out, stderr bytes.Buffer
	code := Execute(t.Context(), append([]string{"--repo", repo}, args...), &out, &stderr, runner)
	if code != status || !strings.Contains(stderr.String(), message) || (status == 0 && stderr.Len() != 0) {
		t.Fatalf("%s: exit %d, stderr %q, stdout %q; want exit %d and stderr containing %q", args[0], code, stderr.String(), out.String(), status, message)
	}
	return out.String()
}

const alpha = `{"package":"packages/first/cmd/alpha","stamp":"main.version","plugins":["pi-envoy","claude-envoy"],"image":true,"floating":false}`
const beta = `{"package":"packages/second/cmd/beta","stamp":"main.version","plugins":["claude-envoy","codex-envoy"],"image":false,"floating":true}`
const fourTargets = `{"linux/amd64":"a","linux/arm64":"b","darwin/amd64":"c","darwin/arm64":"d"}`
const fixtureLauncher = "#!/usr/bin/env bun\nconsole.log('launcher')\n"

func fixtureRepo(t *testing.T, binaries string) string {
	t.Helper()
	repo := t.TempDir()
	put(t, filepath.Join(repo, "packages/legion-cli/launcher.js"), fixtureLauncher)
	putList(t, repo, binaries, fourTargets)
	return repo
}

func putList(t *testing.T, repo, binaries, targets string) {
	t.Helper()
	put(t, filepath.Join(repo, ".github/legion-cli.json"), `{"binaries":`+binaries+`,"targets":`+targets+`}`)
}

func put(t *testing.T, name, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, name string) string {
	t.Helper()
	contents, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

func absent(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s: expected no file, got %v", name, err)
	}
}

func same(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func sameJSON(t *testing.T, got, want string) {
	t.Helper()
	var actual, expected any
	if err := json.Unmarshal([]byte(got), &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	same(t, actual, expected)
}

func fixtureSums() string {
	return strings.Repeat("a", 64) + "  legion-cli-linux-amd64.tar.gz\n" +
		strings.Repeat("b", 64) + "  legion-cli-linux-arm64.tar.gz\n" +
		strings.Repeat("c", 64) + "  legion-cli-darwin-amd64.tar.gz\n" +
		strings.Repeat("d", 64) + " *legion-cli-darwin-arm64.tar.gz\n" +
		strings.Repeat("e", 64) + "  sjawhar-legion-cli-linux-x64-1.2.3.tgz\n"
}

func TestCarrySkipsUnlisted(t *testing.T) {
	for _, fixture := range []string{`{}`, `{"alpha":` + alpha + `,"beta":` + beta + `}`} {
		repo, dir := fixtureRepo(t, fixture), t.TempDir()
		manifest := filepath.Join(dir, "package.json")
		put(t, manifest, "{\"name\":\"untouched\"}\n")
		runCommand(t, repo, nil, 0, "", "carry", "absent", dir, "--version", "1.2.3")
		same(t, get(t, manifest), "{\"name\":\"untouched\"}\n")
		absent(t, filepath.Join(dir, "bin"))
	}
}

func TestCarryLaunchersAndHeldTag(t *testing.T) {
	for _, tc := range []struct {
		name, binaries, plugin, tag string
		names                       []string
	}{
		{"held", `{"alpha":` + alpha + `}`, "pi-envoy", `,"tag":"held"`, []string{"alpha"}},
		{"mixed", `{"alpha":` + alpha + `,"beta":` + beta + `}`, "claude-envoy", `,"tag":"held"`, []string{"alpha", "beta"}},
		{"floating", `{"beta":` + beta + `}`, "codex-envoy", "", []string{"beta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir := fixtureRepo(t, tc.binaries), t.TempDir()
			manifest := filepath.Join(dir, "package.json")
			put(t, manifest, `{"files":["bin/**"],"bin":{"dispatch":"bin/dispatch"},"publishConfig":{"access":"public"}}`)
			runCommand(t, repo, nil, 0, "", "carry", tc.plugin, dir)
			bin, files := `{"dispatch":"bin/dispatch"`, `["bin/**"`
			for _, name := range tc.names {
				file := filepath.Join(dir, "bin", name)
				info, err := os.Lstat(file)
				if err != nil {
					t.Fatal(err)
				}
				same(t, info.Mode(), fs.FileMode(0o755))
				same(t, get(t, file), fixtureLauncher)
				bin += fmt.Sprintf(`,%q:%q`, name, "bin/"+name)
				files += fmt.Sprintf(`,%q`, "bin/"+name)
			}
			entries, err := os.ReadDir(filepath.Join(dir, "bin"))
			if err != nil {
				t.Fatal(err)
			}
			same(t, len(entries), len(tc.names))
			sameJSON(t, get(t, manifest), `{"files":`+files+`],"bin":`+bin+`},"publishConfig":{"access":"public"`+tc.tag+`}}`)
		})
	}
}

const pins = `"@sjawhar/legion-cli-linux-x64":"1.2.3","@sjawhar/legion-cli-linux-arm64":"1.2.3","@sjawhar/legion-cli-darwin-x64":"1.2.3","@sjawhar/legion-cli-darwin-arm64":"1.2.3"`

func TestCarryPinsAndStamp(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "example/fixture")
	for _, tc := range []struct{ name, files, wantFiles string }{
		{"without sums", `["bin"]`, `["bin","bin/alpha","bin/beta","bin/legion-cli.json"]`},
		{"glob of every file", `["./bin/**"]`, `["./bin/**","bin/alpha","bin/beta","bin/legion-cli.json"]`},
		{"glob of directories packs no file", `["./bin/**/"]`, `["./bin/**/","bin/alpha","bin/beta","bin/legion-cli.json"]`},
		{"listed entries stay as they are", `["dist","bin/alpha","bin/legion-cli.json"]`, `["dist","bin/alpha","bin/legion-cli.json","bin/beta"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir := fixtureRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`), t.TempDir()
			manifest := filepath.Join(dir, "package.json")
			put(t, manifest, `{"name":"@sjawhar/sample","version":"9.9.9","files":`+tc.files+`,"optionalDependencies":{"other":"4.5.6","@sjawhar/legion-cli-win32-x64":"0.9.0"}}`)
			args := []string{"carry", "claude-envoy", dir, "--version", "1.2.3"}
			assets := `{}`
			if tc.name != "without sums" {
				sums := filepath.Join(t.TempDir(), "SHA256SUMS")
				put(t, sums, fixtureSums())
				args = append(args, "--sums", sums)
				base := "https://github.com/example/fixture/releases/download/legion-cli-v1.2.3/"
				assets = fmt.Sprintf(`{"linux-x64":{"url":%q,"sha256":%q},"linux-arm64":{"url":%q,"sha256":%q},"darwin-x64":{"url":%q,"sha256":%q},"darwin-arm64":{"url":%q,"sha256":%q}}`,
					base+"legion-cli-linux-amd64.tar.gz", strings.Repeat("a", 64), base+"legion-cli-linux-arm64.tar.gz", strings.Repeat("b", 64),
					base+"legion-cli-darwin-amd64.tar.gz", strings.Repeat("c", 64), base+"legion-cli-darwin-arm64.tar.gz", strings.Repeat("d", 64))
			}
			runCommand(t, repo, nil, 0, "", args...)
			same(t, get(t, filepath.Join(dir, "bin/alpha")), fixtureLauncher)
			same(t, get(t, filepath.Join(dir, "bin/beta")), fixtureLauncher)
			sameJSON(t, get(t, manifest), `{"name":"@sjawhar/sample","version":"9.9.9","files":`+tc.wantFiles+`,"optionalDependencies":{"other":"4.5.6",`+pins+`},"publishConfig":{"tag":"held"}}`)
			sameJSON(t, get(t, filepath.Join(dir, "bin/legion-cli.json")), `{"version":"1.2.3","assets":`+assets+`}`)
			destination := t.TempDir()
			if _, err := (processRunner{os.Stderr}).Run(t.Context(), dir, nil, "bun", "pm", "pack", "--ignore-scripts", "--quiet", "--destination", destination); err != nil {
				t.Fatal(err)
			}
			_, members, _ := inspectTar(t, filepath.Join(destination, npmTarball("@sjawhar/sample", "9.9.9")))
			for _, file := range []string{"bin/alpha", "bin/beta", stampFile} {
				if _, packed := members["package/"+file]; !packed {
					t.Errorf("bun pm pack left %s out of the tarball for files %s", file, tc.wantFiles)
				}
			}
		})
	}
}

// carryFileForms are package.json files lists, among them the forms whose packing Go's path.Match
// or a reading without exclusions would misjudge: a bracket class ([!l] is "not l" to Bun and a
// class of ! and l to path.Match), a directory pattern, a trailing slash on a file's path.
var carryFileForms = [][]string{
	{"bin"}, {"bin/"}, {"./bin"}, {"./bin/"}, {"bin/*"}, {"bin/**"}, {"./bin/**/"}, {"bin/*/"}, {"bin/**/*"},
	{"*"}, {"**"}, {"**/*"}, {"b*"}, {"b?n"}, {"[b]in"}, {"bin/legion-cli.json"}, {"bin/*.json"}, {"bin/legion-cli.*"},
	{"**/legion-cli.json"}, {"bin/alpha"}, {"bin/[!l]*"}, {"bin/[^l]*"}, {"/bin"}, {"{bin,dist}"}, {"bin/**/*.json"},
	{"*/"}, {"**/"}, {"dist", "bin/alpha"}, {"b*/"}, {"./bin/*"}, {"bin/./"}, {"bin//"}, {"*/legion-cli.json"},
	{"bin/l*"}, {"bin/legion-cli.json/"}, {"bi[n]/"}, {"b*/**"}, {"**/bin"}, {"**/bin/"}, {"bin/**/**"}, {"dist"},
}

// TestCarryFilesPackWithBun packs each files form after carry with the real bun pm pack: the
// tarball holds both launchers and the stamp, and carry kept every entry it was given, in order.
func TestCarryFilesPackWithBun(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "example/fixture")
	sums := filepath.Join(t.TempDir(), "SHA256SUMS")
	put(t, sums, fixtureSums())
	repo := fixtureRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`)
	for _, form := range carryFileForms {
		given, err := json.Marshal(form)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(string(given), func(t *testing.T) {
			dir := t.TempDir()
			put(t, filepath.Join(dir, "dist/x.js"), "")
			manifest := filepath.Join(dir, "package.json")
			put(t, manifest, `{"name":"@sjawhar/sample","version":"9.9.9","files":`+string(given)+`}`)
			runCommand(t, repo, nil, 0, "", "carry", "claude-envoy", dir, "--version", "1.2.3", "--sums", sums)
			var written struct{ Files []string }
			if err := json.Unmarshal([]byte(get(t, manifest)), &written); err != nil {
				t.Fatal(err)
			}
			if len(written.Files) < len(form) || !reflect.DeepEqual(written.Files[:len(form)], form) {
				t.Fatalf("carry changed the given entries %s: files is now %q", given, written.Files)
			}
			destination := t.TempDir()
			if _, err := (processRunner{os.Stderr}).Run(t.Context(), dir, nil, "bun", "pm", "pack", "--ignore-scripts", "--quiet", "--destination", destination); err != nil {
				t.Fatal(err)
			}
			_, members, _ := inspectTar(t, filepath.Join(destination, npmTarball("@sjawhar/sample", "9.9.9")))
			for _, file := range []string{"bin/alpha", "bin/beta", stampFile} {
				if _, packed := members["package/"+file]; !packed {
					t.Errorf("bun pm pack left %s out of the tarball for files %q", file, written.Files)
				}
			}
		})
	}
}

// TestCarryRefusesFileExclusions: Bun applies a ! entry of files wherever it stands, also over an
// entry carry adds after it, so carry refuses one before it writes anything.
func TestCarryRefusesFileExclusions(t *testing.T) {
	repo := fixtureRepo(t, `{"alpha":`+alpha+`,"beta":`+beta+`}`)
	for _, files := range []string{
		`["bin","!bin/legion-cli.json"]`, `["bin","!bin/*.json"]`, `["bin/","!bin/legion-cli.json"]`,
		`["bin/alpha","!bin/legion-cli.json"]`, `["!bin/legion-cli.json","bin"]`, `["bin/**/","!bin/legion-cli.json"]`,
		`["bin","!bin/beta"]`, `["bin","!dist"]`,
	} {
		for _, args := range [][]string{{"--version", "1.2.3"}, nil} {
			dir := t.TempDir()
			manifest := filepath.Join(dir, "package.json")
			put(t, manifest, `{"name":"@sjawhar/sample","version":"9.9.9","files":`+files+`}`)
			runCommand(t, repo, nil, 1, "files holds the exclusion", append([]string{"carry", "claude-envoy", dir}, args...)...)
			same(t, get(t, manifest), `{"name":"@sjawhar/sample","version":"9.9.9","files":`+files+`}`)
			absent(t, filepath.Join(dir, "bin"))
		}
	}
}

func TestCarryRejectsMissingChecksumBeforeWriting(t *testing.T) {
	repo, dir := fixtureRepo(t, `{"alpha":`+alpha+`}`), t.TempDir()
	sums := filepath.Join(t.TempDir(), "SHA256SUMS")
	manifest := filepath.Join(dir, "package.json")
	put(t, manifest, "{}\n")
	put(t, sums, fmt.Sprintf("%x  unrelated.tgz\n", sha256.Sum256([]byte("unrelated"))))
	runCommand(t, repo, nil, 1, "has no SHA-256 checksum for legion-cli-linux-amd64.tar.gz", "carry", "pi-envoy", dir, "--version", "1.2.3", "--sums", sums)
	same(t, get(t, manifest), "{}\n")
	absent(t, filepath.Join(dir, "bin"))
	runCommand(t, repo, nil, 2, "--sums", "carry", "pi-envoy", dir, "--sums", sums)
}

func TestCarryRefusesEmptyFlagValues(t *testing.T) {
	repo := fixtureRepo(t, `{"alpha":`+alpha+`}`)
	sums := filepath.Join(t.TempDir(), "SHA256SUMS")
	for _, args := range [][]string{
		{"--version", ""},
		{"--version", "1.2.3", "--sums", ""},
		{"--version", "", "--sums", sums},
	} {
		dir := t.TempDir()
		runCommand(t, repo, nil, 2, "usage", append([]string{"carry", "pi-envoy", dir}, args...)...)
		absent(t, filepath.Join(dir, "bin"))
	}
}

func plan(state, version, sums string) string {
	return fmt.Sprintf(`{"legion_cli":{"state":%q,"resolved_version":%q,"sums":%s}}`, state, version, jsonString(sums))
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestReleaseCarryUnlistedIgnoresFailedBuild(t *testing.T) {
	for _, fixture := range []string{`{}`, `{"alpha":` + strings.Replace(alpha, `["pi-envoy","claude-envoy"]`, `["codex-envoy"]`, 1) + `}`} {
		repo, dir, runnerTemp := fixtureRepo(t, fixture), t.TempDir(), t.TempDir()
		t.Setenv("RUNNER_TEMP", runnerTemp)
		t.Setenv("SUMS", "")
		t.Setenv("PLAN", plan("reserved", "1.2.3", ""))
		put(t, filepath.Join(dir, "package.json"), "{}\n")
		expect := filepath.Join(runnerTemp, "legion-cli-carry/claude-envoy")
		put(t, filepath.Join(expect, "bin-type"), "stale")
		runCommand(t, repo, nil, 0, "", "release-carry", "claude-envoy", dir)
		same(t, get(t, filepath.Join(expect, "version")), "\n")
		absent(t, filepath.Join(expect, "bin-type"))
		absent(t, filepath.Join(dir, "bin"))
		t.Setenv("PLAN", "")
		runCommand(t, repo, nil, 0, "", "release-carry", "claude-envoy", dir)
	}
}

func TestCarryRejectsMalformedAndRepeatedChecksumRows(t *testing.T) {
	for _, tc := range []struct{ row, want string }{
		{"bad  stray.tgz\n", "stray.tgz"},
		{strings.Repeat("a", 64) + "  legion-cli-darwin-amd64.tar.gz\n", "legion-cli-darwin-amd64.tar.gz"},
		{strings.Repeat("A", 64) + "  uppercase.tgz\n", "uppercase.tgz"},
	} {
		repo, dir := fixtureRepo(t, `{"alpha":`+alpha+`}`), t.TempDir()
		put(t, filepath.Join(dir, "package.json"), "{}\n")
		sums := filepath.Join(dir, "SHA256SUMS")
		put(t, sums, fixtureSums()+tc.row)
		runCommand(t, repo, nil, 1, tc.want, "carry", "pi-envoy", dir, "--version", "1.2.3", "--sums", sums)
		absent(t, filepath.Join(dir, "bin"))
	}
}

func TestReleaseCarryPlan(t *testing.T) {
	for _, tc := range []struct {
		name, plan, buildSums, version, sum, message string
		code                                         int
	}{
		{"reserved", plan("reserved", "1.2.3", "unused"), jsonString(fixtureSums()), "1.2.3", fixtureSums(), "", 0},
		{"skipped", plan("skipped", "1.2.2", fixtureSums()), "", "1.2.2", fixtureSums(), "", 0},
		{"no sums", plan("reserved", "1.2.3", ""), "", "1.2.3", "", "this run has no SHA256SUMS of the Legion CLI 1.2.3", 1},
		{"no version", plan("skipped", "", ""), "", "", "", "", 0},
		{"superseded", plan("superseded", "1.2.3", ""), "", "1.2.3", "", "neither releases nor resolves the Legion CLI 1.2.3", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir, runnerTemp := fixtureRepo(t, `{"alpha":`+alpha+`}`), t.TempDir(), t.TempDir()
			expectation := filepath.Join(runnerTemp, "legion-cli-carry/pi-envoy")
			put(t, filepath.Join(expectation, "bin-type"), "stale")
			put(t, filepath.Join(dir, "package.json"), `{"bin":{"dispatch":"bin/dispatch"},"files":["bin"]}`)
			t.Setenv("RUNNER_TEMP", runnerTemp)
			t.Setenv("PLAN", tc.plan)
			t.Setenv("SUMS", tc.buildSums)
			runCommand(t, repo, nil, tc.code, tc.message, "release-carry", "pi-envoy", dir)
			same(t, get(t, filepath.Join(expectation, "version")), tc.version+"\n")
			if tc.sum == "" {
				absent(t, filepath.Join(dir, "bin"))
				absent(t, filepath.Join(expectation, "bin-type"))
			} else {
				same(t, get(t, filepath.Join(expectation, "SHA256SUMS")), tc.sum)
				same(t, get(t, filepath.Join(expectation, "bin-type")), "object\n")
				if !strings.Contains(get(t, filepath.Join(dir, "bin/legion-cli.json")), jsonString(tc.version)) {
					t.Fatal("stamp does not contain the plan version")
				}
			}
		})
	}
}

func TestReleaseCarryRefusesMisCasedPlanKey(t *testing.T) {
	repo, dir, runnerTemp := fixtureRepo(t, `{"alpha":`+alpha+`}`), t.TempDir(), t.TempDir()
	put(t, filepath.Join(dir, "package.json"), `{"bin":{"dispatch":"bin/dispatch"},"files":["bin"]}`)
	t.Setenv("RUNNER_TEMP", runnerTemp)
	t.Setenv("PLAN", strings.Replace(plan("reserved", "1.2.3", "unused"), `"resolved_version"`, `"Resolved_Version"`, 1))
	t.Setenv("SUMS", jsonString(fixtureSums()))
	runCommand(t, repo, nil, 2, `key "Resolved_Version" must be spelled "resolved_version"`, "release-carry", "pi-envoy", dir)
	absent(t, filepath.Join(dir, "bin"))
}

func TestImageAssetsPlan(t *testing.T) {
	for _, tc := range []struct {
		name, binaries, plan, build, sums, message string
		code                                       int
	}{
		{"empty list", `{}`, "", "", "", "", 0},
		{"reserved", `{"alpha":` + alpha + `}`, plan("reserved", "1.2.3", "unused"), "success", jsonString(fixtureSums()), "", 0},
		{"failed build", `{"alpha":` + alpha + `}`, plan("reserved", "1.2.3", ""), "failure", jsonString(fixtureSums()), "ended in 'failure'", 1},
		{"no sums", `{"alpha":` + alpha + `}`, plan("reserved", "1.2.3", ""), "success", "", "this run has no SHA256SUMS of the Legion CLI 1.2.3", 1},
		{"no version", `{"alpha":` + alpha + `}`, plan("skipped", "", ""), "", "", "resolves no Legion CLI version", 1},
		{"superseded", `{"alpha":` + alpha + `}`, plan("superseded", "1.2.3", ""), "", "", "neither releases nor resolves the Legion CLI 1.2.3", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, scratch := fixtureRepo(t, tc.binaries), t.TempDir()
			dir, output := filepath.Join(scratch, "assets"), filepath.Join(scratch, "github-output")
			if tc.name == "reserved" {
				put(t, filepath.Join(dir, "SHA256SUMS"), "stale")
			}
			put(t, output, "another=value\n")
			t.Setenv("RELEASE_PLAN", tc.plan)
			t.Setenv("LEGION_CLI_BUILD", tc.build)
			t.Setenv("LEGION_CLI_SUMS", tc.sums)
			t.Setenv("GITHUB_OUTPUT", output)
			runCommand(t, repo, nil, tc.code, tc.message, "image-assets", dir)
			expected := "another=value\n"
			if tc.name == "reserved" {
				same(t, get(t, filepath.Join(dir, "SHA256SUMS")), fixtureSums())
				expected += "build-contexts=legion-cli-assets=" + dir + "\n"
			}
			if tc.name == "empty list" {
				absent(t, dir)
			}
			same(t, get(t, output), expected)
		})
	}
}

// attestation is one attestation of a release file, in the terms gh attestation verify matches:
// the source repository, the signer (the workflow file and the ref it ran from, the certificate's
// identity), the OIDC issuer, the ref the run built and the kind of runner.
type attestation struct{ repository, signer, issuer, sourceRef, runner string }

const actionsIssuer = "https://token.actions.githubusercontent.com"

// releaseAttestation is how a release run attests a file: worker-image.yaml, run on a
// GitHub-hosted runner by a push to main of example/legion on server.
func releaseAttestation(server string) attestation {
	repository := server + "/example/legion"
	return attestation{repository, repository + "/.github/workflows/worker-image.yaml@refs/heads/main", actionsIssuer, "refs/heads/main", "github-hosted"}
}

// verifyAttestation stands in for gh attestation verify FILE on server: it applies the policy
// that the flags state to the file's attestations, as gh does, and fails when none satisfies it.
// --repo holds the source repository; --cert-identity holds the signer exactly, and without it
// any workflow of the repository signs; --cert-oidc-issuer defaults to the Actions issuer;
// --source-ref holds the ref the run built; --deny-self-hosted-runners holds a GitHub-hosted runner.
// Any other flag, a flag given twice or a flag without its value fails the test.
func verifyAttestation(t *testing.T, server string, records map[string][]attestation, args []string) error {
	t.Helper()
	if len(args) < 3 || args[0] != "attestation" || args[1] != "verify" || strings.HasPrefix(args[2], "-") {
		t.Fatalf("unexpected gh arguments %q", args)
	}
	file := args[2]
	if _, err := os.Stat(file); err != nil {
		return err
	}
	repo, identity, issuer, sourceRef, hosted := "", "", actionsIssuer, "", false
	seen := map[string]bool{}
	for rest := args[3:]; len(rest) > 0; {
		flag := rest[0]
		if seen[flag] {
			t.Fatalf("the fake gh does not model the repeated flag %s in %q", flag, args)
		}
		seen[flag] = true
		if flag == "--deny-self-hosted-runners" {
			hosted, rest = true, rest[1:]
			continue
		}
		if len(rest) < 2 || strings.HasPrefix(rest[1], "-") {
			t.Fatalf("gh flag %s has no value in %q", flag, args)
		}
		switch flag {
		case "--repo":
			repo = rest[1]
		case "--cert-identity":
			identity = rest[1]
		case "--cert-oidc-issuer":
			issuer = rest[1]
		case "--source-ref":
			sourceRef = rest[1]
		default:
			t.Fatalf("the fake gh does not model the flag %s", flag)
		}
		rest = rest[2:]
	}
	if repo == "" {
		return errors.New("gh attestation verify needs --repo")
	}
	repository := server + "/" + repo
	for _, a := range records[filepath.Base(file)] {
		signer := a.signer == identity || identity == "" && strings.HasPrefix(a.signer, repository+"/")
		if a.repository == repository && signer && a.issuer == issuer && (sourceRef == "" || a.sourceRef == sourceRef) && (!hosted || a.runner == "github-hosted") {
			return nil
		}
	}
	return fmt.Errorf("no attestation of %s satisfies the policy", filepath.Base(file))
}

// npmTarball is the file name npm pack and bun pm pack give a package's tarball (measured with npm
// 10.9.9 and bun 1.4.5 on @sjawhar/legion-cli-linux-x64 1.2.3): no leading @, / as -, then -VERSION.tgz.
func npmTarball(name, version string) string {
	return strings.ReplaceAll(strings.TrimPrefix(name, "@"), "/", "-") + "-" + version + ".tgz"
}

// cliRelease is what a Legion CLI release holds: an archive and an npm package for each of the four
// targets and SHA256SUMS. Each file holds its own name unless bodies gives its bytes.
func cliRelease(version string, bodies map[string]string) map[string]string {
	assets := map[string]string{"SHA256SUMS": "sums"}
	for _, target := range []struct{ goos, goarch, cpu string }{{"linux", "amd64", "x64"}, {"linux", "arm64", "arm64"}, {"darwin", "amd64", "x64"}, {"darwin", "arm64", "arm64"}} {
		assets["legion-cli-"+target.goos+"-"+target.goarch+".tar.gz"] = ""
		assets[npmTarball("@sjawhar/legion-cli-"+target.goos+"-"+target.cpu, version)] = ""
	}
	for name := range assets {
		assets[name] = name
		if body, ok := bodies[name]; ok {
			assets[name] = body
		}
	}
	return assets
}

// releaseDownload stands in for `gh release download TAG --pattern GLOB --dir DIR`, the one form
// image-assets runs, as gh 2.106.1 runs it (pkg/cmd/release/download/download.go, downloadRun and
// matchAny): a tag with no release fails with "release not found"; each asset whose name
// filepath.Match matches against the pattern is written into DIR; when none matches, it fails with
// "no assets match the file pattern". Any other argument list fails the test.
func releaseDownload(t *testing.T, releases map[string]map[string]string, args []string) ([]byte, error) {
	t.Helper()
	if len(args) != 7 || args[0] != "release" || args[1] != "download" || strings.HasPrefix(args[2], "-") ||
		args[3] != "--pattern" || args[5] != "--dir" || strings.HasPrefix(args[4], "-") || strings.HasPrefix(args[6], "-") {
		t.Fatalf("the fake gh does not model %q", args)
	}
	assets, ok := releases[args[2]]
	if !ok {
		return nil, errors.New("release not found")
	}
	matched := 0
	for name, body := range assets {
		if match, err := filepath.Match(args[4], name); err == nil && match {
			put(t, filepath.Join(args[6], name), body)
			matched++
		}
	}
	if matched == 0 {
		return nil, errors.New("no assets match the file pattern")
	}
	return nil, nil
}

func TestImageAssetsAttestsEveryDownload(t *testing.T) {
	files := []string{npmTarball("@sjawhar/legion-cli-linux-arm64", "1.2.3"), npmTarball("@sjawhar/legion-cli-linux-x64", "1.2.3")}
	for _, tc := range []struct {
		name, server, failure, message string
		// first changes the attestations of the first file the download gives.
		first func(attestation) []attestation
	}{
		{name: "main signer"},
		{name: "main signer on another server", server: "https://github.example"},
		{name: "branch signer", message: "no attestation of " + files[0], first: func(a attestation) []attestation {
			a.signer, a.sourceRef = strings.TrimSuffix(a.signer, "refs/heads/main")+"refs/heads/feature", "refs/heads/feature"
			return []attestation{a}
		}},
		{name: "branch source", message: "no attestation of " + files[0], first: func(a attestation) []attestation {
			a.sourceRef = "refs/heads/feature"
			return []attestation{a}
		}},
		{name: "other workflow", message: "no attestation of " + files[0], first: func(a attestation) []attestation {
			a.signer = strings.Replace(a.signer, "/worker-image.yaml@", "/ci.yaml@", 1)
			return []attestation{a}
		}},
		{name: "self-hosted runner", message: "no attestation of " + files[0], first: func(a attestation) []attestation {
			a.runner = "self-hosted"
			return []attestation{a}
		}},
		{name: "unattested", message: "no attestation of " + files[0], first: func(attestation) []attestation { return nil }},
		{name: "release not found", failure: "release not found", message: "release not found"},
		{name: "no Linux package", failure: "no Linux package", message: "no assets match the file pattern"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, scratch := fixtureRepo(t, `{"alpha":`+alpha+`}`), t.TempDir()
			dir, output := filepath.Join(scratch, "assets"), filepath.Join(scratch, "github-output")
			t.Setenv("RELEASE_PLAN", plan("skipped", "1.2.3", fixtureSums()))
			t.Setenv("GITHUB_OUTPUT", output)
			t.Setenv("GITHUB_REPOSITORY", "example/legion")
			t.Setenv("GITHUB_SERVER_URL", tc.server)
			server := tc.server
			if server == "" {
				server = "https://github.com"
			}
			records := map[string][]attestation{}
			for _, file := range files {
				records[file] = []attestation{releaseAttestation(server)}
			}
			if tc.first != nil {
				records[files[0]] = tc.first(releaseAttestation(server))
			}
			release := cliRelease("1.2.3", nil)
			if tc.failure == "no Linux package" {
				for _, file := range files {
					delete(release, file)
				}
			}
			releases := map[string]map[string]string{"legion-cli-v1.2.2": cliRelease("1.2.2", nil)}
			if tc.failure != "release not found" {
				releases["legion-cli-v1.2.3"] = release
			}
			var verified []string
			gh := fakeRunner(func(_ string, _ []string, name string, args ...string) ([]byte, error) {
				same(t, name, "gh")
				switch args[0] {
				case "release":
					return releaseDownload(t, releases, args)
				case "attestation":
					err := verifyAttestation(t, server, records, args)
					verified = append(verified, filepath.Base(args[2]))
					return nil, err
				}
				t.Fatalf("unexpected gh arguments %q", args)
				return nil, nil
			})
			code := 0
			if tc.message != "" {
				code = 1
			}
			runCommand(t, repo, gh, code, tc.message, "image-assets", dir)
			if tc.message != "" {
				// The first refusal ends the command, and the image build is given no assets.
				if tc.first != nil {
					same(t, verified, files[:1])
				}
				absent(t, output)
				return
			}
			same(t, verified, files)
			same(t, directoryFiles(t, dir), append([]string{"SHA256SUMS"}, files...))
			for _, file := range files {
				same(t, get(t, filepath.Join(dir, file)), release[file])
			}
			same(t, get(t, filepath.Join(dir, "SHA256SUMS")), fixtureSums())
			same(t, get(t, output), "build-contexts=legion-cli-assets="+dir+"\n")
		})
	}
}
