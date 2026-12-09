package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The tests run the command as `go run` would, on runs laid out as --dir reads them (jobs.json,
// artifacts/<name>/bep.json with its testlogs/, joblogs/<job id>.txt): the captured fixtures of #6877's
// run 47556742744 under testdata/captured, and runs that fakeRun writes from the synthetic timing
// fixtures of testdata/synthetic, which stand in for the first pilot run's until task pilot
// replaces them. The workflows are testdata/workflows, written from the real daemon-go and
// envoy-go files.

const (
	pgTarget     = "//packages/daemon/internal/blockers:blockers_test"
	natsTarget   = "//packages/daemon/internal/natsauth:natsauth_test"
	bothTarget   = "//packages/daemon/internal/admit:admit_test"
	envoyPG      = "//packages/envoy/internal/testpg/testdb:testdb_test"
	pgStatTarget = "//packages/envoy/internal/dispatch/api:api_pg_stat_test"
	serviceTest  = "service_test rule"
	capturedXML  = "testdata/captured/47556742744/artifacts/bazel-bep-daemon-go-legs-1/testlogs/packages/daemon/internal/blockers/blockers_test/test.xml"
	skipsXML     = "testdata/synthetic/test-skips.xml"
	pgStatLog    = "testdata/synthetic/test-pg-stat.txt"
	svcinitLog   = "testdata/synthetic/test-svcinit.txt"
	smokeDir     = "testdata/captured/pod-files-service-smoke"
	skippedCase  = "TestAClaimNamingNoActorIsUnknownOnAReadAsOnAnEvent"
	ranCase      = "TestAReadingLeavesTheValuesItDoesNotCarry"
)

// fakeResult is one BEP TestResult and the files of its test action.
type fakeResult struct {
	label          string
	shard, shards  int // 0 reads as 1
	attempt        int // Bazel's retry attempt; 0 reads as 1, never a GitHub round
	seconds        float64
	status         string // "" reads as PASSED
	cachedLocally  bool
	cachedRemotely bool
	timing         string   // a synthetic timing filename, a testdata path, or an absolute mutation path
	drop           []string // parts left out of that copy
	omit           []int    // lines of that file, from 1, left out of that copy
	xml            string   // the action's test.xml
	log            string   // the action's test.log
}

// fakeArtifact is one bazel-bep-<job>-<unit>-<leg> artifact.
type fakeArtifact struct {
	name    string
	configs []string            // the --config values after ci
	cpu     string              // "" reads as k8
	kinds   map[string]string   // a label's targetKind; "" reads as go_test rule
	sizes   map[string]string   // a label's testSize; "" reads as MEDIUM
	tags    map[string][]string // a label's tags, as its targetConfigured gives them
	results []fakeResult
	// localTestJobs, when not 0, is the --local_test_jobs of the command's options.
	localTestJobs int
	// command is the started event's command: "" reads as test, and "-" leaves it out.
	command string
	// unrun are the targets the command selected and ran no attempt of.
	unrun []fakeUnrun
	// uuid is its invocation id; "" reads as one of its own, made from its run's ref and its name.
	uuid string
	// offset is the seconds after its run's start at which its command starts, as its job's should.
	offset int
}

// fakeUnrun is a target that a command selected and ran no attempt of, in the events of Bazel's
// build_event_stream.proto: how "build" is a failed build (its targetConfigured, a targetCompleted
// that did not succeed and a testSummary FAILED_TO_BUILD), "analysis" a failed analysis (an aborted
// targetConfigured and nothing after it), and "built" a target that a build command built (its
// targetConfigured and a targetCompleted that succeeded).
type fakeUnrun struct {
	label, how string
}

// fakeJob is one job of the jobs API.
type fakeJob struct {
	id      int64
	name    string
	seconds int    // from its start to the end of its last step
	label   string // its runner; "" reads as ubuntu-24.04
	// containers gives it the Initialize containers step of a job that starts service containers.
	containers bool
	attempt    int // its run_attempt; 0 reads as its run's attempt, or 1
	// missingIdentity omits the original run_id/run_attempt fields from this synthetic job.
	missingIdentity bool
	offset          int // the seconds after its run's start at which it starts
	// status and conclusion are the jobs API's; "" reads as completed and success. A job whose
	// status is in_progress has no conclusion and no completed_at.
	status, conclusion string
}

type fakeRun struct {
	id        int64
	attempt   int // the attempt its ref names (<id>@<attempt>); 0 names the run alone
	jobs      []fakeJob
	artifacts []fakeArtifact
	logs      map[int64]string
}

func (r fakeRun) ref() string {
	if r.attempt == 0 {
		return fmt.Sprint(r.id)
	}
	return fmt.Sprintf("%d@%d", r.id, r.attempt)
}

// daemonRun is a run of the daemon-go suite: leg 1 (plain) and, when race holds results, race
// daemon 1, each a job of the given run time; kinds gives the targets a run moved their kind.
func daemonRun(id int64, legSeconds, raceSeconds int, kinds map[string]string, plain, race []fakeResult) fakeRun {
	run := fakeRun{
		id:        id,
		jobs:      []fakeJob{{id: id*10 + 1, name: "daemon-go / daemon-go (leg 1)", seconds: legSeconds}},
		artifacts: []fakeArtifact{{name: "bazel-bep-daemon-go-legs-1", kinds: kinds, results: plain}},
	}
	if len(race) > 0 {
		run.jobs = append(run.jobs, fakeJob{id: id*10 + 2, name: "daemon-go / daemon-go-race (daemon 1)", seconds: raceSeconds})
		run.artifacts = append(run.artifacts, fakeArtifact{name: "bazel-bep-daemon-go-race-daemon-1", configs: []string{"race"}, kinds: kinds, results: race})
	}
	return run
}

func moved(labels ...string) map[string]string {
	kinds := map[string]string{}
	for _, label := range labels {
		kinds[label] = serviceTest
	}
	return kinds
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

// writeRun lays run out under dir as --dir reads it. Its runs are an hour apart in id order, each
// attempt of one run at the same start, and each job ends its last step 5 s before the job itself
// completes.
func writeRun(t *testing.T, dir string, run fakeRun) {
	t.Helper()
	runDir := filepath.Join(dir, run.ref())
	began := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC).Add(time.Duration(run.id) * time.Hour)
	var jobs []map[string]any
	for _, job := range run.jobs {
		start := began.Add(time.Duration(job.offset) * time.Second)
		end := start.Add(time.Duration(job.seconds) * time.Second)
		label := job.label
		if label == "" {
			label = "ubuntu-24.04"
		}
		attempt := job.attempt
		if attempt == 0 {
			attempt = max(run.attempt, 1)
		}
		status, conclusion := job.status, job.conclusion
		if status == "" {
			status = "completed"
		}
		if conclusion == "" && status == "completed" {
			conclusion = "success"
		}
		var completed any = end.Add(5 * time.Second).Format(time.RFC3339)
		var stepEnd any = end.Format(time.RFC3339)
		var ended any = conclusion
		if status != "completed" {
			completed, stepEnd, ended = nil, nil, nil
		}
		steps := []map[string]any{{"name": "Complete job", "number": 31, "started_at": end.Format(time.RFC3339), "completed_at": stepEnd}}
		if job.containers {
			steps = append([]map[string]any{{"name": "Initialize containers", "number": 2, "started_at": start.Format(time.RFC3339), "completed_at": start.Add(time.Second).Format(time.RFC3339)}}, steps...)
		}
		jobs = append(jobs, map[string]any{
			"id": job.id, "run_id": run.id, "run_attempt": attempt, "head_sha": "0123456789abcdef0123456789abcdef01234567",
			"name": job.name, "status": status, "conclusion": ended,
			"started_at": start.Format(time.RFC3339), "completed_at": completed,
			"labels": []string{label},
			"steps":  steps,
		})
		if job.missingIdentity {
			delete(jobs[len(jobs)-1], "run_id")
			delete(jobs[len(jobs)-1], "run_attempt")
		}
	}
	writeFile(t, filepath.Join(runDir, "jobs.json"), []byte(jsonLine(t, map[string]any{"total_count": len(jobs), "jobs": jobs})))
	for id, log := range run.logs {
		writeFile(t, filepath.Join(runDir, jobLogsDir, fmt.Sprintf("%d.txt", id)), []byte(log))
	}
	for _, artifact := range run.artifacts {
		if artifact.uuid == "" {
			artifact.uuid = "synthetic-" + run.ref() + "-" + artifact.name
		}
		writeArtifact(t, runDir, began.Add(time.Duration(artifact.offset)*time.Second), artifact)
	}
}

func writeArtifact(t *testing.T, runDir string, began time.Time, a fakeArtifact) {
	t.Helper()
	dir := filepath.Join(runDir, "artifacts", a.name)
	cpu := a.cpu
	if cpu == "" {
		cpu = "k8"
	}
	explicit := []string{"--config=ci"}
	for _, config := range a.configs {
		explicit = append(explicit, "--config="+config)
	}
	explicit = append(explicit, "--nozip_undeclared_test_outputs")
	cmdLine := slices.Clone(explicit)
	if a.localTestJobs > 0 {
		cmdLine = append(cmdLine, fmt.Sprintf("--local_test_jobs=%d", a.localTestJobs))
	}
	command := map[string]any{"uuid": a.uuid, "startTimeMillis": fmt.Sprint(began.UnixMilli()), "buildToolVersion": "8.9.0", "command": "test"}
	switch a.command {
	case "-":
		delete(command, "command")
	case "":
	default:
		command["command"] = a.command
	}
	var bep strings.Builder
	bep.WriteString(jsonLine(t, map[string]any{"id": map[string]any{"started": map[string]any{}}, "started": command}))
	bep.WriteString(jsonLine(t, map[string]any{"id": map[string]any{"optionsParsed": map[string]any{}}, "optionsParsed": map[string]any{"explicitCmdLine": explicit, "cmdLine": cmdLine}}))
	bep.WriteString(jsonLine(t, map[string]any{"id": map[string]any{"configuration": map[string]any{"id": "cfg"}}, "configuration": map[string]any{"mnemonic": cpu + "-fastbuild", "platformName": cpu, "cpu": cpu}}))
	var labels []string
	shards := map[string]int{}
	for _, r := range a.results {
		if !slices.Contains(labels, r.label) {
			labels = append(labels, r.label)
		}
		shards[r.label] = max(shards[r.label], r.shards, 1)
	}
	configured := func(label string) map[string]any {
		kind := a.kinds[label]
		if kind == "" {
			kind = "go_test rule"
		}
		size := a.sizes[label]
		if size == "" {
			size = "MEDIUM"
		}
		return map[string]any{"targetKind": kind, "testSize": size, "tag": a.tags[label]}
	}
	for _, label := range labels {
		bep.WriteString(jsonLine(t, map[string]any{"id": map[string]any{"targetConfigured": map[string]any{"label": label}}, "configured": configured(label)}))
	}
	for _, u := range a.unrun {
		id := map[string]any{"targetConfigured": map[string]any{"label": u.label}}
		completed := map[string]any{"targetCompleted": map[string]any{"label": u.label, "configuration": map[string]any{"id": "cfg"}}}
		switch u.how {
		case "analysis":
			bep.WriteString(jsonLine(t, map[string]any{"id": id, "aborted": map[string]any{"reason": "ANALYSIS_FAILURE", "description": "Analysis of target '" + u.label + "' failed"}}))
		case "build":
			bep.WriteString(jsonLine(t, map[string]any{"id": id, "configured": configured(u.label)}))
			bep.WriteString(jsonLine(t, map[string]any{"id": completed, "completed": map[string]any{"success": false}}))
			bep.WriteString(jsonLine(t, map[string]any{"id": map[string]any{"testSummary": map[string]any{"label": u.label, "configuration": map[string]any{"id": "cfg"}}}, "testSummary": map[string]any{"overallStatus": "FAILED_TO_BUILD"}}))
		case "built":
			bep.WriteString(jsonLine(t, map[string]any{"id": id, "configured": configured(u.label)}))
			bep.WriteString(jsonLine(t, map[string]any{"id": completed, "completed": map[string]any{"success": true}}))
		default:
			t.Fatalf("fakeUnrun %s: how %q is none of build, analysis and built", u.label, u.how)
		}
	}
	for i, r := range a.results {
		attempt := max(r.attempt, 1)
		shard := max(r.shard, 1)
		rel := strings.Replace(strings.TrimPrefix(r.label, "//"), ":", "/", 1)
		if shards[r.label] > 1 {
			rel = filepath.Join(rel, fmt.Sprintf("shard_%d_of_%d", shard, shards[r.label]))
		}
		uri := "file:///home/runner/.cache/bazel/_bazel_runner/0/execroot/_main/bazel-out/" + cpu + "-fastbuild/testlogs/" + rel
		logRel, xmlRel := filepath.Join(rel, "test.log"), filepath.Join(rel, "test.xml")
		if slices.ContainsFunc(a.results[i+1:], func(next fakeResult) bool {
			return next.label == r.label && max(next.shard, 1) == shard && max(next.attempt, 1) > attempt
		}) {
			logRel = filepath.Join(rel, "test_attempts", fmt.Sprintf("attempt_%d.log", attempt))
			xmlRel = filepath.Join(rel, "test_attempts", fmt.Sprintf("attempt_%d.xml", attempt))
		}
		logURI := strings.TrimSuffix(uri, rel) + filepath.ToSlash(logRel)
		xmlURI := strings.TrimSuffix(uri, rel) + filepath.ToSlash(xmlRel)
		status := r.status
		if status == "" {
			status = "PASSED"
		}
		execution := map[string]any{"strategy": "linux-sandbox"}
		if r.cachedRemotely {
			execution["cachedRemotely"] = true
		}
		result := map[string]any{
			"testActionOutput":            []map[string]any{{"name": "test.log", "uri": logURI}, {"name": "test.xml", "uri": xmlURI}},
			"testAttemptDurationMillis":   fmt.Sprint(int64(math.Round(r.seconds * 1000))),
			"status":                      status,
			"testAttemptStartMillisEpoch": fmt.Sprint(began.Add(time.Duration(i) * time.Second).UnixMilli()),
			"executionInfo":               execution,
		}
		if r.cachedLocally {
			result["cachedLocally"] = true
		}
		bep.WriteString(jsonLine(t, map[string]any{
			"id":         map[string]any{"testResult": map[string]any{"label": r.label, "run": 1, "shard": shard, "attempt": attempt, "configuration": map[string]any{"id": "cfg"}}},
			"testResult": result,
		}))
		if r.timing != "" {
			// A timing file named by its path under testdata, else one of the synthetic ones.
			path := r.timing
			if !filepath.IsAbs(path) && !strings.HasPrefix(path, "testdata/") {
				path = filepath.Join("testdata/synthetic/services-start", path)
			}
			var kept []string
			n := 0
			for line := range strings.Lines(readFile(t, path)) {
				n++
				var part struct{ Part string }
				if err := json.Unmarshal([]byte(line), &part); err != nil {
					t.Fatal(err)
				}
				if !slices.Contains(r.drop, part.Part) && !slices.Contains(r.omit, n) {
					kept = append(kept, line)
				}
			}
			writeFile(t, filepath.Join(dir, "testlogs", outputsDir(logRel), "services-start.jsonl"), []byte(strings.Join(kept, "")))
		}
		if r.xml != "" {
			writeFile(t, filepath.Join(dir, "testlogs", xmlRel), []byte(readFile(t, r.xml)))
		}
		// A service_test's test.log holds svcinit's lines: the captured one of a target of
		// //bazel/postgres:server alone, unless the result names its own.
		log := r.log
		if log == "" && a.kinds[r.label] == serviceTest {
			log = svcinitLog
		}
		if log != "" {
			writeFile(t, filepath.Join(dir, "testlogs", logRel), []byte(readFile(t, log)))
		}
	}
	for _, label := range labels {
		summary := map[string]any{"overallStatus": "PASSED"}
		if shards[label] > 1 {
			summary["shardCount"] = shards[label]
		}
		bep.WriteString(jsonLine(t, map[string]any{"id": map[string]any{"testSummary": map[string]any{"label": label, "configuration": map[string]any{"id": "cfg"}}}, "testSummary": summary}))
	}
	writeFile(t, filepath.Join(dir, "bep.json"), []byte(bep.String()))
}

// reading is one run of the command: its exit code, its output and the record it wrote.
type reading struct {
	code           int
	stdout, stderr string
	record         string
}

// read runs the command over runs, after writing them under a new --dir, with members (a label and
// its classes, tab-separated, each), when kept is not nil, a kept file of those lines, and no
// exceptions file.
func read(t *testing.T, runs []fakeRun, members []string, kept []string) reading {
	t.Helper()
	return readWith(t, "testdata/workflows", runs, members, kept)
}

// readWith is read with the workflow files of workflows.
func readWith(t *testing.T, workflows string, runs []fakeRun, members []string, kept []string) reading {
	t.Helper()
	return readExcepting(t, workflows, runs, members, kept, nil)
}

// readExcepting is readWith with, when exceptions is not nil, an exceptions file of those lines.
func readExcepting(t *testing.T, workflows string, runs []fakeRun, members, kept, exceptions []string) reading {
	t.Helper()
	dir := t.TempDir()
	var ids []string
	for _, run := range runs {
		writeRun(t, filepath.Join(dir, "runs"), run)
		ids = append(ids, run.ref())
	}
	membersFile := filepath.Join(dir, "members.tsv")
	writeFile(t, membersFile, []byte(strings.Join(members, "\n")+"\n"))
	keptFile := filepath.Join(dir, "services-kept.txt")
	if kept != nil {
		writeFile(t, keptFile, []byte(strings.Join(kept, "\n")+"\n"))
	}
	exceptionsFile := filepath.Join(dir, "services-r10-exceptions.txt")
	if exceptions != nil {
		writeFile(t, exceptionsFile, []byte(strings.Join(exceptions, "\n")+"\n"))
	}
	return readArgs(t, dir, append(append([]string{"--runs"}, ids...),
		"--members", membersFile, "--kept", keptFile, "--exceptions", exceptionsFile, "--workflows", workflows,
		"--dir", filepath.Join(dir, "runs"), "--out", filepath.Join(dir, "services-pilot.md")))
}

// withoutServices is a copy of testdata/workflows whose jobs named by id declare no services: the
// state of a job after a commit that takes its service away, as the no-service proof run does.
func withoutServices(t *testing.T, ids ...string) string {
	t.Helper()
	dir := t.TempDir()
	paths, err := filepath.Glob("testdata/workflows/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		var out strings.Builder
		job, skipping := "", false
		for line := range strings.Lines(readFile(t, path)) {
			text := strings.TrimRight(line, "\n")
			if strings.HasPrefix(text, "  ") && !strings.HasPrefix(text, "   ") && strings.HasSuffix(text, ":") {
				job = strings.TrimSuffix(strings.TrimSpace(text), ":")
			}
			switch {
			case text == "    services:" && slices.Contains(ids, job):
				skipping = true
				continue
			case skipping && strings.HasPrefix(text, "      "):
				continue
			}
			skipping = false
			out.WriteString(line)
		}
		writeFile(t, filepath.Join(dir, filepath.Base(path)), []byte(out.String()))
	}
	return dir
}

func readArgs(t *testing.T, dir string, args []string) reading {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	r := reading{code: code, stdout: stdout.String(), stderr: stderr.String()}
	if data, err := os.ReadFile(filepath.Join(dir, "services-pilot.md")); err == nil {
		r.record = string(data)
	}
	return r
}

func (r reading) wantCode(t *testing.T, code int) {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit %d, want %d; stderr:\n%s\nrecord:\n%s", r.code, code, r.stderr, r.record)
	}
}

