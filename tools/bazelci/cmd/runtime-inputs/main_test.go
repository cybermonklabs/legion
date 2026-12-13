package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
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
	t.Setenv("PATH", root)
	t.Setenv("GIT_TEMPLATE_DIR", templates)
	t.Setenv("LEGION_TEST_OMP", "")
	host, err := runtimeinputs.CurrentHost()
	if err != nil {
		t.Fatal(err)
	}
	value, err := runtimeinputs.Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := inputidentity.Identity(value)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	// runner, like the Python CLI, does not parse JSON options it does not use.
	code := run([]string{"runner", "--services-json", "invalid", "--images-json", "invalid", "--settings-json", "invalid"}, &stdout, &stderr)
	want := "LEGION_RUNNER_TOOLS=" + identity + "\n" + emptyServicesOutput
	if code != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("exit %d, stdout %q, stderr %q; want %q", code, &stdout, &stderr, want)
	}
}

func TestCommandUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		nil, {"other"}, {"runner", "services"}, {"services", "extra"}, {"services", "--unknown"}, {"services", "--services-json"},
		{"runner", "--require", "unknown"}, {"services", "--require", "python"}, {"runner", "--verify"},
		{"checkout", "--images-json", "{}"}, {"browser"}, {"browser", "--lane", "unknown"},
		{"runner", "--profile", "ask-card"}, {"services", "--dispatch-bin", "/unused"},
		{"browser", "--profile", "unknown"}, {"browser", "--profile", "shard"},
		{"browser", "--profile", "ask-card", "--lane", "unknown"},
		{"checkout", "--browser-path", "/unused"}, {"runner", "--postgresql-settings-json", "{}"},
		{"services", "--require", "browser_runtime"},
		{"browser", "--lane", "full", "--discover-runtime"},
		{"runner", "--discover-runtime"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("args %q: exit %d, stdout %q, stderr %q", args, code, &stdout, &stderr)
		}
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
	assertCommandFailure(t, []string{"services", "--services-json", cliServices}, "could not inspect a required runtime input")
}

