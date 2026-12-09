//go:build citoolsproof_registry

package citoolsproof

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const regManifestMedia = "application/vnd.oci.image.manifest.v1+json"
const regArchiveMedia = "application/vnd.oci.image.layer.v1.tar+gzip"

type regTool map[string]any

func (row regTool) regString(key string) string { value, _ := row[key].(string); return value }
func (row regTool) regCopy() regTool {
	return maps.Clone(row)
}
func (row regTool) regTag() string {
	return "tool-" + row.regString("name") + "-" + row.regString("version") + "-" + row.regString("digest")[:8]
}
func (row regTool) regAssetPath() string {
	parsed, _ := http.NewRequest("GET", row.regString("primary"), nil)
	return parsed.URL.Path
}

type regFixture struct {
	regContext     context.Context
	regRoot        string
	regWork        string
	regStore       string
	regOptions     regOptions
	regEnvironment []string
	regRegistry    string
	regBootstrap   regTool
	regArchive     []byte
	regBase        string
	regFront       *regFront
	regServer      *httptest.Server
	regCanaries    []string
	regPhase       string
	regConsumer    int
}

func regTestContext(t *testing.T, bound time.Duration) context.Context {
	t.Helper()
	deadline := time.Now().Add(bound)
	if end, ok := t.Deadline(); ok && end.Add(-time.Second).Before(deadline) {
		deadline = end.Add(-time.Second)
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	t.Cleanup(cancel)
	return ctx
}

func regRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if info, err := os.Stat(filepath.Join(root, ".github/scripts/ci-tools.sh")); err == nil && info.Mode().IsRegular() {
			return root
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatal("run the registry test from the repository or one of its directories")
		}
		root = parent
	}
}

func regEnv(base []string, changes map[string]string, remove ...string) []string {
	result := make([]string, 0, len(base)+len(changes))
	for _, item := range base {
		key, _, _ := strings.Cut(item, "=")
		_, changed := changes[key]
		for _, unwanted := range remove {
			if key == unwanted {
				changed = true
			}
		}
		if !changed {
			result = append(result, item)
		}
	}
	for key, value := range changes {
		result = append(result, key+"="+value)
	}
	return result
}

func regUnique(t *testing.T) string {
	t.Helper()
	var value [12]byte
	if _, err := rand.Read(value[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(value[:])
}

func regWrite(t *testing.T, file string, data []byte, mode os.FileMode) {
	t.Helper()
	// Other tests in this package may fork while a script fixture is written.
	syscall.ForkLock.RLock()
	err := os.WriteFile(file, data, mode)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
}

func regTar(t *testing.T, member string, data []byte, mode int64) []byte {
	t.Helper()
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(compressed)
	if err := archive.WriteHeader(&tar.Header{Name: member, Mode: mode, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func regLoadBootstrap(t *testing.T, ctx context.Context, root string) (string, regTool) {
	t.Helper()
	manifest := os.Getenv("CI_TOOLS_MANIFEST")
	if manifest == "" {
		manifest = filepath.Join(root, ".github/ci-tools.yaml")
	}
	cmd := exec.CommandContext(ctx, "conftest", "parse", "--parser", "yaml", manifest)
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("parse real manifest: %v", err)
	}
	data := stdout.Bytes()
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		var documents []map[string]json.RawMessage
		if err := json.Unmarshal(data, &documents); err != nil || len(documents) != 1 {
			t.Fatal("manifest parser did not return one object")
		}
		document = documents[0]
	}
	var registry string
	var rows []regTool
	if err := json.Unmarshal(document["registry"], &registry); err != nil || registry == "" {
		t.Fatal("manifest has no registry")
	}
	if err := json.Unmarshal(document["tools"], &rows); err != nil {
		t.Fatal(err)
	}
	name := "oras"
	if runtime.GOARCH == "arm64" {
		name += "-aarch64"
	}
	for _, row := range rows {
		if row.regString("name") == name {
			return registry, row.regCopy()
		}
	}
	t.Fatal("real manifest has no architecture bootstrap row")
	return "", nil
}

func (fixture *regFixture) regBaseConsumer(t *testing.T) string {
	t.Helper()
	var data []byte
	identity := fixture.regOptions.regBaseHelper
	if identity != "" {
		absolute, err := filepath.Abs(identity)
		if err != nil {
			t.Fatal(err)
		}
		identity = absolute
		data = regRead(t, absolute)
	} else {
		ref := fixture.regOptions.regBaseRef
		if ref == "" && os.Getenv("GITHUB_ACTIONS") == "true" {
			cmd := exec.CommandContext(fixture.regContext, "bash", filepath.Join(fixture.regRoot, ".github/scripts/edited-migrations-base.sh"))
			cmd.Dir = fixture.regRoot
			cmd.Env = regEnv(fixture.regEnvironment, nil, "GITHUB_ACTOR", "GITHUB_TOKEN")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("comparison base preparation failed: %v", err)
			}
			lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
			ref = lines[len(lines)-1]
		}
		if ref == "" {
			ref = "origin/main"
		}
		cmd := exec.CommandContext(fixture.regContext, "git", "merge-base", "HEAD", ref)
		cmd.Dir = fixture.regRoot
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("comparison base unavailable; supply --base-helper or --base-ref: %v", err)
		}
		identity = strings.TrimSpace(stdout.String())
		cmd = exec.CommandContext(fixture.regContext, "git", "show", identity+":.github/scripts/ci-tools.sh")
		cmd.Dir = fixture.regRoot
		stdout.Reset()
		stderr.Reset()
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("base consumer unavailable: %v", err)
		}
		data = stdout.Bytes()
	}
	if !bytes.Contains(data, []byte("ci_tools_fetch_fallback()")) {
		t.Fatal("base consumer has no supported fallback interface")
	}
	target := filepath.Join(fixture.regWork, "base-ci-tools.sh")
	regWrite(t, target, data, 0644)
	regWrite(t, filepath.Join(fixture.regWork, "base-identity"), []byte(identity+"\n"), 0644)
	return target
}