func (r reading) wantRecord(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(r.record, text) {
			t.Errorf("the record holds no %q; record:\n%s", text, r.record)
		}
	}
}

func (r reading) wantStderr(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(r.stderr, text) {
			t.Errorf("stderr holds no %q; stderr:\n%s", text, r.stderr)
		}
	}
}

// decision is the record's line of label in its decisions table.
func (r reading) decision(t *testing.T, label string) string {
	t.Helper()
	section := r.section(t, "## Decisions")
	for line := range strings.Lines(section) {
		if strings.HasPrefix(line, "| `"+label+"` |") {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("the record's decisions name no %s; record:\n%s", label, r.record)
	return ""
}

// section is the record's text from heading to the next heading of its level.
func (r reading) section(t *testing.T, heading string) string {
	t.Helper()
	_, rest, ok := strings.Cut(r.record, "\n"+heading+"\n")
	if !ok {
		t.Fatalf("the record has no %q; record:\n%s", heading, r.record)
	}
	if end := strings.Index(rest, "\n## "); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

func pg(seconds float64) fakeResult {
	return fakeResult{label: pgTarget, seconds: seconds, timing: "postgres.jsonl"}
}

func natsResult(seconds float64) fakeResult {
	return fakeResult{label: natsTarget, seconds: seconds, timing: "nats.jsonl"}
}

// The captured run of #6877 ran every target on the job's servers: each member has a line, none has
// a start measured, the suites' work paths and the cold caches come from its jobs API and logs, and
// the ranking names the slowest and the smallest Postgres targets.
func TestTheCapturedRunNamesEveryTargetNotMeasured(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "services-kept.txt"), nil)
	r := readArgs(t, dir, []string{"--runs", "47556742744", "--members", "testdata/captured/members.tsv",
		"--kept", filepath.Join(dir, "services-kept.txt"), "--exceptions", filepath.Join(dir, "absent-exceptions.txt"), "--workflows", "testdata/workflows",
		"--dir", "testdata/captured", "--out", filepath.Join(dir, "services-pilot.md")})
	r.wantCode(t, 0)
	for _, label := range []string{bothTarget, pgTarget, "//packages/daemon/internal/dispatch:dispatch_test",
		"//packages/envoy/internal/testnats:testnats_test", "//packages/envoy/internal/testpg/roundtrips:roundtrips_test",
		envoyPG, "//packages/envoy/loadtest:loadtest_test"} {
		if got := r.decision(t, label); !strings.Contains(got, "| not measured |") {
			t.Errorf("%s: %s, want not measured", label, got)
		}
	}
	if got := r.decision(t, "//packages/daemon/internal/pause:pause_test"); !strings.Contains(got, "no executed result") {
		t.Errorf("pause_test: %s, want a line naming no executed result", got)
	}
	r.wantRecord(t,
		"| `"+bothTarget+"` | — | postgres, nats | medium | 300 | plain@x86-64 | daemon-go | 47556742744 | 1 | 0 | 346.965 |",
		"| `"+envoyPG+"` | — | postgres | medium | 300 | plain@arm64 | envoy-go | 47556742744 | 1 | 0 | 0.462 |",
		// daemon-go-race (daemon 3), 19:27:31 to 19:46:25; envoy-go (leg 3), 19:30:06 to 19:46:19,
		// then the legs' database skips, 20:03:03 to 20:03:55.
		"| daemon-go | 47556742744 | 1134 | daemon-go / daemon-go-race (daemon 3) | before the move |",
		"| envoy-go | 47556742744 | 1025 | envoy-go / envoy-go (leg 3), envoy-go / envoy-go (legs' database skips) | before the move |",
		"| 47556742744 | 1 | 8980394172eb | 2 | cold: none restored in 2 of 2 | none restored in 2 of 2 |",
		"Slowest Postgres target: `"+bothTarget+"`, median 346.965 s in plain@x86-64.",
		"Smallest Postgres target: `"+envoyPG+"`, median 0.462 s in plain@arm64.",
	)
}

func TestACachedResultIsRefused(t *testing.T) {
	for _, row := range []struct {
		name   string
		result fakeResult
		want   string
	}{
		{"locally", fakeResult{label: pgTarget, seconds: 1, cachedLocally: true}, "cachedLocally"},
		{"remotely", fakeResult{label: pgTarget, seconds: 1, cachedRemotely: true}, "cachedRemotely"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := read(t, []fakeRun{daemonRun(1, 300, 0, nil, []fakeResult{row.result}, nil)}, []string{pgTarget + "\tpostgres"}, nil)
			r.wantCode(t, 1)
			r.wantStderr(t, pgTarget, row.want, "run 1", "bazel-bep-daemon-go-legs-1")
			if r.record != "" {
				t.Errorf("a refused run wrote a record:\n%s", r.record)
			}
		})
	}
}

func TestOneExecutedResultInAConfigurationIsNotMeasured(t *testing.T) {
	kinds := moved(pgTarget)
	r := read(t, []fakeRun{
		daemonRun(2, 600, 600, kinds, []fakeResult{pg(20)}, []fakeResult{pg(40)}),
		daemonRun(3, 600, 0, kinds, []fakeResult{pg(21)}, nil),
	}, []string{pgTarget + "\tpostgres"}, nil)
	r.wantCode(t, 0)
	got := r.decision(t, pgTarget)
	for _, want := range []string{"| not measured |", "race@x86-64", "1 result with its start"} {
		if !strings.Contains(got, want) {
			t.Errorf("decision %s holds no %q", got, want)
		}
	}
}

// A median over half the limit in the race configuration makes a Postgres target wait, naming the
// bar, and a NATS target moves all the same, naming it.
func TestAMedianOverHalfTheLimitInRaceNamesTheBar(t *testing.T) {
	const bar = "half-limit race@x86-64 165.0s/300s"
	for _, row := range []struct {
		name     string
		label    string
		classes  string
		result   func(float64) fakeResult
		kinds    map[string]string
		kept     []string
		decision string
	}{
		{"postgres", pgTarget, "postgres", pg, moved(pgTarget), []string{pgTarget + "\tpostgres\t" + bar}, "| `" + pgTarget + "` | postgres | waits | " + bar + " |"},
		{"nats", natsTarget, "nats", natsResult, nil, nil, "| `" + natsTarget + "` | nats | moves | " + bar + " |"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := read(t, []fakeRun{
				daemonRun(2, 600, 600, row.kinds, []fakeResult{row.result(20)}, []fakeResult{row.result(160)}),
				daemonRun(3, 600, 600, row.kinds, []fakeResult{row.result(30)}, []fakeResult{row.result(170)}),
			}, []string{row.label + "\t" + row.classes}, row.kept)
			r.wantCode(t, 0)
			if got := r.decision(t, row.label); !strings.HasPrefix(got, row.decision) {
				t.Errorf("decision %s, want it to start %s", got, row.decision)
			}
		})
	}
}

// A suite at most 480 s before the move that is over 480 s with it makes its Postgres targets wait
// for a cut; a NATS target of the suite moves, named with the bar.
func TestASuiteTheMoveTakesOver480SecondsMakesItsPostgresTargetsWait(t *testing.T) {
	const bar = "suite daemon-go 500s"
	before := daemonRun(1, 400, 0, nil, []fakeResult{
		{label: pgTarget, seconds: 15}, {label: natsTarget, seconds: 2},
	}, nil)
	kinds := moved(pgTarget)
	r := read(t, []fakeRun{
		before,
		daemonRun(2, 500, 0, kinds, []fakeResult{pg(20), natsResult(2)}, nil),
		daemonRun(3, 500, 0, kinds, []fakeResult{pg(22), natsResult(3)}, nil),
	}, []string{pgTarget + "\tpostgres", natsTarget + "\tnats"}, []string{pgTarget + "\tpostgres\t" + bar})
	r.wantCode(t, 0)
	if got := r.decision(t, pgTarget); !strings.HasPrefix(got, "| `"+pgTarget+"` | postgres | waits | "+bar+" |") {
		t.Errorf("decision %s, want it to wait with %s", got, bar)
	}
	if got := r.decision(t, natsTarget); !strings.HasPrefix(got, "| `"+natsTarget+"` | nats | moves | "+bar+" |") {
		t.Errorf("decision %s, want it to move named with %s", got, bar)
	}
	r.wantRecord(t, "| daemon-go | 400 | 500 | ")
}

// withCPUs gives each job of run a log whose setup-bazel step printed the runner's CPU count.
func withCPUs(run fakeRun, cpus int) fakeRun {
	run.logs = map[int64]string{}
	for _, job := range run.jobs {
		run.logs[job.id] = fmt.Sprintf("2026-12-06T10:00:00.0000000Z %s%d\n", runnerCPUsLine, cpus)
	}
	return run
}

// A suite over 480 s before the move: the target moves, and the record holds S, the starts its moved
// targets add to the job of its longest chain, and B = S / J + max(s), J being the runner's CPUs.
func TestASuiteOver480SecondsGivesSAndBAndMoves(t *testing.T) {
	before := daemonRun(1, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}, {label: natsTarget, seconds: 2}}, nil)
	kinds := moved(pgTarget)
	r := read(t, []fakeRun{
		before,
		withCPUs(daemonRun(2, 640, 0, kinds, []fakeResult{pg(20), natsResult(2)}, nil), 4),
		withCPUs(daemonRun(3, 650, 0, kinds, []fakeResult{pg(22), natsResult(3)}, nil), 4),
	}, []string{pgTarget + "\tpostgres", natsTarget + "\tnats"}, nil)
	r.wantCode(t, 0)
	if got := r.decision(t, pgTarget); !strings.HasPrefix(got, "| `"+pgTarget+"` | postgres | moves | — |") {
		t.Errorf("decision %s, want it to move with no bar", got)
	}
	// postgres.jsonl: initdb 1.402311 + healthy 0.912007 + template 2.513408372 = 4.827726372;
	// nats.jsonl: 0.004215829 + 0.031877 + 0.012004113 + 0.003311 + 0.009875402 + 0.0521 =
	// 0.113383344; S = 4.941109716, and B = S / 4 + 4.827726372 = 6.063.
	r.wantRecord(t,
		"| daemon-go | 600 | 650 | over 480 s before the move: the move goes ahead |",
		"| daemon-go | 2 | daemon-go / daemon-go (leg 1) | 4.941 | 4 | 4.828 | 6.063 |",
		"| daemon-go | 3 | daemon-go / daemon-go (leg 1) | 4.941 | 4 | 4.828 | 6.063 |",
	)
}

// J is the job's --local_test_jobs where its BEP shows one, else the CPU count its log printed; a
// job with neither (a run from before setup-bazel printed the count) has J and B unknown, not a
// count guessed from its runner's label.
func TestJIsTheExplicitConcurrencyElseTheObservedCPUsElseUnknown(t *testing.T) {
	kinds := moved(pgTarget)
	pilot := func(id int64, legSeconds int) fakeRun {
		return daemonRun(id, legSeconds, 0, kinds, []fakeResult{pg(20), natsResult(2)}, nil)
	}
	explicit := func(id int64, legSeconds int) fakeRun {
		run := withCPUs(pilot(id, legSeconds), 4)
		run.artifacts[0].localTestJobs = 2
		return run
	}
	observed := func(id int64, legSeconds int) fakeRun { return withCPUs(pilot(id, legSeconds), 4) }
	// S = 4.941109716 and max(s) = 4.827726372 (TestASuiteOver480SecondsGivesSAndBAndMoves).
	for _, row := range []struct {
		name string
		run  func(int64, int) fakeRun
		want string
	}{
		{"--local_test_jobs over the runner's CPUs", explicit, "| 4.941 | 2 | 4.828 | 7.298 |"},
		{"the runner's CPUs from the log", observed, "| 4.941 | 4 | 4.828 | 6.063 |"},
		{"no evidence", pilot, "| 4.941 | unknown | 4.828 | unknown |"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := read(t, []fakeRun{
				daemonRun(1, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}, {label: natsTarget, seconds: 2}}, nil),
				row.run(2, 640), row.run(3, 650),
			}, []string{pgTarget + "\tpostgres", natsTarget + "\tnats"}, nil)
			r.wantCode(t, 0)
			r.wantRecord(t, "| daemon-go | 2 | daemon-go / daemon-go (leg 1) "+row.want, "| daemon-go | 3 | daemon-go / daemon-go (leg 1) "+row.want)
		})
	}
}

