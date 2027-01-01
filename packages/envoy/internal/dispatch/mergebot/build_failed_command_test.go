package mergebot

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/partcommandtest"
	"github.com/sjawhar/envoy/testexec"
)

// fakeMetadataCurl is a fake curl for the credential helper: it writes its arguments, one per
// line, to FAKE_CURL_ARGS, and answers the metadata server's ID-token request with FAKE_ID_TOKEN.
const fakeMetadataCurl = `#!/usr/bin/env bash
printf '%s\n' "$@" >"$FAKE_CURL_ARGS"
[[ ${*: -1} == http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity ]] || exit 22
printf '%s' "$FAKE_ID_TOKEN"
`

// requireRemoteExecution checks that the part's Bazel test invocation runs on the settings'
// executor and instance with the settings' image, trusts the settings' certificate authority, and
// names a credential helper for the executor's host that prints the ID token a fake metadata
// server gives for the settings' audience.
func requireRemoteExecution(t *testing.T, args []string, settings BuildSettings) {
	t.Helper()
	for _, want := range []string{"--config=remote", "--remote_executor=" + settings.RemoteExecutor, "--remote_cache=" + settings.RemoteExecutor,
		"--remote_instance_name=" + settings.RemoteInstanceName, "--remote_default_exec_properties=container-image=" + settings.RemoteExecImage} {
		if !slices.Contains(args, want) {
			t.Errorf("the Bazel test invocation has no %q", want)
		}
	}
	value := func(flag string) string {
		t.Helper()
		var found []string
		for _, arg := range args {
			if v, ok := strings.CutPrefix(arg, flag+"="); ok {
				found = append(found, v)
			}
		}
		if len(found) != 1 {
			t.Fatalf("the Bazel test invocation has %d %s flags, want 1", len(found), flag)
		}
		return found[0]
	}
	ca, err := os.ReadFile(value("--tls_certificate"))
	if err != nil || strings.TrimSpace(string(ca)) != strings.TrimSpace(settings.RemoteCA) || pemCertificates(string(ca)) != nil {
		t.Fatalf("the --tls_certificate file holds %q (%v), want the settings' certificate authority", ca, err)
	}
	host, helper, _ := strings.Cut(value("--credential_helper"), "=")
	if host != testRemoteHost || !filepath.IsAbs(helper) {
		t.Fatalf("--credential_helper=%s=%s, want the executor's host %s and an absolute path", host, helper, testRemoteHost)
	}
	bin, record := t.TempDir(), filepath.Join(t.TempDir(), "curl-args")
	if err := testexec.WriteFile(filepath.Join(bin, "curl"), []byte(fakeMetadataCurl), 0o755); err != nil {
		t.Fatal(err)
	}
	// Each command that the helper starts beside curl records its arguments first: any process of
	// the host can read another's command line, so none may hold the token.
	argv := filepath.Join(t.TempDir(), "argv")
	for _, name := range []string{"jq", "cat"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		shim := fmt.Sprintf("#!/usr/bin/env bash\nprintf '%%s\\n' '== %s' \"$@\" >>\"$HELPER_ARGV\"\nexec '%s' \"$@\"\n", name, real)
		if err := testexec.WriteFile(filepath.Join(bin, name), []byte(shim), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(token string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), helper, args...)
		cmd.Stdin = strings.NewReader(`{"uri":"https://` + testRemoteHost + `/build.bazel.remote.execution.v2.Execution/Execute"}`)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "FAKE_CURL_ARGS="+record, "FAKE_ID_TOKEN="+token, "HELPER_ARGV="+argv)
		out, err := cmd.Output()
		return string(out), err
	}
	const token = "eyJhbGciOiJSUzI1NiJ9.eyJhdWQiOiJidWlsZCJ9.c2lnbmF0dXJl"
	out, err := run(token, "get")
	if want := `{"headers":{"Authorization":["Bearer ` + token + `"]}}` + "\n"; err != nil || out != want {
		t.Fatalf("the credential helper printed %q (%v), want %q", out, err, want)
	}
	started, err := os.ReadFile(argv)
	switch {
	case err != nil || !strings.Contains(string(started), "== jq\n"):
		t.Fatalf("the commands that the credential helper started recorded %q (%v), want jq among them", started, err)
	case strings.Contains(string(started), token):
		t.Errorf("a command that the credential helper started holds the token in its arguments: %q", started)
	}
	asked, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Metadata-Flavor: Google", "--get", "audience=" + settings.RemoteAudience, "format=full"} {
		if !slices.Contains(strings.Split(string(asked), "\n"), want) {
			t.Errorf("the credential helper asked the metadata server with %q, want %q among its arguments", asked, want)
		}
	}
	if out, err := run(token, "store"); err == nil {
		t.Errorf("the credential helper answered a store request with %q, want a refusal", out)
	}
	if out, err := run("", "get"); err == nil {
		t.Errorf("the credential helper answered with no token: %q, want a refusal", out)
	}
}

func prepareFailedPartCommand(t *testing.T) partcommandtest.Fixture {
	t.Helper()
	return partcommandtest.Prepare(t, "../../..")
}

const fakeHostGo = `#!/usr/bin/env bash
set -euo pipefail
if [[ ! ${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must name the checkout} -ef $(git rev-parse --show-toplevel) ]]; then
	echo "host-go: GITHUB_WORKSPACE $GITHUB_WORKSPACE is not the checkout" >&2
	exit 1
fi
want=$(bash "$(dirname "${BASH_SOURCE[0]}")/go-version.sh")
[[ -n $want ]]
output_base=$(bazel info --config=ci output_base)
printf 'GOTOOLCHAIN=local\nGOROOT=%s\n' "$output_base/external/rules_go++go_sdk+main___download_0" >>"$GITHUB_ENV"
printf '%s\n' "$output_base/external/rules_go++go_sdk+main___download_0/bin" >>"$GITHUB_PATH"
`

const repositoryGoSDKHelper = ".github/actions/setup-bazel/host-go.sh"

var otherMainSuite = BuildMainSuite{Checkout: "/srv/main/source", OutputRoot: "/srv/main/bazel-root", Home: "/srv/main-home",
	PlatformSuffix: "gvisor-amd64", GoSDKHelper: "ci/go-sdk.sh"}

