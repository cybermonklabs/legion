package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
	"github.com/sjawhar/legion/tools/bazelci/runtimeinputs"
)

const emptyServicesOutput = "LEGION_SERVICE_IMAGES=v1:sha256:4b4d8605d0074a86b8a11a3ac17d0a1efd190678beee66105d3efd5166d47b5b\nLEGION_SERVICE_SETTINGS=v1:sha256:2d65379d1cef2371518899afef5a91e830146a01d9435d992980533293316a21\n"
const cliServices = `{"postgres":{"id":"1111111111111111111111111111111111111111111111111111111111111111","ports":{"5432":"49153"}}}`
const cliImages = `{"bazel-remote":{"reference":"example/bazel-remote@sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","platform_image":"sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"}}`
const cliSettings = `{"bazel-remote":{"command":["--max_size=5"],"ratio":0.25,"limits":{},"proxy":null,"big":12345678901234567890}}`
const cliInspect = `{"Id":"1111111111111111111111111111111111111111111111111111111111111111","Name":"/a1b2c3_postgres","Image":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","Config":{"Hostname":"1111111111","Image":"postgres:17@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","Cmd":["postgres","-c","fsync=off"],"Entrypoint":["docker-entrypoint.sh"],"Env":["POSTGRES_PASSWORD=postgres","PATH=/usr/local/bin:/usr/bin","LANG=en_US.utf8","GREETING=caf\u00e9 \u2603 \ud83d\ude00 <&>","lower=after-upper"],"User":"","WorkingDir":"","Healthcheck":{"Test":["CMD-SHELL","pg_isready"],"Interval":1000000000,"Timeout":5000000000,"Retries":30},"ExposedPorts":{"5432/tcp":{}}},"HostConfig":{"ShmSize":67108864,"Memory":0,"MemorySwap":0,"NanoCpus":0,"CpuQuota":0,"CpuPeriod":0,"PidsLimit":null,"CapAdd":null,"CapDrop":null,"SecurityOpt":null,"Privileged":false,"ReadonlyRootfs":false,"NetworkMode":"github_network_1","PortBindings":{"5432/tcp":[{"HostIp":"","HostPort":"49153"}]}},"NetworkSettings":{"Ports":{"5432/tcp":[{"HostIp":"0.0.0.0","HostPort":"49153"}]},"Networks":{"github_network_1":{"IPAddress":"172.18.0.2","Aliases":["postgres"]}}}}`

func dockerFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write(t, root+"/docker", "#!/bin/sh\nexec cat \"$FAKE_DOCKER_DIR/$4.json\"\n", 0o755)
	write(t, root+"/"+strings.Repeat("1", 64)+".json", "["+cliInspect+"]\n", 0o644)
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_DOCKER_DIR", root)
	return root
}

func write(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

func TestServicesCommandMatchesPythonStdout(t *testing.T) {
	dockerFixture(t)
	var stdout, stderr bytes.Buffer
	code := run([]string{"services", "--services-json", cliServices, "--images-json", cliImages, "--settings-json", cliSettings}, &stdout, &stderr)
	const want = "LEGION_SERVICE_IMAGES=v1:sha256:1684438be17a510d5121748d834bec12f73028ce3419113667552baac396bbaf\nLEGION_SERVICE_SETTINGS=v1:sha256:c6d4ac49d2573fb9261ec822708548d00c3512ae0e56c12f5b205cbdfb2745e9\n"
	if code != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q; want Python's stdout %q", code, &stdout, &stderr, want)
	}
}

