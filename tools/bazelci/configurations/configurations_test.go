package configurations

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	for _, tc := range []struct {
		name string
		edit [3]string
		want string
	}{
		{"caller does not call the executor workflow", [3]string{catalog, "contracts/contracts", "envoy-client/contracts"},
			`ci.yaml has no job envoy-client that calls .github/workflows/ci-job-contracts.yaml`},
		{"no executor group names the source", [3]string{catalog, "envoy-smoke/pulumi-host", "envoy-smoke/pulumi-hst"},
			`configuration "envoy-smoke-pulumi-host": pattern source "envoy-smoke/pulumi-hst": executor job envoy-smoke of .github/workflows/ci-job-envoy-smoke.yaml names it in no CONFIGURED_GROUP or BAZEL_UNIT entry`},
		{"literal test step unit is no source", [3]string{".github/workflows/ci-job-contracts.yaml", "unit: contracts\n", "unit: contract\n"},
			`.github/workflows/ci-job-contracts.yaml: job contracts: bazel-test source contracts/contract (job "contracts") is no pattern set's from`},
		{"caller-supplied test step unit is no source", [3]string{".github/workflows/dispatch-browser.yaml", "unit: visual\n", "unit: visuals\n"},
			`.github/workflows/dispatch-browser.yaml: job visual: bazel-test source dispatch-browser/visuals or dispatch-browser-pr/visuals (job "${{ inputs.job }}") is no pattern set's from`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, workflow := liveCopy(t, tc.edit)
			_, err := Read(path, workflow)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Read error = %v, want one containing %q", err, tc.want)
			}
			t.Log(err)
		})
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