var repositoryMainSuite = BuildMainSuite{Checkout: "/work/run/source", OutputRoot: "/work/run/bazel-root", Home: "/work",
	PlatformSuffix: "kata-amd64", GoSDKHelper: repositoryGoSDKHelper}

func goSDKHelperFiles(helper string) map[string]string {
	return map[string]string{helper: fakeHostGo, path.Join(path.Dir(helper), "go-version.sh"): "#!/usr/bin/env bash\nprintf '1.25.5\\n'\n"}
}

func commitSpecimen(t *testing.T, fixture partcommandtest.Fixture, files map[string]string, remove ...string) (string, string) {
	t.Helper()
	specimen := t.TempDir()
	partcommandtest.Run(t, fixture.Dir, "git", "clone", "-q", fixture.Checkout, specimen)
	for name, body := range files {
		partcommandtest.Write(t, specimen, name, body)
	}
	for _, name := range remove {
		partcommandtest.Run(t, specimen, "git", "rm", "-q", "--", name)
	}
	partcommandtest.Run(t, specimen, "git", "add", ".")
	partcommandtest.Run(t, specimen, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false",
		"commit", "-q", "--allow-empty", "-m", "specimen")
	return specimen, partcommandtest.Run(t, specimen, "git", "rev-parse", "HEAD")
}

func mainSuiteSettings(t *testing.T, fixture partcommandtest.Fixture, suite *BuildMainSuite) BuildSettings {
	t.Helper()
	settings := withRemoteExecution(t, BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--test_output=errors"},
		WriterPin: map[string]WriterPin{BuildArchNative: {URL: partcommandtest.WriterURL, SHA256: fixture.Digest}}}, 1)
	settings.MainSuite = suite
	return settings
}

type partCommandRun struct {
	out     []byte
	err     error
	args    []string
	env     map[string]string
	uploads string
}

func runPartCommand(t *testing.T, fixture partcommandtest.Fixture, dir string, settings BuildSettings, req buildJobRequest, failing bool) partCommandRun {
	t.Helper()
	tmp, uploads, logs := t.TempDir(), t.TempDir(), t.TempDir()
	attempts := []map[string]any{{"run": 1, "shard": 1, "attempt": 1, "status": "PASSED"}}
	if failing {
		partcommandtest.Write(t, logs, "gazelle_test/test.log", "--- BUILD.bazel\n+++ BUILD.bazel\n@@ -1 +1 @@\n-# before\n+# after\n")
		attempts[0]["status"], attempts[0]["uri"] = "FAILED", "file://"+filepath.Join(logs, "gazelle_test", "test.log")
	}
	argLog, envLog := filepath.Join(tmp, "bazel-args"), filepath.Join(tmp, "bazel-env")
	keys := []string{"CI", "GITHUB_ACTIONS", "LEGION_PLATFORM", "GOROOT", "GOCACHE", "GOMODCACHE", "GOPATH", "GOPROXY", "GOTOOLCHAIN",
		"XDG_CACHE_HOME", "HOME", "GITHUB_WORKSPACE"}
	cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(partcommandtest.GitEnv(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(keys, name)
	})
	cmd.Env = append(cmd.Env, "PATH="+fixture.Bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp, "FAKE_UPLOADS="+uploads,
		"SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+fixture.Archive, "SPECIMEN_EMPTY_INPUTS=false",
		"SPECIMEN_ATTEMPTS="+string(mustJSON(attempts)), "SPECIMEN_FAILURE=null", "SPECIMEN_BAZEL_ARGS="+argLog, "SPECIMEN_BAZEL_ENV="+envLog,
		"HOME="+t.TempDir(), "GOPATH=/work/gopath", "GOCACHE=/work/gocache", "GOMODCACHE=/work/gopath/pkg/mod",
		"GOPROXY=file:///work/gomod-proxy,https://proxy.golang.org|direct", "XDG_CACHE_HOME=/work/cache", "GITHUB_WORKSPACE="+t.TempDir())
	run := partCommandRun{uploads: uploads, env: map[string]string{}}
	run.out, run.err = cmd.CombinedOutput()
	if args, err := os.ReadFile(argLog); err == nil {
		run.args = strings.Split(string(args), "\n")
	}
	if text, err := os.ReadFile(envLog); err == nil {
		for line := range strings.Lines(string(text)) {
			if name, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "="); ok {
				run.env[name] = value
			}
		}
	}
	return run
}

func (r partCommandRun) failedTargets(t *testing.T) *FailedTargetsFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.uploads, BuildFailedObject))
	if err != nil {
		t.Fatalf("the failed part published no %s: %v\n%s", BuildFailedObject, err, r.out)
	}
	evidence := DecodeFailedTargets(data)
	if evidence.DecodeError != nil || evidence.File == nil || len(evidence.File.Targets) == 0 {
		t.Fatalf("the part's %s does not decode with a failed target: %v", BuildFailedObject, evidence.DecodeError)
	}
	return evidence.File
}

