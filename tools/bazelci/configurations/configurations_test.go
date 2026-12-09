package configurations

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func writeConfigurationFixture(t *testing.T, job, timeout string) string {
	t.Helper()
	configuration := Configuration{
		Name: "test", Architecture: "arm64", Job: job, Command: "test",
		Flags:       []string{"--test_timeout=" + timeout},
		PatternSets: []PatternSet{{From: "test/unit", Patterns: []string{"//test:unit"}}},
	}
	if job == "browser" {
		configuration.BrowserJob = "alone"
	}
	raw, err := json.Marshal(File{Configurations: []Configuration{configuration}})
	if err != nil {
		t.Fatal(err)
	}
	return writeFixture(t, "configurations.json", string(raw))
}

func writeFixture(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func requireRefusal(t *testing.T, file *File, err error, path string, want Refusal) {
	t.Helper()
	if file != nil {
		t.Fatalf("Read returned a file with error %v; want no file", err)
	}
	var refusal *Refusal
	if !errors.As(fmt.Errorf("caller: %w", err), &refusal) {
		t.Fatalf("Read error %v; want a wrapped *Refusal", err)
	}
	got := *refusal
	got.err = nil
	want.Path = path
	if got != want {
		t.Fatalf("Read refusal %+v; want %+v", got, want)
	}
}

func TestReadRefusesUnreadableOrMalformedConfigurations(t *testing.T) {
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	t.Run("unreadable", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.json")
		file, err := Read(path, workflowPath)
		requireRefusal(t, file, err, path, Refusal{Kind: UnreadableConfigurations})
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Read error %v; want the underlying file-not-found error", err)
		}
		var pathError *os.PathError
		if !errors.As(err, &pathError) || pathError.Path != path {
			t.Fatalf("Read error %v; want the underlying path error for %s", err, path)
		}
	})
	t.Run("malformed", func(t *testing.T) {
		path := writeFixture(t, "configurations.json", `{"configurations": [}`)
		file, err := Read(path, workflowPath)
		requireRefusal(t, file, err, path, Refusal{Kind: MalformedConfigurations})
		var syntaxError *json.SyntaxError
		if !errors.As(err, &syntaxError) {
			t.Fatalf("Read error %v; want the underlying JSON syntax error", err)
		}
	})
	t.Run("unknown field", func(t *testing.T) {
		path := writeFixture(t, "configurations.json", `{"unknown": true}`)
		file, err := Read(path, workflowPath)
		requireRefusal(t, file, err, path, Refusal{Kind: MalformedConfigurations})
	})
}

func TestReadBoundsShardTimeoutFromWorkflow(t *testing.T) {
	for _, timeout := range []string{"1800", "60,300,900,1800"} {
		for _, minutes := range []int{60, 30} {
			t.Run(fmt.Sprintf("%s/%d-minutes", timeout, minutes), func(t *testing.T) {
				configurationsPath := writeConfigurationFixture(t, "shard", timeout)
				workflowPath := writeFixture(t, "workflow.yaml", fmt.Sprintf("jobs:\n  shard:\n    timeout-minutes: %d\n", minutes))
				file, err := Read(configurationsPath, workflowPath)
				if minutes == 60 {
					if err != nil || file == nil {
						t.Fatalf("Read: file %v, error %v; want a configuration under the workflow deadline", file, err)
					}
				} else {
					requireRefusal(t, file, err, configurationsPath, Refusal{
						Kind: TestTimeoutAtDeadline, Configuration: "test", Field: "flags",
						Value: "--test_timeout=" + timeout, DeadlineSeconds: 1800,
					})
				}
			})
		}
	}
}

