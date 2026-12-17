package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFailedInputsReadsMainRepositoryDeletedPackages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bep.json")
	fixtureWrite(t, path, []byte(`{"id":{"structuredCommandLine":{}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":"//,@//a,@@//b,@other//c"},{"optionName":"deleted_packages","optionValue":"d"}]}}]}}`+"\n"))
	m, err := readEventMetadata(path)
	if err != nil || m.optionsErr != nil || !slices.Equal(m.deleted, []string{"", "a", "b", "d"}) {
		t.Fatalf("deleted %q (%v; %v)", m.deleted, err, m.optionsErr)
	}
}

func TestFailedInputsRejectsAbortedPatterns(t *testing.T) {
	raw, err := os.ReadFile(capturedFile("failure", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bep.json")
	fixtureWrite(t, path, append(raw, []byte("\n"+`{"id":{"pattern":{"pattern":["//missing/..."]}},"aborted":{"reason":"LOADING_FAILURE"}}`+"\n")...))
	m, err := readEventMetadata(path)
	if err != nil || m.optionsErr == nil || !strings.Contains(m.optionsErr.Error(), "LOADING_FAILURE") {
		t.Fatalf("aborted pattern: %v; %v", err, m.optionsErr)
	}
}

func TestFailedInputsReconcilesAnnouncedEvents(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	path := filepath.Join(f.leg, "ordinary", "bep.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	changed := false
	for i, line := range lines {
		if strings.Contains(line, `"id":{"pattern"`) {
			lines[i] = strings.Replace(line, `"children":[`, `"children":[{"targetConfigured":{"label":"//:unreported_test"}},`, 1)
			changed = lines[i] != line
		}
	}
	if !changed {
		t.Fatal("capture has no pattern children")
	}
	replacement := strings.Join(lines, "\n") + "\n"
	fixtureWrite(t, path, []byte(replacement))
	got := f.requireRun(t)
	if got.Complete || !strings.Contains(got.Reason, "//:unreported_test") || len(got.Targets) != 1 {
		t.Fatalf("unposted event: %+v", got)
	}
	shapes, err := filepath.Glob(filepath.Join(capturedFile(), "*", "bep.json"))
	nested, nerr := filepath.Glob(filepath.Join(capturedFile(), "*", "*", "bep.json"))
	shapes = append(shapes, nested...)
	if err != nil || nerr != nil || len(shapes) < 13 {
		t.Fatalf("recorded streams %v (%v, %v), want every shape", shapes, err, nerr)
	}
	for _, shape := range shapes {
		if metadata, err := readEventMetadata(shape); err != nil || len(metadata.unposted) != 0 {
			t.Errorf("%s: unposted events %v (%v)", shape, metadata.unposted, err)
		}
	}
}

func TestFailedInputsRetainsFailuresWithUnreadableCanonicalOptions(t *testing.T) {
	t.Run("missing canonical", func(t *testing.T) {
		f := newWriterFixture(t, "failure", "//:fail_test\n")
		path := filepath.Join(f.leg, "ordinary", "bep.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		removed := 0
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var event struct {
				Line *struct {
					Label string `json:"commandLineLabel"`
				} `json:"structuredCommandLine"`
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if event.Line != nil && event.Line.Label == "canonical" {
				removed++
				continue
			}
			kept = append(kept, line)
		}
		if removed != 1 {
			t.Fatalf("capture has %d canonical events", removed)
		}
		fixtureWrite(t, path, []byte(strings.Join(kept, "\n")+"\n"))
		got := f.requireRun(t)
		if got.Complete || !strings.Contains(got.Reason, "no canonical command line") || len(got.Targets) != 1 || got.Targets[0].Label != "//:fail_test" || !slices.Equal(got.Targets[0].Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "defs.bzl", "fail_test.sh", "variant.bzl"}) {
			t.Fatalf("missing canonical: %+v", got)
		}
	})
	for _, tc := range []struct{ name, added, reason string }{
		{"duplicate canonical", `{"id":{},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[]}}`, "second canonical command line"},
		{"malformed options", `{"id":{},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":12}]}}]}}`, "cannot unmarshal"},
		{"aborted pattern", `{"id":{"pattern":{}},"aborted":{"reason":"LOADING_FAILURE"}}`, "LOADING_FAILURE"},
		{"unreadable stream", `{`, "event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			path := filepath.Join(f.leg, "ordinary", "bep.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			inserted := false
			for i, line := range lines {
				var event struct {
					LastMessage bool `json:"lastMessage"`
				}
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatal(err)
				}
				if event.LastMessage {
					lines = slices.Insert(lines, i, tc.added)
					inserted = true
					break
				}
			}
			if !inserted {
				t.Fatal("capture has no last event")
			}
			fixtureWrite(t, path, []byte(strings.Join(lines, "\n")+"\n"))
			got := f.requireRun(t)
			if got.Complete || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("bad options: %+v", got)
			}
			if tc.name != "unreadable stream" && (len(got.Targets) != 1 || got.Targets[0].Label != "//:fail_test" || !slices.Equal(got.Targets[0].Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "defs.bzl", "fail_test.sh", "variant.bzl"})) {
				t.Fatalf("lost known failure or its inputs: %+v", got)
			}
			if tc.name == "unreadable stream" && len(got.Targets) != 0 {
				t.Fatalf("unreadable stream supplied targets: %+v", got)
			}
		})
	}
}