// browser prints what services prints for the maps runtimeinputs.BrowserService returns, from the
// shard job's environment and the lane it is given.
func TestBrowserCommandPrintsTheServicesIdentitiesOfItsMaps(t *testing.T) {
	images := map[string]any{"dispatch-browser": "example/browser@sha256:aaaa"}
	settings := map[string]any{"dispatch-browser": map[string]any{
		"container_options": "--user 1001",
		"tools":             map[string]any{"node": "v1:sha256:bbbb"},
	}}
	var read runtimeinputs.Browser
	saved := browserService
	browserService = func(b runtimeinputs.Browser) (map[string]any, map[string]any, error) {
		read = b
		return images, settings, nil
	}
	t.Cleanup(func() { browserService = saved })
	t.Setenv("BROWSER_IMAGE", "example/browser@sha256:aaaa")
	t.Setenv("BROWSER_CONTAINER_OPTIONS", "--user 1001")

	imagesJSON, err := inputidentity.Canonical(images)
	if err != nil {
		t.Fatal(err)
	}
	settingsJSON, err := inputidentity.Canonical(settings)
	if err != nil {
		t.Fatal(err)
	}
	var want, stderr bytes.Buffer
	if code := run([]string{"services", "--images-json", string(imagesJSON), "--settings-json", string(settingsJSON)}, &want, &stderr); code != 0 {
		t.Fatalf("services: exit %d, stderr %q", code, &stderr)
	}
	var stdout bytes.Buffer
	stderr.Reset()
	code := run([]string{"browser"}, &stdout, &stderr)
	if code != 0 || stdout.String() != want.String() || stderr.Len() != 0 {
		t.Errorf("exit %d, stdout %q, stderr %q; want services' stdout %q", code, &stdout, &stderr, &want)
	}
	if read.Image != "example/browser@sha256:aaaa" || read.ContainerOptions != "--user 1001" ||
		read.Root != "." || read.PostgreSQLBin != runtimeinputs.PostgreSQLServerBinaries {
		t.Errorf("BrowserService read %+v", read)
	}
}

func TestEmptyServicesAndOptionOrder(t *testing.T) {
	for _, args := range [][]string{
		{"services"},
		{"services", "--services-json", "", "--images-json", "null", "--settings-json", "{}"},
		{"--services-json={}", "services", "--images-json={}", "--settings-json={}"},
		{"--services-json", "{}", "--images-json", "{}", "--settings-json", "{}", "services"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		if code != 0 || stdout.String() != emptyServicesOutput || stderr.Len() != 0 {
			t.Errorf("args %q: exit %d, stdout %q, stderr %q", args, code, &stdout, &stderr)
		}
	}
}

func TestRunnerCommandAssignments(t *testing.T) {
	root := t.TempDir()
	templates := filepath.Join(root, "templates")
	if err := os.Mkdir(templates, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, templates+"/description", "Unnamed repository\n", 0o644)
	// The isolated PATH holds only the tools the runner and host identities need.
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ldd", "uname", "getconf"} {
		tool, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(tool, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("GIT_TEMPLATE_DIR", templates)
	host, err := runtimeinputs.CurrentHost()
	if err != nil {
		t.Fatal(err)
	}
	identity := runnerIdentity(t, host)
	// The golden is of a runner with no program and no PostgreSQL, which this machine may have.
	bare := host
	bare.Path = root
	bare.PostgreSQLPrefix = ""
	if got := runnerIdentity(t, bare); host.Machine == "x86_64" && got != "v1:sha256:7bc9893fa72848d901033c87e54d724f1eb6c52519fdb1ad702f1535460775ae" {
		t.Errorf("bare runner identity %s differs from Python's", got)
	}
	var stdout, stderr bytes.Buffer
	// runner, like the Python CLI, does not parse JSON options it does not use.
	code := run([]string{"runner", "--services-json", "invalid", "--images-json", "invalid", "--settings-json", "invalid"}, &stdout, &stderr)
	hostIDs, err := hostTestIdentities(host.Machine, "/proc/sys")
	if err != nil {
		t.Fatal(err)
	}
	want := "LEGION_RUNNER_TOOLS=" + identity + "\n" + strings.Join(hostIDs, "\n") + "\n" + emptyServicesOutput
	if code != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("exit %d, stdout %q, stderr %q; want %q", code, &stdout, &stderr, want)
	}
}

func TestHostIdentityChangesOnlyForItsInput(t *testing.T) {
	root := t.TempDir()
	kernel := filepath.Join(root, "kernel")
	if err := os.Mkdir(kernel, 0o755); err != nil {
		t.Fatal(err)
	}
	pidMax := filepath.Join(kernel, "pid_max")
	write(t, pidMax, "4096\n", 0o644)
	read := func() []string {
		t.Helper()
		ids, err := hostTestIdentities("test-machine", root)
		if err != nil {
			t.Fatal(err)
		}
		for i, prefix := range []string{"LEGION_ID_KERNEL", "LEGION_ID_USER", "LEGION_ID_NAMESPACES"} {
			if len(ids) != 3 || !strings.HasPrefix(ids[i], prefix+"=v1:sha256:") {
				t.Fatalf("missing %s in %q", prefix, ids)
			}
		}
		return ids
	}
	base := read()
	write(t, pidMax, "8192\n", 0o644)
	changed := read()
	if base[0] == changed[0] || base[1] != changed[1] || base[2] != changed[2] {
		t.Fatalf("changing pid_max changed the wrong identities: %q -> %q", base, changed)
	}
	write(t, filepath.Join(kernel, "apparmor_restrict_unprivileged_userns"), "0\n", 0o644)
	namespaced := read()
	if changed[0] != namespaced[0] || changed[1] != namespaced[1] || changed[2] == namespaced[2] {
		t.Fatalf("changing the namespace setting changed the wrong identities: %q -> %q", changed, namespaced)
	}
	if err := os.Remove(pidMax); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(pidMax, 0o755); err != nil {
		t.Fatal(err)
	}
	if ids, err := hostTestIdentities("test-machine", root); err == nil || len(ids) != 0 {
		t.Fatalf("unreadable setting returned %q, %v; want no assignments and an error", ids, err)
	}
}

func runnerIdentity(t *testing.T, host runtimeinputs.Host) string {
	t.Helper()
	value, err := runtimeinputs.Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := inputidentity.Identity(value)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func TestCommandUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		nil, {"other"}, {"runner", "services"}, {"services", "extra"}, {"services", "--unknown"}, {"services", "--services-json"},
		{"browser", "full"}, {"browser", "nightly"}, {"references"}, {"runner", "full"},
		{"browser", "--images-json", "{}"}, {"--services-json={}", "browser"}, {"browser", "--settings-json", "{}"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("args %q: exit %d, stdout %q, stderr %q", args, code, &stdout, &stderr)
		}
	}
}