func TestReadRefusesInvalidWorkflow(t *testing.T) {
	configurationsPath := writeConfigurationFixture(t, "shard", "1800")
	cases := []struct {
		name, workflow string
		want           Refusal
	}{
		{"empty", "", Refusal{Kind: InvalidShardJob, Field: "jobs.shard"}},
		{"malformed", "jobs: [\n", Refusal{Kind: MalformedWorkflow}},
		{"no jobs", "name: ci\n", Refusal{Kind: InvalidShardJob, Field: "jobs.shard"}},
		{"null jobs", "jobs: null\n", Refusal{Kind: InvalidShardJob, Field: "jobs.shard"}},
		{"scalar jobs", "jobs: ci\n", Refusal{Kind: MalformedWorkflow}},
		{"sequence jobs", "jobs: []\n", Refusal{Kind: MalformedWorkflow}},
		{"no shard", "jobs:\n  lint: {}\n", Refusal{Kind: InvalidShardJob, Field: "jobs.shard"}},
		{"null shard", "jobs:\n  shard: null\n", Refusal{Kind: InvalidShardJob, Field: "jobs.shard", Value: "null"}},
		{"scalar shard", "jobs:\n  shard: ci\n", Refusal{Kind: InvalidShardJob, Field: "jobs.shard", Value: "ci"}},
		{"sequence shard", "jobs:\n  shard: []\n", Refusal{Kind: InvalidShardJob, Field: "jobs.shard"}},
		{"no timeout", "jobs:\n  shard: {}\n", Refusal{Kind: InvalidShardTimeout, Field: "jobs.shard.timeout-minutes"}},
	}
	largeIntegerKind := InvalidShardTimeout
	if strconv.IntSize == 32 {
		largeIntegerKind = ShardTimeoutOverflow
	}
	for _, timeout := range []struct {
		raw, value string
		kind       RefusalKind
	}{
		{"", "", InvalidShardTimeout},
		{"null", "null", InvalidShardTimeout},
		{"~", "~", InvalidShardTimeout},
		{`""`, "", InvalidShardTimeout},
		{"60.5", "60.5", InvalidShardTimeout},
		{"30.0", "30.0", InvalidShardTimeout},
		{`"60"`, "60", InvalidShardTimeout},
		{"'60'", "60", InvalidShardTimeout},
		{"0", "0", InvalidShardTimeout},
		{"-5", "-5", InvalidShardTimeout},
		{"true", "true", InvalidShardTimeout},
		{"[]", "", InvalidShardTimeout},
		{"{}", "", InvalidShardTimeout},
		{"${{ inputs.timeout }}", "${{ inputs.timeout }}", InvalidShardTimeout},
		{"0x3c", "0x3c", InvalidShardTimeout},
		{"0o74", "0o74", InvalidShardTimeout},
		{"0b111100", "0b111100", InvalidShardTimeout},
		{"060", "060", InvalidShardTimeout},
		{"6_0", "6_0", InvalidShardTimeout},
		{`!!int "60"`, "60", InvalidShardTimeout},
		{strconv.Itoa(math.MaxInt/60 + 1), strconv.Itoa(math.MaxInt/60 + 1), ShardTimeoutOverflow},
		{strconv.Itoa(math.MaxInt) + "0", strconv.Itoa(math.MaxInt) + "0", largeIntegerKind},
	} {
		cases = append(cases, struct {
			name, workflow string
			want           Refusal
		}{
			"timeout=" + timeout.raw, "jobs:\n  shard:\n    timeout-minutes: " + timeout.raw + "\n",
			Refusal{Kind: timeout.kind, Field: "jobs.shard.timeout-minutes", Value: timeout.value},
		})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflowPath := writeFixture(t, "workflow.yaml", tc.workflow)
			file, err := Read(configurationsPath, workflowPath)
			requireRefusal(t, file, err, workflowPath, tc.want)
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		workflowPath := filepath.Join(t.TempDir(), "missing.yaml")
		file, err := Read(configurationsPath, workflowPath)
		requireRefusal(t, file, err, workflowPath, Refusal{Kind: UnreadableWorkflow})
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Read error %v; want the underlying file-not-found error", err)
		}
	})
}

func TestReadDoesNotBoundBrowserOrLintTimeout(t *testing.T) {
	for _, job := range []string{"browser", "lint"} {
		t.Run(job, func(t *testing.T) {
			configurationsPath := writeConfigurationFixture(t, job, "1800")
			workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 30\n")
			if _, err := Read(configurationsPath, workflowPath); err != nil {
				t.Fatalf("Read: %v; want the shard deadline to apply only to shard configurations", err)
			}
		})
	}
}