// A Postgres target that is also a NATS member and waits keeps the job's Postgres and runs its NATS
// in its process. Its run in that state records its NATS start, which S counts, and that run is no
// measurement of its own Postgres: it neither lets the target move nor counts toward its bar.
func TestAWaitingTargetsNATSStartOnTheJobsPostgresIsRecordedAndCounted(t *testing.T) {
	const bar = "half-limit plain@x86-64 165.0s/300s"
	own := func(seconds float64) fakeResult {
		return fakeResult{label: bothTarget, seconds: seconds, timing: "postgres-nats.jsonl"}
	}
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: bothTarget, seconds: 15}}, nil),
		daemonRun(2, 640, 0, moved(bothTarget), []fakeResult{own(160)}, nil),
		daemonRun(3, 640, 0, moved(bothTarget), []fakeResult{own(170)}, nil),
		// The state it keeps: its kind is go_test (the job's Postgres), and only its NATS is timed.
		withCPUs(daemonRun(4, 650, 0, nil, []fakeResult{{label: bothTarget, seconds: 20, timing: "nats.jsonl"}}, nil), 4),
	}, []string{bothTarget + "\tpostgres,nats"}, []string{bothTarget + "\tpostgres\t" + bar})
	r.wantCode(t, 0)
	if got := r.decision(t, bothTarget); !strings.HasPrefix(got, "| `"+bothTarget+"` | postgres, nats | waits | "+bar+" |") {
		t.Errorf("decision %s, want it to wait with %s", got, bar)
	}
	// Two results on its own Postgres (160 s, 170 s); runs 1 and 4 on the job's (15 s, 20 s); run 4's
	// NATS start is nats.jsonl's 0.113383344 s, and B = 0.113383344 / 4 + 0.113383344 = 0.142.
	r.wantRecord(t,
		"| `"+bothTarget+"` | — | postgres, nats | medium | 300 | plain@x86-64 | daemon-go | 1, 2, 3, 4 | 4 | 2 | 17.500 | 165.000 |",
		"| linux-sandbox | 0.113 |",
		"| daemon-go | 4 | daemon-go / daemon-go (leg 1) | 0.113 | 4 | 0.113 | 0.142 |",
	)
}

// A Postgres target that ran on its own server and misses a part of its start, or a NATS target that
// misses one of its server's, fails naming the target and the part.
func TestAMissingStartPartFailsNamingTheTarget(t *testing.T) {
	for _, row := range []struct {
		label, classes, timing, part string
		kinds                        map[string]string
	}{
		{pgTarget, "postgres", "postgres.jsonl", "initdb", moved(pgTarget)},
		{pgTarget, "postgres", "postgres.jsonl", "start", moved(pgTarget)},
		{pgTarget, "postgres", "postgres.jsonl", "healthy", moved(pgTarget)},
		{natsTarget, "nats", "nats.jsonl", "nats-start", nil},
		{natsTarget, "nats", "nats.jsonl", "nats-ready", nil},
		{bothTarget, "postgres,nats", "postgres-nats.jsonl", "nats-ready", moved(bothTarget)},
		{bothTarget, "postgres,nats", "postgres-nats.jsonl", "healthy", moved(bothTarget)},
		// On the job's Postgres, with its NATS in its process: both NATS lines are still needed.
		{bothTarget, "postgres,nats", "nats.jsonl", "nats-start", nil},
		{bothTarget, "postgres,nats", "nats.jsonl", "nats-ready", nil},
	} {
		t.Run(row.label+"/"+row.part, func(t *testing.T) {
			result := fakeResult{label: row.label, seconds: 10, timing: row.timing, drop: []string{row.part}}
			r := read(t, []fakeRun{daemonRun(2, 600, 0, row.kinds, []fakeResult{result}, nil)}, []string{row.label + "\t" + row.classes}, nil)
			r.wantCode(t, 1)
			r.wantStderr(t, row.label, "no "+row.part+" line")
		})
	}
	// A moved Postgres target with no file at all misses all three.
	r := read(t, []fakeRun{daemonRun(2, 600, 0, moved(pgTarget), []fakeResult{{label: pgTarget, seconds: 10}}, nil)}, []string{pgTarget + "\tpostgres"}, nil)
	r.wantCode(t, 1)
	r.wantStderr(t, pgTarget, "no initdb line", "no start line", "no healthy line")
}

// A moved Postgres target that is also a NATS member and whose tests started no NATS server: the
// testnats helpers write nats-start and nats-ready on each embedded server's first launch, so its
// file holds its Postgres lines alone. Its result measured its own Postgres start, which the record
// shows and S counts, and no NATS start, not one of 0.
func TestAMovedTargetWhoseTestsStartNoNATSServerMeasuresItsPostgresStartAlone(t *testing.T) {
	own := func(seconds float64) fakeResult {
		return fakeResult{label: bothTarget, seconds: seconds, timing: "postgres.jsonl"}
	}
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: bothTarget, seconds: 15}}, nil),
		withCPUs(daemonRun(2, 640, 0, moved(bothTarget), []fakeResult{own(20)}, nil), 4),
		withCPUs(daemonRun(3, 650, 0, moved(bothTarget), []fakeResult{own(30)}, nil), 4),
	}, []string{bothTarget + "\tpostgres,nats"}, nil)
	r.wantCode(t, 0)
	if got := r.decision(t, bothTarget); !strings.HasPrefix(got, "| `"+bothTarget+"` | postgres, nats | moves | — |") {
		t.Errorf("decision %s, want it to move with no bar", got)
	}
	// postgres.jsonl: initdb 1.402311, start 0.731554, healthy 0.912007 and template 2.513408372, its
	// start 1.402311 + 0.912007 + 2.513408372 = 4.827726372, with no NATS part; S = 4.827726372, and
	// B = S / 4 + 4.827726372 = 6.035.
	r.wantRecord(t,
		"| `"+bothTarget+"` | — | postgres, nats | medium | 300 | plain@x86-64 | daemon-go | 1, 2, 3 | 3 | 2 | 15.000 | 25.000 | 4.828 | 1.402 | 0.732 | 0.912 | 2.513 | — | — | — | — | — | linux-sandbox | — | — | — | — |",
		"| daemon-go | 2 | daemon-go / daemon-go (leg 1) | 4.828 | 4 | 4.828 | 6.035 |",
		"| daemon-go | 3 | daemon-go / daemon-go (leg 1) | 4.828 | 4 | 4.828 | 6.035 |",
	)
}

// A target that makes no template (pgmigrate, roundtrips, Envoy's testdb_test) records its template
// part as 0.
func TestATargetThatMakesNoTemplateRecordsItsTemplateAsZero(t *testing.T) {
	result := func(seconds float64) fakeResult {
		return fakeResult{label: envoyPG, seconds: seconds, timing: "postgres-no-template.jsonl"}
	}
	run := func(id int64) fakeRun {
		return fakeRun{
			id:        id,
			jobs:      []fakeJob{{id: id*10 + 1, name: "envoy-go / envoy-go (leg 5)", seconds: 300, label: "ubuntu-24.04-arm"}},
			artifacts: []fakeArtifact{{name: "bazel-bep-envoy-go-legs-5", cpu: "aarch64", kinds: moved(envoyPG), results: []fakeResult{result(float64(id))}}},
		}
	}
	r := read(t, []fakeRun{run(2), run(3)}, []string{envoyPG + "\tpostgres"}, nil)
	r.wantCode(t, 0)
	// initdb 1.398120 + healthy 0.889540 + template 0; its median 2.5 s leaves 27.5 s to small's 30 s.
	r.wantRecord(t, "| `"+envoyPG+"` | — | postgres | medium | 300 | plain@arm64 | envoy-go | 2, 3 | 2 | 2 | — | 2.500 | 2.288 | 1.398 | 0.702 | 0.890 | 0.000 | — | — | — | — | 27.500 | linux-sandbox |")
}

// A case that a moved target skips and that its last run on the job's server ran is named, from
// each run's test.xml.
func TestACaseAMovedTargetSkipsIsNamed(t *testing.T) {
	onJob := fakeResult{label: pgTarget, seconds: 15, xml: capturedXML}
	own := func(seconds float64) fakeResult {
		r := pg(seconds)
		r.xml = skipsXML
		return r
	}
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{onJob}, nil),
		daemonRun(2, 600, 0, moved(pgTarget), []fakeResult{own(20)}, nil),
		daemonRun(3, 600, 0, moved(pgTarget), []fakeResult{own(21)}, nil),
	}, []string{pgTarget + "\tpostgres"}, nil)
	r.wantCode(t, 0)
	skips := r.section(t, "## Cases a moved target skips that its last run on the job's server ran")
	if want := "| `" + pgTarget + "` | — | " + skippedCase + " | 2, 3 | 1 |"; !strings.Contains(skips, want) {
		t.Errorf("the skips hold no %q:\n%s", want, skips)
	}
	if strings.Contains(skips, ranCase) {
		t.Errorf("the skips name %s, which the moved runs ran:\n%s", ranCase, skips)
	}
}

// The targets the record names as waiting are exactly the kept file's labels, each with the service
// and the bar the record names for it.
func TestTheKeptFileHoldsExactlyTheWaitingTargets(t *testing.T) {
	const bar = "half-limit race@x86-64 165.0s/300s"
	const statBar = "half-limit plain@x86-64 200.0s/300s"
	statResult := func(seconds float64) fakeResult {
		return fakeResult{label: pgStatTarget, seconds: seconds, timing: "postgres.jsonl", log: pgStatLog}
	}
	kinds := moved(pgTarget, pgStatTarget)
	runs := []fakeRun{
		daemonRun(2, 600, 600, kinds, []fakeResult{pg(20), statResult(190), {label: natsTarget, seconds: 2, timing: "nats.jsonl"}}, []fakeResult{pg(160)}),
		daemonRun(3, 600, 600, kinds, []fakeResult{pg(30), statResult(210), {label: natsTarget, seconds: 2, timing: "nats.jsonl"}}, []fakeResult{pg(170)}),
	}
	members := []string{pgTarget + "\tpostgres", pgStatTarget + "\tpostgres", natsTarget + "\tnats"}
	good := []string{
		"# The Postgres targets that wait for a cut on the job's Postgres.",
		pgTarget + "\tpostgres\t" + bar,
		pgStatTarget + "\tpostgres-5433\t" + statBar,
	}
	for _, row := range []struct {
		name string
		kept []string
		want []string // in stderr; none when the file agrees
	}{
		{"agrees", good, nil},
		{"a waiting target missing", []string{good[0], good[2]}, []string{pgTarget, "no line"}},
		{"a line the record does not name", append(slices.Clone(good), natsTarget+"\tpostgres\t"+bar), []string{"services-kept.txt:4", natsTarget, "does not name as waiting"}},
		{"the wrong service", []string{good[0], pgTarget + "\tpostgres-5433\t" + bar, good[2]}, []string{"services-kept.txt:2", pgTarget, "postgres-5433"}},
		{"postgres for the second server", []string{good[0], good[1], pgStatTarget + "\tpostgres\t" + statBar}, []string{"services-kept.txt:3", pgStatTarget}},
		{"another bar", []string{good[0], pgTarget + "\tpostgres\tsuite daemon-go 600s", good[2]}, []string{"services-kept.txt:2", pgTarget, "suite daemon-go 600s"}},
		{"not three fields", []string{good[0], pgTarget + " postgres " + bar, good[2]}, []string{"services-kept.txt:2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := read(t, runs, members, row.kept)
			if row.want == nil {
				r.wantCode(t, 0)
				r.wantRecord(t, pgTarget+"\tpostgres\t"+bar, pgStatTarget+"\tpostgres-5433\t"+statBar)
				return
			}
			r.wantCode(t, 1)
			r.wantStderr(t, row.want...)
			if r.record == "" {
				t.Error("a kept file that disagrees left no record; the record stands and the check fails")
			}
		})
	}
}

// approvedSpec is a well-formed content hash (sha256: and 64 hex digits) that readExceptions
// accepts as a spec version: fixture data, independent of bazel/services-inventory.sh's APPROVED.
const approvedSpec = "sha256:30d59e9abf6a6fcc1e666946597f360e6a9df2138dff4ee9d2202986a8ba3a6d"

// A target that a line of the exceptions file names keeps Docker in a no-sandbox target of its own
// and takes no service URL from the job: it owns no server and keeps none of the job's, so it is
// excepted before any measurement, naming its line's spec version, whether or not it ran and
// whatever bar its results break, and it is neither in the waiting set nor a line the kept file
// needs. Its results stay in the targets table. A malformed line writes no record and names its
// file and line; a missing file changes no line of the record.
func TestAnExceptionsLineExceptsItsTargetBeforeAnyMeasurement(t *testing.T) {
	const core = "//packages/envoy/infra/core:core_image_health_test"
	const bar = "half-limit race@x86-64 165.0s/300s"
	kinds := moved(pgTarget)
	runs := []fakeRun{
		daemonRun(2, 600, 600, kinds, []fakeResult{pg(20)}, []fakeResult{pg(160)}),
		daemonRun(3, 600, 600, kinds, []fakeResult{pg(30)}, []fakeResult{pg(170)}),
	}
	members := []string{pgTarget + "\tpostgres", core + "\tpostgres,nats"}
	comment := "# The image-subject tests that keep Docker in a no-sandbox target of their own."
	pgLine := pgTarget + " docker-subject " + approvedSpec
	coreLine := core + " docker-subject " + approvedSpec
	// The lines the reader wrote for these runs before it read an exceptions file.
	targets := []string{
		"| `" + pgTarget + "` | — | postgres | medium | 300 | plain@x86-64 | daemon-go | 2, 3 | 2 | 2 | — | 25.000 | 4.828 | 1.402 | 0.732 | 0.912 | 2.513 | — | — | — | — | — | linux-sandbox | — | — | — | — | — | — |",
		"| `" + pgTarget + "` | — | postgres | medium | 300 | race@x86-64 | daemon-go | 2, 3 | 2 | 2 | — | 165.000 | 4.828 | 1.402 | 0.732 | 0.912 | 2.513 | — | — | — | — | — | linux-sandbox | — | — | — | — | — | — |",
		"| `" + core + "` | — | postgres, nats | — | — | — | — | — | 0 | 0 |" + dashes(19),
	}
	pgWaits := "| `" + pgTarget + "` | postgres | waits | " + bar + " | its median with its start in race@x86-64, 165.000 s, is over half its limit of 300 s: it keeps the job's server until a cut brings it within its bars |"
	coreNotMeasured := "| `" + core + "` | postgres, nats | not measured | — | no executed result in the runs read |"
	excepted := func(label, classes string) string {
		return "| `" + label + "` | " + classes + " | excepted | — | a line of services-r10-exceptions.txt excepts it from R10 by the approved test-isolation spec version " + approvedSpec +
			": it keeps Docker in a no-sandbox target of its own and takes no service URL from the job, so it owns no server and keeps none of the job's |"
	}
	with := func(lines ...string) []string { return append(slices.Clone(targets), lines...) }
	for _, row := range []struct {
		name       string
		exceptions []string // the exceptions file's lines; nil leaves it missing
		kept       []string
		lines      []string // whole lines of the record
		waiting    string   // in the record's kept-file lines
		summary    string   // the end of stdout
		stderr     []string // when the reader refuses the exceptions file, and writes no record
	}{
		{name: "a missing file changes nothing", kept: []string{pgTarget + "\tpostgres\t" + bar},
			lines: with(pgWaits, coreNotMeasured), waiting: pgTarget + "\tpostgres\t" + bar, summary: ": 2 targets, 1 waiting\n"},
		{name: "a listed target with no executed result is excepted", exceptions: []string{comment, coreLine}, kept: []string{pgTarget + "\tpostgres\t" + bar},
			lines: with(pgWaits, excepted(core, "postgres, nats")), waiting: pgTarget + "\tpostgres\t" + bar, summary: ": 2 targets, 1 waiting\n"},
		{name: "a listed target whose results break a bar is excepted and does not wait", exceptions: []string{comment, coreLine, pgLine},
			lines: with(excepted(pgTarget, "postgres"), excepted(core, "postgres, nats")), waiting: "None.", summary: ": 2 targets, 0 waiting\n"},
		{name: "two fields", exceptions: []string{comment, core + " docker-subject"},
			stderr: []string{`services-r10-exceptions.txt:2 "` + core + ` docker-subject"`, "2 fields separated by spaces, not 3"}},
		{name: "fields separated by tabs", exceptions: []string{comment, core + "\tdocker-subject\t" + approvedSpec},
			stderr: []string{"services-r10-exceptions.txt:2 ", "1 field separated by spaces, not 3"}},
		{name: "another route", exceptions: []string{comment, core + " docker-socket " + approvedSpec},
			stderr: []string{"services-r10-exceptions.txt:2 ", `its route is "docker-socket", not docker-subject`}},
		{name: "a short hash", exceptions: []string{comment, coreLine[:len(coreLine)-1]},
			stderr: []string{"services-r10-exceptions.txt:2 ", `its spec version "` + approvedSpec[:len(approvedSpec)-1] + `" is not sha256: and 64 hex digits`}},
		{name: "a hash of another algorithm after a good line", exceptions: []string{comment, coreLine, pgTarget + " docker-subject sha512:" + approvedSpec[len("sha256:"):]},
			stderr: []string{"services-r10-exceptions.txt:3 ", "is not sha256: and 64 hex digits"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := readExcepting(t, "testdata/workflows", runs, members, row.kept, row.exceptions)
			if row.stderr != nil {
				r.wantCode(t, 1)
				r.wantStderr(t, append(row.stderr, "no record is written")...)
				if r.record != "" || r.stdout != "" {
					t.Errorf("a malformed exceptions file wrote a record; stdout %q, record:\n%s", r.stdout, r.record)
				}
				return
			}
			r.wantCode(t, 0)
			r.wantRecord(t, "names is excepted, one of R10's exceptions: an image-subject test that keeps Docker in a no-sandbox target of its own and takes no service URL from the job")
			for _, line := range row.lines {
				if !strings.Contains(r.record, "\n"+line+"\n") {
					t.Errorf("the record holds no line %q; record:\n%s", line, r.record)
				}
			}
			if got := r.section(t, "## Waiting Postgres targets, as bazel/go/services-kept.txt lines"); !strings.Contains(got, row.waiting) {
				t.Errorf("the kept-file lines hold no %q:\n%s", row.waiting, got)
			}
			if !strings.HasSuffix(r.stdout, row.summary) {
				t.Errorf("stdout %q does not end %q", r.stdout, row.summary)
			}
		})
	}
}