// A native part on the build service gives its tests the client values and flags of main's full
// suite only where the settings say where that suite runs (main_suite), and then from those
// settings: the output root and checkout that place main's Go SDK, whose path under the output
// base the checkout's Go SDK helper gives, the home that places main's Go caches, and the suffix
// of LEGION_PLATFORM. The part gives the helper its own checkout as GITHUB_WORKSPACE, whatever its
// launcher gives. Without main_suite, or where the checkout has no such helper, the part tests as
// it did before main's settings, and it gives a result.
func TestBuildPartTestsWithMainsCISettings(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	mainFlags := []string{"--test_env=GITHUB_ACTIONS=true", "--nozip_undeclared_test_outputs", "--repo_env=REGISTRY_MODE=merged-range"}
	for _, tc := range []struct {
		name, helper string
		suite        *BuildMainSuite
	}{
		{name: "with_main_suite", helper: otherMainSuite.GoSDKHelper, suite: &otherMainSuite},
		{name: "without_main_suite", helper: repositoryGoSDKHelper},
		{name: "main_suite_without_the_helper", suite: &otherMainSuite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{}
			if tc.helper != "" {
				files = goSDKHelperFiles(tc.helper)
			}
			specimen, commit := commitSpecimen(t, fixture, files)
			settings := mainSuiteSettings(t, fixture, tc.suite)
			base := strings.Repeat("b", 40)
			req := buildJobRequest{Name: "mbb-1-p1", Role: BuildRolePart, Arch: BuildArchNative, Part: 1, Parts: 1, Commit: commit, Base: base,
				Platforms: settings.platforms()}
			run := runPartCommand(t, fixture, specimen, settings, req, false)
			if run.err != nil {
				t.Fatalf("the part command: %v\n%s", run.err, run.out)
			}
			if _, err := os.Stat(filepath.Join(run.uploads, BuildManifestObject)); err != nil {
				t.Fatalf("the part gave no result: %v\n%s", err, run.out)
			}
			requireRemoteExecution(t, run.args, settings)
			for _, arg := range run.args {
				if strings.HasPrefix(arg, "--platforms") {
					t.Errorf("the Bazel test invocation of a native part has %q; main's full suite tests on Bazel's default platform, and a --platforms value changes each test action's key", arg)
				}
			}
			if tc.name != "with_main_suite" {
				for _, flag := range mainFlags {
					if slices.Contains(run.args, flag) {
						t.Errorf("the Bazel test invocation has main's %q, want the part's own settings", flag)
					}
				}
				for _, name := range []string{"CI", "LEGION_PLATFORM", "GOROOT", "GOTOOLCHAIN"} {
					if value, ok := run.env[name]; ok {
						t.Errorf("the Bazel test client's %s = %q, want it unset as the launcher left it", name, value)
					}
				}
				if run.env["GOPATH"] != "/work/gopath" || run.env["GOPROXY"] == "" {
					t.Errorf("the Bazel test client's GOPATH = %q and GOPROXY = %q, want the launcher's", run.env["GOPATH"], run.env["GOPROXY"])
				}
				return
			}
			for _, want := range slices.Concat(mainFlags, []string{"--config=ci", "--repo_env=LEGION_BASE_SHA=" + base, "--repo_env=LEGION_BASE_KIND=merged-range",
				"--repo_env=REGISTRY_BASE_SHA=" + base, "--repo_env=REGISTRY_HEAD_SHA=" + commit}) {
				if !slices.Contains(run.args, want) {
					t.Errorf("the Bazel test invocation has no %q", want)
				}
			}
			outputBase := md5.Sum([]byte(otherMainSuite.Checkout))
			want := map[string]string{
				"CI":              "true",
				"LEGION_PLATFORM": settings.RemoteExecImage + "/gvisor-amd64",
				"GOROOT":          "/srv/main/bazel-root/" + hex.EncodeToString(outputBase[:]) + "/external/rules_go++go_sdk+main___download_0",
				"GOCACHE":         "/srv/main-home/.cache/go-build",
				"GOMODCACHE":      "/srv/main-home/go/pkg/mod",
				"GOPATH":          "/srv/main-home/go",
				"GOTOOLCHAIN":     "local",
			}
			for name, value := range want {
				if got, ok := run.env[name]; !ok || got != value {
					t.Errorf("the Bazel test client's %s = %q (set: %t), want main's %q", name, got, ok, value)
				}
			}
			if got, ok := run.env["GOPROXY"]; ok {
				t.Errorf("the Bazel test client's GOPROXY = %q, want it unset as in main's full suite", got)
			}
		})
	}
}

// The key of a failed part's Bazel options leaves out the registry range of main's test settings,
// REGISTRY_BASE_SHA and REGISTRY_HEAD_SHA, as it leaves out LEGION_BASE_SHA: each staging and base
// gives another range, so with them no two runs share a key, and main's failure at the base never
// matches the staging's. The key keeps REGISTRY_MODE.
func TestBuildPartKeysItsOptionsWithoutTheRegistryRange(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	first, firstCommit := commitSpecimen(t, fixture, goSDKHelperFiles(repositoryGoSDKHelper))
	later := goSDKHelperFiles(repositoryGoSDKHelper)
	later["later.txt"] = "a later commit\n"
	second, secondCommit := commitSpecimen(t, fixture, later)
	settings := mainSuiteSettings(t, fixture, &repositoryMainSuite)
	keys := map[string][]string{}
	for _, c := range []struct{ name, dir, commit, base string }{
		{"first", first, firstCommit, strings.Repeat("b", 40)},
		{"second", second, secondCommit, strings.Repeat("c", 40)},
	} {
		req := buildJobRequest{Name: "mbb-1-part", Role: BuildRolePart, Arch: BuildArchNative, Part: 1, Parts: 1, Commit: c.commit, Base: c.base,
			Platforms: settings.platforms()}
		run := runPartCommand(t, fixture, c.dir, settings, req, true)
		if run.err != nil {
			t.Fatalf("the %s part command: %v\n%s", c.name, run.err, run.out)
		}
		for _, want := range []string{"--repo_env=REGISTRY_BASE_SHA=" + c.base, "--repo_env=REGISTRY_HEAD_SHA=" + c.commit} {
			if !slices.Contains(run.args, want) {
				t.Fatalf("control: the %s part's Bazel test invocation has no %q", c.name, want)
			}
		}
		keys[c.name] = run.failedTargets(t).BazelOptions
	}
	want := []string{"sha256:" + sha256Hex([]byte(`[["test_output","errors"],["repo_env","REGISTRY_MODE=merged-range"]]`))}
	if !slices.Equal(keys["first"], want) || !slices.Equal(keys["second"], want) {
		t.Fatalf("the parts' option keys are %q and %q, want both %q, the key of test_output and REGISTRY_MODE alone", keys["first"], keys["second"], want)
	}
}