// declaredFieldsFixture is a configuration file whose every declared field stands where Read takes
// it: git_reads on a shard and a lint configuration, each restore on a shard configuration, each
// database skip report on a shard configuration of its own, full_runs_only on a set whose source
// job is no held-back suite, and dispatch_admission on a held-back suite's set.
func declaredFieldsFixture() File {
	configuration := func(name, job, from string) Configuration {
		return Configuration{Name: name, Architecture: "arm64", Job: job, Command: "test", Flags: []string{"--test_timeout=900"},
			PatternSets: []PatternSet{{From: from + "/unit", Patterns: []string{"//" + from + ":unit"}}}}
	}
	file := File{
		HeldBackSuites: map[string]string{"slow": "slow_lane"},
		Configurations: []Configuration{
			configuration("reads-git", "shard", "fast"),
			configuration("counts-broker", "shard", "slow"),
			configuration("counts-api", "shard", "slow-api"),
			configuration("lints", "lint", "lint"),
		},
	}
	file.Configurations[0].GitReads = []string{"stamp", "order"}
	file.Configurations[0].PatternSets[0].FullRunsOnly = true
	file.Configurations[0].Restores = []string{"airlock-fuzz"}
	file.Configurations[1].DatabaseSkips = BrokerSkips
	file.Configurations[1].Restores = []string{"airlock-fuzz"}
	file.Configurations[1].PatternSets[0].DispatchAdmission = true
	file.Configurations[2].DatabaseSkips = DispatchAPISkips
	file.Configurations[3].GitReads = []string{"order"}
	return file
}

// TestReadTakesEachDeclaredField: Read takes each declared field where it stands in the fixture,
// and gives it back as written.
func TestReadTakesEachDeclaredField(t *testing.T) {
	want := declaredFieldsFixture()
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	file, err := Read(writeFixture(t, "configurations.json", string(raw)), workflowPath)
	if err != nil {
		t.Fatalf("Read: %v; want each declared field taken", err)
	}
	if got, err := json.Marshal(file); err != nil || string(got) != string(raw) {
		t.Errorf("Read gave\n%s\nwant\n%s", got, raw)
	}
}