func regStartDistribution(t *testing.T, fixture *regFixture) string {
	t.Helper()
	config := fmt.Sprintf("version: 0.1\nlog:\n  level: info\n  accesslog:\n    disabled: true\nstorage:\n  filesystem:\n    rootdirectory: %q\n  delete:\n    enabled: true\nhttp:\n  addr: 127.0.0.1:0\n", fixture.regStore)
	file := filepath.Join(fixture.regWork, "registry.yaml")
	regWrite(t, file, []byte(config), 0600)
	cmd := exec.CommandContext(fixture.regContext, fixture.regOptions.regBinary, "serve", file)
	cmd.Dir = fixture.regWork
	cmd.Env = regEnv(fixture.regEnvironment, map[string]string{"OTEL_TRACES_EXPORTER": "none"}, "GITHUB_ACTOR", "GITHUB_TOKEN")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan string, 1)
	logsEnded := make(chan struct{})
	go func() {
		defer close(logsEnded)
		scanner := bufio.NewScanner(pipe)
		for scanner.Scan() {
			match := regListening.FindStringSubmatch(scanner.Text())
			if len(match) == 2 {
				select {
				case ready <- "http://127.0.0.1:" + match[1]:
				default:
				}
			}
		}
	}()
	ended := make(chan error, 1)
	go func() { <-logsEnded; ended <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-ended
		}
	})
	select {
	case address := <-ready:
		regWrite(t, filepath.Join(fixture.regWork, "registry-startup.log"), []byte("Distribution v3.0.0 listening "+address+"\n"), 0644)
		return address
	case <-logsEnded:
		t.Fatal("Distribution exited before announcing its loopback listener")
	case <-time.After(10 * time.Second):
		t.Fatal("Distribution did not announce its loopback listener within 10 seconds")
	case <-fixture.regContext.Done():
		t.Fatal("registry test deadline before readiness")
	}
	return ""
}

var regListening = regexp.MustCompile(`listening on 127\.0\.0\.1:(\d+)`)