// A failed part names the checkout's Go SDK helper, and the script that the helper runs, among
// the inputs of each failed target where the part ran the helper to give its tests main's GOROOT:
// the helper runs outside Bazel, so a change to it reaches every test of the part. This holds
// also where the checkout has no base hook.
func TestBuildFailedPartNamesTheGoSDKHelperAmongItsInputs(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	for _, tc := range []struct {
		name   string
		remove []string
	}{
		{name: "with_base_hook"},
		{name: "without_base_hook", remove: []string{"bazel/stage-change-base.py"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			specimen, commit := commitSpecimen(t, fixture, goSDKHelperFiles(repositoryGoSDKHelper), tc.remove...)
			settings := mainSuiteSettings(t, fixture, &repositoryMainSuite)
			req := buildJobRequest{Name: "mbb-1-part", Role: BuildRolePart, Arch: BuildArchNative, Part: 1, Parts: 1, Commit: commit,
				Base: strings.Repeat("b", 40), Platforms: settings.platforms()}
			run := runPartCommand(t, fixture, specimen, settings, req, true)
			if run.err != nil {
				t.Fatalf("the part command: %v\n%s", run.err, run.out)
			}
			if !slices.Contains(run.args, "--test_env=GITHUB_ACTIONS=true") {
				t.Fatalf("control: the part did not give its tests main's settings: %q", run.args)
			}
			for _, target := range run.failedTargets(t).Targets {
				for _, input := range []string{repositoryGoSDKHelper, path.Join(path.Dir(repositoryGoSDKHelper), "go-version.sh")} {
					if !slices.Contains(target.Inputs, input) {
						t.Errorf("failed target %s has the inputs %q, with no %s", target.Label, target.Inputs, input)
					}
				}
			}
		})
	}
}

// A part tests on the platforms that its plan read its targets' compatibility on, also where the
// settings changed after the plan: a native part on Bazel's default platform (no --platforms)
// unless the plan read another, and the Arm part on the plan's Arm platform, whose default,
// //bazel/remote:linux_arm64, names an arm64 Linux host and no cgo setting, so that the cgo targets
// build as on an arm64 host.
func TestBuildPartTestsOnThePlatformItsPlanRead(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	for _, tc := range []struct {
		name, arch string
		plan       BuildPlatforms
		settings   BuildPlatforms
		want       []string
	}{
		{name: "native_part", arch: BuildArchNative, plan: BuildPlatforms{Arm: DefaultBuildArmPlatform},
			settings: BuildPlatforms{Native: "//settings:native", Arm: "//settings:arm64"}},
		{name: "native_part_on_native_platform", arch: BuildArchNative,
			plan:     BuildPlatforms{Native: "//bazel/remote:linux_x86_64", Arm: DefaultBuildArmPlatform},
			settings: BuildPlatforms{Arm: DefaultBuildArmPlatform}, want: []string{"--platforms=//bazel/remote:linux_x86_64"}},
		{name: "arm_part", arch: BuildArchArm, plan: BuildPlatforms{Arm: DefaultBuildArmPlatform},
			settings: BuildPlatforms{Arm: "//settings:arm64"}, want: []string{"--platforms=//bazel/remote:linux_arm64"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp, uploads, logs := t.TempDir(), t.TempDir(), t.TempDir()
			settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", NativePlatform: tc.settings.Native, ArmPlatform: tc.settings.Arm,
				WriterPin: map[string]WriterPin{tc.arch: {URL: partcommandtest.WriterURL, SHA256: fixture.Digest}}}.WithDefaults()
			req := buildJobRequest{Name: "mbb-1-p1", Role: BuildRolePart, Arch: tc.arch, Part: 1, Parts: 1, Commit: fixture.Commit, Base: strings.Repeat("b", 40),
				Platforms: tc.plan, Labels: []string{"//:gazelle_test"}, TargetsSHA256: targetsSHA256([]string{"//:gazelle_test"})}
			argLog := filepath.Join(tmp, "bazel-args")
			cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
			cmd.Dir = fixture.Checkout
			cmd.Env = append(partcommandtest.GitEnv(), "PATH="+fixture.Bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp, "FAKE_UPLOADS="+uploads,
				"SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+fixture.Archive, "SPECIMEN_EMPTY_INPUTS=false",
				`SPECIMEN_ATTEMPTS=[{"run":1,"shard":1,"attempt":1,"status":"PASSED"}]`, "SPECIMEN_FAILURE=null",
				"SPECIMEN_BAZEL_ARGS="+argLog)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the part command: %v\n%s", err, out)
			}
			args, err := os.ReadFile(argLog)
			if err != nil {
				t.Fatalf("read the Bazel test invocation: %v", err)
			}
			var platforms []string
			for _, arg := range strings.Split(string(args), "\n") {
				if strings.HasPrefix(arg, "--platforms") {
					platforms = append(platforms, arg)
				}
			}
			if !slices.Equal(platforms, tc.want) {
				t.Fatalf("the Bazel test invocation of the %s part has the platform flags %q, want %q", tc.arch, platforms, tc.want)
			}
		})
	}
}