// TestQualityMarksPreserveIndependentPatternSets: Read takes a pattern set's quality mark, false
// where the file omits it or writes false, and the exported JSON holds the mark only where it is
// true. The mark changes nothing else: each set keeps its from, its other marks and its patterns,
// read left to right within the set, and the configuration keeps its flags, its query and its
// named labels, each the same as the unmarked file's. Each set is read alone, so the second set's
// subtraction of the first set's target leaves that target in the union.
func TestQualityMarksPreserveIndependentPatternSets(t *testing.T) {
	const wantExpression = `tests("//shared:check" + ((("//b/..." - "//b/slow/...") + "//b/slow:kept") - "//shared:check"))`
	wantNamedLabels := map[string]bool{"//shared:check": true, "//b/slow:kept": true}
	marks := map[string]string{"omitted": "", "false": `, "quality": false`, "true": `, "quality": true`}
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	// catalog is the file whose first and second sets carry the marks named. The second set adds
	// a tree, subtracts a subtree of it, adds back one target of that subtree, and subtracts the
	// first set's target.
	catalog := func(first, second string) string {
		return `{"configurations": [{
			"name": "checks", "architecture": "x86-64", "job": "shard", "command": "test",
			"startup_flags": ["--host_jvm_args=-Xmx2g"],
			"flags": ["--test_timeout=900", "--test_env=CI_BASE_SHA"],
			"pattern_sets": [
				{"from": "lint/quality", "patterns": ["//shared:check"], "dispatch_admission": true` + marks[first] + `},
				{"from": "lint/mixed", "patterns": ["//b/...", "-//b/slow/...", "//b/slow:kept", "-//shared:check"], "full_runs_only": true` + marks[second] + `}
			]
		}]}`
	}
	unmarked, err := Read(writeFixture(t, "unmarked.json", catalog("omitted", "omitted")), workflowPath)
	if err != nil {
		t.Fatalf("Read of the unmarked file: %v; want the file taken", err)
	}
	unmarkedExpression := unmarked.Configurations[0].Expression()
	if unmarkedExpression != wantExpression {
		t.Fatalf("the unmarked file's Expression() = %s; want %s", unmarkedExpression, wantExpression)
	}
	unmarkedNamedLabels := unmarked.Configurations[0].NamedLabels()
	for _, tc := range []struct{ first, second string }{
		{"omitted", "omitted"},
		{"false", "false"},
		{"true", "omitted"},
		{"false", "true"},
		{"true", "true"},
	} {
		t.Run(tc.first+"-"+tc.second, func(t *testing.T) {
			raw := catalog(tc.first, tc.second)
			wantConfiguration := Configuration{
				Name: "checks", Architecture: "x86-64", Job: "shard", Command: "test",
				StartupFlags: []string{"--host_jvm_args=-Xmx2g"},
				Flags:        []string{"--test_timeout=900", "--test_env=CI_BASE_SHA"},
				PatternSets: []PatternSet{
					{From: "lint/quality", Patterns: []string{"//shared:check"}, DispatchAdmission: true, Quality: tc.first == "true"},
					{From: "lint/mixed", Patterns: []string{"//b/...", "-//b/slow/...", "//b/slow:kept", "-//shared:check"}, FullRunsOnly: true, Quality: tc.second == "true"},
				},
			}
			wantFirst := map[string]any{"from": "lint/quality", "patterns": []any{"//shared:check"}, "dispatch_admission": true}
			wantSecond := map[string]any{"from": "lint/mixed", "patterns": []any{"//b/...", "-//b/slow/...", "//b/slow:kept", "-//shared:check"}, "full_runs_only": true}
			if tc.first == "true" {
				wantFirst["quality"] = true
			}
			if tc.second == "true" {
				wantSecond["quality"] = true
			}
			wantExport := map[string]any{"configurations": []any{map[string]any{
				"name": "checks", "architecture": "x86-64", "job": "shard", "command": "test",
				"startup_flags": []any{"--host_jvm_args=-Xmx2g"},
				"flags":         []any{"--test_timeout=900", "--test_env=CI_BASE_SHA"},
				"pattern_sets":  []any{wantFirst, wantSecond},
			}}}

			file, err := Read(writeFixture(t, "configurations.json", raw), workflowPath)
			if err != nil {
				t.Fatalf("Read: %v; want the file taken", err)
			}
			if file.About != "" || file.HeldBackSuites != nil || !reflect.DeepEqual(file.Configurations, []Configuration{wantConfiguration}) {
				t.Fatalf("Read gave %+v; want the one configuration %+v", *file, wantConfiguration)
			}
			expression := file.Configurations[0].Expression()
			if expression != wantExpression {
				t.Errorf("Expression() = %s; want %s", expression, wantExpression)
			}
			if expression != unmarkedExpression {
				t.Errorf("Expression() = %s; the unmarked file's is %s, and a mark changes no query", expression, unmarkedExpression)
			}
			if got := file.Configurations[0].NamedLabels(); !reflect.DeepEqual(got, wantNamedLabels) || !reflect.DeepEqual(got, unmarkedNamedLabels) {
				t.Errorf("NamedLabels() = %v; want %v, the unmarked file's %v", got, wantNamedLabels, unmarkedNamedLabels)
			}

			exported, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			var gotExport any
			if err := json.Unmarshal(exported, &gotExport); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotExport, wantExport) {
				t.Errorf("exported\n%s\nwant %v", exported, wantExport)
			}
			// A reader of the exported file takes the same sets and the same query.
			again, err := Read(writeFixture(t, "exported.json", string(exported)), workflowPath)
			if err != nil {
				t.Fatalf("Read of the export: %v; want the file taken", err)
			}
			if !reflect.DeepEqual(again.Configurations, []Configuration{wantConfiguration}) || again.Configurations[0].Expression() != wantExpression {
				t.Errorf("Read of the export gave %+v; want %+v, whose query is %s", again.Configurations, wantConfiguration, wantExpression)
			}
		})
	}
}