func regNewFixture(t *testing.T, ctx context.Context, options regOptions) *regFixture {
	t.Helper()
	fixture := &regFixture{regContext: ctx, regRoot: regRepoRoot(t), regWork: t.TempDir(), regOptions: options}
	fixture.regStore = filepath.Join(fixture.regWork, "store")
	fixture.regEnvironment = regEnv(os.Environ(), nil, "CI_TOOLS_GHCR_BASE", "CI_TOOLS_GITHUB_BASE", "CI_TOOLS_REDIRECT_HTTP", "CI_TOOLS_URL_BASE", "CI_TOOLS_NPM_BASE", "GITHUB_TOKEN", "GITHUB_ACTOR", "GH_TOKEN", "DOCKER_CONFIG")
	_, fixture.regBootstrap = regLoadBootstrap(t, ctx, fixture.regRoot)
	fixture.regRegistry = "ghcr.io/example/registry-proof/ci"
	fixture.regBase = fixture.regBaseConsumer(t)
	secret := "dummy-push-" + regUnique(t)
	token := "dummy-pull-" + regUnique(t)
	auth := base64.StdEncoding.EncodeToString([]byte("probe:" + secret))
	fixture.regCanaries = []string{secret, token, auth}
	fixture.regEnvironment = regEnv(fixture.regEnvironment, map[string]string{"NO_PROXY": "*", "no_proxy": "*"}, "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy")
	backend := regStartDistribution(t, fixture)
	oras, err := exec.LookPath("oras")
	if err != nil {
		t.Fatal("matrix requires prepared ORAS 1.4.0 on PATH before the fixture installs its sentinel")
	}
	oras, err = filepath.Abs(oras)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, oras, "version")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || !regOrasVersion.Match(stdout.Bytes()) {
		t.Fatal("prepared client is not ORAS 1.4.0")
	}
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	curl, err = filepath.Abs(curl)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(fixture.regWork, "bin")
	if err := os.Mkdir(bin, 0755); err != nil {
		t.Fatal(err)
	}
	for name, source := range map[string]string{"curl": "curl-audit.sh", "oras": "path-oras.sh"} {
		regWrite(t, filepath.Join(bin, name), regRead(t, filepath.Join(fixture.regRoot, "tools/citoolsproof/testdata/registry", source)), 0755)
	}
	fixture.regEnvironment = regEnv(fixture.regEnvironment, map[string]string{
		"PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH"), "REG_REAL_ORAS": oras, "REG_REAL_CURL": curl,
		"REG_CURL_ARGUMENTS": filepath.Join(fixture.regWork, "curl.argv"), "REG_ORAS_ARGUMENTS": filepath.Join(fixture.regWork, "oras.argv"),
		"REG_ORAS_CONFIGS": filepath.Join(fixture.regWork, "oras-configs.log"), "REG_PATH_ORAS_CALLED": filepath.Join(fixture.regWork, "path-oras-called"),
	})
	wrapper := regRead(t, filepath.Join(fixture.regRoot, "tools/citoolsproof/testdata/registry/oras-audit.sh"))
	fixture.regArchive = regTar(t, "oras", wrapper, 0755)
	fixture.regBootstrap["digest"], fixture.regBootstrap["digest_of"] = regSHA(fixture.regArchive), "disposable archive of prepared ORAS 1.4.0"
	for _, key := range []string{"primary_digest", "primary_digest_of", "primary_member"} {
		fixture.regBootstrap[key] = ""
	}
	repository := strings.SplitN(fixture.regRegistry, "/", 2)[1]
	fixture.regFront = regNewFront(backend, repository, token)
	fixture.regServer = httptest.NewServer(fixture.regFront)
	t.Cleanup(fixture.regServer.Close)
	t.Cleanup(fixture.regFront.regTransport.CloseIdleConnections)
	fixture.regFront.regAsset(fixture.regBootstrap.regAssetPath(), fixture.regArchive)
	fixture.regBootstrap["second_source"], fixture.regBootstrap["second_url"], fixture.regBootstrap["second_member"] = "github-release", fixture.regBootstrap["primary"], fixture.regBootstrap["primary_member"]
	delete(fixture.regBootstrap, "mirror_from")
	delete(fixture.regBootstrap, "mirror_member")
	home := filepath.Join(fixture.regWork, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	// Only this dummy login is outside the scanned artifact tree. Distribution
	// accepts anonymous uploads; authentication refusals use the copier harness.
	login := t.TempDir()
	host := strings.TrimPrefix(fixture.regServer.URL, "http://")
	config, err := json.Marshal(map[string]any{"auths": map[string]any{host: map[string]string{"auth": auth}}})
	if err != nil {
		t.Fatal(err)
	}
	regWrite(t, filepath.Join(login, "config.json"), config, 0600)
	fixture.regEnvironment = regEnv(fixture.regEnvironment, map[string]string{
		"CI_TOOLS_GITHUB_BASE": fixture.regServer.URL, "CI_TOOLS_GHCR_BASE": fixture.regServer.URL,
		"CI_TOOLS_REDIRECT_HTTP": "1", "HOME": home, "RUNNER_TEMP": fixture.regWork, "TMPDIR": fixture.regWork,
		"DOCKER_CONFIG": login, "REG_REGISTRY_HOST": host,
	})
	return fixture
}