func TestBuildFailedPartUsesPinnedWriter(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	dir, checkout, bin, commit, archive, digest := fixture.Dir, fixture.Checkout, fixture.Bin, fixture.Commit, fixture.Archive, fixture.Digest

	const rootLog = "--- BUILD.bazel\n+++ BUILD.bazel\n@@ -1 +1 @@\n-# before\n+# after\n"
	const packageLog = "--- pkg/BUILD.bazel\n+++ pkg/BUILD.bazel\n@@ -1 +1 @@\n-# old\n+# new\n"
	type logAttempt struct {
		run, shard, attempt int
		path, text          string
	}
	single := []logAttempt{{1, 1, 1, "test.log", rootLog}}
	shards := []logAttempt{
		{1, 1, 1, "shard_1_of_2/test.log", rootLog},
		{1, 2, 1, "shard_2_of_2/test.log", packageLog},
	}
	shardsAndRuns := []logAttempt{
		{1, 1, 1, "shard_1_of_2_run_1_of_2/test.log", rootLog},
		{1, 2, 1, "", ""},
		{2, 1, 1, "", ""},
		{2, 2, 1, "shard_2_of_2_run_2_of_2/test.log", packageLog},
	}
	retry := []logAttempt{
		{1, 1, 1, "test_attempts/attempt_1.log", rootLog},
		{1, 1, 2, "test.log", packageLog},
	}

	for _, tc := range []struct {
		name, digest string
		usable       bool
		emptyInputs  bool
		attempts     []logAttempt
		bytestream   bool
		logFault     string
		noHook       bool
		remote       bool
	}{
		{name: "verified_archive", digest: digest, usable: true, attempts: single},
		{name: "without_base_hook_or_tree_target", digest: digest, usable: true, attempts: single, noHook: true},
		{name: "with_remote_execution", digest: digest, usable: true, attempts: single, remote: true},
		{name: "two_failed_shards", digest: digest, usable: true, attempts: shards},
		{name: "unreadable_shard_log", digest: digest, usable: true, attempts: shards, logFault: "missing"},
		{name: "bytestream_single_log", digest: digest, usable: true, attempts: single, bytestream: true},
		{name: "two_bytestream_shards", digest: digest, usable: true, attempts: shards, bytestream: true},
		{name: "bytestream_shards_and_runs", digest: digest, usable: true, attempts: shardsAndRuns, bytestream: true},
		{name: "bytestream_failed_retry", digest: digest, usable: true, attempts: retry, bytestream: true},
		{name: "bytestream_wrong_digest", digest: digest, usable: true, attempts: shards, bytestream: true, logFault: "digest"},
		{name: "bytestream_wrong_size", digest: digest, usable: true, attempts: shards, bytestream: true, logFault: "size"},
		{name: "nonlocal_file_uri", digest: digest, usable: true, attempts: single, logFault: "authority"},
		{name: "wrong_archive_digest", digest: strings.Repeat("0", 64), attempts: single},
		{name: "empty_input_query", digest: digest, emptyInputs: true, attempts: single},
	} {
		t.Run(tc.name, func(t *testing.T) {
			specimen, specimenCommit := checkout, commit
			if tc.noHook {
				specimen = t.TempDir()
				partcommandtest.Run(t, dir, "git", "clone", "-q", checkout, specimen)
				partcommandtest.Run(t, specimen, "git", "rm", "--", "bazel/stage-change-base.py")
				partcommandtest.Run(t, specimen, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "remove the base hook")
				specimenCommit = partcommandtest.Run(t, specimen, "git", "rev-parse", "HEAD")
			}
			if tc.remote {
				specimen, specimenCommit = commitSpecimen(t, fixture, goSDKHelperFiles(repositoryGoSDKHelper))
			}
			tmp, uploads := t.TempDir(), t.TempDir()
			logs := t.TempDir()
			attempts := make([]map[string]any, 0, len(tc.attempts))
			for i, log := range tc.attempts {
				event := map[string]any{"run": log.run, "shard": log.shard, "attempt": log.attempt, "status": "PASSED"}
				if log.path != "" {
					fault := ""
					if i == len(tc.attempts)-1 {
						fault = tc.logFault
					}
					name := filepath.Join("gazelle_test", log.path)
					if fault != "missing" {
						partcommandtest.Write(t, logs, name, log.text)
					}
					uri := "file://" + filepath.Join(logs, name)
					if fault == "authority" {
						uri = "file://cache.example.invalid" + filepath.Join(logs, name)
					}
					if tc.bytestream {
						hash, size := sha256Hex([]byte(log.text)), len(log.text)
						if fault == "digest" {
							hash = strings.Repeat("0", 64)
						}
						if fault == "size" {
							size++
						}
						uri = fmt.Sprintf("bytestream://cache.example.invalid/blobs/%s/%d", hash, size)
					}
					event["status"], event["uri"] = "FAILED", uri
				}
				attempts = append(attempts, event)
			}
			settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--test_output=errors"},
				WriterPin: map[string]WriterPin{"amd64": {URL: partcommandtest.WriterURL, SHA256: tc.digest}}}
			if tc.remote {
				settings = withRemoteExecution(t, settings, 1)
			}
			req := buildJobRequest{Name: "mbb-1-part", Role: BuildRolePart, Arch: "amd64", Part: 1, Parts: 1, Commit: specimenCommit, Base: strings.Repeat("b", 40),
				Platforms: settings.platforms()}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
			cmd.Dir = specimen
			cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp, "FAKE_UPLOADS="+uploads,
				"SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+archive)
			cmd.Env = append(cmd.Env, fmt.Sprintf("SPECIMEN_EMPTY_INPUTS=%t", tc.emptyInputs),
				"SPECIMEN_ATTEMPTS="+string(mustJSON(attempts)), "SPECIMEN_FAILURE=null")
			argLog := filepath.Join(tmp, "bazel-args")
			cmd.Env = append(cmd.Env, "SPECIMEN_BAZEL_ARGS="+argLog)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the part command: %v\n%s", err, out)
			}
			t.Logf("part output:\n%s", out)
			args, err := os.ReadFile(argLog)
			if err != nil {
				t.Fatalf("read target Bazel invocation: %v", err)
			}
			actual := strings.Split(string(args), "\n")
			if tc.remote {
				requireRemoteExecution(t, actual, settings)
			} else {
				for _, arg := range actual {
					for _, flag := range []string{"--config=remote", "--remote_executor", "--remote_cache", "--remote_instance_name",
						"--remote_default_exec_properties", "--credential_helper", "--tls_certificate"} {
						if strings.HasPrefix(arg, flag) {
							t.Errorf("with no remote execution the Bazel test invocation has %q", arg)
						}
					}
				}
			}
			for _, arg := range actual {
				if strings.Contains(arg, "remote_upload") {
					t.Errorf("the Bazel test invocation has %q; the build service refuses a client's action-cache write", arg)
				}
			}
			paths, records := []string{"BUILD.bazel"}, []string{"BUILD.bazel\n@@ -1 +1 @@\n-# before\n+# after"}
			if len(tc.attempts) > 1 {
				paths = append(paths, "pkg/BUILD.bazel")
				records = append(records, "pkg/BUILD.bazel\n@@ -1 +1 @@\n-# old\n+# new")
			}
			if tc.logFault != "" {
				paths, records = nil, nil
			}
			if tc.noHook {
				paths = nil
			}
			assertFailedPartUpload(t, uploads, req, tc.usable, !tc.noHook, paths, records)
		})
	}

	for _, tc := range []struct {
		name, class, detail, phase string
		exit                       int32
		verdict                    StagingVerdict
		oomKill                    bool
	}{
		{name: "worker_prepare_retries_same_staging", class: rigPrepareClass, detail: rigPrepareDetail, phase: "before action dispatch"},
		{name: "returned_action_failure_is_attributed", class: ownBuildFailureClass, detail: rigCompileDetail, exit: 1, verdict: StagingLeaves},
		{name: "out_of_memory_kill_is_red", class: ownBuildFailureClass, detail: rigCompileDetail, exit: 1, verdict: StagingSplits, oomKill: true},
		{name: "ambiguous_worker_failure_is_red", class: "worker.REQUEST_FAILURE",
			detail: `{"message":"request write failed","worker":{"code":"REQUEST_FAILURE"}}`, verdict: StagingSplits},
		{name: "unknown_worker_failure_is_red", class: "worker.FUTURE_FAILURE",
			detail: `{"message":"unrecognized worker transition","worker":{"code":"FUTURE_FAILURE"}}`, verdict: StagingSplits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBuildRig(t)
			r.s.SHA = commit
			r.targets = []buildTarget{{Label: "//:gazelle_test", Test: true}}
			r.baseFiles = map[string]string{"go.mod": sha256Hex([]byte("base\n"))}
			settings := &r.tester.Settings
			settings.Parts = 1
			settings.BazelOptions = []string{"--test_output=errors"}
			settings.WriterPin = map[string]WriterPin{BuildArchNative: {URL: partcommandtest.WriterURL, SHA256: digest}}
			const label = "//:gazelle_test"
			const actionLog = "input.txt:1: compiler rejected this action"
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{
				1: {Number: 1, Files: []string{"input.txt"}},
				2: {Number: 2, Files: []string{"other.txt"}},
			}}
			prefix := "automation/merge-bot-build/" + r.s.ID.String() + "/"
			r.push = StagingPush{N: 1, Run: 750, Ref: prefix + "1"}
			members := slices.Clone(r.s.Members)
			tries := 1
			if tc.phase != "" {
				tries = 3
			}
			for n := 1; n <= tries; n++ {
				job := r.toParts(jobRun{})[0]
				tmp, uploads, logs := t.TempDir(), t.TempDir(), t.TempDir()
				partcommandtest.Write(t, logs, "action.stderr", actionLog+"\n")
				read := func(name string) []byte {
					data, err := os.ReadFile(filepath.Join(uploads, name))
					if err != nil {
						t.Fatal(err)
					}
					return data
				}
				r.run(job, jobRun{upload: func(pod BuildPod, workerUID string) []byte {
					req := buildJobRequest{Name: job, Role: BuildRolePart, Arch: BuildArchNative, Part: 1, Parts: 1, Commit: r.s.SHA, Base: r.s.BaseSHA,
						Platforms: settings.platforms()}
					cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
					cmd.Dir = checkout
					cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp,
						"FAKE_UPLOADS="+uploads, "SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+archive,
						"SPECIMEN_EMPTY_INPUTS=false", "SPECIMEN_ATTEMPTS=[]", "SPECIMEN_FAILURE="+tc.detail,
						"MB_TEST_OOM_ROOT="+partcommandtest.OOMRoot(t), fmt.Sprintf("SPECIMEN_OOM_KILL=%t", tc.oomKill))
					cmd.Env = append(cmd.Env, rigPodProofEnv(pod, workerUID)...)
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("the part command: %v\n%s", err, out)
					}
					data := read(BuildManifestObject)
					var manifest buildManifest
					if err := json.Unmarshal(data, &manifest); err != nil {
						t.Fatal(err)
					}
					for _, obj := range manifest.Objects {
						r.bkt.writeGeneration(settings.object(job, obj.Name), obj.Generation, read(obj.Name))
					}
					return data
				}})
				r.stepBot(b)
				records := r.jr.kinds(BuildResult)
				if len(records) != n || len(records[n-1].FailedParts) != 1 || records[n-1].FailedParts[0].Job != job {
					t.Fatalf("results %+v; want the failed part %s on push %d", records, job, n)
				}
				result := records[n-1]
				file := result.FailedParts[0].File
				if file == nil || len(file.Targets) != 1 {
					t.Fatalf("failed part %+v; want one pinned-writer target", result.FailedParts[0])
				}
				target := file.Targets[0]
				if target.Label != label || target.Status != "FAILED_TO_BUILD" || target.Class != tc.class ||
					target.Exit != tc.exit || target.Log != actionLog || target.Infrastructure != (tc.exit == 0) {
					t.Fatalf("pinned-writer target %+v; want %s (%s), action exit %d and its stderr", target, label, tc.class, tc.exit)
				}
				const oomMark = "the kernel's out-of-memory killer ended 1 process while the run lasted (/proc/vmstat oom_kill 0 to 1)"
				if strings.Contains(file.Infrastructure, "out-of-memory") != tc.oomKill || tc.oomKill && file.Infrastructure != oomMark {
					t.Fatalf("failed-target file marked %q; want the out-of-memory mark only where the run raised the count", file.Infrastructure)
				}
				writerDigest := sha256Hex(read(BuildFailedObject))
				if !slices.ContainsFunc(r.jr.kinds(BuildEvidence), func(e BuildEvent) bool {
					return e.Job == job && e.Push == n && e.Digest == sha256Hex(read(BuildManifestObject)) && e.GroupExit == "1" &&
						slices.ContainsFunc(e.Objects, func(obj BuildObjectRef) bool {
							return obj.Name == BuildFailedObject && obj.Generation == 7 && obj.SHA256 == writerDigest
						})
				}) {
					t.Fatalf("push %d lacks the published manifest and writer object: %+v", n, r.jr.kinds(BuildEvidence))
				}
				if tc.phase == "" {
					if result.Result != "failed" || result.TargetReportsDigest == "" || len(stagings.pushes) != 0 ||
						len(stagings.cancels) != 0 || !slices.Equal(stagings.ended, []StagingVerdict{tc.verdict}) {
						t.Fatalf("result %+v, pushes %v, ends %v; want %s without retry", result, stagings.pushes, stagings.ended, tc.verdict)
					}
					left := stagings.left[0]
					if tc.verdict == StagingLeaves {
						if len(left) != 1 || left[0].Number != 1 || left[0].Head != members[0].Head ||
							left[0].Reason != LeftOwnFailure || left[0].Test != label || left[0].Log != actionLog {
							t.Fatalf("departures %+v; want only member #1 at the tested head with the real action's failure", left)
						}
					} else if len(left) != 0 {
						t.Fatalf("a split named members: %+v", left)
					}
					continue
				}
				if result.Result != "none" || result.Reason != "part 1 failed before any test attempt ("+tc.class+"): "+tc.phase ||
					result.TargetReportsDigest != "" || len(r.publications) != 0 || len(stagings.unknown) != 0 ||
					stagings.cancels[BuildServiceWork] != n ||
					!slices.EqualFunc(r.s.Members, members, func(a, b Member) bool { return a.Number == b.Number && a.Head == b.Head }) {
					t.Fatalf("push %d: result %+v, staging %+v, ends %v; want the bound setup diagnosis without attribution",
						n, result, r.s, stagings.ended)
				}
				if n < tries {
					if len(stagings.ended) != 0 || len(stagings.pushes) != n || len(stagings.left) != 0 {
						t.Fatalf("push %d: ends %v, pushes %v, departures %v; want just one more push", n, stagings.ended, stagings.pushes, stagings.left)
					}
					next := stagings.pushes[n-1]
					if next.N != n+1 || next.Reason != PushRunsAgain || next.Ref != fmt.Sprintf("%s%d", prefix, n+1) ||
						stagings.pushParents[n-1] != (buildPushParent{r.s.Repo, r.s.ID, n, r.push.Run}) {
						t.Fatalf("retry %+v of %+v is not the next push of the same staging", next, stagings.pushParents[n-1])
					}
					r.push = next
				} else {
					if len(stagings.pushes) != 2 || !slices.Equal(stagings.ended, []StagingVerdict{StagingCancelledThrice}) {
						t.Fatalf("pushes %v, ends %v; the third no-result must not submit a fourth push", stagings.pushes, stagings.ended)
					}
					if len(stagings.left) != 1 || !slices.EqualFunc(stagings.left[0], members, func(l StagingLeft, m Member) bool {
						return l.Number == m.Number && l.Head == m.Head && l.Reason == LeftCancelledThrice
					}) {
						t.Fatalf("departures %+v; want only the existing cancellation limit for the same members and heads", stagings.left)
					}
				}
			}
		})
	}
}

