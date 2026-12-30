package mergebotbuild

import (
	"encoding/json"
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
		"worker":       map[string]any{"name": "dispatch", "server": "https://worker.example.invalid"},
		"remote_cache": "grpcs://cache.example.invalid",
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
		c["remote_cache"] = "grpcs://cache.example.invalid"
		c["cache_credential_helper"] = "cache.example.invalid=/usr/local/bin/bazel-cache-credential"
		c["deadline"] = "2h"
	}))
	if err != nil {
		t.Fatal(err)
	}
	s := l.Settings
	if s.Namespace != "builds" || s.Parts != 4 || s.AdmitLimit != 60*time.Minute || s.Deadline != 2*time.Hour ||
		s.MaxRunBytes != mergebot.DefaultBuildMaxRun || s.NativePlatform != "@rules_go//go/platform:linux_amd64" ||
		l.Manager.Server != "https://manager.example.invalid" ||
		s.Worker != "dispatch" || l.Worker.Server != "https://worker.example.invalid" ||
		l.GoogleServiceAccount != "builder@example.invalid" || l.WorkloadAPIVersion != "v1beta1" || len(s.NativeJob) == 0 ||
		s.RemoteCache != "grpcs://cache.example.invalid" || s.CacheCredentialHelper != "cache.example.invalid=/usr/local/bin/bazel-cache-credential" {
		t.Fatalf("loaded %+v", l)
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

func TestBuildConfigLoadsWithoutARemoteCache(t *testing.T) {
	t.Parallel()
	l, err := LoadConfig(writeConfig(t, func(c map[string]any) { delete(c, "remote_cache") }))
	if err != nil || l.Settings.RemoteCache != "" || l.Settings.CacheCredentialHelper != "" {
		t.Fatalf("LoadConfig with no remote_cache: %+v, %v; want settings with no cache", l.Settings, err)
	}
}

func TestBuildConfigRefusesAnIncompleteFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		edit       func(map[string]any)
	}{
		{"no namespace", "no namespace", func(c map[string]any) { delete(c, "namespace") }},
		{"no token label", "no token label", func(c map[string]any) { delete(c, "token_label") }},
		{"no native Job", "native_job_file", func(c map[string]any) { delete(c, "native_job_file") }},
		{"no manager", "manager has no server", func(c map[string]any) { delete(c, "manager") }},
		{"a plain http server", "is not https", func(c map[string]any) { c["manager"] = map[string]any{"server": "http://manager.example.invalid"} }},
		{"no worker", "no worker", func(c map[string]any) { delete(c, "worker") }},
		{"unnamed worker", "no worker", func(c map[string]any) {
			c["worker"] = map[string]any{"server": "https://worker.example.invalid"}
		}},
		{"a worker with no server", "worker has no server", func(c map[string]any) { c["worker"] = map[string]any{"name": "dispatch"} }},
		{"a plain http worker", "is not https", func(c map[string]any) {
			c["worker"] = map[string]any{"name": "dispatch", "server": "http://worker.example.invalid"}
		}},
		{"a worker named alone", "cannot unmarshal", func(c map[string]any) { c["worker"] = "dispatch" }},
		{"a map of workers", "unknown field \"workers\"", func(c map[string]any) {
			c["workers"] = map[string]any{"dispatch": map[string]any{"server": "https://worker.example.invalid"}}
		}},
		{"a read interval", "unknown field \"interval\"", func(c map[string]any) { c["interval"] = "30s" }},
		{"a cluster annotation", "unknown field \"cluster_annotation\"", func(c map[string]any) { c["cluster_annotation"] = "example.invalid/cluster" }},
		{"an unknown field", "unknown field", func(c map[string]any) { c["namespcae"] = "builds" }},
		{"a bad duration", "is not a positive duration", func(c map[string]any) { c["admit_limit"] = "soon" }},
		{"too many parts", "parts", func(c map[string]any) { c["parts"] = 13 }},
		{"an unknown Workload version", "workload_api_version", func(c map[string]any) { c["workload_api_version"] = "v1" }},
		{"legacy_cache_key_only", "cache_key_ref does not configure a cache", func(c map[string]any) {
			delete(c, "remote_cache")
			c["cache_key_ref"] = "legacy-key"
		}},
		{"cache_helper_without_endpoint", "cache_credential_helper needs remote_cache", func(c map[string]any) {
			delete(c, "remote_cache")
			c["cache_credential_helper"] = "/usr/local/bin/cache-auth"
		}},
		{"cache_url_with_secret", "without embedded credentials", func(c map[string]any) { c["remote_cache"] = "https://fixture:password@cache.example.invalid" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := LoadConfig(writeConfig(t, tc.edit)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig: %v, want a refusal that says %q", err, tc.want)
			}
		})
	}
}