var regOrasVersion = regexp.MustCompile(`(?m)^Version:[ \t]+1\.4\.0[ \t]*$`)

func (fixture *regFixture) regSetPhase(phase string, fault regFault) {
	fixture.regPhase = phase
	fixture.regFront.regSetPhase(phase, fault)
}

func (fixture *regFixture) regRow(t *testing.T, name string, member bool) (regTool, []byte, string) {
	t.Helper()
	data := []byte("unique disposable registry payload " + name + " " + regUnique(t) + "\n")
	address := fixture.regBootstrap.regString("primary")
	address = address[:strings.LastIndex(address, "/")+1] + name + ".tar.gz"
	value, title, entry := data, name+".tar.gz", ""
	if member {
		entry, title = "bin/probe", "probe"
		value = regTar(t, entry, data, 0755)
	}
	row := regTool{"name": name, "version": "1.0.0", "digest": regSHA(data), "digest_of": "unique disposable probe payload",
		"primary_source": "github-release", "primary": address, "primary_digest": "", "primary_digest_of": "", "primary_member": "",
		"second_source": "ghcr-mirror", "max_time": 5, "mirror_from": address, "mirror_member": entry}
	fixture.regFront.regAsset(row.regAssetPath(), value)
	return row, data, title
}

func (fixture *regFixture) regManifest(t *testing.T, rows []regTool) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"registry": fixture.regRegistry, "tools": rows})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(fixture.regWork, "manifest-"+fixture.regPhase+".yaml")
	regWrite(t, file, append(data, '\n'), 0600)
	return file
}

func (fixture *regFixture) regSave(t *testing.T, name string, data []byte) {
	t.Helper()
	leak := regCanaryCheck(data, fixture.regCanaries)
	sanitized := []byte(regSanitize(string(data), fixture.regCanaries))
	regWrite(t, filepath.Join(fixture.regWork, name), sanitized, 0600)
	if leak != nil {
		t.Fatal(leak)
	}
	procEvidence(t, name, sanitized)
}

func (fixture *regFixture) regCopier(t *testing.T, rows []regTool) (int, string, []regRequest) {
	t.Helper()
	env := regEnv(fixture.regEnvironment, map[string]string{"CI_TOOLS_MANIFEST": fixture.regManifest(t, rows)})
	before, err := fixture.regFront.regSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(fixture.regContext, 150*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(fixture.regRoot, ".github/scripts/mirror-ci-tools.sh"))
	cmd.Dir, cmd.Env = fixture.regRoot, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			t.Fatalf("copier process failed: %v", err)
		}
	}
	output := stdout.String() + stderr.String()
	records, err := fixture.regFront.regSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	fixture.regSave(t, fixture.regPhase+".copier.log", []byte(output))
	status, err := json.Marshal(map[string]any{"phase": fixture.regPhase, "exit_code": code})
	if err != nil {
		t.Fatal(err)
	}
	fixture.regSave(t, fixture.regPhase+".copier.status.json", append(status, '\n'))
	data, err := json.Marshal(records[len(before):])
	if err != nil {
		t.Fatal(err)
	}
	fixture.regSave(t, fixture.regPhase+".requests.json", append(data, '\n'))
	fixture.regAudit(t, false)
	return code, regSanitize(output, fixture.regCanaries), records[len(before):]
}

