package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

func capturedStream(t *testing.T, shape string) *bep.Stream {
	t.Helper()
	s, err := bep.ReadFile(capturedFile(shape, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// streamOf reads build events written here, one JSON event a line.
func streamOf(t *testing.T, events ...string) *bep.Stream {
	t.Helper()
	s, err := bep.Read(strings.NewReader(strings.Join(events, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The events of a build that failed to build a target, as Bazel writes them: the target's own
// action failed, so it completed with no success, and the command ended BUILD_FAILURE.
var buildFailure = []string{
	`{"id":{"started":{}},"started":{"uuid":"u","command":"test"}}`,
	`{"id":{"targetCompleted":{"label":"//:fail_test","configuration":{"id":"c"}}},"completed":{}}`,
	`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`,
}

// noGraph is a query that must not run.
func noGraph(t *testing.T) func([]string) (*Graph, error) {
	return func(labels []string) (*Graph, error) {
		t.Errorf("the graph of %v was queried for a leg with no failed target", labels)
		return nil, errors.New("no query")
	}
}

func capturedQuery(t *testing.T, want ...string) func([]string) (*Graph, error) {
	return func(labels []string) (*Graph, error) {
		if !slices.Equal(labels, want) {
			t.Errorf("the graph is queried for %v, want %v", labels, want)
		}
		return capturedGraph(t), nil
	}
}

// A test that failed is written with the files it reads, from the captured query's walk (its BUILD
// file and its script), beside the rule of the global files and the workspace's packages.
func TestFailedInputsWritesTheCapturedFailedTest(t *testing.T) {
	workspace := workspaceOf(t, "BUILD.bazel", "fail_test.sh")
	o := jobOptions(t, workspace, "", testGroup{configuration: "failed", events: capturedFile("failure", "bep.json")})
	groups, err := planGroups(o.plan, o.job, o.entry)
	if err != nil {
		t.Fatal(err)
	}
	got := jobFailedTargets(workspace, o.keep, groups, nil, func(_ []string, labels []string) (*Graph, error) {
		return capturedQuery(t, "//:fail_test")(labels)
	})
	want := failedTargetsFile{
		Version: failedTargetsVersion, Complete: true,
		GlobalNames: globalNames, GlobalSuffixes: globalSuffixes, GlobalDirs: globalDirs, Packages: []string{""},
		Targets: []failedTarget{{Label: "//:fail_test", Status: "FAILED", Inputs: []string{"BUILD.bazel", "fail_test.sh"}}},
	}
	if g, w := mustJSON(t, got), mustJSON(t, want); g != w {
		t.Errorf("wrote\n%s\nwant\n%s", g, w)
	}
}

// Each failed target also reads the files of the job's steps target, the actions and scripts that
// run it, so a change to them reaches the target. A steps target the graph does not hold leaves
// those files unknown: the leg is not complete, and the target keeps its own inputs.
func TestFailedInputsAddsTheJobsStepFiles(t *testing.T) {
	got, reason := failedTargets(capturedStream(t, "failure"), []string{"//:pass_test"}, capturedQuery(t, "//:fail_test", "//:pass_test"))
	if reason != "" || len(got) != 1 || !slices.Equal(got[0].Inputs, []string{"BUILD.bazel", "fail_test.sh", "pass_test.sh"}) {
		t.Errorf("got %+v (%s), want //:fail_test of a complete leg reading its own files and //:pass_test's", got, reason)
	}
	unknown, reason := failedTargets(capturedStream(t, "failure"), []string{"//.github/ci/jobs:absent_steps"}, capturedQuery(t, "//:fail_test", "//.github/ci/jobs:absent_steps"))
	if !strings.Contains(reason, "//.github/ci/jobs:absent_steps") || len(unknown) != 1 {
		t.Errorf("got %+v (%s), want an incomplete leg naming the steps target the graph does not hold", unknown, reason)
	}
}

// A target the job names in Bazel's short form, //a/b for //a/b:b, as the step names
// //tools/bazelci/cmd/bazel-shards, is the rule the graph holds under its whole label.
func TestFailedInputsReadsAShortLabel(t *testing.T) {
	graph, err := ReadGraph(strings.NewReader(strings.Join([]string{
		`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:8","ruleInput":["//:fail_test.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`,
		`{"type":"RULE","rule":{"name":"//a/b:b","ruleClass":"filegroup","location":"/ws/a/b/BUILD.bazel:1:10","ruleInput":["//a/b:main.go"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//a/b:main.go"}}`,
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	got, reason := failedTargets(capturedStream(t, "failure"), []string{"//a/b"}, func([]string) (*Graph, error) { return graph, nil })
	if reason != "" || len(got) != 1 || !slices.Equal(got[0].Inputs, []string{"BUILD.bazel", "a/b/BUILD.bazel", "a/b/main.go", "fail_test.sh"}) {
		t.Errorf("got %+v (%s), want //:fail_test of a complete leg reading its own files and //a/b:b's", got, reason)
	}
}

// A test past its timeout failed; a test that passed on a second try did not; a build that passed
// failed nothing, and asks for no graph.
func TestFailedInputsReadsEachTestStatus(t *testing.T) {
	timeout, reason := failedTargets(capturedStream(t, "timeout"), nil, capturedQuery(t, "//:timeout_test"))
	if reason != "" || len(timeout) != 1 || timeout[0].Status != "TIMEOUT" || timeout[0].Label != "//:timeout_test" {
		t.Errorf("timeout: %+v (%s), want //:timeout_test TIMEOUT of a complete leg", timeout, reason)
	}
	for _, shape := range []string{"flaky", "cold"} {
		got, reason := failedTargets(capturedStream(t, shape), nil, noGraph(t))
		if reason != "" || len(got) != 0 {
			t.Errorf("%s: %+v (%s), want a complete leg with no failed target", shape, got, reason)
		}
	}
}

// A build failure stops the command, so the targets after it have no result: the failed target
// is written, and the leg is not complete. So are a stream that ends before BuildFinished, a test
// with no result, and a target aborted for any reason but SKIPPED.
func TestFailedInputsTellsALegThatDidNotRunEveryTarget(t *testing.T) {
	built, reason := failedTargets(streamOf(t, buildFailure...), nil, capturedQuery(t, "//:fail_test"))
	if !strings.Contains(reason, "BUILD_FAILURE") || len(built) != 1 || built[0].Status != "FAILED_TO_BUILD" {
		t.Errorf("build failure: %+v (%s), want //:fail_test FAILED_TO_BUILD of a leg that is not complete", built, reason)
	}
	for name, events := range map[string][]string{
		"no BuildFinished": buildFailure[:2],
		"a test with no result": {
			`{"id":{"testSummary":{"label":"//:pass_test","configuration":{"id":"c"}}},"testSummary":{"overallStatus":"NO_STATUS"}}`,
			`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`,
		},
		"an aborted target": {
			`{"id":{"targetCompleted":{"label":"//:pass_test","configuration":{"id":"c"}}},"aborted":{"reason":"NO_BUILD"}}`,
			`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`,
		},
		"another exit": {
			`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"INTERRUPTED","code":8}}}`,
		},
		"tests failed and none is named": {
			`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`,
		},
	} {
		got, reason := failedTargets(streamOf(t, events...), nil, capturedQuery(t, "//:fail_test"))
		if reason == "" {
			t.Errorf("%s: %+v, want a leg that is not complete, with its reason", name, got)
		}
	}
	skipped, reason := failedTargets(streamOf(t,
		`{"id":{"started":{}},"started":{"command":"test"}}`,
		`{"id":{"targetConfigured":{"label":"//:pass_test"}},"configured":{"targetKind":"sh_test rule","testSize":"MEDIUM"}}`,
		`{"id":{"targetCompleted":{"label":"//:pass_test","configuration":{"id":"c"}}},"aborted":{"reason":"SKIPPED"}}`,
		`{"id":{"buildFinished":{}},"lastMessage":true,"finished":{"overallSuccess":true,"exitCode":{"name":"SUCCESS"}}}`,
	), nil, noGraph(t))
	if reason != "" {
		t.Errorf("a target skipped as incompatible: %+v (%s), want a complete leg", skipped, reason)
	}
}

// A query that fails, or a graph that holds no failed target, leaves the target's inputs unread:
// the leg is not complete, so the reader lands nothing on it.
func TestFailedInputsTellsInputsItCouldNotRead(t *testing.T) {
	failed, reason := failedTargets(capturedStream(t, "failure"), nil, func([]string) (*Graph, error) { return nil, errors.New("exit status 7") })
	if !strings.Contains(reason, "exit status 7") || len(failed) != 1 || len(failed[0].Inputs) != 0 {
		t.Errorf("a failed query: %+v (%s), want //:fail_test with no inputs, of a leg that is not complete", failed, reason)
	}
	empty, err := ReadGraph(strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	missing, reason := failedTargets(capturedStream(t, "failure"), nil, func([]string) (*Graph, error) { return empty, nil })
	if !strings.Contains(reason, "//:fail_test") {
		t.Errorf("a graph without the target: %+v (%s), want a leg that is not complete, naming //:fail_test", missing, reason)
	}
}

// The packages are the directories that hold a BUILD or BUILD.bazel file, but each package the
// leg's command deleted (its canonical --deleted_packages), whose files are plain files of the
// package above it, and directories Bazel never reads (version control, node_modules).
func TestFailedInputsListsTheWorkspacesPackages(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"BUILD.bazel", "a/BUILD", "a/b/c/BUILD.bazel", "a/del/BUILD.bazel", "a/del/x.txt", "d/notes.md", ".git/BUILD", "web/node_modules/p/BUILD"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, f), "")
	}
	events := filepath.Join(root, "bep.json")
	writeFile(t, events, `{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"combinedForm":"--deleted_packages=a/del,elsewhere","optionName":"deleted_packages","optionValue":"a/del,elsewhere"}]}}]}}`+"\n")
	metadata, err := readEventMetadata(events)
	if err != nil || metadata.optionsErr != nil {
		t.Fatalf("metadata: %v; canonical options: %v", err, metadata.optionsErr)
	}
	deleted := metadata.deleted
	if !slices.Equal(deleted, []string{"a/del", "elsewhere"}) {
		t.Errorf("deleted packages %v, want a/del and elsewhere", deleted)
	}
	got, err := workspacePackages(root, deleted)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"", "a", "a/b/c"}; !slices.Equal(got, want) {
		t.Errorf("packages %q, want %q", got, want)
	}
	if metadata, err := readEventMetadata(capturedFile("failure", "bep.json")); err != nil || metadata.optionsErr != nil || len(metadata.deleted) != 0 {
		t.Errorf("the captured failure's metadata %+v (%v), want no deleted packages", metadata, err)
	}
}

// testGroup is one configuration group of a plan entry, and the build events bazel-shards run kept
// for it: the path of a recorded bep.json, or "" for none.
type testGroup struct {
	configuration string
	startup       []string
	runUnder      string
	events        string
}

// jobOptions writes a shard plan whose shard entry "1" holds the groups, keeps each group's build
// events where bazel-shards run keeps them (<keep>/<configuration>-0000/bep.json), and returns the
// options that read them.
func jobOptions(t *testing.T, workspace, bazel string, groups ...testGroup) failedOptions {
	t.Helper()
	work := t.TempDir()
	keep := filepath.Join(work, "kept")
	type group struct {
		Configuration string   `json:"configuration"`
		Command       string   `json:"command"`
		StartupFlags  []string `json:"startup_flags"`
		RunUnder      string   `json:"run_under,omitempty"`
		LabelsFile    string   `json:"labels_file"`
	}
	var planned []group
	for _, g := range groups {
		planned = append(planned, group{Configuration: g.configuration, Command: "test", StartupFlags: nonNilFlags(g.startup), RunUnder: g.runUnder, LabelsFile: g.configuration + ".labels"})
		if g.events == "" {
			continue
		}
		data, err := os.ReadFile(g.events)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(keep, g.configuration+"-0000")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "bep.json"), string(data))
		result := bep.GroupResult{BundleOK: true}
		if stream, err := bep.ReadFile(g.events); err == nil && stream.Finished != nil {
			result.ExitCode = int(stream.Finished.ExitCode)
		}
		if err := bep.WriteGroupResult(dir, result); err != nil {
			t.Fatal(err)
		}
	}
	plan := map[string]any{
		"head": "0000000000000000000000000000000000000000", "ci_base_sha": "", "registry_mode": "head", "query_seconds": 0,
		"shard":   []any{map[string]any{"entry": "1", "architecture": "x86-64", "runs_on": "ubuntu-24.04", "groups": planned}},
		"browser": []any{}, "lint": []any{},
	}
	planPath := filepath.Join(work, "shard-plan.json")
	writeFile(t, planPath, mustJSON(t, plan))
	return failedOptions{plan: planPath, job: "shard", entry: "1", keep: keep, out: filepath.Join(work, "out", "failed-targets.json"), workspace: workspace, bazel: bazel}
}

func nonNilFlags(flags []string) []string {
	if flags == nil {
		return []string{}
	}
	return flags
}

// readWritten reads the file the command wrote.
func readWritten(t *testing.T, o failedOptions) (failedTargetsFile, []byte) {
	t.Helper()
	data, err := os.ReadFile(o.out)
	if err != nil {
		t.Fatal(err)
	}
	var got failedTargetsFile
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got, data
}

// workspaceOf writes a workspace that holds files, each empty.
func workspaceOf(t *testing.T, files ...string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "workspace")
	for _, f := range files {
		path := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, "")
	}
	return root
}

// The command reads the shard plan's entry, and the build events bazel-shards run kept for each of
// its configuration groups. For a group that failed it queries the graph of the failed targets and
// of the targets every failed target also reads (the job's runner; //:pass_test stands in for it
// here), with that group's own startup flags and the query flags it is given; a group that passed
// asks for no graph. Each failed target also reads its group's run_under wrapper. The file is what
// tools/bazelci/testdata/bazel/failure/bep.json gives, byte for byte. Its JSON names are written
// out here, not read from failedTargetsFile's tags, since the merge bot's reader
// (mergebot.FailedTargetsFile) parses them: a renamed tag fails this test.
func TestFailedInputsCommandWritesTheFile(t *testing.T) {
	work := t.TempDir()
	dump, err := filepath.Abs(queryDump)
	if err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(work, "calls")
	bazel := filepath.Join(work, "bazel")
	// A stand-in for bazel: it appends the directory it ran in and its arguments, one call a
	// paragraph, and prints the captured query.
	writeFile(t, bazel, "#!/bin/sh\n{ printf '%s\\n' \"$PWD\" \"$@\"; echo; } >> '"+calls+"'\ncat '"+dump+"'\n")
	if err := os.Chmod(bazel, 0o755); err != nil {
		t.Fatal(err)
	}
	workspace := workspaceOf(t, "BUILD.bazel", "fail_test.sh", "pass_test.sh", "wrapper.py")
	o := jobOptions(t, workspace, bazel,
		testGroup{configuration: "x86-64-failing", startup: []string{"--host_jvm_args=-Xmx1g"}, runUnder: "wrapper.py", events: capturedFile("failure", "bep.json")},
		testGroup{configuration: "x86-64-passing", startup: []string{"--host_jvm_args=-Xmx2g"}, events: capturedFile("cold", "bep.json")})
	var stdout, stderr bytes.Buffer
	status := execute(t.Context(), []string{"bazel-replay", "failed-inputs", "--plan", o.plan, "--job", "shard", "--entry", "1", "--keep", o.keep,
		"--out", o.out, "--workspace", workspace, "--bazel", bazel, "--query-flag=--lockfile_mode=error", "--also-reads=//:pass_test"}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("exit %d: %s%s", status, stdout.String(), stderr.String())
	}
	ran, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join([]string{workspace, "--host_jvm_args=-Xmx1g", "query", "--lockfile_mode=error", "--output=streamed_jsonproto", `deps(set("//:fail_test" "//:pass_test"))`}, "\n") + "\n\n"; string(ran) != want {
		t.Errorf("bazel ran as\n%s\nwant\n%s", ran, want)
	}
	_, written := readWritten(t, o)
	want := `{"version":1,"complete":true,"global_names":` + mustJSON(t, globalNames) + `,"global_suffixes":` + mustJSON(t, globalSuffixes) +
		`,"global_dirs":[".github/workflows"],"packages":[""],"targets":[{"label":"//:fail_test","status":"FAILED","inputs":["BUILD.bazel","fail_test.sh","pass_test.sh","wrapper.py"]}]}` + "\n"
	if string(written) != want {
		t.Errorf("wrote\n%s\nwant\n%s", written, want)
	}
	if !strings.Contains(stdout.String(), "1 failed target") {
		t.Errorf("printed %q, want the count of failed targets", stdout.String())
	}
}

// Every configuration group of the entry must have kept its build events, and all must delete the
// same packages: a group with none, or two that disagree, leave the file incomplete, since a group
// with no events may have failed a target no file names.
func TestFailedInputsReadsEveryGroupOfTheEntry(t *testing.T) {
	workspace := workspaceOf(t, "BUILD.bazel", "fail_test.sh")
	query := func([]string, []string) (*Graph, error) { return capturedGraph(t), nil }
	o := jobOptions(t, workspace, "",
		testGroup{configuration: "x86-64-failing", events: capturedFile("failure", "bep.json")},
		testGroup{configuration: "x86-64-lost"})
	groups, err := planGroups(o.plan, o.job, o.entry)
	if err != nil {
		t.Fatal(err)
	}
	got := jobFailedTargets(workspace, o.keep, groups, nil, query)
	if got.Complete || !strings.Contains(got.Reason, "x86-64-lost") || len(got.Targets) != 1 {
		t.Errorf("a group with no build events: %+v, want an incomplete file naming the group, with the other group's failed target", got)
	}
	data, err := os.ReadFile(capturedFile("cold", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	deleting := filepath.Join(t.TempDir(), "bep.json")
	edited := strings.Replace(string(data), `"commandLineLabel":"canonical","sections":[`,
		`"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":"a"}]}},`, 1)
	if edited == string(data) {
		t.Fatal("the recorded stream holds no canonical command line to delete a package in")
	}
	writeFile(t, deleting, edited)
	o = jobOptions(t, workspace, "",
		testGroup{configuration: "x86-64-failing", events: capturedFile("failure", "bep.json")},
		testGroup{configuration: "x86-64-deleting", events: deleting})
	if groups, err = planGroups(o.plan, o.job, o.entry); err != nil {
		t.Fatal(err)
	}
	got = jobFailedTargets(workspace, o.keep, groups, nil, query)
	if got.Complete || !strings.Contains(got.Reason, "delete different packages") {
		t.Errorf("groups that delete different packages: %+v, want an incomplete file saying so", got)
	}
	for _, tc := range []struct{ job, entry string }{{"shard", "9"}, {"deploy", "1"}} {
		if _, err := planGroups(o.plan, tc.job, tc.entry); err == nil {
			t.Errorf("the plan's %s entry %s read with no error", tc.job, tc.entry)
		}
	}
}

// symlinkWorkspace writes again the workspace of tools/bazelci/testdata/bazel/symlink (its
// command.txt): a test whose data is alias.txt, a symlink to backing/value.txt.
func symlinkWorkspace(t *testing.T) string {
	t.Helper()
	root := workspaceOf(t, "MODULE.bazel", ".bazelrc", "defs.bzl", "BUILD.bazel", "backing/value.txt")
	if err := os.Symlink("backing/value.txt", filepath.Join(root, "alias.txt")); err != nil {
		t.Fatal(err)
	}
	return root
}

// The auditor's case, captured with real Bazel 8.9.0 (tools/bazelci/testdata/bazel/symlink): a
// test reading alias.txt, a symlink to backing/value.txt, failed after only backing/value.txt
// changed. The graph names alias.txt alone, so the file must also name the file the symlink
// resolves to, or the change that broke the test reaches nothing.
func TestFailedInputsResolvesSymlinkedInputs(t *testing.T) {
	graph, err := ReadGraphFile(capturedFile("symlink", "deps.streamed_jsonproto"))
	if err != nil {
		t.Fatal(err)
	}
	query := func(_, labels []string) (*Graph, error) {
		if !slices.Equal(labels, []string{"//:symlink_test"}) {
			t.Errorf("the graph is queried for %v, want //:symlink_test", labels)
		}
		return graph, nil
	}
	run := func(workspace string) failedTargetsFile {
		o := jobOptions(t, workspace, "", testGroup{configuration: "x86-64-symlink", events: capturedFile("symlink", "bep.json")})
		groups, err := planGroups(o.plan, o.job, o.entry)
		if err != nil {
			t.Fatal(err)
		}
		return jobFailedTargets(workspace, o.keep, groups, nil, query)
	}
	got := run(symlinkWorkspace(t))
	if !got.Complete || len(got.Targets) != 1 || got.Targets[0].Label != "//:symlink_test" || got.Targets[0].Status != "FAILED" ||
		!slices.Equal(got.Targets[0].Inputs, []string{"BUILD.bazel", "alias.txt", "backing/value.txt"}) {
		t.Errorf("got %+v, want //:symlink_test FAILED of a complete file, reading alias.txt and the backing/value.txt it resolves to", got)
	}
	// A symlink that leaves the repository, one to an absolute path, and one that resolves to
	// nothing name no repository file a change could reach: the file is incomplete.
	for name, target := range map[string]string{"leaves the repository": "../outside.txt", "absolute": "/etc/hostname", "dangling": "backing/missing.txt"} {
		workspace := symlinkWorkspace(t)
		writeFile(t, filepath.Join(filepath.Dir(workspace), "outside.txt"), "")
		alias := filepath.Join(workspace, "alias.txt")
		if err := os.Remove(alias); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, alias); err != nil {
			t.Fatal(err)
		}
		if got := run(workspace); got.Complete || !strings.Contains(got.Reason, "alias.txt") {
			t.Errorf("%s: %+v, want an incomplete file naming alias.txt", name, got)
		}
	}
}

// The auditor's second case, captured with real Bazel 8.9.0 (tools/bazelci/testdata/bazel/symlink-dirs):
// a_test reads dir-a and b_test reads dir-b, both symlinks to the directory backing, and both
// failed after only backing/value.txt changed, each in a configuration group of its own. Each
// target must name backing/value.txt, though the second resolves to a directory the first already
// walked.
func TestFailedInputsResolvesADirectoryForEachTarget(t *testing.T) {
	root := workspaceOf(t, "MODULE.bazel", ".bazelrc", "defs.bzl", "BUILD.bazel", "backing/value.txt")
	for _, link := range []string{"dir-a", "dir-b"} {
		if err := os.Symlink("backing", filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	graph, err := ReadGraphFile(capturedFile("symlink-dirs", "deps.streamed_jsonproto"))
	if err != nil {
		t.Fatal(err)
	}
	o := jobOptions(t, root, "",
		testGroup{configuration: "x86-64-a", events: capturedFile("symlink-dirs", "a", "bep.json")},
		testGroup{configuration: "x86-64-b", events: capturedFile("symlink-dirs", "b", "bep.json")})
	groups, err := planGroups(o.plan, o.job, o.entry)
	if err != nil {
		t.Fatal(err)
	}
	got := jobFailedTargets(root, o.keep, groups, nil, func([]string, []string) (*Graph, error) { return graph, nil })
	want := map[string][]string{
		"//:a_test": {"BUILD.bazel", "backing/value.txt", "dir-a"},
		"//:b_test": {"BUILD.bazel", "backing/value.txt", "dir-b"},
	}
	if !got.Complete || len(got.Targets) != 2 {
		t.Fatalf("got %+v, want a complete file with //:a_test and //:b_test", got)
	}
	for _, target := range got.Targets {
		if !slices.Equal(target.Inputs, want[target.Label]) {
			t.Errorf("%s reads %q, want %q", target.Label, target.Inputs, want[target.Label])
		}
	}
}

// Each symlink an input path crosses is itself a file a change can reach, as is the file the path
// ends at; a directory input reads every file under it. A link cycle ends.
func TestFailedInputsResolvesEachLinkAndDirectory(t *testing.T) {
	root := workspaceOf(t, "backing/value.txt", "backing/deeper/more.txt")
	for link, target := range map[string]string{"linked": "backing", "chain.txt": "mid.txt", "mid.txt": "backing/value.txt", "backing/deeper/loop": ".."} {
		if err := os.Symlink(target, filepath.Join(root, filepath.FromSlash(link))); err != nil {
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
			t.Errorf("%s resolved to %q (%v), want %q", tc.input, got, err, tc.want)
		}
	}
}

// The build-event protocol posts every event it announces, as an aborted one where it did not
// happen. The auditor's synthetic stream announces //:unreported_test as a child of the pattern and
// never posts it, so a failure of that target could be missing from a file that says complete.
// Every recorded stream posts each event it announces.
func TestFailedInputsReconcilesAnnouncedEvents(t *testing.T) {
	data, err := os.ReadFile(capturedFile("failure", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.Contains(line, `"id":{"pattern"`) {
			line = strings.Replace(line, `"children":[`, `"children":[{"targetConfigured":{"label":"//:unreported_test"}},`, 1)
		}
		lines = append(lines, line)
	}
	announced := filepath.Join(t.TempDir(), "bep.json")
	writeFile(t, announced, strings.Join(lines, "\n")+"\n")
	if string(data) == strings.Join(lines, "\n")+"\n" {
		t.Fatal("the recorded stream holds no pattern event to add a child to")
	}
	workspace := workspaceOf(t, "BUILD.bazel", "fail_test.sh")
	o := jobOptions(t, workspace, "", testGroup{configuration: "x86-64-announced", events: announced})
	groups, err := planGroups(o.plan, o.job, o.entry)
	if err != nil {
		t.Fatal(err)
	}
	got := jobFailedTargets(workspace, o.keep, groups, nil, func([]string, []string) (*Graph, error) { return capturedGraph(t), nil })
	if got.Complete || !strings.Contains(got.Reason, "//:unreported_test") || len(got.Targets) != 1 {
		t.Errorf("an announced target never posted: %+v, want an incomplete file naming //:unreported_test beside //:fail_test", got)
	}
	shapes, err := filepath.Glob(filepath.Join(capturedFile(), "*", "bep.json"))
	nested, nerr := filepath.Glob(filepath.Join(capturedFile(), "*", "*", "bep.json"))
	if shapes = append(shapes, nested...); err != nil || nerr != nil || len(shapes) < 13 {
		t.Fatalf("recorded streams %v (%v, %v), want every shape", shapes, err, nerr)
	}
	for _, shape := range shapes {
		if metadata, err := readEventMetadata(shape); err != nil || len(metadata.unposted) != 0 {
			t.Errorf("%s: unposted events %v (%v), want none", shape, metadata.unposted, err)
		}
	}
}

// A finish event alone says nothing about results omitted from an unfinished stream. Each
// configured target and each test attempt must also have its own final result.
func TestFailedInputsRequiresEveryTargetsResult(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*bep.Stream)
	}{
		{"no last event", "last", func(s *bep.Stream) { s.LastMessage = false }},
		{"no start", "BuildStarted", func(s *bep.Stream) { s.Started = nil }},
		{"another command", "query", func(s *bep.Stream) { s.Started.Command = "query" }},
		{"missing completion", "did not complete", func(s *bep.Stream) {
			s.Configured = append(s.Configured, bep.Configured{Label: "//:other_test", TargetKind: "sh_test rule", TestSize: "MEDIUM"})
		}},
		{"missing test summary", "no test summary", func(s *bep.Stream) {
			s.Configured = append(s.Configured, bep.Configured{Label: "//:other_test", TargetKind: "sh_test rule", TestSize: "MEDIUM"})
			s.Completed = append(s.Completed, bep.Completed{Label: "//:other_test", Configuration: "other", Success: true})
		}},
		{"attempt without summary", "no test summary", func(s *bep.Stream) {
			s.TestResults = append(s.TestResults, bep.TestResult{ID: bep.ResultID{Label: "//:other_test", Configuration: "other"}, Status: "PASSED"})
		}},
		{"build failure beside failed test", "failed to build", func(s *bep.Stream) {
			s.Completed = append(s.Completed, bep.Completed{Label: "//:pass_test", Configuration: "other"})
		}},
		{"mismatched exit code", "exit code", func(s *bep.Stream) { s.Finished.ExitCode = 1 }},
		{"success with failed test", "SUCCESS", func(s *bep.Stream) {
			s.Finished.ExitName, s.Finished.ExitCode = "SUCCESS", 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := capturedStream(t, "failure")
			tc.change(s)
			got, reason := failedTargets(s, nil, func([]string) (*Graph, error) { return capturedGraph(t), nil })
			if !strings.Contains(reason, tc.reason) {
				t.Errorf("got %+v (%s), want an incomplete leg naming %q", got, reason, tc.reason)
			}
		})
	}
}

// These statuses keep a leg incomplete even beside a test with a known failure. The other
// failure must not mask a target that never ran.
func TestFailedInputsKeepsUnrunTestsIncomplete(t *testing.T) {
	for _, status := range []string{"NO_STATUS", "INCOMPLETE", "TOOL_HALTED_BEFORE_TESTING", "unknown"} {
		t.Run(status, func(t *testing.T) {
			s := capturedStream(t, "failure")
			s.TestSummaries = append(s.TestSummaries, bep.TestSummary{Label: "//:pass_test", Configuration: "other", OverallStatus: status})
			got, reason := failedTargets(s, nil, func([]string) (*Graph, error) { return capturedGraph(t), nil })
			if !strings.Contains(reason, status) {
				t.Errorf("got %+v (%s), want an incomplete leg naming %s", got, reason, status)
			}
		})
	}
}

// A remote or build failure remains a named result, so the reader can compare the target's
// inputs with the group even though no test process produced that result.
func TestFailedInputsNamesRemoteAndBuildFailures(t *testing.T) {
	for _, status := range []string{"REMOTE_FAILURE", "FAILED_TO_BUILD"} {
		t.Run(status, func(t *testing.T) {
			s := capturedStream(t, "failure")
			s.TestSummaries[0].OverallStatus = status
			if status == "FAILED_TO_BUILD" {
				s.Completed[0].Success = false
			}
			got, reason := failedTargets(s, nil, capturedQuery(t, "//:fail_test"))
			if reason != "" || len(got) != 1 || got[0].Status != status {
				t.Errorf("got %+v (%s), want a complete leg with the named %s failure", got, reason, status)
			}
		})
	}
}

// A query can print a whole graph and then fail, or print only part of its JSON. Neither graph
// is an input list that the cause reader can trust.
func TestFailedInputsDiscardsFailedQueryOutput(t *testing.T) {
	dump, err := filepath.Abs(queryDump)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, program string
	}{
		{"query fails after output", "#!/bin/sh\ncat \"$QUERY_DUMP\"\nexit 7\n"},
		{"query prints partial JSON", "#!/bin/sh\nprintf '{\"rule\":'\n"},
		{"query cannot start", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			t.Setenv("QUERY_DUMP", dump)
			bazel := filepath.Join(work, "bazel")
			if tc.program != "" {
				writeFile(t, bazel, tc.program)
				if err := os.Chmod(bazel, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			o := jobOptions(t, workspaceOf(t, "BUILD.bazel", "fail_test.sh"), bazel, testGroup{configuration: "x86-64-failing", events: capturedFile("failure", "bep.json")})
			var stdout, stderr bytes.Buffer
			if err := o.run(t.Context(), &stdout, &stderr); err != nil {
				t.Fatal(err)
			}
			got, data := readWritten(t, o)
			if got.Complete || !strings.Contains(got.Reason, "query") || len(got.Targets) != 1 || len(got.Targets[0].Inputs) != 0 {
				t.Errorf("got %s, want a failed query with no trusted inputs", data)
			}
		})
	}
}

// A missing or unreadable input writes an incomplete file rather than a clean empty result.
func TestFailedInputsWritesUnreadableInputs(t *testing.T) {
	for _, tc := range []struct {
		name, events, reason string
		missingWorkspace     bool
	}{
		{name: "missing BEP", reason: "build events"},
		{name: "malformed BEP", events: "{", reason: "build events"},
		{name: "canonical options cannot read", events: `{"id":{"structuredCommandLine":{}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":12}]}}]}}`, reason: "deleted packages"},
		{name: "no canonical options", events: `{"id":{"buildFinished":{}},"lastMessage":true,"finished":{"exitCode":{"name":"SUCCESS"}}}`, reason: "canonical"},
		{name: "workspace cannot read", missingWorkspace: true, reason: "workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			writeFile(t, filepath.Join(work, "BUILD.bazel"), "")
			events := ""
			if tc.events != "" {
				events = filepath.Join(work, "bep.json")
				writeFile(t, events, tc.events+"\n")
			}
			workspace := work
			if tc.missingWorkspace {
				workspace = filepath.Join(work, "missing")
				events = capturedFile("cold", "bep.json")
			}
			o := jobOptions(t, workspace, filepath.Join(work, "no-bazel"), testGroup{configuration: "x86-64-group", events: events})
			var stdout, stderr bytes.Buffer
			if err := o.run(t.Context(), &stdout, &stderr); err != nil {
				t.Fatal(err)
			}
			got, data := readWritten(t, o)
			if got.Complete || !strings.Contains(got.Reason, tc.reason) || len(got.Targets) != 0 || len(got.Packages) != 0 {
				t.Errorf("got %s, want an incomplete file naming %q and no targets or packages", data, tc.reason)
			}
		})
	}
}

// Both BUILD names declare one package, while a deleted parent does not delete a child package.
// A symlink to a BUILD file is readable, while directory symlinks are not followed.
func TestFailedInputsPackageBoundaries(t *testing.T) {
	root := t.TempDir()
	for _, file := range []string{"BUILD", "BUILD.bazel", "deleted/BUILD", "deleted/child/BUILD", "linked/source", "ignored/BUILD"} {
		path := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, "")
	}
	if err := os.Symlink("source", filepath.Join(root, "linked", "BUILD.bazel")); err != nil {
		t.Fatal(err)
	}
	got, err := workspacePackages(root, []string{"deleted"})
	if want := []string{"", "deleted/child", "ignored", "linked"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("packages %q (%v), want %q", got, err, want)
	}
	if err := os.Symlink(root, filepath.Join(root, "cycle")); err != nil {
		t.Fatal(err)
	}
	if withCycle, err := workspacePackages(root, []string{"deleted"}); err != nil || !slices.Equal(withCycle, got) {
		t.Errorf("packages %q (%v), want %q without following the directory symlink", withCycle, err, got)
	}
}

// Package identifiers for the main repository can name the root or have an explicit repository
// prefix. External packages do not remove a package of this workspace.
func TestFailedInputsReadsMainRepositoryDeletedPackages(t *testing.T) {
	work := t.TempDir()
	events := filepath.Join(work, "bep.json")
	writeFile(t, events, `{"id":{"structuredCommandLine":{}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":"//,@//a,@@//b,@other//c"},{"optionName":"deleted_packages","optionValue":"d"}]}}]}}`+"\n")
	metadata, err := readEventMetadata(events)
	if want := []string{"", "a", "b", "d"}; err != nil || metadata.optionsErr != nil || !slices.Equal(metadata.deleted, want) {
		t.Errorf("deleted packages %q (%v; %v), want %q", metadata.deleted, err, metadata.optionsErr, want)
	}
}

// Query words use a quote the label does not contain. Bazel's query lexer has no escapes, so a
// label with both quote characters is refused rather than interpreted as another expression.
func TestFailedInputsQuotesQueryLabels(t *testing.T) {
	for _, tc := range []struct {
		label, expression string
	}{
		{`//pkg:quote"test`, `deps(set('//pkg:quote"test'))`},
		{`//pkg:quote'test`, `deps(set("//pkg:quote'test"))`},
		{`//pkg:quote'"test`, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			work := t.TempDir()
			args := filepath.Join(work, "args")
			t.Setenv("QUERY_ARGS", args)
			bazel := filepath.Join(work, "bazel")
			writeFile(t, bazel, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$QUERY_ARGS\"\n")
			if err := os.Chmod(bazel, 0o755); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			_, err := queryGraph(t.Context(), bazel, nil, nil, work, []string{tc.label}, &stderr)
			if tc.expression == "" {
				if err == nil {
					t.Fatal("a label holding both quotes was not refused")
				}
				if _, err := os.Stat(args); !os.IsNotExist(err) {
					t.Errorf("the refused query ran: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(args)
			if err != nil {
				t.Fatal(err)
			}
			if want := "query\n--output=streamed_jsonproto\n" + tc.expression + "\n"; string(got) != want {
				t.Errorf("query arguments %q, want %q", got, want)
			}
		})
	}
}

// Aborts of pattern expansion are not TargetCompleted events and do not appear in Stream's
// Completed field. They still prevent a leg from claiming it ran every requested target.
func TestFailedInputsRejectsAbortedPatterns(t *testing.T) {
	data, err := os.ReadFile(capturedFile("failure", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	events := filepath.Join(work, "bep.json")
	data = append(data, []byte("\n"+`{"id":{"pattern":{"pattern":["//missing/..."]}},"aborted":{"reason":"LOADING_FAILURE"}}`+"\n")...)
	writeFile(t, events, string(data))
	metadata, err := readEventMetadata(events)
	if err != nil || metadata.optionsErr == nil || !strings.Contains(metadata.optionsErr.Error(), "LOADING_FAILURE") {
		t.Errorf("aborted pattern: %v; %v, want an options error naming LOADING_FAILURE", err, metadata.optionsErr)
	}
}

// A workspace given through a symlink still has packages. An ignored directory symlink is not
// walked, and a broken BUILD symlink cannot create a package boundary.
func TestFailedInputsReadsSymlinkedWorkspace(t *testing.T) {
	work := t.TempDir()
	root := filepath.Join(work, "workspace")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "BUILD.bazel"), "")
	link := filepath.Join(work, "workspace-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(work, filepath.Join(root, "node_modules")); err != nil {
		t.Fatal(err)
	}
	if got, err := workspacePackages(link, nil); err != nil || !slices.Equal(got, []string{""}) {
		t.Errorf("symlinked workspace packages %q (%v), want the root package", got, err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "BUILD")); err != nil {
		t.Fatal(err)
	}
	if got, err := workspacePackages(root, nil); err != nil || !slices.Equal(got, []string{""}) {
		t.Errorf("broken BUILD beside BUILD.bazel gave %q (%v), want the root package", got, err)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestFailedInputsWritesAnIncompleteFileForMalformedPlanMetadata(t *testing.T) {
	work := workspaceOf(t, "BUILD.bazel", "fail_test.sh")
	o := jobOptions(t, work, filepath.Join(t.TempDir(), "no-bazel"), testGroup{configuration: "failed", events: capturedFile("failure", "bep.json")})
	writeFile(t, o.plan, `{"shard":[{"entry":"1","groups":[{"configuration":"failed","count":"x"}]}]}`)
	var stdout, stderr bytes.Buffer
	if err := o.run(t.Context(), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	got, data := readWritten(t, o)
	if got.Complete || !strings.Contains(got.Reason, "count") || !strings.Contains(got.Reason, "cannot unmarshal") {
		t.Errorf("got %s, want an incomplete file naming the plan's count parse error", data)
	}
}

func TestFailedInputsRetainsFailuresWithUnreadableCanonicalOptions(t *testing.T) {
	data, err := os.ReadFile(capturedFile("failure", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	var canonical, without []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event struct {
			Line *struct {
				Label string `json:"commandLineLabel"`
			} `json:"structuredCommandLine"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Line != nil && event.Line.Label == "canonical" {
			canonical = append(canonical, line)
		} else {
			without = append(without, line)
		}
	}
	if len(canonical) != 1 {
		t.Fatalf("want one canonical event, got %d", len(canonical))
	}
	for _, tc := range []struct {
		name, events, reason string
		wantTargets          int
	}{
		{"missing canonical", strings.Join(without, "\n"), "no canonical command line", 1},
		{"duplicate canonical", string(data) + "\n" + canonical[0], "second canonical command line", 1},
		{"malformed options", string(data) + "\n" + `{"id":{},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":12}]}}]}}`, "cannot unmarshal", 1},
		{"aborted pattern", string(data) + "\n" + `{"id":{"pattern":{}},"aborted":{"reason":"LOADING_FAILURE"}}`, "LOADING_FAILURE", 1},
		{"unreadable stream", string(data) + "\n{", "event", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := filepath.Join(t.TempDir(), "bep.json")
			writeFile(t, events, tc.events+"\n")
			workspace := workspaceOf(t, "BUILD.bazel", "fail_test.sh")
			o := jobOptions(t, workspace, "", testGroup{configuration: "failed", events: events})
			groups, err := planGroups(o.plan, o.job, o.entry)
			if err != nil {
				t.Fatal(err)
			}
			got := jobFailedTargets(workspace, o.keep, groups, nil, func([]string, []string) (*Graph, error) { return capturedGraph(t), nil })
			if got.Complete || !strings.Contains(got.Reason, tc.reason) || len(got.Targets) != tc.wantTargets {
				t.Fatalf("got %+v, want incomplete with %d known failures and %q", got, tc.wantTargets, tc.reason)
			}
			if tc.wantTargets == 1 && (got.Targets[0].Label != "//:fail_test" || !slices.Equal(got.Targets[0].Inputs, []string{"BUILD.bazel", "fail_test.sh"})) {
				t.Errorf("known failure lost its label or inputs: %+v", got.Targets[0])
			}
		})
	}
}

func TestFailedInputsNamesTheKeyOfEachFailedSpawn(t *testing.T) {
	s := capturedStream(t, "flaky")
	log, err := execlog.ReadFile(capturedFile("flaky", "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	const key = "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19"
	if got := failedInputKeys(s, log, "//:flaky_test"); !slices.Equal(got, []string{key}) {
		t.Fatalf("failed spawn keys %q, want the recorded failed attempt's key %s", got, key)
	}
}

func TestFailedInputsLeavesTheKeysEmptyWithoutALog(t *testing.T) {
	s := capturedStream(t, "failure")
	if got := failedInputKeys(s, nil, "//:fail_test"); len(got) != 0 {
		t.Fatalf("missing log supplied keys %q", got)
	}
}

func TestFailedInputsRefusesUnmatchedAndIncompleteSpawnKeys(t *testing.T) {
	for _, fault := range []string{"unknown fields", "cut log", "other invocation", "unmatched output", "incomplete input", "missing failed attempt"} {
		t.Run(fault, func(t *testing.T) {
			s := capturedStream(t, "flaky")
			log, err := execlog.ReadFile(capturedFile("flaky", "execution-log.binpb.zst"))
			if err != nil {
				t.Fatal(err)
			}
			spawn := log.TestSpawns("//:flaky_test")[0]
			switch fault {
			case "unknown fields":
				log.Unknown = []string{"Spawn field 999"}
			case "cut log":
				log.Cut = &execlog.Cut{Err: errors.New("cut")}
			case "other invocation":
				log.Invocation.ID = "another"
			case "unmatched output":
				s.TestResults[0].Outputs[0].URI = "file:///different/test.log"
			case "incomplete input":
				log.Invocation.HashFunctionName = "unknown"
			case "missing failed attempt":
				spawn.TargetLabel = "//:unrelated_test"
			}
			if got := failedInputKeys(s, log, "//:flaky_test"); len(got) != 0 {
				t.Fatalf("%s supplied keys %q", fault, got)
			}
		})
	}
}

func TestFailedInputsAddsKeysWithoutChangingTheFailedTargets(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel", "fail_test.sh")
	o := jobOptions(t, root, "", testGroup{configuration: "failed", events: capturedFile("failure", "bep.json")})
	groups, err := planGroups(o.plan, o.job, o.entry)
	if err != nil {
		t.Fatal(err)
	}
	query := func([]string, []string) (*Graph, error) { return capturedGraph(t), nil }
	before := jobFailedTargets(root, o.keep, groups, nil, query)
	raw, err := os.ReadFile(capturedFile("failure", "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.keep, "failed-0000", "execution-log.binpb.zst"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	after := jobFailedTargets(root, o.keep, groups, nil, query)
	if len(after.Targets) != 1 || !slices.Equal(after.Targets[0].FailedInputKeys, []string{"869d302189cca94bcc86fdff996cda67892c41be43472481f93599d1946f008c"}) {
		t.Fatalf("failed target keys %+v", after.Targets)
	}
	after.Targets[0].FailedInputKeys = nil
	if mustJSON(t, before) != mustJSON(t, after) {
		t.Fatalf("key enrichment changed old fields: %s versus %s", mustJSON(t, before), mustJSON(t, after))
	}
}