// A word after browser is refused as a usage error, which names the kinds, rather than read.
func TestBrowserCommandTakesNoArgument(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"browser", "full"}, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `want one kind, runner, services or browser; got ["browser" "full"]`) {
		t.Errorf("exit %d, stdout %q, stderr %q; want a usage error naming the kinds", code, &stdout, &stderr)
	}
}

func TestHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"--help"}, &stdout, &stderr)
	if code != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), usage) {
		t.Errorf("exit %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}
}

func TestCommandFailuresUseStderrOnly(t *testing.T) {
	root := dockerFixture(t)
	for _, args := range [][]string{
		{"services", "--services-json", "{"},
		{"services", "--images-json", "{"},
		{"services", "--settings-json", "{} {}"},
		{"services", "--services-json", cliServices, "--images-json", `{"postgres":{}}`},
	} {
		assertCommandFailure(t, args, "")
	}
	write(t, root+"/"+strings.Repeat("1", 64)+".json", "["+strings.Replace(cliInspect, "postgres:17@sha256:"+strings.Repeat("b", 64), "postgres:17", 1)+"]", 0o644)
	assertCommandFailure(t, []string{"services", "--services-json", cliServices}, "no pinned image digest")
	write(t, root+"/docker", "#!/bin/sh\necho 'inspect failure' >&2\nexit 7\n", 0o755)
	assertCommandFailure(t, []string{"services", "--services-json", cliServices}, "inspect failure")
}

func TestCommandsRejectIllFormedUnicode(t *testing.T) {
	root := dockerFixture(t)
	for _, c := range []struct{ name, text, message string }{
		{"lone_high", `{"value":"\ud800"}`, "UTF-16"},
		{"lone_low", `{"value":"\udc00"}`, "UTF-16"},
		{"high_key", `{"\ud800":1}`, "UTF-16"},
		{"low_key", `{"\udfff":1}`, "UTF-16"},
		{"invalid_utf8_string", "{\"value\":\"\xff\"}", "UTF-8"},
		{"invalid_utf8_key", "{\"\xff\":1}", "UTF-8"},
		{"invalid_pair", `{"value":"\udbff\ue000"}`, "UTF-16"},
		{"separate_strings", `{"value":["\ud800","\udc00"]}`, "UTF-16"},
	} {
		for _, option := range []string{"--services-json", "--images-json", "--settings-json"} {
			t.Run(c.name+"/"+option, func(t *testing.T) {
				assertCommandFailure(t, []string{"services", option, c.text}, c.message)
			})
		}
		t.Run(c.name+"/inspect", func(t *testing.T) {
			inspect := "[" + strings.TrimSuffix(cliInspect, "}") + `,"unicode":` + c.text + "}]"
			write(t, root+"/"+strings.Repeat("1", 64)+".json", inspect, 0o644)
			assertCommandFailure(t, []string{"services", "--services-json", cliServices}, c.message)
		})
	}
}

func TestServicesCommandUnicodeIdentities(t *testing.T) {
	images, _, _ := strings.Cut(emptyServicesOutput, "\n")
	for _, c := range []struct{ name, text, value string }{
		{"astral_pair", `"\ud83d\ude00"`, "😀"},
		{"literal_astral", `"😀"`, "😀"},
		{"literal_replacement", `"�"`, "�"},
		{"escaped_replacement", `"\ufffd"`, "�"},
		{"literal_high_escape", `"\\ud800"`, `\ud800`},
		{"literal_low_escape", `"\\udc00"`, `\udc00`},
	} {
		t.Run(c.name, func(t *testing.T) {
			settings := map[string]any{"schema": 1, "settings": map[string]any{"service": map[string]any{"value": c.value}}}
			identity, err := inputidentity.Identity(settings)
			if err != nil {
				t.Fatal(err)
			}
			want := images + "\nLEGION_SERVICE_SETTINGS=" + identity + "\n"
			var stdout, stderr bytes.Buffer
			code := run([]string{"services", "--settings-json", `{"service":{"value":` + c.text + "}}"}, &stdout, &stderr)
			if code != 0 || stdout.String() != want || stderr.Len() != 0 {
				t.Errorf("exit %d, stdout %q, stderr %q; want %q", code, &stdout, &stderr, want)
			}
		})
	}
}

func assertCommandFailure(t *testing.T, args []string, message string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || stderr.Len() == 0 || !strings.Contains(stderr.String(), message) {
		t.Errorf("args %q: exit %d, stdout %q, stderr %q; want failure containing %q", args, code, &stdout, &stderr, message)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("output closed") }

func TestOutputFailureUsesStderr(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"services"}, failingWriter{}, &stderr); code != 1 || !strings.Contains(stderr.String(), "output closed") {
		t.Errorf("exit %d, stderr %q", code, &stderr)
	}
}