func (fixture *regFixture) regAudit(t *testing.T, requireOras bool) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(fixture.regWork, "path-oras-called")); !os.IsNotExist(err) {
		t.Fatal("copier bypassed verified ORAS preparation")
	}
	for _, name := range []string{"curl.argv", "oras.argv"} {
		data, err := os.ReadFile(filepath.Join(fixture.regWork, name))
		if os.IsNotExist(err) && !requireOras {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := regCanaryCheck(data, fixture.regCanaries); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("empty %s audit", name)
		}
	}
	if requireOras && len(regRead(t, filepath.Join(fixture.regWork, "oras-configs.log"))) == 0 {
		t.Fatal("no verified ORAS Docker-config upload observed")
	}
	if err := regScanArtifacts(fixture.regWork, fixture.regCanaries); err != nil {
		t.Fatal(regSanitize(err.Error(), fixture.regCanaries))
	}
}

func (fixture *regFixture) regConsumerCommand(t *testing.T, label, source, body string, row regTool, args, env []string) (int, string) {
	t.Helper()
	fixture.regConsumer++
	receipt := fmt.Sprintf("%s.consumer-%03d.%s", fixture.regPhase, fixture.regConsumer, label)
	input, err := json.Marshal(map[string]any{
		"consumer": label, "helper": source, "helper_sha256": regSHA(regRead(t, source)),
		"body": body, "args": args, "registry": fixture.regRegistry, "tool": row,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(fixture.regContext, 150*time.Second)
	defer cancel()
	argv := append([]string{"-c", `source "$1"; shift; ` + body, "registry-consumer", source}, args...)
	cmd := exec.CommandContext(ctx, "bash", argv...)
	cmd.Dir, cmd.Env = fixture.regRoot, regEnv(env, nil, "GITHUB_ACTOR", "GITHUB_TOKEN")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			t.Fatalf("consumer start failed: %v", err)
		}
	}
	output := stdout.String() + stderr.String()
	if err := regCanaryCheck([]byte(output), fixture.regCanaries); err != nil {
		t.Fatal(err)
	}
	fixture.regSave(t, receipt+".input.json", append(input, '\n'))
	fixture.regSave(t, receipt+".stdout", stdout.Bytes())
	fixture.regSave(t, receipt+".stderr", stderr.Bytes())
	status, err := json.Marshal(map[string]any{"phase": fixture.regPhase, "exit_code": code})
	if err != nil {
		t.Fatal(err)
	}
	fixture.regSave(t, receipt+".status.json", append(status, '\n'))
	return code, regSanitize(output, fixture.regCanaries)
}