// TestReadRefusesADeclaredFieldItCannotHonour: a git read, a restore or a database skip report that
// is none of the reader's, a git read or a restore named twice, the git read stamp without order,
// a restore or database_skips on a browser or lint configuration, database_skips on two
// configurations of one report, and full_runs_only on a held-back suite's set are refused, each
// with its reason, where the fixture otherwise reads.
func TestReadRefusesADeclaredFieldItCannotHonour(t *testing.T) {
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	for _, tc := range []struct {
		name   string
		change func(*File)
		want   Refusal
	}{
		{"an unknown git read", func(f *File) { f.Configurations[0].GitReads = []string{"order", "tags"} },
			Refusal{Kind: InvalidGitRead, Configuration: "reads-git", Field: "git_reads", Value: "tags"}},
		{"a repeated git read", func(f *File) { f.Configurations[3].GitReads = []string{"order", "stamp", "order"} },
			Refusal{Kind: DuplicateGitRead, Configuration: "lints", Field: "git_reads", Value: "order"}},
		{"the git read stamp without order", func(f *File) { f.Configurations[0].GitReads = []string{"stamp"} },
			Refusal{Kind: StampWithoutOrder, Configuration: "reads-git", Field: "git_reads", Value: "stamp"}},
		{"an unknown restore", func(f *File) { f.Configurations[0].Restores = []string{"airlock-fuzz", "go-modules"} },
			Refusal{Kind: InvalidRestore, Configuration: "reads-git", Field: "restores", Value: "go-modules"}},
		{"a repeated restore", func(f *File) { f.Configurations[0].Restores = []string{"airlock-fuzz", "airlock-fuzz"} },
			Refusal{Kind: DuplicateRestore, Configuration: "reads-git", Field: "restores", Value: "airlock-fuzz"}},
		{"the airlock-fuzz restore of a lint configuration", func(f *File) { f.Configurations[3].Restores = []string{"airlock-fuzz"} },
			Refusal{Kind: RestoreOutsideShard, Configuration: "lints", Field: "restores", Value: "airlock-fuzz"}},
		{"the airlock-fuzz restore of a browser configuration", func(f *File) {
			c := &f.Configurations[1]
			c.Job, c.BrowserJob = "browser", "alone"
		}, Refusal{Kind: RestoreOutsideShard, Configuration: "counts-broker", Field: "restores", Value: "airlock-fuzz"}},
		{"an unknown database skip report", func(f *File) { f.Configurations[1].DatabaseSkips = "envoy-go" },
			Refusal{Kind: InvalidDatabaseSkips, Configuration: "counts-broker", Field: "database_skips", Value: "envoy-go"}},
		{"a database skip report of a lint configuration", func(f *File) {
			f.Configurations[2].DatabaseSkips = ""
			f.Configurations[3].DatabaseSkips = DispatchAPISkips
		}, Refusal{Kind: DatabaseSkipsOutsideShard, Configuration: "lints", Field: "database_skips", Value: DispatchAPISkips}},
		{"a database skip report of a browser configuration", func(f *File) {
			c := &f.Configurations[2]
			c.Job, c.BrowserJob = "browser", "alone"
		}, Refusal{Kind: DatabaseSkipsOutsideShard, Configuration: "counts-api", Field: "database_skips", Value: DispatchAPISkips}},
		{"a database skip report of two configurations", func(f *File) { f.Configurations[0].DatabaseSkips = DispatchAPISkips },
			Refusal{Kind: DuplicateDatabaseSkips, Configuration: "counts-api", Field: "database_skips", Value: DispatchAPISkips}},
		{"full_runs_only on a held-back suite's set", func(f *File) { f.Configurations[1].PatternSets[0].FullRunsOnly = true },
			Refusal{Kind: HeldBackFullRunsOnly, Configuration: "counts-broker", Field: "pattern_sets.full_runs_only", Value: "true", PatternSet: "slow/unit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := declaredFieldsFixture()
			tc.change(&file)
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			configurationsPath := writeFixture(t, "configurations.json", string(raw))
			got, err := Read(configurationsPath, workflowPath)
			requireRefusal(t, got, err, configurationsPath, tc.want)
		})
	}
}

