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

// writeFixture writes c's catalog with a ci.yaml whose job caller calls work.yaml, and returns the
// catalog and ci.yaml paths.
func writeFixture(t *testing.T, c Configuration) (string, string) {
	t.Helper()
	root := t.TempDir()
	workflows := filepath.Join(root, ".github/workflows")
	if err := os.MkdirAll(workflows, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"ci.yaml":   "jobs:\n  caller:\n    uses: ./.github/workflows/work.yaml\n",
		"work.yaml": "jobs:\n  work:\n    runs-on: ubuntu-24.04-arm\n    timeout-minutes: 5\n    strategy:\n      matrix:\n        leg: [1, 2]\n    env:\n      CONFIGURED_GROUP: caller/unit\n",
	} {
		if err := os.WriteFile(filepath.Join(workflows, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(root, "configurations.json")
	raw, err := json.Marshal(File{Configurations: []Configuration{c}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path, filepath.Join(workflows, "ci.yaml")
}

// live is the checkout's root from this package's directory, under go test and in Bazel's runfiles.
const live = "../../.."

// liveCopy copies the checkout's catalog and workflows into a temporary root, applying each edit
// (file relative to the root, old value, new value) exactly once, and returns the catalog and
// ci.yaml paths. Catalog edits replace pattern source values; workflow edits replace text.
func liveCopy(t *testing.T, edits ...[3]string) (string, string) {
	t.Helper()
	root := t.TempDir()
	files := []string{".github/ci/configurations.json"}
	entries, err := os.ReadDir(filepath.Join(live, ".github/workflows"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".yaml") {
			files = append(files, ".github/workflows/"+entry.Name())
		}
	}
	for _, file := range files {
		body, err := os.ReadFile(filepath.Join(live, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, edit := range edits {
			if edit[0] != file {
				continue
			}
			matches := 0
			if file == ".github/ci/configurations.json" {
				var catalog File
				if err := json.Unmarshal(body, &catalog); err != nil {
					t.Fatal(err)
				}
				for i := range catalog.Configurations {
					for j := range catalog.Configurations[i].PatternSets {
						source := &catalog.Configurations[i].PatternSets[j].From
						if *source == edit[1] {
							*source = edit[2]
							matches++
						}
					}
				}
				body, err = json.Marshal(catalog)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				text := string(body)
				matches = strings.Count(text, edit[1])
				body = []byte(strings.Replace(text, edit[1], edit[2], 1))
			}
			if matches != 1 {
				t.Fatalf("%s holds %q %d times, want once", file, edit[1], matches)
			}
		}
		target := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(root, ".github/ci/configurations.json"), filepath.Join(root, ".github/workflows/ci.yaml")
}

func TestReadLiveCatalog(t *testing.T) {
	if _, err := Read(filepath.Join(live, ".github/ci/configurations.json"), filepath.Join(live, ".github/workflows/ci.yaml")); err != nil {
		t.Fatal(err)
	}
	path, workflow := liveCopy(t)
	if _, err := Read(path, workflow); err != nil {
		t.Fatalf("unedited copy refused: %v", err)
	}
}

func TestReadRefusesSourcesTheWorkflowsDoNotRun(t *testing.T) {
	const catalog = ".github/ci/configurations.json"
	const daemonGo = ".github/workflows/ci-job-daemon-go.yaml"
	legNamed := [3]string{daemonGo, "name: daemon-go (share ${{ matrix.leg }})", "name: daemon-go (leg ${{ matrix.leg }})"}
	for _, tc := range []struct {
		name  string
		edits [][3]string
		want  string
	}{
		{"caller does not call the executor workflow", [][3]string{{catalog, "contracts/contracts", "envoy-client/contracts"}},
			`ci.yaml has no job envoy-client that calls .github/workflows/ci-job-contracts.yaml`},
		{"no executor group names the source", [][3]string{{catalog, "envoy-smoke/pulumi-host", "envoy-smoke/pulumi-hst"}},
			`configuration "envoy-smoke-pulumi-host": pattern source "envoy-smoke/pulumi-hst": executor job envoy-smoke of .github/workflows/ci-job-envoy-smoke.yaml names it in no CONFIGURED_GROUP or BAZEL_UNIT entry`},
		{"literal test step unit is no source", [][3]string{{".github/workflows/ci-job-contracts.yaml", "unit: contracts\n", "unit: contract\n"}},
			`.github/workflows/ci-job-contracts.yaml: job contracts: bazel-test source contracts/contract (job "contracts") is no pattern set's from`},
		{"caller-supplied test step unit is no source", [][3]string{{".github/workflows/dispatch-browser.yaml", "unit: visual\n", "unit: visuals\n"}},
			`.github/workflows/dispatch-browser.yaml: job visual: bazel-test source dispatch-browser/visuals or dispatch-browser-pr/visuals (job "${{ inputs.job }}") is no pattern set's from`},
		// The daily reading takes a job named "(leg N)" to upload only leg N's artifacts.
		{"a job named for its leg uploads under another leg", [][3]string{legNamed, {daemonGo, "unit: legs\n          leg: ${{ matrix.leg }}\n", "unit: legs\n          leg: 1\n"}},
			`.github/workflows/ci-job-daemon-go.yaml: job daemon-go-legs: named for its leg, but a bazel-test step passes leg "1", not ${{ matrix.leg }}`},
		{"a job names a leg that is not its matrix leg", [][3]string{{daemonGo, "name: daemon-go (share ${{ matrix.leg }})", "name: daemon-go (leg 3)"}},
			`.github/workflows/ci-job-daemon-go.yaml: job daemon-go-legs: name "daemon-go (leg 3)" names a leg but does not end "(leg ${{ matrix.leg }})"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, workflow := liveCopy(t, tc.edits...)
			_, err := Read(path, workflow)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Read error = %v, want one containing %q", err, tc.want)
			}
			t.Log(err)
		})
	}
	// The control: the same job named for its leg, passing its matrix leg, is read.
	path, workflow := liveCopy(t, legNamed)
	if _, err := Read(path, workflow); err != nil {
		t.Errorf("a job named for its leg that passes leg ${{ matrix.leg }}: %v", err)
	}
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