// Each member of the inventory has a line, a member no run ran among them.
func TestEachMemberOfTheInventoryHasALine(t *testing.T) {
	const absent = "//packages/daemon/internal/pause:pause_test"
	const wrapped = "//packages/daemon/internal/projection:projection_test"
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}, {label: wrapped, seconds: 4}}, nil),
	}, []string{pgTarget + "\tpostgres", absent + "\tpostgres", wrapped + "_inner\tpostgres"}, nil)
	r.wantCode(t, 0)
	for _, label := range []string{pgTarget, absent, wrapped} {
		r.decision(t, label)
	}
	r.wantRecord(t, "| `"+absent+"` | — | postgres | — | — | — | — | — | 0 | 0 |")
	if strings.Contains(r.record, wrapped+"_inner") {
		t.Errorf("the record names the inner go_test of %s, where Bazel runs the service_test:\n%s", wrapped, r.record)
	}
}

// A sharded target has a line for each shard: each is a test action with a start of its own.
func TestAShardedTargetHasALineForEachShard(t *testing.T) {
	result := func(shard int, seconds float64) fakeResult {
		r := pg(seconds)
		r.shard, r.shards = shard, 2
		return r
	}
	kinds := moved(pgTarget)
	r := read(t, []fakeRun{
		daemonRun(2, 600, 0, kinds, []fakeResult{result(1, 20), result(2, 40)}, nil),
		daemonRun(3, 600, 0, kinds, []fakeResult{result(1, 22), result(2, 42)}, nil),
	}, []string{pgTarget + "\tpostgres"}, nil)
	r.wantCode(t, 0)
	r.wantRecord(t,
		"| `"+pgTarget+"` | 1 of 2 | postgres | medium | 300 | plain@x86-64 | daemon-go | 2, 3 | 2 | 2 | — | 21.000 |",
		"| `"+pgTarget+"` | 2 of 2 | postgres | medium | 300 | plain@x86-64 | daemon-go | 2, 3 | 2 | 2 | — | 41.000 |",
	)
}

func TestTheCommandLineIsChecked(t *testing.T) {
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"no runs", []string{"--members", "m", "--out", "o"}, "--runs"},
		{"a run that is no number", []string{"--runs", "abc", "--members", "m", "--out", "o"}, "abc"},
		{"an attempt that is no number", []string{"--runs", "1@x", "--members", "m", "--out", "o"}, "1@x"},
		{"a repeated run", []string{"--runs", "1", "1", "--members", "m", "--out", "o"}, "each attempt counts once"},
		{"no out", []string{"--runs", "1", "--members", "m"}, "--out"},
		{"no members", []string{"--runs", "1", "--out", "o"}, "--members"},
		{"an unknown flag", []string{"--runs", "1", "--members", "m", "--out", "o", "--fast"}, "--fast"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(row.args, &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), row.want) {
				t.Errorf("stderr holds no %q:\n%s", row.want, stderr.String())
			}
		})
	}
}

const noServiceTarget = "//packages/envoy/loadtest:loadtest_alone_test"

// noServiceRun is a daemon-go run of the no-service target's result, beside a Postgres member that
// ran without its start; tagged gives the target no-test-services in the run's BEP.
func noServiceRun(id int64, tagged bool, result fakeResult) fakeRun {
	result.label = noServiceTarget
	run := daemonRun(id, 300, 0, nil, []fakeResult{result, {label: pgTarget, seconds: float64(14 + id)}}, nil)
	if tagged {
		run.artifacts[0].tags = map[string][]string{noServiceTarget: {"exclusive", noTestServices}}
	}
	return run
}

var noServiceMembers = []string{noServiceTarget + "\tpostgres,nats,no-service", pgTarget + "\tpostgres"}

// readNoService reads runs of the no-service target in the state of the run that proves its class:
// daemon-go's legs declare no services, and their jobs start no service container.
func readNoService(t *testing.T, runs ...fakeRun) reading {
	t.Helper()
	return readWith(t, withoutServices(t, "daemon-go-legs"), runs, noServiceMembers, nil)
}

// A member of the no-service class that ran tagged and passed with its case run needs no service:
// an outcome apart from not measured, with no start part and no place in the Postgres ranking.
func TestANoServiceTargetNeedsNoServiceAndIsNotRanked(t *testing.T) {
	passed := fakeResult{seconds: 0.061, xml: capturedXML}
	r := readNoService(t, noServiceRun(2, true, passed), noServiceRun(3, true, passed))
	r.wantCode(t, 0)
	if got := r.decision(t, noServiceTarget); !strings.HasPrefix(got, "| `"+noServiceTarget+"` | postgres, nats, no-service | needs no service | — |") {
		t.Errorf("decision %s, want it to need no service", got)
	}
	r.wantRecord(t,
		"| `"+noServiceTarget+"` | — | postgres, nats, no-service | medium | 300 | plain@x86-64 | daemon-go | 2, 3 | 2 | 0 | 0.061 | — | — | — | — | — | — | — | — | — | — |",
		"Smallest Postgres target: `"+pgTarget+"`",
	)
	if ranking := r.section(t, "## Postgres targets by median testAttemptDurationMillis"); strings.Contains(ranking, noServiceTarget) {
		t.Errorf("the ranking names the no-service target:\n%s", ranking)
	}
}

// Results from runs before the tag ran with the job's server URLs, so they show nothing: the target
// is not measured, not a target that needs no service.
func TestANoServiceTargetWithNoTaggedRunIsNotMeasured(t *testing.T) {
	passed := fakeResult{seconds: 0.061, xml: capturedXML}
	r := readNoService(t, noServiceRun(2, false, passed), noServiceRun(3, false, passed))
	r.wantCode(t, 0)
	got := r.decision(t, noServiceTarget)
	if !strings.Contains(got, "| not measured |") || !strings.Contains(got, "0 results that ran tagged no-test-services") {
		t.Errorf("decision %s, want not measured for want of a tagged run", got)
	}
}

// The negative controls: a target that opens a database and is tagged no-test-services fails or
// skips with every server URL empty, and a target that starts a server is no no-service target;
// none of these reads as a target that needs no service.
func TestAFalseNoServiceTargetIsRefused(t *testing.T) {
	for _, row := range []struct {
		name   string
		result fakeResult
		kinds  map[string]string
		want   []string
	}{
		{"a failed test report", fakeResult{seconds: 1, status: "FAILED", xml: "testdata/synthetic/test-failure.xml"}, nil, []string{"ran tagged no-test-services", "its result is FAILED"}},
		{"a case that skipped for want of a database", fakeResult{seconds: 1, xml: skipsXML}, nil, []string{"ran tagged no-test-services", skippedCase + " skipped, its reason naming LEGION_TEST_PG_DSN"}},
		{"a passing result whose report shows a failed case", fakeResult{seconds: 1, xml: "testdata/synthetic/test-failure.xml"}, nil, []string{"TestSamplerHeapReadDelaysNoSample failed"}},
		{"a server's start in its timing file", fakeResult{seconds: 1, xml: capturedXML, timing: "postgres-no-template.jsonl"}, nil, []string{"holds a server's start"}},
		{"a service_test that wraps it", fakeResult{seconds: 1, xml: capturedXML}, moved(noServiceTarget), []string{"ran wrapped in a service_test"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			first, second := noServiceRun(2, true, row.result), noServiceRun(3, true, fakeResult{seconds: 0.061, xml: capturedXML})
			first.artifacts[0].kinds = row.kinds
			r := readNoService(t, first, second)
			r.wantCode(t, 1)
			r.wantStderr(t, append([]string{noServiceTarget, "run 2"}, row.want...)...)
			if r.record != "" {
				t.Errorf("a refused no-service result wrote a record:\n%s", r.record)
			}
		})
	}
}

// A skip that names no service (here a platform's) is no evidence against the class: a tagged run
// with a case that ran and passed, beside such a skip, needs no service, and the record names the
// skipped case. The missing-database skip of TestAFalseNoServiceTargetIsRefused stays refused.
func TestANoServiceTargetKeepsASkipThatNamesNoService(t *testing.T) {
	const platformSkipped = "TestSamplerListensOnAnyLoopbackAddress"
	passed := fakeResult{seconds: 0.412, xml: "testdata/synthetic/test-platform-skip.xml"}
	r := readNoService(t, noServiceRun(2, true, passed), noServiceRun(3, true, passed))
	r.wantCode(t, 0)
	got := r.decision(t, noServiceTarget)
	if !strings.HasPrefix(got, "| `"+noServiceTarget+"` | postgres, nats, no-service | needs no service | — |") ||
		!strings.Contains(got, "skipped for a reason that names no service: "+platformSkipped) {
		t.Errorf("decision %s, want it to need no service and name the platform skip", got)
	}
}

const (
	processOnly    = "//packages/envoy/internal/tests3:tests3_test"
	gcpTarget      = "//packages/envoy/infra/gcp:gcp_test"
	leftTarget     = "//packages/daemon/internal/ompsessions:ompsessions_left_settings_test"
	brokerStore    = "//packages/envoy/internal/cipher/store/storetest:storetest_test"
	serversHeading = "## Servers started as processes"
)

// dashes is n cells that hold no value.
func dashes(n int) string { return strings.Repeat(" — |", n) }

func (r reading) wantDecision(t *testing.T, label, prefix string) {
	t.Helper()
	if got := r.decision(t, label); !strings.HasPrefix(got, prefix) {
		t.Errorf("decision %s, want it to start %s", got, prefix)
	}
}

// A target that starts its servers itself and takes no Postgres or NATS server measured its start
// only where a server started. Results with no services-start.jsonl, or an empty one, measured
// none: the target is not measured, its runs are before the move, and no start of 0 moves it.
func TestAProcessOnlyActionWithNoStartIsNotMeasured(t *testing.T) {
	empty := fakeResult{label: processOnly, seconds: 13, timing: "tests3.jsonl", drop: []string{"process-start", "process-ready"}}
	r := read(t, []fakeRun{
		daemonRun(2, 600, 0, nil, []fakeResult{{label: processOnly, seconds: 12}}, nil),
		daemonRun(3, 600, 0, nil, []fakeResult{empty}, nil),
	}, []string{processOnly + "\trunfiles-binary"}, nil)
	r.wantCode(t, 0)
	r.wantDecision(t, processOnly, "| `"+processOnly+"` | runfiles-binary | not measured | — | plain@x86-64 has 0 results with its start, of 2 executed |")
	r.wantRecord(t,
		"| `"+processOnly+"` | — | runfiles-binary | medium | 300 | plain@x86-64 | daemon-go | 2, 3 | 2 | 0 | 12.500 |"+dashes(11)+" linux-sandbox |"+dashes(4),
		"| daemon-go | 2 | 600 | daemon-go / daemon-go (leg 1) | before the move |",
		"| daemon-go | 3 | 600 | daemon-go / daemon-go (leg 1) | before the move |",
	)
	if servers := r.section(t, serversHeading); !strings.Contains(servers, "None.") {
		t.Errorf("the record names a server that no result started:\n%s", servers)
	}
}

// infra/gcp's cluster tests start nats-server as processes. One complete pair of a nats-server's
// process-start and process-ready is the NATS target's start, with no line of an embedded server.
func TestANATSProcessPairIsARealNATSStart(t *testing.T) {
	result := func(seconds float64) fakeResult {
		// process-nats.jsonl's first server alone.
		return fakeResult{label: gcpTarget, seconds: seconds, timing: "process-nats.jsonl", omit: []int{3, 4, 5, 6, 7, 8}}
	}
	r := read(t, []fakeRun{
		daemonRun(2, 600, 0, nil, []fakeResult{result(30)}, nil),
		daemonRun(3, 600, 0, nil, []fakeResult{result(32)}, nil),
	}, []string{gcpTarget + "\tnats"}, nil)
	r.wantCode(t, 0)
	r.wantDecision(t, gcpTarget, "| `"+gcpTarget+"` | nats | moves | — |")
	// 0.041203917 + 0.083106441 = 0.124310358; it holds no part of an embedded server, which reads —,
	// not 0.
	r.wantRecord(t,
		"| `"+gcpTarget+"` | — | nats | medium | 300 | plain@x86-64 | daemon-go | 2, 3 | 2 | 2 | — | 31.000 | 0.124 |"+dashes(8)+" -1.000 | linux-sandbox | — | 0.041 | 0.083 | — |",
		"| daemon-go | 2 | 600 | daemon-go / daemon-go (leg 1) | with the move |",
	)
}

// ompsessions' left-settings target runs on its own Postgres (rules_itest's phases), and its test
// starts PostgreSQL 16 and a PgBouncer as processes. Its start holds both, each line once: the
// process lines of the PostgreSQL 16 are no part of its own server's initdb or healthy.
func TestPostgresPhasesAndTheServersATestStartsEachCountOnce(t *testing.T) {
	own := func(seconds float64) fakeResult {
		return fakeResult{label: leftTarget, seconds: seconds, timing: "ompsessions-left.jsonl"}
	}
	kinds := moved(leftTarget)
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: leftTarget, seconds: 15}}, nil),
		withCPUs(daemonRun(2, 640, 0, kinds, []fakeResult{own(20)}, nil), 4),
		withCPUs(daemonRun(3, 650, 0, kinds, []fakeResult{own(22)}, nil), 4),
	}, []string{leftTarget + "\tpostgres,runfiles-binary"}, nil)
	r.wantCode(t, 0)
	r.wantDecision(t, leftTarget, "| `"+leftTarget+"` | postgres, runfiles-binary | moves | — |")
	// initdb 1.402311 + healthy 0.912007 + template 2.513408372 = 4.827726372, and the processes
	// 1.871204533 + 0.402117809 + 0.01244187 + 0.020931554 = 2.306695766: 7.134422138, and
	// B = 7.134422138 / 4 + 7.134422138 = 8.918.
	r.wantRecord(t,
		"| `"+leftTarget+"` | — | postgres, runfiles-binary | medium | 300 | plain@x86-64 | daemon-go | 1, 2, 3 | 3 | 2 | 15.000 | 21.000 | 7.134 | 1.402 | 0.732 | 0.912 | 2.513 |"+dashes(5)+" linux-sandbox | — | 1.884 | 0.423 | — |",
		"| `"+leftTarget+"` | — | plain@x86-64 | 2 | 1 | postgres 8301: 1.871 + 0.402; pgbouncer 8320: 0.012 + 0.021 | — | 2.307 | its start |",
		"| daemon-go | 2 | daemon-go / daemon-go (leg 1) | 7.134 | 4 | 7.134 | 8.918 |",
		"| daemon-go | 3 | daemon-go / daemon-go (leg 1) | 7.134 | 4 | 7.134 | 8.918 |",
	)
}