func TestReadRefusesInvalidConfigurationFields(t *testing.T) {
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	for _, tc := range []struct {
		name   string
		change func(*File)
		want   Refusal
	}{
		{"no configurations", func(f *File) { f.Configurations = nil },
			Refusal{Kind: NoConfigurations, Field: "configurations"}},
		{"invalid held-back suite", func(f *File) { f.HeldBackSuites = map[string]string{"slow_suite": "slow_lane"} },
			Refusal{Kind: InvalidHeldBackSuite, Field: "held_back_suites", Value: "slow_suite"}},
		{"invalid lane", func(f *File) { f.HeldBackSuites["slow"] = "9lane" },
			Refusal{Kind: InvalidLane, Field: "held_back_suites", Value: "9lane"}},
		{"duplicate configuration", func(f *File) { f.Configurations = append(f.Configurations, f.Configurations[0]) },
			Refusal{Kind: DuplicateConfiguration, Configuration: "reads-git", Field: "name", Value: "reads-git"}},
		{"invalid name", func(f *File) { f.Configurations[0].Name = "bad_name" },
			Refusal{Kind: InvalidName, Configuration: "bad_name", Field: "name", Value: "bad_name"}},
		{"invalid architecture", func(f *File) { f.Configurations[0].Architecture = "riscv64" },
			Refusal{Kind: InvalidArchitecture, Configuration: "reads-git", Field: "architecture", Value: "riscv64"}},
		{"invalid job", func(f *File) { f.Configurations[0].Job = "other" },
			Refusal{Kind: InvalidJob, Configuration: "reads-git", Field: "job", Value: "other"}},
		{"invalid browser job", func(f *File) { f.Configurations[0].Job, f.Configurations[0].BrowserJob = "browser", "other" },
			Refusal{Kind: InvalidBrowserJob, Configuration: "reads-git", Field: "browser_job", Value: "other"}},
		{"unexpected browser job", func(f *File) { f.Configurations[0].BrowserJob = "alone" },
			Refusal{Kind: UnexpectedBrowserJob, Configuration: "reads-git", Field: "browser_job", Value: "alone"}},
		{"invalid command", func(f *File) { f.Configurations[0].Command = "query" },
			Refusal{Kind: InvalidCommand, Configuration: "reads-git", Field: "command", Value: "query"}},
		{"invalid tag", func(f *File) { f.Configurations[0].Tag = "other" },
			Refusal{Kind: InvalidTag, Configuration: "reads-git", Field: "tag", Value: "other"}},
		{"tag on build", func(f *File) { f.Configurations[0].Command, f.Configurations[0].Tag = "build", "memory" },
			Refusal{Kind: TagWithoutTest, Configuration: "reads-git", Field: "tag", Value: "memory"}},
		{"tag with test filter", func(f *File) {
			f.Configurations[0].Tag = "memory"
			f.Configurations[0].Flags = append(f.Configurations[0].Flags, "--test_filter=Test")
		}, Refusal{Kind: TagWithTestFilter, Configuration: "reads-git", Field: "flags", Value: "--test_filter=Test"}},
		{"startup workflow expression", func(f *File) { f.Configurations[0].StartupFlags = []string{"--host_jvm_args=${{ inputs.jvm }}"} },
			Refusal{Kind: WorkflowExpression, Configuration: "reads-git", Field: "startup_flags", Value: "--host_jvm_args=${{ inputs.jvm }}"}},
		{"flag workflow expression", func(f *File) { f.Configurations[0].Flags = []string{"--test_timeout=${{ inputs.timeout }}"} },
			Refusal{Kind: WorkflowExpression, Configuration: "reads-git", Field: "flags", Value: "--test_timeout=${{ inputs.timeout }}"}},
		{"wrapper workflow expression", func(f *File) { f.Configurations[0].RunUnder = "${{ inputs.wrapper }}" },
			Refusal{Kind: WorkflowExpression, Configuration: "reads-git", Field: "run_under", Value: "${{ inputs.wrapper }}"}},
		{"non-integer test timeout", func(f *File) { f.Configurations[0].Flags = []string{"--test_timeout=1m"} },
			Refusal{Kind: InvalidTestTimeout, Configuration: "reads-git", Field: "flags", Value: "--test_timeout=1m", DeadlineSeconds: 3600}},
		{"missing test timeout", func(f *File) { f.Configurations[0].Flags = nil },
			Refusal{Kind: MissingTestTimeout, Configuration: "reads-git", Field: "flags", DeadlineSeconds: 3600}},
		{"no targets", func(f *File) { f.Configurations[0].PatternSets = nil },
			Refusal{Kind: NoTargets, Configuration: "reads-git", Field: "pattern_sets"}},
		{"missing pattern source", func(f *File) { f.Configurations[0].PatternSets[0].From = "" },
			Refusal{Kind: MissingPatternSource, Configuration: "reads-git", Field: "pattern_sets.from"}},
		{"no patterns", func(f *File) { f.Configurations[0].PatternSets[0].Patterns = nil },
			Refusal{Kind: NoPatterns, Configuration: "reads-git", Field: "pattern_sets.patterns", PatternSet: "fast/unit"}},
		{"empty pattern", func(f *File) { f.Configurations[0].PatternSets[0].Patterns = []string{""} },
			Refusal{Kind: EmptyPattern, Configuration: "reads-git", Field: "pattern_sets.patterns", PatternSet: "fast/unit"}},
		{"bare subtraction", func(f *File) { f.Configurations[0].PatternSets[0].Patterns = []string{"-"} },
			Refusal{Kind: EmptyPattern, Configuration: "reads-git", Field: "pattern_sets.patterns", Value: "-", PatternSet: "fast/unit"}},
		{"leading subtraction", func(f *File) { f.Configurations[0].PatternSets[0].Patterns = []string{"-//fast:unit"} },
			Refusal{Kind: LeadingSubtraction, Configuration: "reads-git", Field: "pattern_sets.patterns", Value: "-//fast:unit", PatternSet: "fast/unit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := declaredFieldsFixture()
			tc.change(&file)
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			path := writeFixture(t, "configurations.json", string(raw))
			got, err := Read(path, workflowPath)
			requireRefusal(t, got, err, path, tc.want)
		})
	}
}