// exactTargets refuses patterns that need Bazel expansion or filtering: this parity check is
// valid only while the daemon configurations name individual targets explicitly.
func exactTargets(c Configuration) (map[string]bool, error) {
	targets := make(map[string]bool)
	for _, set := range c.PatternSets {
		if set.TargetTag != "" {
			return nil, fmt.Errorf("%s uses target tag %q", c.Name, set.TargetTag)
		}
		for _, pattern := range set.Patterns {
			pkg, target, ok := strings.Cut(pattern, ":")
			if !ok || !strings.HasPrefix(pkg, "//") || len(pkg) == 2 || target == "" ||
				strings.Contains(pkg, "...") || strings.ContainsAny(pkg, "*:") ||
				strings.Contains(target, "...") || strings.ContainsAny(target, "/*:") ||
				target == "all" || target == "all-targets" {
				return nil, fmt.Errorf("%s has non-explicit target %q", c.Name, pattern)
			}
			targets[pattern] = true
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("%s has no targets", c.Name)
	}
	return targets, nil
}

// withoutTargets returns a copy of c whose pattern sets drop the named targets. The pr-rest parity
// uses it for internal/rolefile, which a plain pull-request leg already runs (daemon-go-legs leg 2),
// so it needs no pull-request twin even though the race-rest unit runs it under the detector.
func withoutTargets(c Configuration, remove []string) Configuration {
	drop := make(map[string]bool, len(remove))
	for _, target := range remove {
		drop[target] = true
	}
	sets := make([]PatternSet, 0, len(c.PatternSets))
	for _, set := range c.PatternSets {
		kept := make([]string, 0, len(set.Patterns))
		for _, pattern := range set.Patterns {
			if !drop[pattern] {
				kept = append(kept, pattern)
			}
		}
		set.Patterns = kept
		sets = append(sets, set)
	}
	c.PatternSets = sets
	return c
}

func daemonTargetParity(pr, race Configuration) error {
	prTargets, err := exactTargets(pr)
	if err != nil {
		return err
	}
	raceTargets, err := exactTargets(race)
	if err != nil {
		return err
	}
	var onlyPR, onlyRace []string
	for target := range prTargets {
		if !raceTargets[target] {
			onlyPR = append(onlyPR, target)
		}
	}
	for target := range raceTargets {
		if !prTargets[target] {
			onlyRace = append(onlyRace, target)
		}
	}
	sort.Strings(onlyPR)
	sort.Strings(onlyRace)
	if len(onlyPR) != 0 || len(onlyRace) != 0 {
		return fmt.Errorf("target mismatch: only in %s: %v; only in %s: %v", pr.Name, onlyPR, race.Name, onlyRace)
	}
	return nil
}

func TestDaemonPRTargetsMatchRaceTargets(t *testing.T) {
	catalog, err := Read(filepath.Join(live, ".github/ci/configurations.json"), filepath.Join(live, ".github/workflows/ci.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	configs := make(map[string]Configuration)
	for _, c := range catalog.Configurations {
		configs[c.Name] = c
	}
	for _, pair := range []struct {
		pr, race  string
		plainOnPR []string
	}{
		{"daemon-go-pr-daemon", "daemon-go-race-daemon", nil},
		// internal/rolefile runs plain in daemon-go-legs leg 2, which a pull request runs, so it
		// needs no pull-request twin; the rest of daemon-go-race runs only under the detector.
		{"daemon-go-pr-rest", "daemon-go-race", []string{"//packages/daemon/internal/rolefile:rolefile_test"}},
	} {
		t.Run(pair.pr, func(t *testing.T) {
			pr, ok := configs[pair.pr]
			if !ok {
				t.Fatalf("missing configuration %s", pair.pr)
			}
			race, ok := configs[pair.race]
			if !ok {
				t.Fatalf("missing configuration %s", pair.race)
			}
			race = withoutTargets(race, pair.plainOnPR)
			if err := daemonTargetParity(pr, race); err != nil {
				t.Fatal(err)
			}

			// Remove an actual catalog target from each side in turn. A passing control
			// must identify the missing target and the side that still contains it.
			for _, removePR := range []bool{true, false} {
				editedPR, editedRace := pr, race
				edited := &editedRace
				remaining := pr.Name
				if removePR {
					edited, remaining = &editedPR, race.Name
				}
				patterns := edited.Patterns()
				removed := patterns[0]
				edited.PatternSets = []PatternSet{{Patterns: append([]string(nil), patterns[1:]...)}}
				err := daemonTargetParity(editedPR, editedRace)
				want := fmt.Sprintf("only in %s: [%s]", remaining, removed)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("removing %s from %s: got %v, want %q", removed, edited.Name, err, want)
				}
				t.Logf("planted mismatch caught: %v", err)
			}

			for _, empty := range []struct {
				name     string
				pr, race Configuration
			}{
				{"empty PR", Configuration{Name: pr.Name}, race},
				{"empty race", pr, Configuration{Name: race.Name}},
				{"both empty", Configuration{Name: pr.Name}, Configuration{Name: race.Name}},
			} {
				t.Run(empty.name, func(t *testing.T) {
					if err := daemonTargetParity(empty.pr, empty.race); err == nil || !strings.Contains(err.Error(), "has no targets") {
						t.Fatalf("empty target set: got %v", err)
					}
				})
			}
			for _, pattern := range []string{"//packages/daemon/...", "//packages/daemon:all", "-//packages/daemon:daemon_test"} {
				t.Run("reject "+pattern, func(t *testing.T) {
					edited := pr
					edited.PatternSets = []PatternSet{{Patterns: []string{pattern}}}
					if err := daemonTargetParity(edited, race); err == nil || !strings.Contains(err.Error(), "non-explicit target") {
						t.Fatalf("pattern %q: got %v", pattern, err)
					}
				})
			}
			t.Run("reject target tag", func(t *testing.T) {
				edited := pr
				edited.PatternSets = []PatternSet{{Patterns: pr.Patterns(), TargetTag: "filtered"}}
				if err := daemonTargetParity(edited, race); err == nil || !strings.Contains(err.Error(), "uses target tag") {
					t.Fatalf("filtered target set: got %v", err)
				}
			})
		})
	}
}
