package dispatchstack

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// manifestStacks are two stacks as the launcher reports them: one with its variables and a
// process, one with neither.
var manifestStacks = []manifestStack{
	{
		Index: 0,
		Env:   map[string]string{"FAKE_ENVOY_PORT": "41234", "DATABASE_URL": "postgres://postgres@/dispatch_e2e?host=%2Frun%2Fworker-0&port=5432&sslmode=disable"},
		Processes: []manifestProcess{
			{Name: "dispatch", PID: 4242, Log: "/run/worker-0/log/dispatch.log"},
			{Name: "signin-issuer", PID: 4243, Log: ""},
		},
	},
	{Index: 1},
}

// Standard output is JSON lines alone, one object per line, its kind first: a line per stack,
// then the ready line, then a process's end.
func TestManifestLinesAreOneJSONObjectPerLineWithTheReadyLineAfterTheStacks(t *testing.T) {
	t.Parallel()
	var written bytes.Buffer
	out := &output{to: &written}
	for _, stack := range manifestStacks {
		if err := out.stack(stack); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.ready(); err != nil {
		t.Fatal(err)
	}
	if err := out.exited("dispatch", "exit status 1"); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		`{"kind":"stack","index":0,"env":{"DATABASE_URL":"postgres://postgres@/dispatch_e2e?host=%2Frun%2Fworker-0&port=5432&sslmode=disable","FAKE_ENVOY_PORT":"41234"},"processes":[{"name":"dispatch","pid":4242,"log":"/run/worker-0/log/dispatch.log"},{"name":"signin-issuer","pid":4243,"log":""}]}`,
		`{"kind":"stack","index":1,"env":{},"processes":[]}`,
		`{"kind":"ready"}`,
		`{"kind":"exited","name":"dispatch","status":"exit status 1"}`,
	}, "\n") + "\n"
	if written.String() != want {
		t.Fatalf("the launcher wrote\n%s\nnot\n%s", written.String(), want)
	}
	// Each line is one JSON value that a reader decodes alone.
	for _, line := range strings.Split(strings.TrimSuffix(written.String(), "\n"), "\n") {
		decoder := json.NewDecoder(strings.NewReader(line))
		var value map[string]any
		if err := decoder.Decode(&value); err != nil || decoder.More() {
			t.Errorf("%s is not one JSON object: %v", line, err)
		}
	}
}

// The manifest file holds the same stacks as one document, readable by its owner alone, written
// whole under its name with no temporary file left beside it; a second write replaces it whole.
func TestManifestFileHoldsTheStacksWholeOnceRenamedIntoPlace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.json")
	if err := writeManifestFile(path, manifestStacks); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"stacks":[{"index":0,"env":{"DATABASE_URL":"postgres://postgres@/dispatch_e2e?host=%2Frun%2Fworker-0&port=5432&sslmode=disable","FAKE_ENVOY_PORT":"41234"},"processes":[{"name":"dispatch","pid":4242,"log":"/run/worker-0/log/dispatch.log"},{"name":"signin-issuer","pid":4243,"log":""}]},{"index":1,"env":{},"processes":[]}]}` + "\n"
	if string(raw) != want {
		t.Fatalf("the manifest file holds\n%s\nnot\n%s", raw, want)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var document struct {
		Stacks []manifestStack `json:"stacks"`
	}
	if err := decoder.Decode(&document); err != nil || len(document.Stacks) != 2 || document.Stacks[0].Env["FAKE_ENVOY_PORT"] != "41234" {
		t.Fatalf("the manifest file reads back as %+v: %v", document, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("the manifest file is %v, not readable by its owner alone", perm)
	}
	if err := writeManifestFile(path, manifestStacks[1:]); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != `{"stacks":[{"index":1,"env":{},"processes":[]}]}`+"\n" {
		t.Fatalf("the rewritten manifest file holds %s: %v", raw, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "manifest.json" {
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("the manifest's directory holds %v, not the manifest alone", names)
	}
}