func (fixture *regFixture) regAPI(t *testing.T, method, suffix string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(fixture.regContext, method, fixture.regServer.URL+"/v2/"+fixture.regFront.regPackage+suffix, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", regManifestMedia)
	client := &http.Client{Transport: fixture.regFront.regTransport, Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal("owned registry API request failed")
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, data
}

func (fixture *regFixture) regDelete(t *testing.T, suffix string) {
	t.Helper()
	status, _, _ := fixture.regAPI(t, "DELETE", suffix)
	if status != 202 {
		t.Fatalf("owned fixture deletion answered %d", status)
	}
}

func (fixture *regFixture) regCorrupt(t *testing.T, row regTool) {
	t.Helper()
	digest := row.regString("digest")
	file := filepath.Join(fixture.regStore, "docker/registry/v2/blobs/sha256", digest[:2], digest, "data")
	data := regRead(t, file)
	if len(data) == 0 {
		t.Fatal("owned blob was empty")
	}
	data[0] ^= 1
	regWrite(t, file, data, 0644)
	if regSHA(regRead(t, file)) == digest {
		t.Fatal("owned storage corruption was not applied")
	}
}

func (fixture *regFixture) regFilled(t *testing.T, row regTool) {
	t.Helper()
	code, output, records := fixture.regCopier(t, []regTool{row, fixture.regBootstrap})
	if code != 0 || !strings.Contains(output, "filled "+row.regString("name")+" ") {
		t.Fatalf("seed fill failed (exit %d): %s", code, output)
	}
	for _, record := range records {
		if record.Method == "HEAD" && strings.HasSuffix(record.Path, "/blobs/sha256:"+row.regString("digest")) && record.Status == 200 {
			return
		}
	}
	t.Fatal("seed fill had no successful post-fill HEAD")
}

func (fixture *regFixture) regConsumers(t *testing.T, row regTool, data []byte, title string) {
	t.Helper()
	env := regEnv(fixture.regEnvironment, map[string]string{"CI_TOOLS_MANIFEST": fixture.regManifest(t, []regTool{row, fixture.regBootstrap})})
	helper := filepath.Join(fixture.regRoot, ".github/scripts/ci-tools.sh")
	for _, consumer := range []struct{ label, source string }{{"delivered", helper}, {"base", fixture.regBase}} {
		destination := filepath.Join(fixture.regWork, fixture.regPhase+"."+consumer.label+".payload")
		code, output := fixture.regConsumerCommand(t, consumer.label, consumer.source, `ci_tools_fetch_fallback "$1" "$2"`, row, []string{row.regString("name"), destination}, env)
		fixture.regSave(t, fixture.regPhase+"."+consumer.label+".log", []byte(output))
		if code != 0 {
			t.Fatalf("%s consumer exit %d: %s", consumer.label, code, output)
		}
		actual := regRead(t, destination)
		if !bytes.Equal(actual, data) || regSHA(actual) != row.regString("digest") {
			t.Fatalf("%s consumer bytes/digest mismatch", consumer.label)
		}
	}
	status, _, body := fixture.regAPI(t, "GET", "/manifests/"+row.regTag())
	if status != 200 {
		t.Fatalf("manifest GET answered %d", status)
	}
	var manifest struct {
		MediaType string `json:"mediaType"`
		Layers    []struct {
			Digest      string            `json:"digest"`
			Size        int               `json:"size"`
			MediaType   string            `json:"mediaType"`
			Annotations map[string]string `json:"annotations"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatal("published manifest is malformed")
	}
	if manifest.MediaType != regManifestMedia || len(manifest.Layers) != 1 {
		t.Fatal("published manifest does not have exactly one OCI layer")
	}
	layer := manifest.Layers[0]
	media := regArchiveMedia
	if row.regString("mirror_member") != "" {
		media = "application/octet-stream"
	}
	if layer.Digest != "sha256:"+row.regString("digest") || layer.Size != len(data) || layer.MediaType != media || layer.Annotations["org.opencontainers.image.title"] != title {
		t.Fatal("published layer descriptor differs from exact payload")
	}
	fixture.regSave(t, fixture.regPhase+".published-manifest.json", body)
	status, headers, _ := fixture.regAPI(t, "HEAD", "/manifests/"+row.regTag())
	if status != 200 || headers.Get("Docker-Content-Digest") != "sha256:"+regSHA(body) || headers.Get("Content-Type") != regManifestMedia {
		t.Fatal("tag HEAD descriptor differs from GET")
	}
	t.Logf("readback GET=200 HEAD=200 manifest=sha256:%s layer=sha256:%s bytes=%d delivered=exact base=exact", regSHA(body), row.regString("digest"), len(data))
}

func (fixture *regFixture) regRefuseCorruptConsumers(t *testing.T, row regTool) {
	t.Helper()
	env := regEnv(fixture.regEnvironment, map[string]string{"CI_TOOLS_MANIFEST": fixture.regManifest(t, []regTool{row, fixture.regBootstrap})})
	for _, consumer := range []struct{ label, source string }{{"delivered", filepath.Join(fixture.regRoot, ".github/scripts/ci-tools.sh")}, {"base", fixture.regBase}} {
		destination := filepath.Join(fixture.regWork, "corrupt-"+consumer.label)
		code, output := fixture.regConsumerCommand(t, consumer.label, consumer.source, `ci_tools_fetch_fallback "$1" "$2"`, row, []string{row.regString("name"), destination}, env)
		fixture.regSave(t, fixture.regPhase+"."+consumer.label+".log", []byte(output))
		if code == 0 || !strings.Contains(output, "not the pinned ones") {
			t.Fatalf("%s accepted damaged stored layer", consumer.label)
		}
		if _, err := os.Stat(destination); !os.IsNotExist(err) {
			t.Fatalf("%s left a refused destination", consumer.label)
		}
	}
}

// The observer has no copier, login or bootstrap preparation. Its only external
// operations are public reads, including the two consumer subprocesses.
func regObserverFixture(t *testing.T, ctx context.Context, options regOptions) *regFixture {
	t.Helper()
	work := t.TempDir()
	home := filepath.Join(work, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	return &regFixture{
		regContext: ctx, regRoot: regRepoRoot(t), regWork: work, regOptions: options, regPhase: "observer",
		regEnvironment: regEnv(os.Environ(), map[string]string{
			"HOME": home, "RUNNER_TEMP": work, "TMPDIR": work,
		}, "GITHUB_TOKEN", "GITHUB_ACTOR", "GH_TOKEN", "DOCKER_CONFIG"),
	}
}

func (fixture *regFixture) regProbeManifest(t *testing.T) (string, regTool) {
	t.Helper()
	file := filepath.Join(fixture.regWork, "probe-manifest.yaml")
	cmd := exec.CommandContext(fixture.regContext, "bash",
		filepath.Join(fixture.regRoot, ".github/scripts/registry-probe-manifest.sh"),
		os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT"), file)
	cmd.Dir, cmd.Env = fixture.regRoot, fixture.regEnvironment
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("probe manifest generation failed: %v: %s", err, output)
	}
	var document struct {
		Registry string    `json:"registry"`
		Tools    []regTool `json:"tools"`
	}
	if err := json.Unmarshal(regRead(t, file), &document); err != nil || len(document.Tools) != 2 {
		t.Fatal("probe manifest must contain the probe and bootstrap rows")
	}
	fixture.regRegistry = document.Registry
	fixture.regBootstrap = document.Tools[1]
	return file, document.Tools[0]
}

func regPublicGET(t *testing.T, ctx context.Context, client *http.Client, address, token, accept string, fixtureHTTP bool) []byte {
	t.Helper()
	for redirects := 0; ; redirects++ {
		request, err := http.NewRequestWithContext(ctx, "GET", address, nil)
		if err != nil {
			t.Fatal("invalid public read URL")
		}
		localHTTP := fixtureHTTP && request.URL.Scheme == "http" && net.ParseIP(request.URL.Hostname()).IsLoopback()
		if request.URL.User != nil || (request.URL.Scheme != "https" && !localHTTP) {
			t.Fatal("public reads require HTTPS or explicit loopback fixture HTTP")
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		if accept == regManifestMedia {
			request.Header.Set("Accept", accept)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal("public read failed")
		}
		if response.StatusCode >= 300 && response.StatusCode < 400 && accept != "token" {
			location, err := response.Location()
			response.Body.Close()
			if err != nil {
				t.Fatal("public read redirect has no valid location")
			}
			if redirects >= 10 {
				t.Fatal("too many public read redirects")
			}
			// As in the production held request, the bearer stops here. Each
			// store hop is a new request, validated before any contact.
			address, token = location.String(), ""
			continue
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("public %s GET answered %d", accept, response.StatusCode)
		}
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal("public response body read failed")
		}
		return data
	}
}

func (fixture *regFixture) regObserveProbe(t *testing.T, manifest string, row regTool) {
	t.Helper()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport, Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	fixtureHTTP := os.Getenv("CI_TOOLS_REDIRECT_HTTP") == "1"
	base := os.Getenv("CI_TOOLS_GHCR_BASE")
	if base == "" {
		base = "https://ghcr.io"
	}
	repository := strings.SplitN(fixture.regRegistry, "/", 2)[1]
	tokenURL := base + "/token?" + url.Values{
		"service": {"ghcr.io"}, "scope": {"repository:" + repository + ":pull"},
	}.Encode()
	var auth struct {
		Token string `json:"token"`
	}
	// No Authorization header or login is sent to the token service.
	if err := json.Unmarshal(regPublicGET(t, fixture.regContext, client, tokenURL, "", "token", fixtureHTTP), &auth); err != nil || auth.Token == "" {
		t.Fatal("anonymous pull token response has no token")
	}
	fixture.regCanaries = append(fixture.regCanaries, auth.Token)
	registryURL := base + "/v2/" + repository
	body := regPublicGET(t, fixture.regContext, client, registryURL+"/manifests/"+row.regTag(), auth.Token, regManifestMedia, fixtureHTTP)
	fixture.regSave(t, "observer.published-manifest.json", body)
	var published struct {
		MediaType string `json:"mediaType"`
		Layers    []struct {
			Digest string `json:"digest"`
			Size   int    `json:"size"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &published); err != nil || published.MediaType != regManifestMedia || len(published.Layers) != 1 {
		t.Fatal("probe tag does not name exactly one OCI layer")
	}
	layer := published.Layers[0]
	if layer.Digest != "sha256:"+row.regString("digest") {
		t.Fatal("probe layer descriptor differs from pinned digest")
	}
	blob := regPublicGET(t, fixture.regContext, client, registryURL+"/blobs/"+layer.Digest, auth.Token, "blob", fixtureHTTP)
	blobDigest := regSHA(blob)
	layerReceipt, err := json.Marshal(map[string]any{
		"registry": fixture.regRegistry, "tag": row.regTag(), "pinned_digest": "sha256:" + row.regString("digest"),
		"descriptor_digest": layer.Digest, "descriptor_size": layer.Size,
		"blob_digest": "sha256:" + blobDigest, "blob_size": len(blob),
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.regSave(t, "observer.layer.json", append(layerReceipt, '\n'))
	if blobDigest != row.regString("digest") || len(blob) != layer.Size {
		t.Fatal("probe blob bytes differ from pinned digest or size")
	}
	primaryURL := row.regString("primary")
	if origin := os.Getenv("CI_TOOLS_GITHUB_BASE"); origin != "" {
		primaryURL = origin + strings.TrimPrefix(primaryURL, "https://github.com")
	}
	primary := regPublicGET(t, fixture.regContext, client, primaryURL, "", "primary", fixtureHTTP)
	primaryDigest := regSHA(primary)
	primaryEqual := bytes.Equal(primary, blob)
	primaryReceipt, err := json.Marshal(map[string]any{
		"registry": fixture.regRegistry, "tag": row.regTag(), "pinned_digest": "sha256:" + row.regString("digest"),
		"primary_url": row.regString("primary"), "primary_digest": "sha256:" + primaryDigest, "primary_size": len(primary),
		"blob_digest": "sha256:" + blobDigest, "blob_size": len(blob), "bytes_equal": primaryEqual,
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.regSave(t, "observer.primary-comparison.json", append(primaryReceipt, '\n'))
	if primaryDigest != row.regString("digest") || !primaryEqual {
		t.Fatal("probe blob differs from independently fetched primary bytes")
	}
	// ci_tools_fetch must take the ghcr second source, not silently succeed
	// through the healthy primary just compared above.
	unavailable := httptest.NewServer(http.NotFoundHandler())
	defer unavailable.Close()
	env := regEnv(fixture.regEnvironment, map[string]string{
		"CI_TOOLS_MANIFEST": manifest, "CI_TOOLS_GITHUB_BASE": unavailable.URL,
	})
	fixture.regBase = fixture.regBaseConsumer(t)
	for _, consumer := range []struct{ label, source, body string }{
		{"delivered", filepath.Join(fixture.regRoot, ".github/scripts/ci-tools.sh"), `ci_tools_fetch "$1" "$2"`},
		{"base", fixture.regBase, `ci_tools_fetch_fallback "$1" "$2"`},
	} {
		destination := filepath.Join(fixture.regWork, consumer.label+".payload")
		code, output := fixture.regConsumerCommand(t, consumer.label, consumer.source, consumer.body, row, []string{row.regString("name"), destination}, env)
		if code != 0 || !strings.Contains(output, "ghcr-mirror served the bytes") {
			t.Fatalf("%s consumer did not read the second source (exit %d): %s", consumer.label, code, output)
		}
		actual := regRead(t, destination)
		if regSHA(actual) != row.regString("digest") || !bytes.Equal(actual, blob) {
			t.Fatalf("%s consumer bytes/digest mismatch", consumer.label)
		}
	}
	t.Logf("registry-roundtrip: tag=%s layer=sha256:%s bytes=%d anonymous=exact primary=exact delivered=exact base=exact",
		row.regTag(), row.regString("digest"), len(blob))
}