func TestReadBuildTargetTags(t *testing.T) {
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	for _, tc := range []struct {
		name, command, tag string
		want               *Refusal
	}{
		{"build set", "build", "release-cross-build", nil},
		{"test set", "test", "release-cross-build",
			&Refusal{Kind: TargetTagWithoutBuild, Configuration: "reads-git", Field: "pattern_sets.target_tag", Value: "release-cross-build", PatternSet: "fast/unit"}},
		{"invalid tag", "build", "release.*",
			&Refusal{Kind: InvalidTargetTag, Configuration: "reads-git", Field: "pattern_sets.target_tag", Value: "release.*", PatternSet: "fast/unit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := declaredFieldsFixture()
			file.Configurations[0].Command = tc.command
			file.Configurations[0].PatternSets[0].TargetTag = tc.tag
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			configurationsPath := writeFixture(t, "configurations.json", string(raw))
			got, err := Read(configurationsPath, workflowPath)
			if tc.want != nil {
				requireRefusal(t, got, err, configurationsPath, *tc.want)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Configurations[0].PatternSets[0].TargetTag != tc.tag {
				t.Fatalf("Read lost target_tag %q", tc.tag)
			}
		})
	}
}

func TestExpressionMatchesExactBuildTargetTag(t *testing.T) {
	configuration := Configuration{
		Command: "build",
		PatternSets: []PatternSet{{
			Patterns:  []string{"//packages/daemon/cmd/legion:all"},
			TargetTag: "release-cross-build",
		}},
	}
	expression := configuration.Expression()
	filter, ok := strings.CutPrefix(expression, `attr(tags, "`)
	if !ok {
		t.Fatalf("Expression() = %s; want a tags attribute filter", expression)
	}
	pattern, target, ok := strings.Cut(filter, `", `)
	if !ok || target != `"//packages/daemon/cmd/legion:all")` {
		t.Fatalf("Expression() = %s; want a tag pattern filtering the requested target", expression)
	}
	matcher, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("Expression() tag pattern %q: %v", pattern, err)
	}
	for _, tc := range []struct {
		tags string
		want bool
	}{
		{"[release-cross-build]", true},
		{"[manual, release-cross-build]", true},
		{"[release-cross-build, manual]", true},
		{"[a, release-cross-build, b]", true},
		{"[]", false},
		{"[manual]", false},
		{"[release-cross-build-extra]", false},
		{"[extra-release-cross-build]", false},
		{"[release-cross-build_extra]", false},
		{"[extra_release-cross-build]", false},
		{"[release-cross-build.v2]", false},
		{"[v2.release-cross-build]", false},
		{"[release-cross-build:1]", false},
		{"[foo/release-cross-build]", false},
	} {
		t.Run(tc.tags, func(t *testing.T) {
			if got := matcher.MatchString(tc.tags); got != tc.want {
				t.Errorf("Expression() tag pattern %q matches %q = %v; want %v", pattern, tc.tags, got, tc.want)
			}
		})
	}
}

