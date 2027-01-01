package mergebotbuild

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func writeConfig(t *testing.T, edit func(map[string]any)) string {
	t.Helper()
	dir := t.TempDir()
	job := filepath.Join(dir, "native.json")
	if err := os.WriteFile(job, []byte(`{"spec":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c := map[string]any{
		"namespace": "builds", "token_label": "example.invalid/run-token", "bucket": "bucket", "prefix": "out/legion/",
		"native_job_file": job, "manager": map[string]any{"server": "https://manager.example.invalid"},
		"workers": map[string]any{"dispatch": map[string]any{"server": "https://worker.example.invalid"}},
	}
	if edit != nil {
		edit(c)
	}
	path := filepath.Join(dir, "tester.json")
	data, _ := json.Marshal(c)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuildConfigLoadsWithTheSpecsDefaults(t *testing.T) {
	t.Parallel()
	l, err := LoadConfig(writeConfig(t, func(c map[string]any) {
		c["google_service_account"] = "builder@example.invalid"
		c["workload_api_version"] = "v1beta1"
		c["deadline"] = "2h"
	}))
	if err != nil {
		t.Fatal(err)
	}
	s := l.Settings
	if s.Namespace != "builds" || s.Parts != 4 || s.AdmitLimit != 60*time.Minute || s.Deadline != 2*time.Hour ||
		s.MaxRunBytes != mergebot.DefaultBuildMaxRun || s.NativePlatform != "" || s.ArmPlatform != "//bazel/remote:linux_arm64" ||
		l.Manager.Server != "https://manager.example.invalid" ||
		len(l.Workers) != 1 || l.Workers["dispatch"].Server != "https://worker.example.invalid" ||
		l.GoogleServiceAccount != "builder@example.invalid" || l.WorkloadAPIVersion != "v1beta1" || len(s.NativeJob) == 0 {
		t.Fatalf("loaded %+v", l)
	}
}

func TestBuildConfigLoadsEveryWorker(t *testing.T) {
	t.Parallel()
	l, err := LoadConfig(writeConfig(t, func(c map[string]any) {
		c["workers"] = map[string]any{
			"dispatch":            map[string]any{"server": "https://worker.example.invalid"},
			"theorem-us-central1": map[string]any{"server": "https://second-worker.example.invalid"},
		}
	}))
	if err != nil || len(l.Workers) != 2 || l.Workers["dispatch"].Server != "https://worker.example.invalid" ||
		l.Workers["theorem-us-central1"].Server != "https://second-worker.example.invalid" {
		t.Fatalf("LoadConfig with two workers: %+v, %v; want both workers with their servers", l.Workers, err)
	}
}

func TestBuildConfigIgnoresLegacyWorkerSettings(t *testing.T) {
	t.Parallel()
	l, err := LoadConfig(writeConfig(t, func(c map[string]any) {
		c["kata_worker"] = "legacy-kata"
		c["native_platform"] = "//example:linux"
		c["kata_job_file"] = c["native_job_file"]
	}))
	if err != nil {
		t.Fatal(err)
	}
	if l.Settings.NativePlatform != "//example:linux" || len(l.Settings.KataJob) == 0 || l.Manager.Server != "https://manager.example.invalid" {
		t.Fatalf("loaded %+v, want the configured manager, platform, and Kata template", l)
	}
}

func TestBuildConfigReadsTheWorkloadAPIAtV1beta2WhereUnset(t *testing.T) {
	t.Parallel()
	l, err := LoadConfig(writeConfig(t, nil))
	if err != nil || l.WorkloadAPIVersion != "v1beta2" {
		t.Fatalf("workload_api_version unset: %q (%v), want v1beta2", l.WorkloadAPIVersion, err)
	}
}

func TestBuildConfigLoadsWithoutRemoteExecution(t *testing.T) {
	t.Parallel()
	l, err := LoadConfig(writeConfig(t, nil))
	s := l.Settings
	if err != nil || s.RemoteExecutor != "" || s.RemoteInstanceName != "" || s.RemoteAudience != "" || s.RemoteCA != "" ||
		s.RemoteExecImage != "" || s.MaxRunningParts != 0 {
		t.Fatalf("LoadConfig with no remote execution: %+v, %v; want settings with no executor and no cap", s, err)
	}
}

const (
	testExecutor = "grpcs://build.example.invalid:443"
	testAudience = "https://build.example.invalid"
	testImage    = "docker://registry.example.invalid/ci-images/ci-runner-tests@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// testCA writes a self-signed certificate authority's PEM to a file in dir and returns its path
// and text.
func testCA(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "build service front door"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	text := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	path := filepath.Join(dir, "front-door-ca.pem")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, text
}

// withRemote sets every remote execution key, with the certificate authority at ca and a cap of 2.
func withRemote(ca string) func(map[string]any) {
	return func(c map[string]any) {
		c["remote_executor"], c["remote_instance_name"], c["remote_audience"] = testExecutor, "rocq/legion-ci", testAudience
		c["remote_ca_file"], c["remote_exec_image"], c["max_running_parts"] = ca, testImage, 2
	}
}

func TestBuildConfigLoadsRemoteExecution(t *testing.T) {
	t.Parallel()
	ca, text := testCA(t, t.TempDir())
	l, err := LoadConfig(writeConfig(t, withRemote(ca)))
	if err != nil {
		t.Fatal(err)
	}
	s := l.Settings
	if s.RemoteExecutor != testExecutor || s.RemoteInstanceName != "rocq/legion-ci" || s.RemoteAudience != testAudience ||
		s.RemoteCA != text || s.RemoteExecImage != testImage || s.MaxRunningParts != 2 {
		t.Fatalf("loaded %+v; want each remote execution setting, the certificate authority's text, and a cap of 2", s)
	}
}

func mainSuiteFile() map[string]any {
	return map[string]any{"checkout": "/work/run/source", "output_root": "/work/run/bazel-root", "home": "/work",
		"platform_suffix": "kata-amd64", "go_sdk_helper": ".github/actions/setup-bazel/host-go.sh"}
}

// The settings say where main's full suite runs its tests, with main_suite, only where a
// deployment gives it; the native parts then give their tests main's client values from it.
func TestBuildConfigLoadsMainsSuite(t *testing.T) {
	t.Parallel()
	ca, _ := testCA(t, t.TempDir())
	l, err := LoadConfig(writeConfig(t, func(c map[string]any) {
		withRemote(ca)(c)
		c["main_suite"] = mainSuiteFile()
	}))
	want := mergebot.BuildMainSuite{Checkout: "/work/run/source", OutputRoot: "/work/run/bazel-root", Home: "/work",
		PlatformSuffix: "kata-amd64", GoSDKHelper: ".github/actions/setup-bazel/host-go.sh"}
	if err != nil || l.Settings.MainSuite == nil || *l.Settings.MainSuite != want {
		t.Fatalf("LoadConfig with main_suite: %+v, %v; want %+v", l.Settings.MainSuite, err, want)
	}
	l, err = LoadConfig(writeConfig(t, withRemote(ca)))
	if err != nil || l.Settings.MainSuite != nil {
		t.Fatalf("LoadConfig without main_suite: %+v, %v; want no main suite", l.Settings.MainSuite, err)
	}
}

func TestBuildConfigRefusesAnIncompleteFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ca, _ := testCA(t, dir)
	remote := func(edit func(map[string]any)) func(map[string]any) {
		return func(c map[string]any) {
			withRemote(ca)(c)
			edit(c)
		}
	}
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	notPEM := file("not-pem.pem", "front door\n")
	key := file("key.pem", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not a key")})))
	garbage := file("garbage.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")})))
	for _, tc := range []struct {
		name, want string
		edit       func(map[string]any)
	}{
		{"no namespace", "no namespace", func(c map[string]any) { delete(c, "namespace") }},
		{"no token label", "no token label", func(c map[string]any) { delete(c, "token_label") }},
		{"no native Job", "native_job_file", func(c map[string]any) { delete(c, "native_job_file") }},
		{"no manager", "manager has no server", func(c map[string]any) { delete(c, "manager") }},
		{"a plain http server", "is not https", func(c map[string]any) { c["manager"] = map[string]any{"server": "http://manager.example.invalid"} }},
		{"no workers", "no workers", func(c map[string]any) { delete(c, "workers") }},
		{"an empty map of workers", "no workers", func(c map[string]any) { c["workers"] = map[string]any{} }},
		{"a worker with an empty name", "worker name is empty", func(c map[string]any) {
			c["workers"] = map[string]any{"": map[string]any{"server": "https://worker.example.invalid"}}
		}},
		{"a worker with no server", `worker "dispatch" has no server`, func(c map[string]any) {
			c["workers"] = map[string]any{"dispatch": map[string]any{}}
		}},
		{"a plain http worker", "is not https", func(c map[string]any) {
			c["workers"] = map[string]any{"dispatch": map[string]any{"server": "http://worker.example.invalid"}}
		}},
		{"a list of workers", "cannot unmarshal", func(c map[string]any) { c["workers"] = []any{"dispatch"} }},
		{"the one worker object", "unknown field \"worker\"", func(c map[string]any) {
			c["worker"] = map[string]any{"name": "dispatch", "server": "https://worker.example.invalid"}
		}},
		{"a read interval", "unknown field \"interval\"", func(c map[string]any) { c["interval"] = "30s" }},
		{"an unknown field", "unknown field", func(c map[string]any) { c["namespcae"] = "builds" }},
		{"a bad duration", "is not a positive duration", func(c map[string]any) { c["admit_limit"] = "soon" }},
		{"too many parts", "parts", func(c map[string]any) { c["parts"] = 13 }},
		{"an unknown Workload version", "workload_api_version", func(c map[string]any) { c["workload_api_version"] = "v1" }},
		{"remote execution with no certificate authority", "remote execution needs remote_ca_file", remote(func(c map[string]any) { delete(c, "remote_ca_file") })},
		{"remote execution with no image", "remote execution needs remote_exec_image", remote(func(c map[string]any) { delete(c, "remote_exec_image") })},
		{"remote execution with no cap", "max_running_parts 0, want 1 to 5", remote(func(c map[string]any) { delete(c, "max_running_parts") })},
		{"a cap over the parts and the Arm part", "max_running_parts 6, want 1 to 5", remote(func(c map[string]any) { c["max_running_parts"] = 6 })},
		{"a cap with no remote execution", "max_running_parts needs remote execution", func(c map[string]any) { c["max_running_parts"] = 2 }},
		{"a plain grpc executor", "is not grpcs://<host>:<port>", remote(func(c map[string]any) { c["remote_executor"] = "grpc://build.example.invalid:443" })},
		{"an executor with no port", "is not grpcs://<host>:<port>", remote(func(c map[string]any) { c["remote_executor"] = "grpcs://build.example.invalid" })},
		{"an executor with a path", "is not grpcs://<host>:<port>", remote(func(c map[string]any) { c["remote_executor"] = "grpcs://build.example.invalid:443/x" })},
		{"an executor port out of range", "no port from 1 to 65535", remote(func(c map[string]any) { c["remote_executor"] = "grpcs://build.example.invalid:70000" })},
		{"an instance name with a space", "is not an instance name", remote(func(c map[string]any) { c["remote_instance_name"] = "rocq/legion ci" })},
		{"a plain http audience", "is not an https URL", remote(func(c map[string]any) { c["remote_audience"] = "http://build.example.invalid" })},
		{"an audience with a user", "is not an https URL", remote(func(c map[string]any) { c["remote_audience"] = "https://user@build.example.invalid" })},
		{"a certificate authority that is not PEM", "not a PEM block", remote(func(c map[string]any) { c["remote_ca_file"] = notPEM })},
		{"a private key for a certificate authority", "not CERTIFICATE", remote(func(c map[string]any) { c["remote_ca_file"] = key })},
		{"a certificate that does not parse", "does not parse", remote(func(c map[string]any) { c["remote_ca_file"] = garbage })},
		{"an unreadable certificate authority", "remote_ca_file", remote(func(c map[string]any) { c["remote_ca_file"] = filepath.Join(dir, "absent.pem") })},
		{"an image with no digest", "pinned by @sha256", remote(func(c map[string]any) {
			c["remote_exec_image"] = "docker://registry.example.invalid/ci-images/ci-runner-tests:latest"
		})},
		{"an image with no docker scheme", "pinned by @sha256", remote(func(c map[string]any) { c["remote_exec_image"] = strings.TrimPrefix(testImage, "docker://") })},
		{"the remote cache of the cache mode", `unknown field "remote_cache"`, func(c map[string]any) { c["remote_cache"] = "grpcs://cache.example.invalid" }},
		{"the cache credential helper of the cache mode", `unknown field "cache_credential_helper"`, func(c map[string]any) {
			c["cache_credential_helper"] = "cache.example.invalid=/usr/local/bin/bazel-cache-credential"
		}},
		{"the legacy cache key", `unknown field "cache_key_ref"`, func(c map[string]any) { c["cache_key_ref"] = "legacy-key" }},
		{"main_suite with no remote execution", "main_suite needs remote execution", func(c map[string]any) { c["main_suite"] = mainSuiteFile() }},
		{"main_suite with no checkout", "main_suite checkout \"\" is not an absolute clean path", remote(func(c map[string]any) {
			m := mainSuiteFile()
			delete(m, "checkout")
			c["main_suite"] = m
		})},
		{"main_suite with a relative checkout", "main_suite checkout \"run/source\" is not an absolute clean path", remote(func(c map[string]any) {
			m := mainSuiteFile()
			m["checkout"] = "run/source"
			c["main_suite"] = m
		})},
		{"main_suite with an unclean output root", "main_suite output_root \"/work/run/../bazel-root\" is not an absolute clean path", remote(func(c map[string]any) {
			m := mainSuiteFile()
			m["output_root"] = "/work/run/../bazel-root"
			c["main_suite"] = m
		})},
		{"main_suite with a relative home", "main_suite home \"work\" is not an absolute clean path", remote(func(c map[string]any) {
			m := mainSuiteFile()
			m["home"] = "work"
			c["main_suite"] = m
		})},
		{"main_suite with no platform suffix", "main_suite platform_suffix \"\" is not a platform name", remote(func(c map[string]any) {
			m := mainSuiteFile()
			delete(m, "platform_suffix")
			c["main_suite"] = m
		})},
		{"main_suite with a platform suffix of two names", "main_suite platform_suffix \"kata/amd64\" is not a platform name", remote(func(c map[string]any) {
			m := mainSuiteFile()
			m["platform_suffix"] = "kata/amd64"
			c["main_suite"] = m
		})},
		{"main_suite with no helper", "main_suite go_sdk_helper \"\" is not a clean path in the checkout", remote(func(c map[string]any) {
			m := mainSuiteFile()
			delete(m, "go_sdk_helper")
			c["main_suite"] = m
		})},
		{"main_suite with an absolute helper", "main_suite go_sdk_helper \"/usr/local/bin/host-go.sh\" is not a clean path in the checkout", remote(func(c map[string]any) {
			m := mainSuiteFile()
			m["go_sdk_helper"] = "/usr/local/bin/host-go.sh"
			c["main_suite"] = m
		})},
		{"main_suite with a helper outside the checkout", "main_suite go_sdk_helper \"../host-go.sh\" is not a clean path in the checkout", remote(func(c map[string]any) {
			m := mainSuiteFile()
			m["go_sdk_helper"] = "../host-go.sh"
			c["main_suite"] = m
		})},
		{"main_suite with an unknown key", `unknown field "helper"`, remote(func(c map[string]any) {
			m := mainSuiteFile()
			m["helper"] = "host-go.sh"
			c["main_suite"] = m
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := LoadConfig(writeConfig(t, tc.edit)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig: %v, want a refusal that says %q", err, tc.want)
			}
		})
	}
}