// Each Bazel command of a part Job starts Bazel's server with the 4 GiB heap that main's hosted CI
// setup gives, as each of the plan Job's does.
func TestBuildPartGivesBazelTheHeapOfMainsCI(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	tmp, uploads, logs := t.TempDir(), t.TempDir(), t.TempDir()
	partcommandtest.Write(t, logs, "gazelle_test/test.log", "--- BUILD.bazel\n+++ BUILD.bazel\n@@ -1 +1 @@\n-# before\n+# after\n")
	attempts := []map[string]any{{"run": 1, "shard": 1, "attempt": 1, "status": "FAILED", "uri": "file://" + filepath.Join(logs, "gazelle_test", "test.log")}}
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--test_output=errors"},
		WriterPin: map[string]WriterPin{BuildArchNative: {URL: partcommandtest.WriterURL, SHA256: fixture.Digest}}}
	req := buildJobRequest{Name: "mbb-1-part", Role: BuildRolePart, Arch: BuildArchNative, Part: 1, Parts: 1, Commit: fixture.Commit, Base: strings.Repeat("b", 40),
		Platforms: settings.platforms()}
	calls := filepath.Join(tmp, "bazel-calls")
	cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
	cmd.Dir = fixture.Checkout
	cmd.Env = append(partcommandtest.GitEnv(), "PATH="+fixture.Bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp, "FAKE_UPLOADS="+uploads,
		"SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+fixture.Archive, "SPECIMEN_EMPTY_INPUTS=false",
		"SPECIMEN_ATTEMPTS="+string(mustJSON(attempts)), "SPECIMEN_FAILURE=null", "SPECIMEN_BAZEL_LOG="+calls)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the part command: %v\n%s", err, out)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	var commands []string
	for _, call := range strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' }) {
		startup, command, _ := splitBazelCall(call)
		if !slices.Equal(startup, []string{"--host_jvm_args=-Xmx4g"}) {
			t.Errorf("the part's bazel %s has the startup options %q, want only --host_jvm_args=-Xmx4g", command, startup)
		}
		commands = append(commands, command)
	}
	if !slices.Contains(commands, "test") {
		t.Fatalf("control: the part's Bazel commands are %q, with no bazel test", commands)
	}
}

