package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

func runNativeVerdict(t *testing.T, data []byte, labels string) (nativeReport, string) {
	t.Helper()
	dir := t.TempDir()
	bepPath, labelsPath := filepath.Join(dir, "bep.json"), filepath.Join(dir, "requested.txt")
	if err := os.WriteFile(bepPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(labelsPath, []byte(labels), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if status := execute(context.Background(), []string{"verdict", "--requested", labelsPath, bepPath}, &out, &stderr); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr.String())
	}
	var got nativeReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got, out.String()
}

func TestNativeVerdictNamesTheStatusAndTheDeletedPackages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ shape, label, status string }{
		{"cold", "//:pass_test", "PASSED"}, {"failure", "//:fail_test", "FAILED"},
		{"flaky", "//:flaky_test", "FLAKY"}, {"timeout", "//:timeout_test", "TIMEOUT"},
	} {
		got, out := runNativeVerdict(t, nativeFixture(t, tc.shape), tc.label+"\n")
		if len(got.Targets) != 1 || got.Targets[0].Status != tc.status {
			t.Errorf("%s: %s, want status %s", tc.shape, out, tc.status)
		}
		if got.DeletedPackages == nil || len(got.DeletedPackages) != 0 || !strings.Contains(out, `"deleted_packages":[]`) {
			t.Errorf("%s: a canonical command line that deletes nothing reads %s, want []", tc.shape, out)
		}
	}
	deleting := alterNative(t, nativeFixture(t, "failure"), func(e map[string]any) bool {
		if id := nativeID(e, "structuredCommandLine"); id == nil || id["commandLineLabel"] != "canonical" {
			return true
		}
		for _, s := range e["structuredCommandLine"].(map[string]any)["sections"].([]any) {
			section := s.(map[string]any)
			if section["sectionLabel"] != "command options" {
				continue
			}
			list := section["optionList"].(map[string]any)
			list["option"] = append(list["option"].([]any),
				map[string]any{"combinedForm": "--deleted_packages=tools/a,tools/b", "optionName": "deleted_packages", "optionValue": "tools/a,tools/b"},
				map[string]any{"combinedForm": "--deleted_packages=tools/c", "optionName": "deleted_packages", "optionValue": "tools/c"})
		}
		return true
	})
	if got, out := runNativeVerdict(t, deleting, "//:fail_test\n"); !slices.Equal(got.DeletedPackages, []string{"tools/a", "tools/b", "tools/c"}) {
		t.Errorf("deleted packages %q, want every --deleted_packages in order: %s", got.DeletedPackages, out)
	}
	_, out := runNativeVerdict(t, deleting, "//:fail_test\n")
	var options struct {
		Options []string `json:"options"`
	}
	if err := json.Unmarshal([]byte(out), &options); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--deleted_packages=tools/a,tools/b", "--deleted_packages=tools/c"} {
		if !slices.Contains(options.Options, want) {
			t.Errorf("canonical options %q omit %q", options.Options, want)
		}
	}
	silent := alterNative(t, nativeFixture(t, "failure"), func(e map[string]any) bool {
		id := nativeID(e, "structuredCommandLine")
		return id == nil || id["commandLineLabel"] != "canonical"
	})
	if got, out := runNativeVerdict(t, silent, "//:fail_test\n"); got.DeletedPackages != nil || !strings.Contains(out, `"deleted_packages":null`) {
		t.Errorf("no canonical command line reads %s, want deleted_packages null", out)
	}
	_, out = runNativeVerdict(t, silent, "//:fail_test\n")
	if !strings.Contains(out, `"options":null`) {
		t.Errorf("no canonical command line reads %s, want options null", out)
	}
}

func TestNativeStatusOfABuildFailureAndOfNoSummary(t *testing.T) {
	t.Parallel()
	config := func(c nativeConfigurationEvidence) *nativeTargetEvidence {
		return &nativeTargetEvidence{configurations: map[string]*nativeConfigurationEvidence{"k8": &c}}
	}
	for _, tc := range []struct {
		name string
		e    *nativeTargetEvidence
		want string
	}{
		{"a failed build of the target itself", config(nativeConfigurationEvidence{completed: []*bep.Completed{{HasPayload: true}}}), "FAILED_TO_BUILD"},
		{"a failed aspect alone", config(nativeConfigurationEvidence{completed: []*bep.Completed{{HasPayload: true, Success: true}, {Aspect: "a", HasPayload: true}}}), ""},
		{"an aborted summary", config(nativeConfigurationEvidence{summaries: []*bep.TestSummary{{Aborted: &bep.Aborted{Reason: "x"}}}}), ""},
		{"a failed summary beside a failed build", config(nativeConfigurationEvidence{completed: []*bep.Completed{{HasPayload: true}},
			summaries: []*bep.TestSummary{{HasPayload: true, OverallStatus: "TIMEOUT"}}}), "TIMEOUT"},
		{"no evidence", config(nativeConfigurationEvidence{}), ""},
	} {
		if got := nativeStatus(tc.e); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