// tests3_test starts its weed servers itself and takes no other server: the pairs of the SeaweedFS
// processes it started are its start, so it is measured, moves, and adds that start to S.
func TestAProcessOnlyActionIsMeasuredByTheServersItStarted(t *testing.T) {
	own := func(seconds float64) fakeResult {
		return fakeResult{label: processOnly, seconds: seconds, timing: "tests3.jsonl"}
	}
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: processOnly, seconds: 9}}, nil),
		withCPUs(daemonRun(2, 640, 0, nil, []fakeResult{own(10)}, nil), 4),
		withCPUs(daemonRun(3, 650, 0, nil, []fakeResult{own(12)}, nil), 4),
	}, []string{processOnly + "\trunfiles-binary"}, nil)
	r.wantCode(t, 0)
	r.wantDecision(t, processOnly, "| `"+processOnly+"` | runfiles-binary | moves | — |")
	// 0.051240338 + 1.204873115 + 0.049917402 + 1.187305662 = 2.493336517, and
	// B = 2.493336517 / 4 + 2.493336517 = 3.117.
	r.wantRecord(t,
		"| `"+processOnly+"` | — | runfiles-binary | medium | 300 | plain@x86-64 | daemon-go | 1, 2, 3 | 3 | 2 | 9.000 | 11.000 | 2.493 |"+dashes(8)+" 19.000 | linux-sandbox | — | 0.101 | 2.392 | — |",
		"| `"+processOnly+"` | — | plain@x86-64 | 2 | 1 | seaweedfs 9501: 0.051 + 1.205; seaweedfs 9502: 0.050 + 1.187 | — | 2.493 | its start |",
		"| daemon-go | 1 | 600 | daemon-go / daemon-go (leg 1) | before the move |",
		"| daemon-go | 2 | 640 | daemon-go / daemon-go (leg 1) | with the move |",
		"| daemon-go | 2 | daemon-go / daemon-go (leg 1) | 2.493 | 4 | 2.493 | 3.117 |",
	)
}

// Half a pair is refused, naming the service and the pid: a process-start with no process-ready
// shows no ready server, and a process-ready with no process-start no measured start.
func TestHalfAProcessPairIsRefusedNamingItsServiceAndPID(t *testing.T) {
	for _, row := range []struct {
		name, label, classes, timing string
		omit                         []int
		kinds                        map[string]string
		want                         string
	}{
		{"a SeaweedFS start with no readiness", processOnly, "runfiles-binary", "tests3.jsonl", []int{4}, nil, "the process-start of seaweedfs pid 9502 has no process-ready"},
		{"a SeaweedFS readiness with no start", processOnly, "runfiles-binary", "tests3.jsonl", []int{1}, nil, "the process-ready of seaweedfs pid 9501 follows no process-start of it"},
		{"a PgBouncer start with no readiness beside its own Postgres", leftTarget, "postgres,runfiles-binary", "ompsessions-left.jsonl", []int{8}, moved(leftTarget), "the process-start of pgbouncer pid 8320 has no process-ready"},
		{"a nats-server start with no readiness", gcpTarget, "nats", "process-nats.jsonl", []int{6}, nil, "the process-start of nats pid 9103 has no process-ready"},
	} {
		t.Run(row.name, func(t *testing.T) {
			result := fakeResult{label: row.label, seconds: 10, timing: row.timing, omit: row.omit}
			r := read(t, []fakeRun{daemonRun(2, 600, 0, row.kinds, []fakeResult{result}, nil)}, []string{row.label + "\t" + row.classes}, nil)
			r.wantCode(t, 1)
			r.wantStderr(t, row.label, row.want)
			if r.record != "" {
				t.Errorf("a refused result wrote a record:\n%s", r.record)
			}
		})
	}
}

// A NATS target whose cluster test starts three nats-server processes and restarts one keeps the
// cost of each start: four pairs, summed, each named in the record, none averaged with another.
func TestEveryServerAndRestartOfATargetCounts(t *testing.T) {
	own := func(seconds float64) fakeResult {
		return fakeResult{label: gcpTarget, seconds: seconds, timing: "process-nats.jsonl"}
	}
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: gcpTarget, seconds: 2}}, nil),
		withCPUs(daemonRun(2, 640, 0, nil, []fakeResult{own(30)}, nil), 4),
		withCPUs(daemonRun(3, 650, 0, nil, []fakeResult{own(32)}, nil), 4),
	}, []string{gcpTarget + "\tnats"}, nil)
	r.wantCode(t, 0)
	// process-start 0.041203917 + 0.039811204 + 0.040522871 + 0.038904113 = 0.160442105 and
	// process-ready 0.083106441 + 0.091402873 + 0.088617005 + 0.102318562 = 0.365444881: 0.525886986,
	// and B = 0.525886986 / 4 + 0.525886986 = 0.657.
	r.wantRecord(t,
		"| `"+gcpTarget+"` | — | nats | medium | 300 | plain@x86-64 | daemon-go | 1, 2, 3 | 3 | 2 | 2.000 | 31.000 | 0.526 |"+dashes(8)+" -1.000 | linux-sandbox | — | 0.160 | 0.365 | — |",
		"| `"+gcpTarget+"` | — | plain@x86-64 | 3 | 1 | nats 9101: 0.041 + 0.083; nats 9102: 0.040 + 0.091; nats 9103: 0.041 + 0.089; nats 9140: 0.039 + 0.102 | — | 0.526 | its start |",
		"| daemon-go | 3 | daemon-go / daemon-go (leg 1) | 0.526 | 4 | 0.526 | 0.657 |",
	)
}

// A preparation readies no server: a process-only result whose file holds only storetest.jsonl's
// pristine initdb measured no start, so its target is not measured and the record lists no start.
func TestAPreparationAloneIsNoStartOfAProcessOnlyAction(t *testing.T) {
	prepared := func(seconds float64) fakeResult {
		return fakeResult{label: processOnly, seconds: seconds, timing: "storetest.jsonl",
			drop: []string{"initdb", "start", "healthy", "template", "process-start", "process-ready"}}
	}
	r := read(t, []fakeRun{
		daemonRun(2, 600, 0, nil, []fakeResult{prepared(12)}, nil),
		daemonRun(3, 600, 0, nil, []fakeResult{prepared(13)}, nil),
	}, []string{processOnly + "\trunfiles-binary"}, nil)
	r.wantCode(t, 0)
	r.wantDecision(t, processOnly, "| `"+processOnly+"` | runfiles-binary | not measured | — | plain@x86-64 has 0 results with its start, of 2 executed |")
	if servers := r.section(t, serversHeading); strings.Contains(servers, processOnly) {
		t.Errorf("the record names a start of %s, which only prepared one:\n%s", processOnly, servers)
	}
}

// A waiting Postgres target keeps the job's Postgres, and its test still starts its own servers as
// processes (the broker storetest's ownServer, after its pristine initdb). Its results in that
// state record those starts, which S counts, and they are no measurement of its own Postgres. Its
// moved results count the preparation once in their start, beside the two starts.
func TestAWaitingTargetsProcessesOnTheJobsPostgresAreRecordedAndCounted(t *testing.T) {
	const bar = "half-limit plain@x86-64 165.0s/300s"
	own := func(seconds float64) fakeResult {
		return fakeResult{label: brokerStore, seconds: seconds, timing: "storetest.jsonl"}
	}
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: brokerStore, seconds: 15}}, nil),
		daemonRun(2, 640, 0, moved(brokerStore), []fakeResult{own(160)}, nil),
		daemonRun(3, 640, 0, moved(brokerStore), []fakeResult{own(170)}, nil),
		// The state it keeps: its kind is go_test (the job's Postgres), and its template is made there.
		withCPUs(daemonRun(4, 650, 0, nil, []fakeResult{{label: brokerStore, seconds: 20, timing: "storetest.jsonl", drop: []string{"initdb", "start", "healthy"}}}, nil), 4),
	}, []string{brokerStore + "\tpostgres,runfiles-binary"}, []string{brokerStore + "\tpostgres\t" + bar})
	r.wantCode(t, 0)
	r.wantDecision(t, brokerStore, "| `"+brokerStore+"` | postgres, runfiles-binary | waits | "+bar+" |")
	// Its own Postgres 1.398120 + 0.889540 + 2.48812011 = 4.77578011, and its processes
	// 1.204417352 + 0.610338027 + 0.301926114 + 0.598201776 + 0.288114503 = 3.002997772: 7.778777882.
	// Run 4 keeps the job's Postgres and starts the processes, 3.002997772 s, and
	// B = 3.002997772 / 4 + 3.002997772 = 3.754.
	r.wantRecord(t,
		"| `"+brokerStore+"` | — | postgres, runfiles-binary | medium | 300 | plain@x86-64 | daemon-go | 1, 2, 3, 4 | 4 | 2 | 17.500 | 165.000 | 7.779 | 1.398 | 0.702 | 0.890 | 2.488 |"+dashes(4)+" -135.000 | linux-sandbox | 3.003 | 1.209 | 0.590 | 1.204 |",
		"| `"+brokerStore+"` | — | plain@x86-64 | 2 | 1 | postgres 7748: 0.610 + 0.302; postgres 7790: 0.598 + 0.288 | postgres 7731: 1.204 | 3.003 | its start |",
		"| `"+brokerStore+"` | — | plain@x86-64 | 4 | 1 | postgres 7748: 0.610 + 0.302; postgres 7790: 0.598 + 0.288 | postgres 7731: 1.204 | 3.003 | its start with the job's Postgres |",
		"| daemon-go | 4 | daemon-go / daemon-go (leg 1) | 3.003 | 4 | 3.003 | 3.754 |",
	)
}

// An explicit no-service target has no start: its results that passed with no server show none,
// the process parts among them, and a result whose test started a server as a process contradicts
// its class and is refused.
func TestANoServiceTargetHasNoProcessStartAndRefusesOne(t *testing.T) {
	passed := fakeResult{seconds: 0.061, xml: capturedXML}
	r := readNoService(t, noServiceRun(2, true, passed), noServiceRun(3, true, passed))
	r.wantCode(t, 0)
	r.wantDecision(t, noServiceTarget, "| `"+noServiceTarget+"` | postgres, nats, no-service | needs no service | — |")
	r.wantRecord(t, "| `"+noServiceTarget+"` | — | postgres, nats, no-service | medium | 300 | plain@x86-64 | daemon-go | 2, 3 | 2 | 0 | 0.061 |"+dashes(11)+" linux-sandbox |"+dashes(4))
	if servers := r.section(t, serversHeading); strings.Contains(servers, noServiceTarget) {
		t.Errorf("the record names a start of the no-service target:\n%s", servers)
	}

	started := fakeResult{seconds: 0.061, xml: capturedXML, timing: "tests3.jsonl"}
	refused := readNoService(t, noServiceRun(2, true, started), noServiceRun(3, true, passed))
	refused.wantCode(t, 1)
	refused.wantStderr(t, noServiceTarget, "run 2", "holds a server's start (process-start at line 1, process-ready at line 2)")
	if refused.record != "" {
		t.Errorf("a refused no-service result wrote a record:\n%s", refused.record)
	}
}

// A wrapped member is three lines of the inventory's list: its go_test <name>_inner (postgres),
// the sh_test <name>_run and the service_test <name>, whose Postgres service puts it in the
// runfiles-binary class. They are one member with the classes of all three, so a moved Postgres
// target is measured by its Postgres start, not taken for a target that starts its servers itself
// with a start of 0.
func TestAWrappedMembersLinesAreOneMemberWithEachClass(t *testing.T) {
	kinds := moved(pgTarget)
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}}, nil),
		daemonRun(2, 600, 0, kinds, []fakeResult{pg(20)}, nil),
		daemonRun(3, 600, 0, kinds, []fakeResult{pg(22)}, nil),
	}, []string{pgTarget + "\trunfiles-binary", pgTarget + "_inner\tpostgres", pgTarget + "_run\trunfiles-binary"}, nil)
	r.wantCode(t, 0)
	r.wantDecision(t, pgTarget, "| `"+pgTarget+"` | postgres, runfiles-binary | moves | — |")
	// postgres.jsonl: initdb 1.402311 + healthy 0.912007 + template 2.513408372 = 4.827726372.
	r.wantRecord(t, "| `"+pgTarget+"` | — | postgres, runfiles-binary | medium | 300 | plain@x86-64 | daemon-go | 1, 2, 3 | 3 | 2 | 15.000 | 21.000 | 4.828 | 1.402 |")
	if strings.Contains(r.record, pgTarget+"_") {
		t.Errorf("the record names the inner go_test or the sh_test of %s, where Bazel runs the service_test:\n%s", pgTarget, r.record)
	}
}

// withRace adds to run the race job of daemon-go, whose command (as fakeArtifact's) selected unrun
// and ran no attempt of it.
func withRace(run fakeRun, command string, unrun fakeUnrun) fakeRun {
	run.jobs = append(run.jobs, fakeJob{id: run.id*10 + 2, name: "daemon-go / daemon-go-race (daemon 1)", seconds: 600})
	run.artifacts = append(run.artifacts, fakeArtifact{name: "bazel-bep-daemon-go-race-daemon-1", configs: []string{"race"},
		kinds: run.artifacts[0].kinds, tags: run.artifacts[0].tags, command: command, unrun: []fakeUnrun{unrun}})
	return run
}

// A configuration that a test command selected a target in is one CI runs it in, whether or not an
// attempt of it ran there. Two plain results with its start do not move a target whose race job
// selected it and ran no attempt (its build or its analysis failed): it is not measured, its line
// naming race, and no result stands in for the attempt. A job that only built the target selected
// no test of it, so the plain results alone decide.
func TestAConfigurationThatSelectedATargetAndRanNoAttemptIsNotMeasured(t *testing.T) {
	const missing = "| `" + pgTarget + "` | postgres | not measured | — | race@x86-64 has 0 results with its start, of 0 executed |"
	kinds := moved(pgTarget)
	for _, row := range []struct {
		name, command, how, decision string
	}{
		{"its race build failed", "", "build", missing},
		{"its race analysis failed", "", "analysis", missing},
		{"its race job only built it", "build", "built", "| `" + pgTarget + "` | postgres | moves | — |"},
	} {
		t.Run(row.name, func(t *testing.T) {
			unrun := fakeUnrun{label: pgTarget, how: row.how}
			r := read(t, []fakeRun{
				daemonRun(1, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}}, nil),
				withRace(daemonRun(2, 600, 0, kinds, []fakeResult{pg(20)}, nil), row.command, unrun),
				withRace(daemonRun(3, 600, 0, kinds, []fakeResult{pg(22)}, nil), row.command, unrun),
			}, []string{pgTarget + "\tpostgres"}, nil)
			r.wantCode(t, 0)
			r.wantDecision(t, pgTarget, row.decision)
			race := "| `" + pgTarget + "` | — | postgres | medium | 300 | race@x86-64 | — | — | 0 | 0 |" + dashes(19) + "\n"
			if got := strings.Contains(r.record, race); got != (row.decision == missing) {
				t.Errorf("the record holds the race line %q: %v, want %v; record:\n%s", race, got, row.decision == missing, r.record)
			}
		})
	}
	t.Run("a no-service target", func(t *testing.T) {
		passed := fakeResult{seconds: 0.061, xml: capturedXML}
		unrun := fakeUnrun{label: noServiceTarget, how: "build"}
		r := readNoService(t, withRace(noServiceRun(2, true, passed), "", unrun), withRace(noServiceRun(3, true, passed), "", unrun))
		r.wantCode(t, 0)
		r.wantDecision(t, noServiceTarget, "| `"+noServiceTarget+"` | postgres, nats, no-service | not measured | — | race@x86-64 has 0 results that ran tagged no-test-services")
	})
}

// A BEP file whose started event names no command cannot show which members it selected to test,
// so the reader refuses it rather than read its results alone.
func TestABEPThatNamesNoCommandIsRefused(t *testing.T) {
	run := daemonRun(2, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}}, nil)
	run.artifacts[0].command = "-"
	r := read(t, []fakeRun{run}, []string{pgTarget + "\tpostgres"}, nil)
	r.wantCode(t, 1)
	r.wantStderr(t, "run 2, bazel-bep-daemon-go-legs-1: its bep.json names no command")
	if r.record != "" {
		t.Errorf("a refused run wrote a record:\n%s", r.record)
	}
}