func TestReadDedicatedShardEntries(t *testing.T) {
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	for _, tc := range []struct {
		name, job, entry, otherArchitecture string
		want                                *Refusal
	}{
		{"numbered placement", "shard", "", "", nil},
		{"dedicated placement", "shard", "arm64-release-builds", "", nil},
		{"same architecture sharing", "shard", "arm64-release-builds", "arm64", nil},
		{"different architecture sharing", "shard", "release-builds", "x86-64",
			&Refusal{Kind: ConflictingArchitecture, Configuration: "other-builds", Field: "architecture", Value: "x86-64"}},
		{"browser job", "browser", "release-builds", "",
			&Refusal{Kind: UnexpectedEntry, Configuration: "release-builds", Field: "entry", Value: "release-builds"}},
		{"lint job", "lint", "release-builds", "",
			&Refusal{Kind: UnexpectedEntry, Configuration: "release-builds", Field: "entry", Value: "release-builds"}},
		{"arm64 numbered collision", "shard", "arm64-1", "",
			&Refusal{Kind: NumberedEntry, Configuration: "release-builds", Field: "entry", Value: "arm64-1"}},
		{"x86 numbered collision", "shard", "x86-64-12", "",
			&Refusal{Kind: NumberedEntry, Configuration: "release-builds", Field: "entry", Value: "x86-64-12"}},
		{"leading zero numbered collision", "shard", "arm64-01", "",
			&Refusal{Kind: NumberedEntry, Configuration: "release-builds", Field: "entry", Value: "arm64-01"}},
		{"invalid token", "shard", "release_builds", "",
			&Refusal{Kind: InvalidEntry, Configuration: "release-builds", Field: "entry", Value: "release_builds"}},
		{"invalid path", "shard", "../release-builds", "",
			&Refusal{Kind: InvalidEntry, Configuration: "release-builds", Field: "entry", Value: "../release-builds"}},
		{"leading dash", "shard", "-release-builds", "",
			&Refusal{Kind: InvalidEntry, Configuration: "release-builds", Field: "entry", Value: "-release-builds"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Configuration{
				Name: "release-builds", Architecture: "arm64", Job: tc.job, Entry: tc.entry,
				Command: "build", Flags: []string{"--test_timeout=900"},
				PatternSets: []PatternSet{{From: "release/builds", Patterns: []string{"//release:all"}}},
			}
			if c.Job == "browser" {
				c.BrowserJob = "alone"
			}
			file := File{Configurations: []Configuration{c}}
			if tc.otherArchitecture != "" {
				c.Name, c.Architecture = "other-builds", tc.otherArchitecture
				file.Configurations = append(file.Configurations, c)
			}
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			configurationsPath := writeFixture(t, "configurations.json", string(raw))
			got, err := Read(configurationsPath, workflowPath)
			if tc.want != nil {
				requireRefusal(t, got, err, configurationsPath, *tc.want)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range got.Configurations {
				if c.Entry != tc.entry {
					t.Errorf("Read entry = %q; want %q", c.Entry, tc.entry)
				}
			}
		})
	}
}
