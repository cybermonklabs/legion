package main

import (
	"bytes"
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
	// Produced by the old Python CLI, with the same docker script and inspect JSON.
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
	// Every runner tool absent and the one template: the Python CLI's bare value, with each runner
	// tool added since as one more null.
	const bare = "v1:sha256:3ce0b14e0b6313de64a882a4e86d13dcb83c6c99ee50e90a2f527e361bbf173e"
	if host.Machine == "x86_64" && identity != bare {
		t.Errorf("bare runner identity %s, want %s", identity, bare)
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
	for _, args := range [][]string{nil, {"other"}, {"runner", "services"}, {"services", "extra"}, {"services", "--unknown"}, {"services", "--services-json"}} {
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
	assertCommandFailure(t, []string{"services", "--services-json", cliServices}, "inspect failure")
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
