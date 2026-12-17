package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func workspaceOf(t *testing.T, files ...string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "workspace")
	for _, file := range files {
		fixtureWrite(t, filepath.Join(root, filepath.FromSlash(file)), nil)
	}
	return root
}

func TestFailedInputsListsTheWorkspacesPackages(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel", "a/BUILD", "a/b/c/BUILD.bazel", "a/del/BUILD.bazel", "d/notes.md", ".git/BUILD", "web/node_modules/p/BUILD")
	events := filepath.Join(root, "events.json")
	fixtureWrite(t, events, []byte(`{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"combinedForm":"--deleted_packages=a/del,elsewhere","optionName":"deleted_packages","optionValue":"a/del,elsewhere"}]}}]}}`+"\n"))
	metadata, err := readEventMetadata(events)
	if err != nil || metadata.optionsErr != nil || !slices.Equal(metadata.deleted, []string{"a/del", "elsewhere"}) {
		t.Fatalf("metadata %+v: %v", metadata, err)
	}
	got, err := workspacePackages(root, metadata.deleted)
	if err != nil || !slices.Equal(got, []string{"", "a", "a/b/c"}) {
		t.Fatalf("packages %q: %v", got, err)
	}
	metadata, err = readEventMetadata(capturedFile("failure", "bep.json"))
	if err != nil || metadata.optionsErr != nil || len(metadata.deleted) != 0 {
		t.Fatalf("capture deleted packages %+v: %v", metadata, err)
	}
}

func TestFailedInputsPackageBoundaries(t *testing.T) {
	root := workspaceOf(t, "BUILD", "BUILD.bazel", "deleted/BUILD", "deleted/child/BUILD", "linked/source", "ignored/BUILD")
	if err := os.Symlink("source", filepath.Join(root, "linked", "BUILD.bazel")); err != nil {
		t.Fatal(err)
	}
	got, err := workspacePackages(root, []string{"deleted"})
	want := []string{"", "deleted/child", "ignored", "linked"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("packages %q (%v), want %q", got, err, want)
	}
	if err := os.Symlink(root, filepath.Join(root, "cycle")); err != nil {
		t.Fatal(err)
	}
	got, err = workspacePackages(root, []string{"deleted"})
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("cycle packages %q: %v", got, err)
	}
}

func TestFailedInputsReadsSymlinkedWorkspace(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel")
	link := filepath.Join(filepath.Dir(root), "workspace-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(root), filepath.Join(root, "node_modules")); err != nil {
		t.Fatal(err)
	}
	if got, err := workspacePackages(link, nil); err != nil || !slices.Equal(got, []string{""}) {
		t.Fatalf("packages %q: %v", got, err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "BUILD")); err != nil {
		t.Fatal(err)
	}
	if got, err := workspacePackages(root, nil); err != nil || !slices.Equal(got, []string{""}) {
		t.Fatalf("broken BUILD packages %q: %v", got, err)
	}
}

func TestFailedInputsResolvesEachLinkAndDirectory(t *testing.T) {
	root := workspaceOf(t, "backing/value.txt", "backing/deeper/more.txt")
	for link, dest := range map[string]string{"linked": "backing", "chain.txt": "mid.txt", "mid.txt": "backing/value.txt", "backing/deeper/loop": ".."} {
		if err := os.Symlink(dest, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		input string
		want  []string
	}{
		{"linked/value.txt", []string{"backing/value.txt", "linked", "linked/value.txt"}},
		{"chain.txt", []string{"backing/value.txt", "chain.txt", "mid.txt"}},
		{"backing/deeper", []string{"backing/deeper", "backing/deeper/loop", "backing/deeper/more.txt", "backing/value.txt"}},
	} {
		got, err := resolveInputs(root, []string{tc.input})
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s resolved %q (%v), want %q", tc.input, got, err, tc.want)
		}
	}
}

