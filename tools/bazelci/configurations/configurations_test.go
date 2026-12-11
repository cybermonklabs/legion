package configurations

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureConfiguration() Configuration {
	return Configuration{Name: "example", Architecture: "arm64", Execution: "bazel", Command: "test", Flags: []string{"--test_timeout=60"},
		Executor:    Executor{Workflow: ".github/workflows/work.yaml", Job: "work", Matrix: []map[string]any{{"leg": 1}, {"leg": 2}}, DeadlineMinutes: 5, Runner: "ubuntu-24.04-arm"},
		PatternSets: []PatternSet{{From: "caller/unit", Patterns: []string{"//example/...", "-//example/slow/...", "//example/slow:explicit_test"}}}}
}

func writeFixture(t *testing.T, c Configuration) (string, string) {
	t.Helper()
	root := t.TempDir()
	workflow := filepath.Join(root, ".github/workflows/work.yaml")
	if err := os.MkdirAll(filepath.Dir(workflow), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workflow, []byte("jobs:\n  work:\n    runs-on: ubuntu-24.04-arm\n    timeout-minutes: 5\n    strategy:\n      matrix:\n        leg: [1, 2]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "configurations.json")
	raw, err := json.Marshal(File{Configurations: []Configuration{c}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path, workflow
}

func TestReadRefusesUnreadableOrMalformedConfigurations(t *testing.T) {
	path, workflow := writeFixture(t, fixtureConfiguration())
	for _, body := range []string{"", "{", `{"configurations":[]}`, `{"unknown":true,"configurations":[]}`} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(path, workflow); err == nil {
			t.Fatalf("accepted malformed catalog %q", body)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path, workflow); err == nil {
		t.Fatal("missing catalog passed")
	}
}

func TestReadBoundsShardTimeoutFromWorkflow(t *testing.T) {
	c := fixtureConfiguration()
	path, workflow := writeFixture(t, c)
	if _, err := Read(path, workflow); err != nil {
		t.Fatal(err)
	}
	c.Executor.DeadlineMinutes = 6
	path, workflow = writeFixture(t, c)
	if _, err := Read(path, workflow); err == nil {
		t.Fatal("a different executor deadline passed")
	}
}

func TestReadDedicatedShardEntries(t *testing.T) {
	c := fixtureConfiguration()
	path, workflow := writeFixture(t, c)
	file, err := Read(path, workflow)
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Configurations[0].Executor.Matrix) != 2 {
		t.Fatal("literal source legs were lost")
	}
	c.Executor.Job = "shard"
	path, workflow = writeFixture(t, c)
	if _, err := Read(path, workflow); err == nil {
		t.Fatal("nonexistent synthetic shard job passed")
	}
}

func TestIndependentPatternSetsJoinInOneQuery(t *testing.T) {
	c := fixtureConfiguration()
	c.PatternSets = []PatternSet{{From: "caller/a", Patterns: []string{"//a/...", "-//a/excluded/..."}}, {From: "caller/b", Patterns: []string{"//a/excluded:kept_test"}}}
	expression := c.Expression()
	want := `tests(("//a/..." - "//a/excluded/...") + "//a/excluded:kept_test")`
	if expression != want {
		t.Fatalf("ordered sets: got %s, want %s", expression, want)
	}
}

func TestReadBuildTargetTags(t *testing.T) {
	c := fixtureConfiguration()
	c.Command = "build"
	c.PatternSets[0].TargetTag = "quality"
	if !strings.Contains(c.Expression(), `[\[ ]quality[,\]]`) {
		t.Fatal("target tag does not match an exact tag")
	}
}

func TestReadRefusesADeclaredFieldItCannotHonour(t *testing.T) {
	for _, mutate := range []func(*Configuration){
		func(c *Configuration) { c.Executor.Matrix = []map[string]any{{"leg": 3}} },
		func(c *Configuration) { c.Flags = []string{"--config=${{ inputs.mode }}"} },
		func(c *Configuration) { c.PatternSets[0].Patterns = []string{"-//a/..."} },
		func(c *Configuration) { c.Tag = "memory"; c.Flags = []string{"--test_filter=TestBehavior"} },
	} {
		c := fixtureConfiguration()
		mutate(&c)
		path, workflow := writeFixture(t, c)
		if _, err := Read(path, workflow); err == nil {
			t.Fatalf("accepted unexecutable declaration: %+v", c)
		}
	}
}