const (
	filesTarget  = "//packages/envoy/internal/dispatch/files:files_test"
	storetestXML = "testdata/synthetic/test-storetest.xml"
)

// Each itest_service that svcinit starts for a service_test needs its start in the result's
// services-start.jsonl, by the pid svcinit names for it: the Postgres phases of
// //bazel/postgres:server, or the process-start and process-ready of //bazel/seaweedfs:server. The
// captured pod run shows that pg_server.sh's lines carry svcinit's pid, and that its SeaweedFS wrote
// no line yet.
func TestEachServiceSvcinitStartedNeedsItsStartByItsPID(t *testing.T) {
	smoke := fakeResult{label: filesTarget, seconds: 17.736, log: smokeDir + "/test.txt", timing: smokeDir + "/services-start.jsonl", xml: smokeDir + "/test.xml"}
	for _, row := range []struct {
		name      string
		log       string // "" keeps the capture's
		timing    string // "" keeps the capture's
		want, not []string
	}{
		{"the captured run, whose SeaweedFS wrote no line", "", "", []string{filesTarget, "svcinit started //bazel/seaweedfs:server (pid 38287), and its services-start.jsonl holds no start of that pid"}, []string{"//bazel/postgres:server (pid"}},
		{"with SeaweedFS's pair of svcinit's pid", "", "files-seaweedfs.jsonl", nil, nil},
		{"Postgres lines of another pid", "", "postgres.jsonl", []string{filesTarget, "svcinit started //bazel/postgres:server (pid 38286), and its services-start.jsonl holds no start of that pid", "//bazel/seaweedfs:server (pid 38287)"}, nil},
		{"a test.log that names no pid", "testdata/synthetic/test-svcinit-terse.txt", "postgres.jsonl", []string{filesTarget, "svcinit started //bazel/postgres:server, and its test.log names no pid of it"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			result := smoke
			if row.log != "" {
				result.log = row.log
			}
			if row.timing != "" {
				result.timing = row.timing
			}
			r := read(t, []fakeRun{daemonRun(2, 600, 0, moved(filesTarget), []fakeResult{result}, nil)}, []string{filesTarget + "\tpostgres,runfiles-binary"}, nil)
			if row.want == nil {
				r.wantCode(t, 0)
				// initdb 3.253132 + healthy 0.556315 + template 13.445319519, and SeaweedFS's
				// 0.014233871 + 9.751080916 = 9.765314787: 27.020081306.
				r.wantRecord(t,
					"| `"+filesTarget+"` | — | postgres, runfiles-binary | medium | 300 | plain@x86-64 | daemon-go | 2 | 1 | 1 | — | 17.736 | 27.020 | 3.253 | 0.437 | 0.556 | 13.445 |",
					"| `"+filesTarget+"` | — | plain@x86-64 | 2 | 1 | seaweedfs 38287: 0.014 + 9.751 | — | 9.765 | its start |",
				)
				return
			}
			r.wantCode(t, 1)
			r.wantStderr(t, row.want...)
			for _, text := range row.not {
				if strings.Contains(r.stderr, text) {
					t.Errorf("stderr holds %q; stderr:\n%s", text, r.stderr)
				}
			}
		})
	}
}

// The owner's control: a copy of the broker storetest's result that drops ownServer's process
// start but keeps the target's Postgres lines fails, naming the target and the server. Its go_test
// declares, by a tag, each top-level test that starts a server itself, and each such test that
// passed must have its start. The runfiles-binary class alone declares nothing (a wrapped target
// reaches the pinned Postgres through its service), and an action that did not run a declared
// test owes nothing for it.
func TestADroppedOwnServerStartIsRefusedNamingTheTargetAndTheServer(t *testing.T) {
	declared := []string{"no-sandbox", "requires-network",
		"starts-process:postgres:TestABuilderBehindAHeldTemplateLockGivesUpNamingIt",
		"starts-process:postgres:TestTheTemplateLockIsTheServersWhateverDatabaseTheURLNames"}
	passed := "TestABuilderBehindAHeldTemplateLockGivesUpNamingIt, TestTheTemplateLockIsTheServersWhateverDatabaseTheURLNames passed"
	pairs := []string{"process-start", "process-ready"}
	for _, row := range []struct {
		name, xml string
		tags      []string
		omit      []int
		drop      []string
		want      []string // in stderr; none when the reader takes the result
	}{
		{"both ownServer starts", storetestXML, declared, nil, nil, nil},
		{"one ownServer start dropped", storetestXML, declared, []int{6, 7}, nil, []string{brokerStore, passed, "each starts a postgres server itself", "holds 1 start of a postgres server its tests started, fewer than 2"}},
		{"both dropped, its Postgres lines kept", storetestXML, declared, nil, pairs, []string{brokerStore, passed, "holds 0 starts of a postgres server its tests started, fewer than 2"}},
		{"no declaration: the class requires no process", storetestXML, []string{"no-sandbox"}, nil, pairs, nil},
		{"an action that ran neither declared test", capturedXML, declared, nil, pairs, nil},
		{"a declaration of no known service", storetestXML, append(slices.Clone(declared), "starts-process:postgress:TestEachURLIsAMigratedDatabaseOfItsOwn"), nil, nil, []string{brokerStore, `"starts-process:postgress:TestEachURLIsAMigratedDatabaseOfItsOwn"`}},
		{"a declaration of a subtest", storetestXML, append(slices.Clone(declared), "starts-process:postgres:TestTheTemplateLockIsTheServersWhateverDatabaseTheURLNames/postgres"), nil, nil, []string{brokerStore, `"starts-process:postgres:TestTheTemplateLockIsTheServersWhateverDatabaseTheURLNames/postgres"`}},
		{"a declaration with an invalid identifier", storetestXML, append(slices.Clone(declared), "starts-process:postgres:Test-invalid"), nil, nil, []string{brokerStore, `"starts-process:postgres:Test-invalid"`}},
		{"a name go test does not discover", storetestXML, append(slices.Clone(declared), "starts-process:postgres:Testinvalid"), nil, nil, []string{brokerStore, `"starts-process:postgres:Testinvalid"`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := daemonRun(2, 600, 0, moved(brokerStore), []fakeResult{{label: brokerStore, seconds: 30, timing: "storetest.jsonl", omit: row.omit, drop: row.drop, xml: row.xml}}, nil)
			run.artifacts[0].tags = map[string][]string{brokerStore: row.tags}
			r := read(t, []fakeRun{run}, []string{brokerStore + "\tpostgres,runfiles-binary"}, nil)
			if row.want == nil {
				r.wantCode(t, 0)
				return
			}
			r.wantCode(t, 1)
			r.wantStderr(t, row.want...)
		})
	}
}

// The tag empties every server URL of the action's env and says nothing of its job: a tagged
// result counts only from a job whose workflow declares no services and whose jobs API shows no
// Initialize containers step. A job that declares its Postgres, or one that started a container all
// the same, shows nothing either way, and the target stays not measured.
func TestANoServiceResultCountsOnlyFromAJobWithNoServiceContainer(t *testing.T) {
	passed := fakeResult{seconds: 0.061, xml: capturedXML}
	containers := func(run fakeRun) fakeRun {
		run.jobs[0].containers = true
		return run
	}
	for _, row := range []struct {
		name, workflows string
		runs            []fakeRun
	}{
		{"a job whose workflow declares its Postgres", "testdata/workflows", []fakeRun{noServiceRun(2, true, passed), noServiceRun(3, true, passed)}},
		{"a job that started a service container", withoutServices(t, "daemon-go-legs"), []fakeRun{containers(noServiceRun(2, true, passed)), containers(noServiceRun(3, true, passed))}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := readWith(t, row.workflows, row.runs, noServiceMembers, nil)
			r.wantCode(t, 0)
			got := r.decision(t, noServiceTarget)
			for _, want := range []string{
				"| not measured |",
				"plain@x86-64 has 0 results that ran tagged no-test-services in a job with no service container on its GitHub surface",
				"(2 more did so in a job whose workflow declares services or whose jobs API shows an Initialize containers step",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("decision %s holds no %q", got, want)
				}
			}
		})
	}
}

// A member labelled no-service whose tests start an embedded NATS server is no no-service target:
// its services-start.jsonl holds that server's lines, and the reader refuses it, naming each part's
// first line, its nats-start among them.
func TestANATSStartingMemberLabelledNoServiceIsRefused(t *testing.T) {
	started := fakeResult{seconds: 0.5, xml: capturedXML, timing: "nats.jsonl"}
	r := readNoService(t, noServiceRun(2, true, started), noServiceRun(3, true, fakeResult{seconds: 0.061, xml: capturedXML}))
	r.wantCode(t, 1)
	r.wantStderr(t, noServiceTarget, "run 2", "holds a server's start (nats-start at line 1, nats-jetstream at line 2, nats-ready at line 3, nats-accounts at line 6)")
	if r.record != "" {
		t.Errorf("a refused no-service result wrote a record:\n%s", r.record)
	}
}

const leg1 = "daemon-go / daemon-go (leg 1)"

var pgMembers = []string{pgTarget + "\tpostgres"}

// beforeRun is a run of daemon-go before the move, its path over 480 s.
func beforeRun() fakeRun {
	return daemonRun(1, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}}, nil)
}

// One Bazel invocation counts once, however many snapshots hold it: run R and run R@1 of its only
// attempt download the same files, so its one execution is one result, fewer than the two the
// target needs, and the record names the copy it read no result from. Two executions still move it.
func TestTwoCopiesOfOneExecutionAreOneResult(t *testing.T) {
	run := daemonRun(2, 600, 0, moved(pgTarget), []fakeResult{pg(20)}, nil)
	run.artifacts[0].uuid = "invocation-of-run-2"
	alias := run
	alias.attempt = 1
	r := read(t, []fakeRun{beforeRun(), run, alias}, pgMembers, nil)
	r.wantCode(t, 0)
	r.wantDecision(t, pgTarget, "| `"+pgTarget+"` | postgres | not measured | — | plain@x86-64 has 1 result with its start, of 2 executed |")
	r.wantRecord(t, "- run 2@1, bazel-bep-daemon-go-legs-1 holds the same Bazel invocation (invocation-of-run-2) as run 2, bazel-bep-daemon-go-legs-1, which the record reads: this copy adds no result")

	second := daemonRun(3, 600, 0, moved(pgTarget), []fakeResult{pg(22)}, nil)
	genuine := read(t, []fakeRun{beforeRun(), run, second}, pgMembers, nil)
	genuine.wantCode(t, 0)
	genuine.wantDecision(t, pgTarget, "| `"+pgTarget+"` | postgres | moves | — |")
}

// A job-only re-run uploads its artifact over the earlier attempt's. Run R@1 downloaded after the
// re-run holds attempt 2's files under attempt 1's job: that command ran outside the job, so R@1
// reads nothing of it, the record says attempt 1's own files are in no snapshot, and R@2 reads the
// one execution once, which is fewer than two.
func TestAnOverwrittenAttemptsArtifactIsReadOnlyUnderItsOwnJob(t *testing.T) {
	rerun := fakeArtifact{name: "bazel-bep-daemon-go-legs-1", kinds: moved(pgTarget), results: []fakeResult{pg(20)}, uuid: "attempt-2", offset: 3600}
	first := fakeRun{id: 2, attempt: 1, jobs: []fakeJob{{id: 21, name: leg1, seconds: 600}}, artifacts: []fakeArtifact{rerun}}
	second := fakeRun{id: 2, attempt: 2, jobs: []fakeJob{{id: 22, name: leg1, seconds: 600, offset: 3600}}, artifacts: []fakeArtifact{rerun}}
	r := read(t, []fakeRun{beforeRun(), first, second}, pgMembers, nil)
	r.wantCode(t, 0)
	r.wantDecision(t, pgTarget, "| `"+pgTarget+"` | postgres | not measured | — | plain@x86-64 has 1 result with its start, of 2 executed |")
	r.wantRecord(t,
		"- run 2@1, bazel-bep-daemon-go-legs-1: its Bazel command (invocation attempt-2, started 2026-12-06T03:00:00.000Z) ran outside each job this jobs API lists for it, job 21 (attempt 1, 2026-12-06T02:00:00.000Z to 2026-12-06T02:10:05.000Z)",
		"the record reads no result of it here, and reads them under run 2@2, bazel-bep-daemon-go-legs-1 (job 22, attempt 2); job 21's own files of attempt 1 are in no snapshot read",
	)
}

// The jobs API gives whole seconds, cut down, so a test that ended in the last second of its job
// belongs to it; one that ended a second after the job's completion did not run in it.
func TestATestInItsJobsLastSecondIsItsJobs(t *testing.T) {
	for _, row := range []struct {
		name    string
		seconds float64 // the job runs 100 s and completes 5 s after its last step
		stale   bool
	}{
		{"in the job's last second", 105.7, false},
		{"a second after the job", 106, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := daemonRun(2, 100, 0, moved(pgTarget), []fakeResult{pg(row.seconds)}, nil)
			r := read(t, []fakeRun{run}, pgMembers, nil)
			r.wantCode(t, 0)
			if got := strings.Contains(r.record, "ran outside each job this jobs API lists for it"); got != row.stale {
				t.Errorf("the record names the artifact as another attempt's: %v, want %v; record:\n%s", got, row.stale, r.record)
			}
		})
	}
}

// A job-only re-run of leg 1 runs one new execution, and its attempt carries the race job's files
// from attempt 1. Read beside the snapshot saved before the re-run, leg 1 has two executions, each
// read once, so its target moves; the race execution is one result though both snapshots hold it,
// whichever is read first, and whether or not the later attempt's jobs API lists the carried job.
func TestAJobOnlyRerunAddsOneResultAndCarriedFilesAddNone(t *testing.T) {
	const race = "daemon-go / daemon-go-race (daemon 1)"
	kinds := moved(pgTarget)
	carried := fakeArtifact{name: "bazel-bep-daemon-go-race-daemon-1", configs: []string{"race"}, results: []fakeResult{natsResult(2)}, uuid: "race-attempt-1"}
	saved := fakeRun{id: 7, attempt: 1,
		jobs: []fakeJob{{id: 71, name: leg1, seconds: 600}, {id: 72, name: race, seconds: 600}},
		artifacts: []fakeArtifact{
			{name: "bazel-bep-daemon-go-legs-1", kinds: kinds, results: []fakeResult{pg(20)}, uuid: "leg-1-attempt-1"},
			carried,
		}}
	rerun := func(listsCarried bool) fakeRun {
		run := fakeRun{id: 7, attempt: 2,
			jobs: []fakeJob{{id: 73, name: leg1, seconds: 600, offset: 3600}},
			artifacts: []fakeArtifact{
				{name: "bazel-bep-daemon-go-legs-1", kinds: kinds, results: []fakeResult{pg(22)}, uuid: "leg-1-attempt-2", offset: 3600},
				carried,
			}}
		if listsCarried {
			run.jobs = append(run.jobs, fakeJob{id: 72, name: race, seconds: 600, attempt: 1})
		}
		return run
	}
	members := []string{pgTarget + "\tpostgres", natsTarget + "\tnats"}
	for _, row := range []struct {
		name       string
		runs       []fakeRun
		copy, read string // the copy of the race files the record reads no result from; the runs read
	}{
		{"the attempt lists the carried job", []fakeRun{beforeRun(), saved, rerun(true)}, "run 7@2", "1, 7@1, 7@2"},
		{"the later attempt read first", []fakeRun{beforeRun(), rerun(true), saved}, "run 7@1", "1, 7@2, 7@1"},
		{"the attempt lists no carried job", []fakeRun{beforeRun(), rerun(false), saved}, "run 7@2", "1, 7@2, 7@1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := read(t, row.runs, members, nil)
			r.wantCode(t, 0)
			r.wantDecision(t, pgTarget, "| `"+pgTarget+"` | postgres | moves | — |")
			r.wantDecision(t, natsTarget, "| `"+natsTarget+"` | nats | not measured | — | race@x86-64 has 1 result with its start, of 1 executed |")
			r.wantRecord(t, "- "+row.copy+", bazel-bep-daemon-go-race-daemon-1 holds the same Bazel invocation (race-attempt-1) as ")
			r.wantRecord(t, "| `"+pgTarget+"` | — | postgres | medium | 300 | plain@x86-64 | daemon-go | "+row.read+" | 3 | 2 | 15.000 | 21.000 |")
		})
	}
}