func TestBrowserCommandReadsItsEnvironment(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("BROWSER_IMAGE", "example/browser@sha256:"+strings.Repeat("a", 64))
	t.Setenv("BROWSER_CONTAINER_OPTIONS", "--init")
	for _, c := range []struct {
		want  string
		unset []string
	}{
		{"BROWSER_IMAGE is not set", []string{"BROWSER_IMAGE"}},
		{"BROWSER_CONTAINER_OPTIONS is not set", []string{"BROWSER_CONTAINER_OPTIONS"}},
		// Every variable is set; the empty working directory holds none of the prepared contracts.
		{"browser runtime input is missing or empty: packages/contracts/dist", nil},
	} {
		t.Run(c.want, func(t *testing.T) {
			for _, name := range c.unset {
				t.Setenv(name, "")
				os.Unsetenv(name)
			}
			assertCommandFailure(t, []string{"browser"}, c.want)
		})
	}
}

// The file `bazel --bazelrc=PATH test --config=ci` reads: exactly the two service identities, each
// as a test:ci line, since a plain test line loses to the --config=ci expansion of .bazelrc.
func TestServicesBazelrcLines(t *testing.T) {
	dockerFixture(t)
	path := filepath.Join(t.TempDir(), "runtime.bazelrc")
	write(t, path, "test:ci --test_env=LEGION_SERVICE_IMAGES=stale\n", 0o600)
	for _, c := range []struct {
		args []string
		want string
	}{
		{
			[]string{"services", "--services-json", cliServices, "--images-json", cliImages, "--settings-json", cliSettings, "--bazelrc", path},
			"test:ci --test_env=LEGION_SERVICE_IMAGES=v1:sha256:1684438be17a510d5121748d834bec12f73028ce3419113667552baac396bbaf\n" +
				"test:ci --test_env=LEGION_SERVICE_SETTINGS=v1:sha256:c6d4ac49d2573fb9261ec822708548d00c3512ae0e56c12f5b205cbdfb2745e9\n",
		},
		{
			[]string{"--bazelrc=" + path, "services"},
			"test:ci --test_env=LEGION_SERVICE_IMAGES=v1:sha256:4b4d8605d0074a86b8a11a3ac17d0a1efd190678beee66105d3efd5166d47b5b\n" +
				"test:ci --test_env=LEGION_SERVICE_SETTINGS=v1:sha256:2d65379d1cef2371518899afef5a91e830146a01d9435d992980533293316a21\n",
		},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(c.args, &stdout, &stderr); code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("args %q: exit %d, stdout %q, stderr %q", c.args, code, &stdout, &stderr)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("args %q: %s holds %q; want %q", c.args, path, got, c.want)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
			t.Errorf("args %q: %s: mode %v, %v; want 0644", c.args, path, info.Mode(), err)
		}
	}
	assertOnlyEntries(t, filepath.Dir(path), "runtime.bazelrc")
}