func TestCommandsRejectIllFormedUnicode(t *testing.T) {
	root := dockerFixture(t)
	for _, c := range []struct{ name, text string }{
		{"lone_high", `{"value":"\ud800"}`},
		{"lone_low", `{"value":"\udc00"}`},
		{"high_key", `{"\ud800":1}`},
		{"low_key", `{"\udfff":1}`},
		{"invalid_utf8_string", "{\"value\":\"\xff\"}"},
		{"invalid_utf8_key", "{\"\xff\":1}"},
		{"invalid_pair", `{"value":"\udbff\ue000"}`},
		{"separate_strings", `{"value":["\ud800","\udc00"]}`},
	} {
		for _, option := range []string{"--services-json", "--images-json", "--settings-json", "--docker-images-json"} {
			t.Run(c.name+"/"+option, func(t *testing.T) {
				assertCommandFailure(t, []string{"services", option, c.text}, option+": invalid JSON object")
			})
		}
		t.Run(c.name+"/inspect", func(t *testing.T) {
			inspect := "[" + strings.TrimSuffix(cliInspect, "}") + `,"unicode":` + c.text + "}]"
			write(t, root+"/"+strings.Repeat("1", 64)+".json", inspect, 0o644)
			assertCommandFailure(t, []string{"services", "--services-json", cliServices}, "could not inspect a required runtime input")
		})
		t.Run(c.name+"/image_inspect", func(t *testing.T) {
			write(t, root+"/docker", "#!/bin/sh\nexec /bin/cat \"$FAKE_DOCKER_DIR/image.json\"\n", 0o755)
			write(t, root+"/image.json", "["+c.text+"]", 0o644)
			assertCommandFailure(t, []string{"services", "--docker-images-json", `{"judge":"example/judge@sha256:` + strings.Repeat("a", 64) + `"}`}, "could not inspect a required runtime input")
			write(t, root+"/docker", "#!/bin/sh\nexec cat \"$FAKE_DOCKER_DIR/$4.json\"\n", 0o755)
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

func TestRuntimeInputRequiredInputs(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	t.Setenv("GIT_TEMPLATE_DIR", root+"/absent")
	t.Setenv("LEGION_TEST_OMP", "")
	for _, name := range strings.Fields("ar as awk base64 basename bash bun cat cc chmod cmp cp curl cut date dirname docker env find flock gcc getent git grep gzip head id jj jq ld ln ls mkdir mkfifo mktemp mv node openssl paste pgrep pkg-config printenv ps python3 readlink realpath rm rmdir sed seq setsid sh sha256sum sleep sort stat strace tail tar tee timeout tmux touch tr uname unzip wc wget xargs yes omp python libpq docker_daemon") {
		t.Run("missing/"+name, func(t *testing.T) {
			assertCommandFailure(t, []string{"runner", "--require", name}, "missing required runner inputs: "+name)
		})
	}
	assertCommandFailure(t, []string{"runner", "--require", "browser_runtime"}, "browser runtime inspection tool is missing: bun")
	assertCommandFailure(t, []string{"runner", "--require", "omp", "--require", "libpq", "--require", "omp"}, "missing required runner inputs: libpq, omp")
	write(t, root+"/docker", "#!/bin/sh\nexit 1\n", 0o755)
	probe := `{"executable":"` + hex.EncodeToString([]byte(root+"/python3")) + `","version_info":{"major":3},"libpq":null,"modules":{},"stdlib_roots":[],"site_roots":[],"yaml_roots":[]}`
	write(t, root+"/python3", "#!/bin/sh\nprintf '%s\\n' '"+probe+"'\n", 0o755)
	assertCommandFailure(t, []string{"runner", "--require", "docker", "--require", "python", "--require", "libpq", "--require", "docker_daemon"}, "missing required runner inputs: docker_daemon, libpq")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--require", "python", "runner", "--require", "docker"}, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "LEGION_RUNNER_TOOLS=") || stderr.Len() != 0 {
		t.Fatalf("available clients: exit %d stdout %q stderr %q", code, &stdout, &stderr)
	}
	write(t, root+"/bun", "#!/bin/sh\necho v1\n", 0o755)
	var bunOut1, bunOut2, bunErr bytes.Buffer
	if code := run([]string{"runner", "--require", "bun"}, &bunOut1, &bunErr); code != 0 || !strings.HasPrefix(bunOut1.String(), "LEGION_RUNNER_TOOLS=") || bunErr.Len() != 0 {
		t.Fatalf("required bun present: exit %d stdout %q stderr %q", code, &bunOut1, &bunErr)
	}
	write(t, root+"/bun", "#!/bin/sh\necho v2\n", 0o755)
	if code := run([]string{"runner", "--require", "bun"}, &bunOut2, &bunErr); code != 0 || bunOut2.String() == bunOut1.String() || bunErr.Len() != 0 {
		t.Fatalf("mutated bun bytes did not change runner identity: exit %d before=%q after=%q stderr=%q", code, &bunOut1, &bunOut2, &bunErr)
	}
	if err := os.Remove(root + "/bun"); err != nil {
		t.Fatal(err)
	}
	assertCommandFailure(t, []string{"runner", "--require", "bun"}, "missing required runner inputs: bun")
	var unknownOut, unknownErr bytes.Buffer
	if code := run([]string{"runner", "--require", "not_a_real_tool"}, &unknownOut, &unknownErr); code != 2 || unknownOut.Len() != 0 || !strings.Contains(unknownErr.String(), "unknown runner input: not_a_real_tool") {
		t.Fatalf("unknown requirement: exit %d stdout %q stderr %q", code, &unknownOut, &unknownErr)
	}
	for _, path := range []string{root + "/missing", root + "/not-executable"} {
		if path == root+"/not-executable" {
			write(t, path, "not executable", 0o644)
		}
		t.Setenv("LEGION_TEST_OMP", path)
		assertCommandFailure(t, []string{"runner"}, "LEGION_TEST_OMP")
	}
	t.Setenv("LEGION_TEST_OMP", "")
	for _, body := range []string{
		"printf '%s\\n' 'excluded-container-id credential-value' >&2; exit 7",
		"printf '%s\\n' 'excluded-container-id credential-value'",
	} {
		write(t, root+"/docker", "#!/bin/sh\n"+body+"\n", 0o755)
		for _, args := range [][]string{
			{"services", "--services-json", `{"postgres":{"id":"excluded-container-id"}}`},
			{"services", "--docker-images-json", `{"judge":"example/judge@sha256:` + strings.Repeat("a", 64) + `"}`},
		} {
			var out, diagnostic bytes.Buffer
			code := run(args, &out, &diagnostic)
			if code != 1 || out.Len() != 0 || diagnostic.Len() == 0 {
				t.Fatalf("inspection refusal: exit %d stdout %q stderr %q", code, &out, &diagnostic)
			}
			for _, sensitive := range []string{"excluded-container-id", "credential-value"} {
				if strings.Contains(diagnostic.String(), sensitive) {
					t.Fatal("inspection failure leaked lookup arguments or inspected content")
				}
			}
		}
	}
	// Exercise the production ten-second bound, not a fixture's own timeout or a build failure.
	for _, kind := range []string{"runner-probe", "named-image"} {
		t.Run("timeout/"+kind, func(t *testing.T) {
			args := []string{"runner", "--require", "python"}
			program := root + "/python3"
			if kind == "named-image" {
				args = []string{"services", "--docker-images-json", `{"judge":"example/judge@sha256:` + strings.Repeat("a", 64) + `"}`}
				program = root + "/docker"
			}
			write(t, program, "#!/bin/sh\nexec /bin/sleep 30\n", 0o755)
			assertCommandFailure(t, args, "runtime input inspection timed out")
		})
	}
	// A preloaded-image/job-service collision refuses without consulting a daemon.
	assertCommandFailure(t, []string{"services", "--services-json", `{"judge":{"id":"excluded-container-id"}}`, "--docker-images-json", `{"judge":"example/judge@sha256:` + strings.Repeat("a", 64) + `"}`}, "duplicate service input: judge")
}

func TestNamedImageCommand(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	digest := "sha256:" + strings.Repeat("b", 64)
	reference := "example/judge@sha256:" + strings.Repeat("a", 64)
	write(t, root+"/docker", "#!/bin/sh\nprintf '%s\\n' '[{\"Id\":\""+digest+"\",\"Architecture\":\"amd64\",\"Os\":\"linux\",\"Config\":{\"Env\":[\"Z=last\",\"A=first\"],\"Entrypoint\":[\"/judge\"],\"Cmd\":[\"run\"]}}]'\n", 0o755)
	named := `{"judge":"` + reference + `"}`
	settings := `{"judge":{"cpus":"2","memory":"4g","read_only":true}}`
	var stdout, stderr bytes.Buffer
	code := run([]string{"--docker-images-json", named, "services", "--settings-json", settings}, &stdout, &stderr)
	images := map[string]any{"schema": 1, "images": map[string]any{"judge": map[string]any{"reference": reference, "platform_image": digest}}}
	defaults := map[string]any{"environment": []string{"A=first", "Z=last"}, "entrypoint": []string{"/judge"}, "command": []string{"run"}, "user": "", "working_directory": "", "architecture": "amd64", "os": "linux"}
	runSettings := map[string]any{"cpus": "2", "memory": "4g", "read_only": true}
	imageID, err := inputidentity.Identity(images)
	if err != nil {
		t.Fatal(err)
	}
	settingsID, err := inputidentity.Identity(map[string]any{"schema": 1, "settings": map[string]any{"judge": map[string]any{"image": defaults, "run": runSettings}}})
	if err != nil {
		t.Fatal(err)
	}
	want := "LEGION_SERVICE_IMAGES=" + imageID + "\nLEGION_SERVICE_SETTINGS=" + settingsID + "\n"
	if code != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Fatalf("named image command: exit %d stdout %q stderr %q; want %q", code, &stdout, &stderr, want)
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
		{"runner", "--bazelrc", filepath.Join(directory, "runtime.bazelrc")},
		{"checkout", "--bazelrc", filepath.Join(directory, "runtime.bazelrc")},
		{"browser", "--lane", "full", "--bazelrc", filepath.Join(directory, "runtime.bazelrc")},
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

func TestRunnerBrowserRuntimeCommand(t *testing.T) {
	root := t.TempDir()
	put := func(name, text string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, path, text, mode)
	}
	for name, text := range map[string]string{
		"browser/chrome": "\x7fELF browser", "browser/data.pak": "resource",
		"modules/registry.js": "registry", "styles/app.css": "body { font-family: Fixture; }",
		"fonts/font.ttf": "font", "locale/locale-archive": "locale", "zones/UTC": "timezone",
		"gconv/gconv-modules.cache": "conversion", "loader/cache": "loader cache", "lib/loaded.so": "library",
		"dynamic/libpci.so.3": "pci", "dynamic/libwayland-client.so.0": "wayland",
		"dynamic/libxcb-shm.so.0": "xcb", "dynamic/libva.so.2": "va",
		"fontconfig/fonts.conf": "<fontconfig><dir>" + root + "/fonts</dir></fontconfig>",
	} {
		put(name, text, 0o755)
	}
	if err := os.MkdirAll(root+"/docs/site", 0o755); err != nil {
		t.Fatal(err)
	}
	selection := map[string]any{
		"engine": "chromium", "library_directories": []string{root + "/browser"},
		"executable": root + "/browser/chrome", "directory": root + "/browser", "registry": root + "/cache",
		"modules": []string{root + "/modules/registry.js"}, "stylesheets": []string{root + "/styles/app.css"},
		"families": []string{"Fixture"}, "locale_directories": []string{root + "/locale"},
		"locale_files": []string{root + "/locale/locale-archive"}, "locale_aliases": []string{},
		"gconv_directories": []string{root + "/gconv"}, "timezone_files": []string{root + "/zones/UTC"},
		"loader_files":       []string{root + "/loader/cache"},
		"loader_directories": []string{root + "/dynamic"},
	}
	data, err := json.Marshal(selection)
	if err != nil {
		t.Fatal(err)
	}
	put("bin/bun", "#!/bin/sh\nprintf '%s\\n' '"+string(data)+"'\n", 0o755)
	put("bin/ldd", "#!/bin/sh\nprintf 'libfixture.so => %s (0x1234)\\n' '"+root+"/lib/loaded.so'\n", 0o755)
	put("bin/fc-conflist", "#!/bin/sh\nprintf '+ %s: fixture\\n' '"+root+"/fontconfig/fonts.conf'\n", 0o755)
	for _, name := range []string{"fc-match", "fc-list"} {
		put("bin/"+name, "#!/bin/sh\nprintf '%s\\n' '"+root+"/fonts/font.ttf'\n", 0o755)
	}
	put("bin/locale", "#!/bin/sh\nprintf 'LANG=C.UTF-8\\n'\n", 0o755)
	put("bin/ldconfig", "#!/bin/sh\nprintf '%s (libc6) => %s/%s\\n' libpci.so.3 '"+root+"/dynamic' libpci.so.3 libwayland-client.so.0 '"+root+"/dynamic' libwayland-client.so.0 libxcb-shm.so.0 '"+root+"/dynamic' libxcb-shm.so.0 libva.so.2 '"+root+"/dynamic' libva.so.2\n", 0o755)
	t.Setenv("PATH", root+"/bin")
	t.Setenv("GIT_TEMPLATE_DIR", root+"/absent")
	t.Setenv("LEGION_TEST_OMP", "")
	t.Chdir(root)
	compute := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("exit %d stdout %q stderr %q", code, &stdout, &stderr)
		}
		return stdout.String()
	}
	baseline := compute("runner")
	selected := compute("runner", "--require", "browser_runtime")
	if selected == baseline || !strings.HasSuffix(selected, emptyServicesOutput) {
		t.Fatal("selection did not change the runner identity or changed the service identities")
	}
	if duplicate := compute("--require", "browser_runtime", "runner", "--require", "browser_runtime"); duplicate != selected {
		t.Fatal("repeated requirement changed the declaration")
	}
	for _, name := range []string{"browser/chrome", "browser/data.pak", "lib/loaded.so", "fonts/font.ttf", "fontconfig/fonts.conf", "locale/locale-archive", "zones/UTC"} {
		old, err := os.ReadFile(root + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		put(name, string(old)+"\n", 0o755)
		next := compute("runner", "--require", "browser_runtime")
		if next == selected {
			t.Fatalf("changed %s did not change the CLI's identity", name)
		}
		selected = next
	}
	put("unrelated/file", "unrelated", 0o644)
	if compute("runner", "--require", "browser_runtime") != selected || compute("runner") != baseline {
		t.Fatal("unrelated bytes or unselected inputs changed identity")
	}
	if err := os.Remove(root + "/fonts/font.ttf"); err != nil {
		t.Fatal(err)
	}
	assertCommandFailure(t, []string{"runner", "--require", "browser_runtime"}, "font.ttf")
}

func TestBrowserPreparedCommand(t *testing.T) {
	for _, profile := range []string{"shard", "chromium-alone", "chromium-bus", "firefox-alone", "webkit-alone", "multiprocess", "embedder", "ask-card"} {
		t.Run(profile, func(t *testing.T) {
			root := t.TempDir()
			put := func(name, text string, mode os.FileMode) {
				t.Helper()
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				write(t, path, text, mode)
			}
			for _, name := range []string{
				"packages/dispatch/web/dist/index.html", "packages/contracts/dist/index.js",
				"packages/contracts/src/dispatch-api.generated.ts", "packages/contracts/schemas/dispatch-openapi.json",
				"dispatch", "issuer", "natsd", "browser/chrome", "native.so",
				"postgres/postgres", "postgres/initdb", "postgres/pg_ctl",
				"previous/web/index.html", "previous/COMMIT", "retention/web/index.html", "retention/COMMIT",
			} {
				put(name, "prepared "+name, 0o755)
			}
			reference := "example/browser@sha256:" + strings.Repeat("a", 64)
			put(".github/workflows/dispatch-browser.yaml", "jobs:\n  shard:\n    container:\n      image: "+reference+"\n  alone:\n    container:\n      image: "+reference+"\n      options: --ipc=host --init\n", 0o644)
			put("image.json", `[{"Id":"sha256:`+strings.Repeat("b", 64)+`","Architecture":"amd64","Os":"linux","Config":{"Env":["PGDATA=/data"],"Entrypoint":["docker-entrypoint.sh"],"Cmd":["postgres"],"User":"postgres","WorkingDir":"/"}}]`, 0o644)
			put("version.json", `{"Version":"27.5.1","GitCommit":"engine-one"}`, 0o644)
			put("info.json", `{"ServerVersion":"27.5.1","SecurityOptions":[],"Runtimes":{}}`, 0o644)
			put("bin/docker", "#!/bin/sh\ncase \"$1\" in\nimage) /bin/cat '"+root+"/image.json' ;;\nversion) /bin/cat '"+root+"/version.json' ;;\ninfo) /bin/cat '"+root+"/info.json' ;;\n*) exit 9 ;;\nesac\n", 0o755)
			t.Setenv("PATH", root+"/bin")
			t.Setenv("CONNECTIONS", "72")
			t.Setenv("DISPATCH_E2E_LEGACY_WEB_DIST", root+"/previous/web")
			args := []string{"browser", "--root", root}
			if profile == "shard" || strings.HasSuffix(profile, "-alone") || profile == "chromium-bus" {
				args = append(args, "--postgresql-bin", root+"/postgres")
			}
			if profile == "shard" {
				for _, name := range []string{"dispatch", "dev-oidc-issuer", "broker", "requestseed", "natsd"} {
					put("packages/envoy/out/dispatch-e2e-broker/"+name, "static "+name, 0o755)
				}
				for _, name := range strings.Fields("node openssl weed wget timeout setsid env tee mkfifo awk tail cat tr cut basename date ls ps sleep") {
					put("bin/"+name, "tool "+name, 0o755)
				}
				args = append(args, "--lane", "full")
			} else {
				settings := `{"default":{"server_settings":["max_connections=75","pg_textsearch.compress_segments=off"],"run":{"user":"postgres","socket_mount":"stack-owned"}}}`
				if profile == "multiprocess" {
					settings = `{"two-builds":{"server_settings":["max_connections=75"],"run":{"stall":false}},"multiprocess":{"server_settings":["max_connections=75"],"run":{"stall":true}},"oidc":{"server_settings":["max_connections=75"],"run":{"stall":true}}}`
					args = append(args, "--issuer-bin", root+"/issuer", "--previous-web-dist", root+"/previous/web")
				}
				args = append(args, "--profile", profile, "--connections", "72", "--dispatch-bin", root+"/dispatch",
					"--browser-path", root+"/browser", "--native-path", root+"/native.so",
					"--postgresql-image", "example/postgres@sha256:"+strings.Repeat("c", 64),
					"--postgresql-settings-json", settings)
				if profile == "chromium-bus" {
					args = append(args, "--natsd", root+"/natsd")
				}
			}
			compute := func(args []string) string {
				t.Helper()
				var stdout, stderr bytes.Buffer
				if code := run(args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
					t.Fatalf("exit %d stdout %q stderr %q", code, &stdout, &stderr)
				}
				lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
				if len(lines) != 2 || !strings.HasPrefix(lines[0], "images=") || !strings.HasPrefix(lines[1], "settings=") {
					t.Fatalf("unexpected browser output: %q", &stdout)
				}
				for _, line := range lines {
					_, text, _ := strings.Cut(line, "=")
					value, err := runtimeinputs.ParseObject(text)
					if err != nil {
						t.Fatal(err)
					}
					canonical, err := inputidentity.Canonical(value)
					if err != nil || string(canonical) != text {
						t.Fatalf("noncanonical browser JSON: %q, %v", text, err)
					}
				}
				return stdout.String()
			}
			baseline := compute(args)
			for _, name := range []string{
				"packages/contracts/src/dispatch-api.generated.ts",
				"packages/contracts/schemas/dispatch-openapi.json",
			} {
				t.Run("generated/"+name, func(t *testing.T) {
					path := filepath.Join(root, name)
					original, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					put(name, string(original)+"\n", 0o755)
					if compute(args) == baseline {
						t.Fatal("CLI omitted generated input bytes")
					}
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					assertCommandFailure(t, args, filepath.Base(name))
					put(name, string(original), 0o755)
					if compute(args) != baseline {
						t.Fatal("restored generated bytes did not restore the CLI declaration")
					}
				})
			}
			if profile == "shard" {
				if compute(append(append([]string{}, args...), "--profile", "shard")) != baseline {
					t.Fatal("explicit shard profile changed old CLI output")
				}
				return
			}
			put("dispatch", "changed selected Dispatch", 0o755)
			changed := compute(args)
			if changed == baseline {
				t.Fatal("CLI omitted selected executable bytes")
			}
			put("unrelated/file", "not consumed", 0o644)
			if compute(args) != changed {
				t.Fatal("CLI hashed unrelated bytes")
			}
			if profile == "multiprocess" {
				retained := compute(append(append([]string{}, args...), "--retention-web-dist", root+"/retention/web"))
				if retained == changed {
					t.Fatal("CLI omitted optional retention transition")
				}
				if err := os.Remove(root + "/retention/COMMIT"); err != nil {
					t.Fatal(err)
				}
				assertCommandFailure(t, append(append([]string{}, args...), "--retention-web-dist", root+"/retention/web"), "COMMIT")
				if compute(args) != changed {
					t.Fatal("absent retention read an unselected build")
				}
			}
			assertCommandFailure(t, append(append([]string{}, args...), "--postgresql-settings-json", "{}"), "actual PostgreSQL settings")
			assertCommandFailure(t, append(append([]string{}, args...), "--dispatch-bin", root+"/missing"), "missing")
			if !strings.HasSuffix(profile, "-alone") && profile != "chromium-bus" {
				assertCommandFailure(t, append(append([]string{}, args...), "--postgresql-image", ""), "pinned")
				put("version.json", "null", 0o644)
				assertCommandFailure(t, args, "Docker engine")
			}
		})
	}
}