func TestBuildServicePartCarriesTheFailureDetailAndStderr(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	const label = "//:gazelle_test"
	const failure = `{"message":"compile failed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":7}}`
	const stderr = "input.txt:2: invalid declaration"
	req := buildJobRequest{Name: "mbb-1-part", Role: BuildRolePart, Arch: BuildArchNative, Part: 1, Parts: 1, Commit: fixture.Commit, Base: strings.Repeat("b", 40)}
	settings := BuildSettings{
		Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--test_output=errors"},
		WriterPin: map[string]WriterPin{req.Arch: {URL: partcommandtest.WriterURL, SHA256: fixture.Digest}},
	}
	req.Platforms = settings.platforms()
	read := func(t *testing.T, path string) []byte {
		t.Helper()
		payload, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	run := func(t *testing.T, exit string) (string, string, buildManifest) {
		t.Helper()
		tmp, uploads, logs := t.TempDir(), t.TempDir(), t.TempDir()
		partcommandtest.Write(t, logs, "action.stderr", "\n  "+stderr+"\nsecond line\n")
		cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
		cmd.Dir = fixture.Checkout
		cmd.Env = append(partcommandtest.GitEnv(), "PATH="+fixture.Bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp,
			"FAKE_UPLOADS="+uploads, "SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+fixture.Archive,
			"SPECIMEN_EMPTY_INPUTS=false", "SPECIMEN_ATTEMPTS=[]", "SPECIMEN_FAILURE="+failure, "SPECIMEN_BUILD_EXIT="+exit)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the part command: %v\n%s", err, out)
		}
		if got := strings.Fields(string(read(t, filepath.Join(uploads, BuildExitObject)))); len(got) == 0 || got[0] != exit {
			t.Fatalf("published Bazel exit %q, want %s", got, exit)
		}
		var manifest buildManifest
		if err := json.Unmarshal(read(t, filepath.Join(uploads, BuildManifestObject)), &manifest); err != nil {
			t.Fatal(err)
		}
		return tmp, uploads, manifest
	}
	tmp, uploads, manifest := run(t, "1")
	verdictPaths, err := filepath.Glob(filepath.Join(tmp, "mb-failure.*", "verdict.json"))
	if err != nil || len(verdictPaths) != 1 {
		t.Fatalf("part writer verdict paths = %v, %v, want one recorded verdict", verdictPaths, err)
	}
	var verdict struct {
		Complete bool
		Targets  []struct {
			Label, Status string
			Failure       struct {
				Class string
				Exit  int
				Log   string
			}
		}
	}
	if err := json.Unmarshal(read(t, verdictPaths[0]), &verdict); err != nil {
		t.Fatal(err)
	}
	if len(verdict.Targets) != 1 {
		t.Fatalf("part writer received %d targets, want one", len(verdict.Targets))
	}
	target := verdict.Targets[0]
	t.Run("real_part_command", func(t *testing.T) {
		if !verdict.Complete || target.Label != label || target.Status != "FAILED_TO_BUILD" {
			t.Fatalf("part writer verdict = %+v, want complete build failure for %s", verdict, label)
		}
		payload := read(t, filepath.Join(uploads, BuildFailedObject))
		if !slices.ContainsFunc(manifest.Objects, func(object buildManifestObject) bool {
			return object.Name == BuildFailedObject && object.Size == int64(len(payload)) && object.SHA256 == sha256Hex(payload)
		}) {
			t.Fatalf("manifest does not bind the posted %s: %+v", BuildFailedObject, manifest.Objects)
		}
		for _, exit := range []string{"34", "36", "39"} {
			t.Run("bazel_exit_"+exit, func(t *testing.T) {
				_, uploads, manifest := run(t, exit)
				if slices.ContainsFunc(manifest.Objects, func(object buildManifestObject) bool { return object.Name == BuildFailedObject }) {
					t.Fatalf("Bazel exit %s published failed-target evidence: %+v", exit, manifest.Objects)
				}
				if _, err := os.Stat(filepath.Join(uploads, BuildFailedObject)); !os.IsNotExist(err) {
					t.Fatalf("Bazel exit %s left a failed-target upload, stat error = %v", exit, err)
				}
			})
		}
	})
	t.Run("detail_kept", func(t *testing.T) {
		if target.Failure.Class != "spawn.NON_ZERO_EXIT" || target.Failure.Exit != 7 {
			t.Fatalf("part writer received class %q and spawn exit %d, want spawn.NON_ZERO_EXIT and 7", target.Failure.Class, target.Failure.Exit)
		}
	})
	t.Run("stderr_kept", func(t *testing.T) {
		if target.Failure.Log != stderr {
			t.Fatalf("part writer received stderr %q, want %q", target.Failure.Log, stderr)
		}
	})
}