func TestBazelrcUsageErrorsWriteNothing(t *testing.T) {
	directory := t.TempDir()
	t.Chdir(directory)
	for _, args := range [][]string{
		{"browser", "full", "--bazelrc", filepath.Join(directory, "runtime.bazelrc")},
		{"runner", "--bazelrc", filepath.Join(directory, "runtime.bazelrc")},
		{"services", "--bazelrc", ""},
		{"services", "--bazelrc", "runtime.bazelrc"},
		{"services", "--bazelrc=./runtime.bazelrc"},
		{"services", "--bazelrc"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("args %q: exit %d, stdout %q, stderr %q", args, code, &stdout, &stderr)
		}
	}
	assertOnlyEntries(t, directory)
}

func TestBazelrcFailuresLeaveTheFileAsItWas(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "runtime.bazelrc")
	const old = "test:ci --test_env=LEGION_SERVICE_IMAGES=old\n"
	write(t, path, old, 0o644)
	assertCommandFailure(t, []string{"services", "--services-json", "{", "--bazelrc", path}, "--services-json")
	if got, err := os.ReadFile(path); err != nil || string(got) != old {
		t.Errorf("%s holds %q, %v after a failed run; want %q", path, got, err, old)
	}
	// A directory at the path, and a path whose directory is missing.
	taken := filepath.Join(directory, "taken")
	if err := os.Mkdir(taken, 0o755); err != nil {
		t.Fatal(err)
	}
	assertCommandFailure(t, []string{"services", "--bazelrc", taken}, "--bazelrc")
	assertCommandFailure(t, []string{"services", "--bazelrc", filepath.Join(directory, "missing", "runtime.bazelrc")}, "--bazelrc")
	assertOnlyEntries(t, directory, "runtime.bazelrc", "taken")
	assertOnlyEntries(t, taken)
}

// assertOnlyEntries fails unless directory holds exactly names: no stray file of a rename.
func assertOnlyEntries(t *testing.T, directory string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if strings.Join(got, " ") != strings.Join(names, " ") {
		t.Errorf("%s holds %q; want %q", directory, got, names)
	}
}