// A suite job that failed, was cancelled or had not ended stops its run time short: the run reads
// no work path, so it shows neither that the suite is within 480 s nor that it is over, no S or B
// comes from it, and a Postgres target whose start that run holds is not measured, not moved. A
// re-run that finished replaces the earlier attempt of its job, and an unfinished job of another
// suite is no job of this one.
func TestAnUnfinishedSuiteJobGivesNoWorkPath(t *testing.T) {
	for _, row := range []struct {
		name     string
		jobs     []fakeJob // added to each run with the move
		inBefore bool      // added to the run before the move instead
		decision string
		unread   string // the record's line of each run with the move: "" when it reads its path
	}{
		{"a cancelled matrix leg", []fakeJob{{id: 5, name: "daemon-go / daemon-go (leg 2)", seconds: 100, conclusion: "cancelled"}}, false,
			"run 2 holds its start in plain@x86-64, and its suite daemon-go did not finish there (daemon-go / daemon-go (leg 2) (attempt 1) ended cancelled)",
			"with the move; not measured, its suite did not finish: daemon-go / daemon-go (leg 2) (attempt 1) ended cancelled |"},
		{"a failed race job", []fakeJob{{id: 5, name: "daemon-go / daemon-go-race (daemon 1)", seconds: 50, conclusion: "failure"}}, false,
			"its suite daemon-go did not finish there (daemon-go / daemon-go-race (daemon 1) (attempt 1) ended failure)",
			"with the move; not measured, its suite did not finish: daemon-go / daemon-go-race (daemon 1) (attempt 1) ended failure |"},
		{"a leg still running", []fakeJob{{id: 5, name: "daemon-go / daemon-go (leg 3)", seconds: 30, status: "in_progress"}}, false,
			"its suite daemon-go did not finish there (daemon-go / daemon-go (leg 3) (attempt 1) still in_progress)",
			"with the move; not measured, its suite did not finish: daemon-go / daemon-go (leg 3) (attempt 1) still in_progress |"},
		{"a cancelled leg before the move", []fakeJob{{id: 5, name: "daemon-go / daemon-go (leg 2)", seconds: 100, conclusion: "cancelled"}}, true,
			"suite daemon-go: no work path before the move", ""},
		{"a failed leg that its re-run finished", []fakeJob{
			{id: 5, name: "daemon-go / daemon-go (leg 2)", seconds: 100, conclusion: "failure", attempt: 1},
			{id: 6, name: "daemon-go / daemon-go (leg 2)", seconds: 300, attempt: 2, offset: 900},
		}, false, "| moves | — |", ""},
		{"another suite's cancelled job", []fakeJob{{id: 5, name: "envoy-go / envoy-go (leg 1)", seconds: 100, conclusion: "cancelled"}}, false,
			"| moves | — |", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			with := func(id int64) fakeRun {
				run := daemonRun(id, 640, 0, moved(pgTarget), []fakeResult{pg(float64(18 + id))}, nil)
				if !row.inBefore {
					for _, job := range row.jobs {
						job.id += id * 10
						run.jobs = append(run.jobs, job)
					}
				}
				return run
			}
			before := beforeRun()
			if row.inBefore {
				for _, job := range row.jobs {
					job.id += 10
					before.jobs = append(before.jobs, job)
				}
			}
			r := read(t, []fakeRun{before, with(2), with(3)}, pgMembers, nil)
			r.wantCode(t, 0)
			if got := r.decision(t, pgTarget); !strings.Contains(got, row.decision) {
				t.Errorf("decision %s holds no %q", got, row.decision)
			}
			if row.unread == "" {
				return
			}
			r.wantRecord(t, row.unread,
				"| daemon-go | — | not measured: no run read in which the suite finished ran a target of it on its own servers | — | — | — | — |",
				"; 2 runs of it read no work path, since a job of the suite did not finish there |",
			)
			if strings.Contains(r.record, "| daemon-go | 2 | daemon-go / daemon-go (leg 1) |") {
				t.Errorf("the record gives S for a run whose suite did not finish:\n%s", r.record)
			}
		})
	}
}

func timingInput(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "services-start.jsonl")
	writeFile(t, path, []byte(data))
	return path
}

// mutateTimingRows derives test controls from original bytes. Returning false removes a row.
func mutateTimingRows(t *testing.T, data string, mutate func(int, map[string]any) bool) string {
	t.Helper()
	var result strings.Builder
	for i, text := range strings.Split(strings.TrimSpace(data), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(text), &row); err != nil {
			t.Fatal(err)
		}
		if mutate(i+1, row) {
			result.WriteString(jsonLine(t, row))
		}
	}
	return result.String()
}

func serviceLogInput(t *testing.T, services ...startedService) string {
	t.Helper()
	var log strings.Builder
	for _, service := range services {
		fmt.Fprintf(&log, "00:00:00.000001 Starting @@%s []\n", service.Label)
		fmt.Fprintf(&log, "00:00:00.000002 CMD Healthchecking @@%s (pid %d) : ready\n", service.Label, service.PID)
	}
	path := filepath.Join(t.TempDir(), "test.log")
	writeFile(t, path, []byte(log.String()))
	return path
}

func TestWaitingStartsFromOwnedSamples(t *testing.T) {
	pgData := readFile(t, "testdata/synthetic/services-start/postgres.jsonl")
	natsData := readFile(t, "testdata/captured/producer-timing/nats-embedded.jsonl")
	processData := readFile(t, "testdata/synthetic/services-start/storetest.jsonl")
	weedData := readFile(t, "testdata/synthetic/services-start/files-seaweedfs.jsonl")
	const bar = "half-limit plain@x86-64 165.0s/300s"
	for _, row := range []struct {
		name, data string
		part       string
		want       float64
	}{
		{"shared Postgres phases and template are excluded", pgData, "", 0},
		{"embedded launch", natsData, "nats-start", 0.001828776 + 0.000363037 + 0.000442228 + 0.000394548 + 0.0005169 + 0.000556698 + 0.000431719 + 0.000445223 + 0.000534031 + 0.000463721 + 0.000418268 + 0.000453907},
		{"launch readiness", natsData, "nats-ready", 0.012055861 + 0.011664761 + 0.011564346 + 0.011547989 + 0.010900051 + 0.010840792 + 0.012362895 + 0.008731932 + 0.009340308 + 0.008584999 + 0.010836835 + 0.011643431},
		{"JetStream", natsData, "nats-jetstream", 0.000431606 + 0.000323024 + 0.000349955 + 0.013365292 + 0.002824109 + 0.002534547 + 0.002524211 + 0.000326325 + 0.000426386},
		{"accounts", natsData, "nats-accounts", 0.011144854},
		{"constructor admission", natsData, "nats-admission", 0.000875211 + 0.001026837 + 0.000718891 + 0.000693208 + 0.000632947 + 0.000586183},
		{"constructor cluster", natsData, "nats-cluster", 0.125014286 + 0.644414414},
		{"test-owned process start", processData, "process-start", 0.610338027 + 0.598201776},
		{"test-owned process readiness", processData, "process-ready", 0.301926114 + 0.288114503},
		{"preparation", processData, "process-prepare", 1.204417352},
		{"SeaweedFS", weedData, "seaweedfs", 0.014233871 + 9.751080916},
	} {
		t.Run(row.name, func(t *testing.T) {
			// This mutation isolates one component. Other observed components remain measured at zero.
			components := mutateTimingRows(t, row.data, func(_ int, line map[string]any) bool {
				part, _ := line["part"].(string)
				if stage, _ := line["stage"].(string); stage != "" {
					part = "nats-" + stage
				}
				if slices.Contains(postgresParts, part) {
					return false
				}
				if part != row.part && !(row.part == "seaweedfs" && line["service"] == "seaweedfs") {
					line["seconds"] = 0
				}
				return true
			})
			input := timingInput(t, pgData+components)
			own := fakeResult{label: bothTarget, seconds: 160, timing: input}
			run2 := withCPUs(daemonRun(2, 640, 0, moved(bothTarget), []fakeResult{own}, nil), 4)
			own.seconds = 170
			run3 := withCPUs(daemonRun(3, 650, 0, moved(bothTarget), []fakeResult{own}, nil), 4)
			r := read(t, []fakeRun{run2, run3}, []string{bothTarget + "\tpostgres,nats,runfiles-binary"}, []string{bothTarget + "\tpostgres\t" + bar})
			r.wantCode(t, 0)
			r.wantDecision(t, bothTarget, "| `"+bothTarget+"` | postgres, nats, runfiles-binary | waits | "+bar+" |")
			added := r.section(t, "## Added start of each suite over 480 s")
			for _, id := range []int{2, 3} {
				want := fmt.Sprintf("| daemon-go | %d | %s | %s | 4 | %s | %s | — | %s | 1 |", id, leg1, seconds3(row.want), seconds3(row.want), seconds3(row.want*1.25), seconds3(row.want))
				if !strings.Contains(added, want) {
					t.Errorf("missing derived start %q:\n%s", want, added)
				}
			}
			targets := r.section(t, "## Targets")
			if !strings.Contains(targets, "| linux-sandbox | — |") {
				t.Errorf("an owned sample invented a measured retained result:\n%s", targets)
			}
			s, found, err := readTiming(input)
			if err != nil || !found || math.Abs(s.inProcess()-row.want) > 1e-12 {
				t.Fatalf("component total %v, want %v, found %v, error %v", s.inProcess(), row.want, found, err)
			}
		})
	}
	t.Run("measured retained samples take precedence", func(t *testing.T) {
		own := fakeResult{label: bothTarget, seconds: 165, timing: timingInput(t, pgData+natsData)}
		retained := fakeResult{label: bothTarget, seconds: 20, timing: "nats.jsonl"}
		r := read(t, []fakeRun{
			withCPUs(daemonRun(2, 640, 0, moved(bothTarget), []fakeResult{own}, nil), 4),
			withCPUs(daemonRun(3, 650, 0, moved(bothTarget), []fakeResult{own}, nil), 4),
			withCPUs(daemonRun(4, 650, 0, nil, []fakeResult{retained}, nil), 4),
		}, []string{bothTarget + "\tpostgres,nats"}, []string{bothTarget + "\tpostgres\t" + bar})
		r.wantCode(t, 0)
		added := r.section(t, "## Added start of each suite over 480 s")
		for _, id := range []int{2, 3} {
			want := fmt.Sprintf("| daemon-go | %d | %s | — | 4 | — | unknown | — | — | 0 |", id, leg1)
			if !strings.Contains(added, want) {
				t.Errorf("owned sample was counted beside retained evidence:\n%s", added)
			}
		}
		r.wantRecord(t, "| daemon-go | 4 | "+leg1+" | 0.113 | 4 | 0.113 | 0.142 | 0.113 | — | 0 |")
	})
	t.Run("retained preparation is measured without a process pair", func(t *testing.T) {
		preparation := mutateTimingRows(t, processData, func(_ int, row map[string]any) bool {
			return row["part"] == "process-prepare"
		})
		own := fakeResult{label: pgTarget, seconds: 165, timing: "storetest.jsonl"}
		r := read(t, []fakeRun{
			daemonRun(2, 640, 0, moved(pgTarget), []fakeResult{own}, nil),
			daemonRun(3, 650, 0, moved(pgTarget), []fakeResult{own}, nil),
			withCPUs(daemonRun(4, 650, 0, nil, []fakeResult{{label: pgTarget, seconds: 20, timing: timingInput(t, preparation)}}, nil), 4),
		}, pgMembers, []string{pgTarget + "\tpostgres\t" + bar})
		r.wantCode(t, 0)
		r.wantRecord(t, "| daemon-go | 4 | "+leg1+" | 1.204 | 4 | 1.204 | 1.506 | 1.204 | — | 0 |")
	})
	t.Run("retained precedence stays within its action and configuration", func(t *testing.T) {
		s, _, err := readTiming(timingInput(t, pgData+natsData))
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct {
			name, label, config string
			shard               int
			derived             bool
		}{
			{"same action", bothTarget, "plain@x86-64", 1, false},
			{"another target", pgTarget, "plain@x86-64", 1, true},
			{"another shard", bothTarget, "plain@x86-64", 2, true},
			{"another configuration", bothTarget, "race@x86-64", 1, true},
		} {
			t.Run(row.name, func(t *testing.T) {
				job := &apiJob{}
				art := &artifact{Job: job, LocalTestJobs: 4}
				run := &runData{Artifacts: []*artifact{art}}
				own := &measurement{run: run, art: art, member: member{Classes: []string{"postgres"}},
					res: bepResult{Label: bothTarget, Shard: 1}, config: "plain@x86-64", pgOwn: true, start: &s}
				retained := &measurement{run: run, art: art, member: member{Classes: []string{"postgres"}},
					res: bepResult{Label: row.label, Shard: row.shard}, config: row.config, natsOwn: true, start: &s}
				additions := added(&suiteRun{Run: run, Path: chain{Jobs: []*apiJob{job}}}, []*measurement{own, retained}, map[string]string{bothTarget: "waits", pgTarget: "waits"})
				want, samples := s.inProcess(), 0
				if row.derived {
					want *= 2
					samples = 1
				}
				if len(additions) != 1 || math.Abs(additions[0].S-want) > 1e-12 || additions[0].DerivedSamples != samples {
					t.Fatalf("retained cohort suppressed the wrong owned sample: %+v, want %.12f and %d derived samples", additions, want, samples)
				}
			})
		}
	})
}

