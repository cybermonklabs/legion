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
		"namespace": "builds", "worker": "dispatch", "token_label": "example.invalid/run-token", "bucket": "bucket", "prefix": "out/legion/",
		"native_job_file": job, "manager": map[string]any{"server": "https://manager.example.invalid"},
		"workers": map[string]any{"dispatch": map[string]any{"server": "https://dispatch.example.invalid"}},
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
		c["kata_job_file"] = c["native_job_file"]
		c["kata_worker"] = "central"
		c["workers"].(map[string]any)["central"] = map[string]any{"server": "https://central.example.invalid"}
		c["google_service_account"] = "builder@example.invalid"
		c["workload_api_version"] = "v1beta1"
		c["cache_key_ref"] = "shared-cache-key"
		c["deadline"] = "2h"
	}))
	if err != nil {
		t.Fatal(err)
	}
	s := l.Settings
	if s.Namespace != "builds" || s.Parts != mergebot.DefaultBuildParts || s.AdmitLimit != mergebot.DefaultBuildAdmitLimit || s.Deadline != 2*time.Hour ||
		s.MaxRunBytes != mergebot.DefaultBuildMaxRun || l.Manager.Server != "https://manager.example.invalid" || l.Workers["dispatch"].Server == "" ||
		l.GoogleServiceAccount != "builder@example.invalid" || len(s.KataJob) == 0 || l.Workers["central"].Server == "" || l.WorkloadAPIVersion != "v1beta1" || s.CacheKeyRef != "shared-cache-key" || len(s.NativeJob) == 0 {
		t.Fatalf("loaded %+v", l)
	}
}

func TestBuildConfigLoadsEndpointsWithoutAWorkerPin(t *testing.T) {
	t.Parallel()
	l, err := LoadConfig(writeConfig(t, func(c map[string]any) {
		delete(c, "worker")
		c["workers"].(map[string]any)["second"] = map[string]any{"server": "https://second.example.invalid"}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Workers) != 2 || l.Workers["second"].Server != "https://second.example.invalid" {
		t.Fatalf("worker endpoints: %+v", l.Workers)
	}
}

func TestBuildConfigReadsTheWorkloadAPIAtV1beta2WhereUnset(t *testing.T) {
	t.Parallel()
	l, err := LoadConfig(writeConfig(t, nil))
	if err != nil || l.WorkloadAPIVersion != "v1beta2" {
		t.Fatalf("workload_api_version unset: %q (%v), want v1beta2", l.WorkloadAPIVersion, err)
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
		{"no worker endpoints", "workers contains no endpoints", func(c map[string]any) { delete(c, "workers") }},
		{"unnamed worker endpoint", "workers contains an empty worker name", func(c map[string]any) {
			c["workers"] = map[string]any{"": map[string]any{"server": "https://worker.example.invalid"}}
		}},
		{"a plain http server", "is not https", func(c map[string]any) { c["manager"] = map[string]any{"server": "http://manager.example.invalid"} }},
		{"an unknown field", "unknown field", func(c map[string]any) { c["namespcae"] = "builds" }},
		{"a bad duration", "is not a positive duration", func(c map[string]any) { c["admit_limit"] = "soon" }},
		{"too many parts", "parts", func(c map[string]any) { c["parts"] = 13 }},
		{"an unknown Workload version", "workload_api_version", func(c map[string]any) { c["workload_api_version"] = "v1" }},
		{"an unreadable Kata Job", "kata_job_file", func(c map[string]any) { c["kata_job_file"] = "/nonexistent/kata.json" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := LoadConfig(writeConfig(t, tc.edit)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig: %v, want a refusal that says %q", err, tc.want)
			}
		})
	}
}