func TestFailedInputsResolvesSymlinkedInputs(t *testing.T) {
	for _, tc := range []struct {
		name, dest string
		complete   bool
	}{
		{"inside", "backing/value.txt", true},
		{"outside", "../outside.txt", false},
		{"absolute", "/etc/hostname", false},
		{"dangling", "backing/missing.txt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "symlink", "//:symlink_test\n")
			fixtureWrite(t, filepath.Join(f.root, "backing/value.txt"), nil)
			fixtureWrite(t, filepath.Join(filepath.Dir(f.root), "outside.txt"), nil)
			if err := os.Symlink(tc.dest, filepath.Join(f.root, "alias.txt")); err != nil {
				t.Fatal(err)
			}
			dump, err := filepath.Abs(capturedFile("symlink", "deps.streamed_jsonproto"))
			if err != nil {
				t.Fatal(err)
			}
			f.standIn(t, dump, f.rootBuildFile(t))
			got := f.requireRun(t)
			requireQuery(t, f, "//:symlink_test")
			if got.Complete != tc.complete {
				t.Fatalf("symlink: %+v", got)
			}
			if !tc.complete {
				if !strings.Contains(got.Reason, "alias.txt") || len(got.Targets) != 0 {
					t.Fatalf("symlink reason or a target its inputs do not cover whole: %+v", got)
				}
				return
			}
			target := requireFailure(t, got, "//:symlink_test", "FAILED")
			if !slices.Equal(target.Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "alias.txt", "backing/value.txt"}) {
				t.Fatalf("symlink inputs: %+v", got)
			}
		})
	}
}

func TestFailedInputsResolvesADirectoryForEachTarget(t *testing.T) {
	f := newWriterFixture(t, "", "//:a_test\n//:b_test\n")
	fixtureWrite(t, filepath.Join(f.root, "backing/value.txt"), nil)
	for _, name := range []string{"dir-a", "dir-b"} {
		if err := os.Symlink("backing", filepath.Join(f.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := os.ReadFile(capturedFile("symlink-dirs", "a", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(capturedFile("symlink-dirs", "b", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	var targetEvents []string
	for _, line := range strings.Split(strings.TrimSpace(string(second)), "\n") {
		var event struct {
			ID map[string]json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"targetConfigured", "targetCompleted", "testResult", "testSummary"} {
			if _, ok := event.ID[kind]; ok {
				targetEvents = append(targetEvents, line)
				break
			}
		}
	}
	if len(targetEvents) != 4 {
		t.Fatalf("second capture has %d target events", len(targetEvents))
	}
	lines := strings.Split(strings.TrimSpace(string(first)), "\n")
	foundPattern := false
	for i, line := range lines {
		if strings.Contains(line, `"id":{"pattern"`) {
			lines[i] = strings.Replace(line, `"children":[`, `"children":[{"targetConfigured":{"label":"//:b_test"}},`, 1)
			foundPattern = lines[i] != line
		}
	}
	if !foundPattern {
		t.Fatal("first capture has no pattern children")
	}
	last := lines[len(lines)-1]
	lines = append(append(lines[:len(lines)-1], targetEvents...), last)
	fixtureWrite(t, filepath.Join(f.leg, "ordinary", "bep.json"), []byte(strings.Join(lines, "\n")+"\n"))
	fixtureWrite(t, filepath.Join(f.leg, "ordinary", "status"), []byte("3\n"))
	dump, err := filepath.Abs(capturedFile("symlink-dirs", "deps.streamed_jsonproto"))
	if err != nil {
		t.Fatal(err)
	}
	f.standIn(t, dump, f.rootBuildFile(t))
	got := f.requireRun(t)
	want := map[string][]string{"//:a_test": {".github/workflows/ci.yaml", "BUILD.bazel", "backing/value.txt", "dir-a"}, "//:b_test": {".github/workflows/ci.yaml", "BUILD.bazel", "backing/value.txt", "dir-b"}}
	if !got.Complete || len(got.Targets) != 2 {
		t.Fatalf("directory targets: %+v", got)
	}
	for _, target := range got.Targets {
		if target.Status != "FAILED" || !slices.Equal(target.Inputs, want[target.Label]) {
			t.Errorf("%s inputs %q, want %q", target.Label, target.Inputs, want[target.Label])
		}
		delete(want, target.Label)
	}
	if len(want) != 0 {
		t.Fatalf("missing directory targets: %v", want)
	}
}