func TestServerPhasesKeepTheirIdentity(t *testing.T) {
	const capture = "testdata/captured/producer-timing/"
	const socket = "/scratch/controls/tmp/lg4255559593:5432"
	originals := map[string]startTimes{}
	for _, row := range []struct {
		file                   string
		lines, servers, starts int
	}{
		{"postgres-launcher.jsonl", 6, 2, 0},
		{"nats-embedded.jsonl", 42, 14, 0},
		{"broker-templates.jsonl", 8, 3, 1},
	} {
		s, found, err := readTiming(capture + row.file)
		if err != nil || !found || len(s.Observations) != row.lines || len(s.servers()) != row.servers || len(s.Processes) != row.starts {
			t.Fatalf("original %s: found %v, observations %d, servers %+v, processes %+v, error %v", row.file, found, len(s.Observations), s.servers(), s.Processes, err)
		}
		originals[row.file] = s
	}
	postgres := originals["postgres-launcher.jsonl"]
	for part, want := range map[string]float64{
		"initdb": 0.931506 + 0.945542, "start": 0.136879 + 0.152469, "healthy": 0.136879 + 0.152469,
	} {
		if math.Abs(postgres.Parts[part]-want) > 1e-12 {
			t.Errorf("original Postgres %s = %.12f, want %.12f", part, postgres.Parts[part], want)
		}
	}
	if !postgres.startOf(23) || !postgres.startOf(28) {
		t.Errorf("lost original Postgres PIDs: %+v", postgres)
	}
	broker := originals["broker-templates.jsonl"]
	for _, row := range broker.servers() {
		switch row.Server {
		case "127.0.0.1:36261":
			if row.Parts["template"] != 0.192996186 || row.Parts["process-start"] != 0 || !slices.Equal(row.PIDs, []int{23, 69}) {
				t.Errorf("job template joined the wrong server: %+v", row)
			}
		case socket:
			if row.Parts["template"] != 0.266342754 || row.Parts["process-start"] != 0.059290634 ||
				row.Parts["process-ready"] != 0.025844453 || !slices.Equal(row.PIDs, []int{93, 69}) ||
				!slices.Equal(row.Ordinals, []int{6, 7, 8}) {
				t.Errorf("socket process and template lost identity: %+v", row)
			}
		case "":
			if row.Parts["process-prepare"] != 0.42067519 || !slices.Equal(row.Ordinals, []int{4}) {
				t.Errorf("unattributed preparation changed: %+v", row)
			}
		default:
			t.Errorf("invented Postgres endpoint: %+v", row)
		}
	}
	if math.Abs(broker.process()-(0.42067519+0.059290634+0.025844453)) > 1e-12 {
		t.Errorf("socket process pair was counted twice: %+v", broker)
	}
	nats := originals["nats-embedded.jsonl"]
	if !nats.hasLaunchReady() || nats.Lines["nats-start"] != 12 || nats.Lines["nats-ready"] != 20 ||
		math.Abs(nats.Parts["nats-cluster"]-(0.125014286+0.644414414)) > 1e-12 ||
		math.Abs(nats.Parts["nats-admission"]-(0.000875211+0.001026837+0.000718891+0.000693208+0.000632947+0.000586183)) > 1e-12 {
		t.Fatalf("original NATS launches and constructor stages changed: %+v", nats)
	}
	var observedNATS float64
	for _, row := range nats.Observations {
		observedNATS += row.Seconds
	}
	if math.Abs(nats.nats()-observedNATS) > 1e-12 {
		t.Errorf("NATS total %.12f, original observations %.12f", nats.nats(), observedNATS)
	}
	for _, event := range []struct {
		part, stage string
		count       int
	}{
		{"nats-start", "", 12}, {"nats-ready", "", 12}, {"nats-ready", "admission", 6},
		{"nats-ready", "cluster", 2}, {"nats-jetstream", "", 9}, {"nats-accounts", "", 1},
	} {
		count := 0
		for _, observation := range nats.Observations {
			if observation.Part == event.part && observation.Stage == event.stage {
				count++
			}
		}
		if count != event.count {
			t.Errorf("original %s stage %q has %d observations, want %d", event.part, event.stage, count, event.count)
		}
	}
	pgLog := serviceLogInput(t, startedService{Label: pgService, PID: 23}, startedService{Label: pgStatService, PID: 28})
	brokerLog := serviceLogInput(t, startedService{Label: pgService, PID: 23})
	results := []fakeResult{
		{label: pgTarget, seconds: 20, timing: capture + "postgres-launcher.jsonl", log: pgLog},
		{label: natsTarget, seconds: 20, timing: capture + "nats-embedded.jsonl"},
		{label: brokerStore, seconds: 20, timing: capture + "broker-templates.jsonl", log: brokerLog},
	}
	r := read(t, []fakeRun{
		daemonRun(1, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 10}, {label: natsTarget, seconds: 10}, {label: brokerStore, seconds: 10}}, nil),
		daemonRun(2, 600, 0, moved(pgTarget, brokerStore), results, nil),
		daemonRun(3, 600, 0, moved(pgTarget, brokerStore), results, nil),
	}, []string{pgTarget + "\tpostgres", natsTarget + "\tnats", brokerStore + "\tpostgres,runfiles-binary"}, nil)
	r.wantCode(t, 0)
	for _, label := range []string{pgTarget, natsTarget, brokerStore} {
		if !strings.Contains(r.decision(t, label), "| moves |") {
			t.Errorf("original capture did not form an owned measurement for %s", label)
		}
	}
	for _, sample := range []struct {
		label, classes string
		timing         startTimes
	}{
		{pgTarget, "postgres", postgres}, {natsTarget, "nats", nats}, {brokerStore, "postgres, runfiles-binary", broker},
	} {
		r.wantRecord(t, fmt.Sprintf("| `%s` | — | %s | medium | 300 | plain@x86-64 | daemon-go | 1, 2, 3 | 3 | 2 | 10.000 | 20.000 | %s |", sample.label, sample.classes, seconds3(sample.timing.total())))
	}
	r.wantRecord(t,
		"| `"+brokerStore+"` | — | plain@x86-64 | 2 | 1 | 1 | 1 | postgres | "+socket+" | 93, 69 | 6, 7, 8 | attributed | — | — | — | 0.266 |",
		"| postgres | 127.0.0.1:36261 | 23, 69 | 1, 2, 3, 5 | attributed | 0.442 | 0.191 | 0.191 | 0.193 |",
		"| nats | nats-7, nats-8 | 22 | 26 | cluster members |"+dashes(7)+" 0.125 |",
		"| nats | nats-3 | 22 | 6, 7, 8 | attributed |"+dashes(4)+" 0.000 | 0.012 | 0.001 |",
	)
	originalNATS := readFile(t, capture+"nats-embedded.jsonl")
	for _, mutation := range []struct {
		name, want string
		change     func(int, map[string]any) bool
		decode     bool
	}{
		{"invalid stage", "invalid NATS readiness stage", func(n int, row map[string]any) bool {
			if n == 8 {
				row["stage"] = "later"
			}
			return true
		}, false},
		{"cluster with a single server", "cluster readiness requires at least two members and no server", func(n int, row map[string]any) bool {
			if n == 26 {
				row["server"] = "nats-7"
			}
			return true
		}, false},
		{"cluster with one member", "cluster readiness requires at least two members and no server", func(n int, row map[string]any) bool {
			if n == 26 {
				row["members"] = []string{"nats-7"}
			}
			return true
		}, false},
		{"cluster with no members", "cluster readiness requires at least two members and no server", func(n int, row map[string]any) bool {
			if n == 26 {
				delete(row, "members")
			}
			return true
		}, false},
		{"admission without server", "require one server and no members", func(n int, row map[string]any) bool {
			if n == 8 {
				delete(row, "server")
			}
			return true
		}, false},
		{"mixed attributed and unattributed rows", "attributed and unattributed embedded NATS rows cannot mix", func(n int, row map[string]any) bool {
			if n == 1 {
				delete(row, "server")
			}
			return true
		}, false},
		{"ordinary row with cluster members", "require one server and no members", func(n int, row map[string]any) bool {
			if n == 1 {
				row["members"] = []string{"nats-1", "nats-2"}
			}
			return true
		}, false},
		{"stage on launch start", "stage is valid only on nats-ready", func(n int, row map[string]any) bool {
			if n == 1 {
				row["stage"] = "admission"
			}
			return true
		}, false},
		{"launch with only admission readiness", "no nats-ready line for launch", func(n int, _ map[string]any) bool { return n != 7 }, true},
		{"launch with only cluster readiness", "no nats-ready line for launch", func(n int, _ map[string]any) bool { return n != 22 }, true},
		{"one server missing its start", `server "nats-1"`, func(n int, _ map[string]any) bool { return n != 1 }, true},
	} {
		t.Run("mutation "+mutation.name, func(t *testing.T) {
			input := timingInput(t, mutateTimingRows(t, originalNATS, mutation.change))
			s, found, err := readTiming(input)
			if !found || (err == nil) != mutation.decode {
				t.Fatalf("mutation decoder: found %v, error %v", found, err)
			}
			if mutation.decode && strings.Contains(mutation.name, "readiness") && s.hasLaunchReady() {
				t.Error("constructor readiness replaced missing launch readiness")
			}
			r := read(t, []fakeRun{daemonRun(2, 600, 0, nil, []fakeResult{{label: natsTarget, seconds: 20, timing: input}}, nil)}, []string{natsTarget + "\tnats"}, nil)
			r.wantCode(t, 1)
			r.wantStderr(t, natsTarget, mutation.want)
			if r.record != "" {
				t.Error("a refused mutation wrote a record")
			}
		})
	}
	t.Run("mutation identical NATS IDs in different child binaries", func(t *testing.T) {
		child := mutateTimingRows(t, originalNATS, func(_ int, row map[string]any) bool { row["pid"] = 23; return true })
		input := timingInput(t, originalNATS+child)
		s, found, err := readTiming(input)
		if err != nil || !found || len(s.servers()) != 28 || math.Abs(s.nats()-2*nats.nats()) > 1e-12 {
			t.Fatalf("child identities merged: %+v, found %v, error %v", s.servers(), found, err)
		}
		r := read(t, []fakeRun{daemonRun(2, 600, 0, nil, []fakeResult{{label: natsTarget, seconds: 20, timing: input}}, nil)}, []string{natsTarget + "\tnats"}, nil)
		r.wantCode(t, 0)
		r.wantRecord(t, "| nats | nats-1 | 22 | 1, 2 |", "| nats | nats-1 | 23 | 43, 44 |")
		missing := mutateTimingRows(t, child, func(n int, _ map[string]any) bool { return n != 2 })
		r = read(t, []fakeRun{daemonRun(2, 600, 0, nil, []fakeResult{{label: natsTarget, seconds: 20, timing: timingInput(t, originalNATS+missing)}}, nil)}, []string{natsTarget + "\tnats"}, nil)
		r.wantCode(t, 1)
		r.wantStderr(t, `server "nats-1", pids [23] has no nats-ready line for launch`)
	})
	t.Run("mutation retained job template stays unjoined", func(t *testing.T) {
		input := timingInput(t, mutateTimingRows(t, readFile(t, capture+"broker-templates.jsonl"), func(n int, _ map[string]any) bool { return n > 3 }))
		r := read(t, []fakeRun{daemonRun(2, 600, 0, nil, []fakeResult{{label: brokerStore, seconds: 20, timing: input}}, nil)}, []string{brokerStore + "\tpostgres,runfiles-binary"}, nil)
		r.wantCode(t, 0)
		r.wantRecord(t, "| postgres | 127.0.0.1:36261 | 69 | 2 | unjoined template | — | — | — | 0.193 |",
			"| postgres | "+socket+" | 93, 69 | 3, 4, 5 | attributed | — | — | — | 0.266 |")
	})
	t.Run("mutation job template without any observed server stays unjoined", func(t *testing.T) {
		input := timingInput(t, mutateTimingRows(t, readFile(t, capture+"broker-templates.jsonl"), func(n int, _ map[string]any) bool { return n == 5 }))
		r := read(t, []fakeRun{daemonRun(2, 600, 0, nil, []fakeResult{{label: brokerStore, seconds: 20, timing: input}}, nil)}, []string{brokerStore + "\tpostgres,runfiles-binary"}, nil)
		r.wantCode(t, 0)
		r.wantDecision(t, brokerStore, "| `"+brokerStore+"` | postgres, runfiles-binary | not measured |")
		r.wantRecord(t, "| postgres | 127.0.0.1:36261 | 69 | 1 | unjoined template | — | — | — | 0.193 |")
	})
	t.Run("mutation Postgres phases on different endpoints do not form one server", func(t *testing.T) {
		input := timingInput(t, mutateTimingRows(t, readFile(t, capture+"postgres-launcher.jsonl"), func(n int, row map[string]any) bool {
			if n == 4 {
				row["server"] = "another opaque endpoint"
			}
			return true
		}))
		r := read(t, []fakeRun{daemonRun(2, 600, 0, moved(pgTarget), []fakeResult{{label: pgTarget, seconds: 20, timing: input, log: pgLog}}, nil)}, pgMembers, nil)
		r.wantCode(t, 1)
		r.wantStderr(t, "svcinit started "+pgService+" (pid 23)", "holds no start of that pid")
	})
	t.Run("mutation process readiness cannot join another endpoint", func(t *testing.T) {
		input := timingInput(t, mutateTimingRows(t, readFile(t, capture+"broker-templates.jsonl"), func(n int, row map[string]any) bool {
			if n == 7 {
				row["server"] = "another opaque endpoint"
			}
			return true
		}))
		if _, found, err := readTiming(input); !found || err == nil || !strings.Contains(err.Error(), "process-ready of postgres pid 93 follows no process-start") {
			t.Fatalf("different process endpoints joined: found %v, error %v", found, err)
		}
	})
	t.Run("mutation zero-time restart keeps its ordinal", func(t *testing.T) {
		original := readFile(t, capture+"broker-templates.jsonl")
		pair := mutateTimingRows(t, original, func(n int, row map[string]any) bool {
			if n == 6 {
				row["seconds"] = 0
			}
			return n == 6 || n == 7
		})
		data := mutateTimingRows(t, original, func(n int, row map[string]any) bool {
			if n == 6 {
				row["seconds"] = 0
			}
			return true
		}) + pair
		s, found, err := readTiming(timingInput(t, data))
		if err != nil || !found || len(s.Processes) != 2 || len(s.servers()) != 4 ||
			s.Processes[0].Ordinal != 6 || s.Processes[1].Ordinal != 9 ||
			s.Processes[0].Server != socket || s.Processes[1].Server != socket ||
			math.Abs(s.Parts["process-ready"]-2*0.025844453) > 1e-12 {
			t.Fatalf("restart observations collapsed: %+v, found %v, error %v", s, found, err)
		}
		r := read(t, []fakeRun{daemonRun(2, 600, 0, nil, []fakeResult{{label: brokerStore, seconds: 20, timing: timingInput(t, data)}}, nil)}, []string{brokerStore + "\tpostgres,runfiles-binary"}, nil)
		r.wantCode(t, 0)
		r.wantRecord(t, "| postgres | "+socket+" | 93, 69 | 6, 7, 8 |", "| postgres | "+socket+" | 93 | 9, 10 |")
		unattributed := mutateTimingRows(t, data, func(_ int, row map[string]any) bool {
			if row["part"] == "process-start" || row["part"] == "process-ready" {
				delete(row, "server")
			}
			return true
		})
		s, found, err = readTiming(timingInput(t, unattributed))
		if err != nil || !found || len(s.Processes) != 2 || s.Processes[0].Server != "" ||
			s.Processes[1].Server != "" || s.Processes[0].PID != s.Processes[1].PID ||
			s.Processes[0].Ordinal != 6 || s.Processes[1].Ordinal != 9 {
			t.Fatalf("unattributed process ordinals collapsed: %+v, found %v, error %v", s.Processes, found, err)
		}
	})
	t.Run("historical phases remain unattributed", func(t *testing.T) {
		r := read(t, []fakeRun{daemonRun(2, 600, 0, moved(pgTarget), []fakeResult{pg(20)}, nil)}, pgMembers, nil)
		r.wantCode(t, 0)
		phases := r.section(t, "## Per-execution server phases")
		if !strings.Contains(phases, "| postgres | unattributed | 7665 | 1 | unattributed |") ||
			strings.Contains(phases, "127.0.0.1:") {
			t.Errorf("historical phases acquired an endpoint:\n%s", phases)
		}
	})
}

func TestMixedServiceOwnershipUsesSvcinitLabels(t *testing.T) {
	original := readFile(t, smokeDir+"/test.txt")
	// This mutation keeps the real SeaweedFS svcinit lines and removes the job-owned Postgres service.
	var seaweedLog strings.Builder
	for line := range strings.Lines(original) {
		if !strings.Contains(line, "//bazel/postgres:") {
			seaweedLog.WriteString(line)
		}
	}
	log := filepath.Join(t.TempDir(), "mixed-service-mutation.log")
	writeFile(t, log, []byte(seaweedLog.String()))
	for _, row := range []struct {
		name string
		drop []string
		omit []int
		want string
	}{
		{"SeaweedFS-only wrapper retains job Postgres", nil, nil, ""},
		{"mutation missing SeaweedFS readiness", nil, []int{5}, "process-start of seaweedfs pid 38287 has no process-ready"},
		{"mutation missing SeaweedFS output", []string{"process-start", "process-ready"}, nil, "svcinit started //bazel/seaweedfs:server (pid 38287)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			result := fakeResult{label: filesTarget, seconds: 20, log: log, timing: "files-seaweedfs.jsonl",
				drop: append([]string{"initdb", "start", "healthy"}, row.drop...), omit: row.omit}
			r := read(t, []fakeRun{
				daemonRun(2, 600, 0, moved(filesTarget), []fakeResult{result}, nil),
				daemonRun(3, 600, 0, moved(filesTarget), []fakeResult{result}, nil),
			}, []string{filesTarget + "\tpostgres,runfiles-binary"}, nil)
			if row.want != "" {
				r.wantCode(t, 1)
				r.wantStderr(t, filesTarget, row.want)
				return
			}
			r.wantCode(t, 0)
			r.wantDecision(t, filesTarget, "| `"+filesTarget+"` | postgres, runfiles-binary | not measured |")
			r.wantRecord(t, "| 2, 3 | 2 | 0 | 20.000 |", "| linux-sandbox | 9.765 |",
				"| seaweedfs | unattributed | 38287 | 1, 2 | unattributed |",
				"| its start with the job's Postgres |")
			if strings.Contains(r.record, "unjoined template") {
				t.Error("an unattributed historical template acquired a server")
			}
		})
	}
}