func assertFailedPartUpload(t *testing.T, uploads string, req buildJobRequest, usable, hasHook bool, wantPaths, wantRecords []string) {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(uploads, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	objects := map[string][]byte{
		BuildPartObject: read(BuildPartObject), BuildBEPObject: read(BuildBEPObject), BuildExitObject: read(BuildExitObject),
		buildTargetTags: read(buildTargetTags),
	}
	if len(objects[BuildBEPObject]) == 0 {
		t.Fatal("the failed part published no build events")
	}
	if fields := strings.Fields(string(objects[BuildExitObject])); len(fields) == 0 || fields[0] != "3" {
		t.Fatalf("recorded Bazel exit %q, want 3", objects[BuildExitObject])
	}
	var part buildPart
	if err := json.Unmarshal(objects[BuildPartObject], &part); err != nil {
		t.Fatal(err)
	}
	var manifest buildManifest
	manifestBytes := read(BuildManifestObject)
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Commit != req.Commit || manifest.TargetsSHA256 != part.TargetsSHA256 {
		t.Fatalf("manifest %+v does not describe the published part %+v", manifest, part)
	}
	index := slices.IndexFunc(manifest.Objects, func(ref buildManifestObject) bool { return ref.Name == BuildFailedObject })
	if index >= 0 {
		data := read(BuildFailedObject)
		if strings.Contains(string(data), "specimen-credential") || strings.Contains(string(data), "/temporary/runner/") {
			t.Fatal("published evidence contains a Bazel credential or per-job path")
		}
		ref := manifest.Objects[index]
		if ref.Generation != 7 || ref.SHA256 != sha256Hex(data) || ref.Size != int64(len(data)) {
			t.Fatalf("failed-target manifest entry %+v does not bind the uploaded bytes", ref)
		}
		objects[BuildFailedObject] = data
	} else if usable {
		t.Fatalf("part with the pinned writer uploaded no %s: %+v", BuildFailedObject, manifest.Objects)
	}
	planPart := buildPlanPart{Part: 1, Arch: req.Arch, Targets: []string{"//:gazelle_test"}}
	plan := buildPlan{Base: req.Base, BaseFiles: part.BaseFiles, TargetsSHA256: part.TargetsSHA256, BazelOptions: []string{"--test_output=errors"}, Targets: []buildTarget{{Label: "//:gazelle_test", Test: true}}}
	outcome, why := checkPart(Staging{SHA: req.Commit}, plan, planPart, map[string]bool{"//:gazelle_test": true}, objects)
	if why != "" {
		t.Fatalf("Dispatch refused the part: %s", why)
	}
	cause := FindStagingCause([]FailedJob{{Name: req.Name, Evidence: outcome.evidence}}, []MemberChange{{Number: 1, Files: []string{"BUILD.bazel"}}}, nil)
	verdict, named := cause.Verdict()
	if !usable {
		if cause.Unknown == "" || len(named) != 0 {
			t.Fatalf("unusable failed-target evidence gave cause %+v, want explicit unknown", cause)
		}
		return
	}
	file := outcome.evidence.File
	wantOptions := []string{"sha256:" + sha256Hex([]byte(`[["test_output","errors"]]`))}
	if file == nil || cause.Unknown != "" || verdict != CauseLeaves || !slices.Equal(named, []int{1}) ||
		len(file.Targets) != 1 || !slices.Equal(file.BazelOptions, wantOptions) {
		t.Fatalf("released writer evidence %+v, cause %+v", outcome.evidence, cause)
	}
	target := file.Targets[0]
	if target.WholeTree != hasHook || !slices.Equal(target.NamedPaths, wantPaths) || !slices.Equal(target.Records, wantRecords) ||
		slices.Contains(target.Inputs, "bazel/stage-change-base.py") != hasHook || !slices.Contains(target.Inputs, "input.txt") ||
		!slices.Contains(target.Defects, "no-sandbox") {
		t.Fatalf("released writer target %+v lacks its own log, rule or checkout inputs", target)
	}
}
