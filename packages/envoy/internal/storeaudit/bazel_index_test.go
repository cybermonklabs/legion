package storeaudit_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
)

func productionAttributionRequiresBazelPrerequisites(t *testing.T) {
	if want := os.Getenv("ENVOY_TEST_INDEX_ROUTE_CHILD"); want != "" {
		_, err := attributionIndex()
		if (err != nil) != (want == "refuse") {
			t.Fatalf("production attribution error = %v, expected %s", err, want)
		}
		return
	}
	list := register(t)
	index := &storesites.Index{Version: storesites.IndexVersion, Selection: storesites.AuditSelection()}
	if err := index.Bind(moduleRoot, list, []string{"go.mod"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	absolute := filepath.Join(root, "index.json")
	if err := storesites.WriteIndex(absolute, index); err != nil {
		t.Fatal(err)
	}
	if _, err := audit.LoadAttributor(absolute, moduleRoot, list, storesites.AuditSelection()); err != nil {
		t.Fatalf("explicit-file fixture index is invalid: %v", err)
	}
	runfiles := filepath.Join(root, "runfiles")
	workspace := filepath.Join(runfiles, "_main")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(absolute, filepath.Join(workspace, "index.json")); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var binaries []map[string]any
	for _, name := range []string{"envoy-listener", "envoy-dispatch", "envoy-infra", "nats-server", "calloutd"} {
		if err := os.Symlink(executable, filepath.Join(workspace, name)); err != nil {
			t.Fatal(err)
		}
		binaries = append(binaries, map[string]any{"command": name, "binaries": []map[string]any{
			{"flags": []string{}, "path": "_main/" + name},
			{"flags": []string{"-tags", "storeaudit"}, "path": "_main/" + name},
		}})
	}
	encoded, err := json.Marshal(binaries)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, source, workspace, path, binaries, want string
	}{
		{"direct go external index", "", "", absolute, string(encoded), "refuse"},
		{"absolute index in Bazel", runfiles, "_main", absolute, string(encoded), "refuse"},
		{"index outside runfiles", runfiles, "_main", "../index.json", string(encoded), "refuse"},
		{"no prebuilt binaries", runfiles, "_main", "_main/index.json", "", "refuse"},
		{"declared symlink runfiles", runfiles, "_main", "_main/index.json", string(encoded), "accept"},
	} {
		t.Run(row.name, func(t *testing.T) {
			command := exec.Command(executable, "-test.run=^TestTheAuditRequiresObservedRequestsAndCompleteRuns$/^production_Bazel_prerequisites$", "-test.count=1")
			for _, value := range os.Environ() {
				name, _, _ := strings.Cut(value, "=")
				if name != "TEST_SRCDIR" && name != "TEST_WORKSPACE" && name != "ENVOY_STOREAUDIT_INDEX" && name != "ENVOY_TEST_BINARIES" && name != "ENVOY_TEST_INDEX_ROUTE_CHILD" {
					command.Env = append(command.Env, value)
				}
			}
			command.Env = append(command.Env, "ENVOY_TEST_INDEX_ROUTE_CHILD="+row.want, "TEST_SRCDIR="+row.source, "TEST_WORKSPACE="+row.workspace,
				"ENVOY_STOREAUDIT_INDEX="+row.path, "ENVOY_TEST_BINARIES="+row.binaries)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("production route: %v\n%s", err, output)
			}
		})
	}
}
