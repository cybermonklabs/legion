package mergebotgithub_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	repo  = "acme/widgets"
	head  = "1111111111111111111111111111111111111111"
	other = "2222222222222222222222222222222222222222"
	group = "9999999999999999999999999999999999999999"
)

// step is one step of a fixture job, as GitHub's jobs list names it: its name, status and
// conclusion ("" for none).
type step struct{ name, status, conclusion string }

// ran is a step that completed with conclusion.
func ran(name, conclusion string) step {
	return step{name: name, status: "completed", conclusion: conclusion}
}

// fixtureJob is one job of a fixture run: its job and check run id, its name and conclusion
// (GitHub's status of it is completed), its steps (nil where GitHub sent no step data), and
// whether it uploaded its failed-target file, bazel-failed-<id>.
type fixtureJob struct {
	id         int64
	name       string
	conclusion any
	steps      []step
	uploaded   bool
}

// groupsFailed are the steps of a shard job whose configuration groups failed: the groups' step
// is its one failed step, and the steps after it, which write and upload its file, passed.
var groupsFailed = []step{ran("Set up job", "success"), ran(mergebot.FailedTargetsStep, "failure"),
	ran("Write each failed target and the files it reads", "success"), ran("Upload the failed targets", "success")}

// nativeFailed are the steps of a native leg whose test step failed alone: the steps after it,
// the merge bot's among them, passed.
func nativeFailed(test string) []step {
	return []step{ran("Set up job", "success"), ran(test, "failure"), ran("Report the round trips", "success"),
		ran("Download this run's selection for the merge bot", "success"), ran("Decide whether the merge bot reads this leg's failure", "success"),
		ran("Set up Bazel for the merge bot's failed targets", "success"), ran("Write this leg's failed targets for the merge bot", "success"),
		ran("Keep this leg's failed targets for the merge bot", "success"), ran("Check the job kept go test events", "success"),
		ran("Upload the go test events", "success")}
}

// failedRuns is each fixture run's jobs, by run id. Run 21 holds a lint job that timed out and
// uploaded nothing, a go job whose groups failed and that uploaded its file, ci-ok, and a go job
// that passed. Runs 31 to 39 each hold one failed job that uploaded its file, but run 37's.
var failedRuns = map[int64][]fixtureJob{
	21: {
		{5001, "lint", "timed_out", []step{ran("Set up job", "success"), ran("Lint", "failure")}, false},
		{5002, "go (leg 1)", "failure", groupsFailed, true},
		{5003, mergebot.CIOKCheck, "failure", []step{ran("Check every job", "failure")}, false},
		{5004, "go (leg 2)", "success", []step{ran(mergebot.FailedTargetsStep, "success")}, false},
	},
	31: {{6001, "go (leg 1)", "failure", groupsFailed, true}},
	32: {{6002, "go (leg 1)", "failure", []step{ran(mergebot.FailedTargetsStep, "failure"),
		ran("Write each failed target and the files it reads", "success"), ran("Upload the failed targets", "cancelled")}, true}},
	33: {{6003, "go (leg 1)", "cancelled", groupsFailed, true}},
	34: {{6004, "go (leg 1)", "failure", nil, true}},
	35: {{6005, "go (leg 1)", "failure", []step{ran("Check the job's identity", "failure"), ran(mergebot.FailedTargetsStep, "failure"),
		ran("Upload the failed targets", "success")}, true}},
	36: {{6006, "go (leg 1)", "failure", []step{ran("Run this entry's configuration group", "failure"), ran("Upload the failed targets", "success")}, true}},
	37: {{6007, "go (leg 1)", "failure", groupsFailed, false}},
	38: {{6008, "go (leg 1)", "failure", []step{ran(mergebot.FailedTargetsStep, "failure"), {name: "Upload the failed targets", status: "in_progress"}}, true}},
	39: {{6009, "go (leg 1)", "failure", []step{ran(mergebot.FailedTargetsStep, "failure"), ran("Upload the failed targets", "timed_out")}, true}},
	40: {
		{7001, "go (leg 1)", "failure", groupsFailed, true},
		{7002, "go (leg 2)", "cancelled", []step{ran("Set up job", "success"), ran(mergebot.FailedTargetsStep, "cancelled")}, false},
	},
	41: {{7101, "go (leg 1)", "cancelled", groupsFailed, true}},
	42: {{7001, "go (leg 1)", "failure", groupsFailed, true}},
	43: {{7001, "go (leg 1)", "failure", groupsFailed, true}, {7201, "blocked", "action_required", nil, false}},
	44: {{7001, "go (leg 1)", "failure", groupsFailed, true}, {7201, "new result", "future_unknown_result", nil, false}},
	45: {{7001, "go (leg 1)", "failure", groupsFailed, true}, {7201, "stale job", "stale", nil, false}},
	46: {{7001, "go (leg 1)", "failure", groupsFailed, true}, {7201, "startup job", "startup_failure", nil, false}},
	47: {{7001, "go (leg 1)", "failure", groupsFailed, true}, {7201, "no conclusion", nil, nil, false}},
	48: {{7001, "go (leg 1)", "failure", groupsFailed, true},
		{7201, "successful", "success", nil, false}, {7202, "neutral", "neutral", nil, false}, {7203, "skipped", "skipped", nil, false},
		{7204, mergebot.CIOKCheck, "failure", []step{ran("Check every job", "failure")}, false}},
	49: {{7001, "go (leg 1)", "failure", groupsFailed, true}, {7201, mergebot.CIOKCheck, "action_required", nil, false}},
	// Runs 50 and 51 each hold a job whose groups failed and that uploaded its file, beside the
	// explained job 7001: run 50's job concluded a word GitHub does not document, and run 51's
	// groups step timed out. Neither file may explain its job.
	50: {{7001, "go (leg 1)", "failure", groupsFailed, true}, {7202, "go (leg 2)", "future_unknown_result", groupsFailed, true}},
	51: {{7001, "go (leg 1)", "failure", groupsFailed, true}, {7203, "go (leg 3)", "failure", []step{ran("Set up job", "success"),
		ran(mergebot.FailedTargetsStep, "timed_out"), ran("Write each failed target and the files it reads", "success"),
		ran("Upload the failed targets", "success")}, true}},
	52: {{7001, "test-arm64 (2)", "failure", []step{ran("Set up job", "success"), ran("Download this run's selection", "success"), ran("Run this leg's ordinary bazel test", "success"), ran("Keep the ordinary run's evidence", "success"), ran("Judge this leg", "failure")}, true}},
	53: {{7001, "test-arm64 (2)", "failure", []step{ran("Judge this leg", "failure"), ran("Check the Playwright consumers left the shared store as they found it", "failure")}, true}},
	54: {{7001, "test-arm64 (2)", "failure", []step{ran("Run this leg's ordinary bazel test", "failure")}, true}},
	55: {{7001, "test-arm64 (2)", "failure", []step{ran("Judge this leg", "failure")}, true}, {7204, "ci-ok (staging)", "failure", []step{ran("Check every job", "failure")}, false}},
	56: {{7001, "test-arm64 (2)", "failure", []step{ran("Judge this leg", "failure")}, true}, {7204, "ci-ok", "failure", []step{ran("Check every job", "failure")}, false}},
	// Runs 57 to 62 hold a native leg of the envoy-go and race-docs calls, as GitHub names a
	// called workflow's job: the caller's name, " / ", the called job's.
	57: {{8001, "envoy-go / envoy-go (leg 3)", "failure", nativeFailed("Unit test envoy Go package"), true}},
	58: {{8002, "envoy-go / envoy-go (leg 3)", "failure", []step{ran("Set up job", "success"), ran("Read the service's settings back", "failure"),
		ran("Unit test envoy Go package", "skipped"), ran("Upload the go test events", "success")}, true}},
	59: {{8003, "envoy-go-race-docs / envoy-go-race-docs (leg 2)", "failure", nativeFailed("Race-test the document service"), true}},
	60: {{8004, "go (leg 1)", "failure", nativeFailed("Unit test envoy Go package"), true}},
	61: {{8005, "envoy-go / envoy-go (leg 3)", "failure", []step{ran("Set up job", "success"), ran(mergebot.FailedTargetsStep, "failure")}, true}},
	62: {{8006, "envoy-go / envoy-go (leg 3)", "failure", append(nativeFailed("Unit test envoy Go package"), ran("Check the job kept go test events", "failure")), true}},
}

// fakeGitHub answers the App's installation and token mint and the reads the bot makes of
// acme/widgets: pull request #7 at head with its files, #8 at another head, the runs of one merge
// group, run 21's jobs and artifacts, and the download of each failed-target file: zipped, the go
// job's, and earlier, that of a job of the run's first attempt. It counts the reads of #8's files,
// which a head that moved makes none of.
type fakeGitHub struct {
	t       *testing.T
	base    string
	zipped  []byte
	earlier []byte
	// readable is a failed-target file the cause reader reads: one complete failed test,
	// //a:a_test, that reads a/BUILD.bazel and a/a.go. Jobs 7001 and 7101 upload it.
	readable []byte
	files8   int
	pageSize string
}

// zipOf is a zip holding the one file cievidence.FailedTargetsName, with data.
func zipOf(t *testing.T, data string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	file, err := archive.Create(cievidence.FailedTargetsName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func newReads(t *testing.T) (mergebotgithub.Reads, *fakeGitHub) {
	t.Helper()
	readable, err := json.Marshal(cievidence.FailedTargetsFile{Version: cievidence.FailedTargetsVersion, Complete: true,
		GlobalNames: []string{"MODULE.bazel"}, GlobalDirs: []string{".github/workflows"}, Packages: []string{"", "a", "b"},
		Targets: []cievidence.FailedTarget{{Label: "//a:a_test", Status: "FAILED", Inputs: []string{"a/BUILD.bazel", "a/a.go"}}}})
	if err != nil {
		t.Fatal(err)
	}
	g := &fakeGitHub{t: t, zipped: zipOf(t, `{"version": 1}`), earlier: zipOf(t, `{"version": 1, "attempt": 1}`), readable: zipOf(t, string(readable))}
	g.base = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.mergebotgithub", PEM: pemText}, g.base)
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	return mergebotgithub.New(client), g
}

func (g *fakeGitHub) encode(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.t.Errorf("encode: %v", err)
	}
}

func (g *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	reads := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
	page := r.URL.Query().Get("page")
	switch path := r.URL.Path; {
	case path == "/repos/"+repo+"/installation", path == "/app/installations/1":
		g.encode(w, map[string]any{"id": 1, "permissions": reads})
	case r.Method == http.MethodPost && path == "/app/installations/1/access_tokens":
		var asked struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		w.WriteHeader(http.StatusCreated)
		g.encode(w, map[string]any{"token": "ghs_read", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": asked.Permissions})
	case path == "/repos/"+repo+"/pulls/7":
		g.encode(w, map[string]any{"number": 7, "state": "closed", "merged": true, "merged_at": "2026-12-07T10:00:00Z", "changed_files": 5,
			"head": map[string]any{"sha": head}, "base": map[string]any{"ref": "main"}})
	case path == "/repos/"+repo+"/pulls/8":
		g.encode(w, map[string]any{"number": 8, "state": "open", "changed_files": 2, "head": map[string]any{"sha": other}, "base": map[string]any{"ref": "main"}})
	case path == "/repos/"+repo+"/pulls/9":
		g.encode(w, map[string]any{"number": 9, "state": "open", "changed_files": 3, "head": map[string]any{"sha": head}, "base": map[string]any{"ref": "main"}})
	case path == "/repos/"+repo+"/pulls/7/files":
		g.pageSize = r.URL.Query().Get("per_page")
		files := []map[string]any{}
		if page == "1" {
			files = []map[string]any{
				{"filename": "a/a.go", "status": "modified"},
				{"filename": "a/new.go", "status": "added"},
				{"filename": "a/copy.go", "status": "copied"},
				{"filename": "b/gone.go", "status": "removed"},
				{"filename": "c/now.go", "status": "renamed", "previous_filename": "c/was.go"},
			}
		}
		g.encode(w, files)
	case path == "/repos/"+repo+"/pulls/8/files":
		g.files8++
		g.encode(w, []map[string]any{})
	case path == "/repos/"+repo+"/pulls/9/files":
		files := []map[string]any{}
		if page == "1" {
			files = []map[string]any{{"filename": "d/d.go", "status": "modified"}}
		}
		g.encode(w, files)
	case path == "/repos/"+repo+"/actions/workflows/ci.yaml/runs":
		runs := []map[string]any{}
		if page == "1" && r.URL.Query().Get("event") == "merge_group" && r.URL.Query().Get("head_sha") == group {
			runs = []map[string]any{
				{"id": 21, "run_attempt": 2, "head_sha": group, "status": "completed", "conclusion": "failure", "created_at": "2026-12-07T09:00:00Z", "updated_at": "2026-12-07T09:30:00Z"},
				{"id": 22, "run_attempt": 1, "head_sha": group, "status": "in_progress", "created_at": "2026-12-07T09:05:00Z", "updated_at": "2026-12-07T09:06:00Z"},
			}
		}
		total := 0
		if r.URL.Query().Get("head_sha") == group {
			total = 2
		}
		g.encode(w, map[string]any{"total_count": total, "workflow_runs": runs})
	case path == "/repos/"+repo+"/actions/runs/21/attempts/1":
		g.encode(w, map[string]any{"id": 21, "run_attempt": 1, "head_sha": group, "status": "completed",
			"conclusion": "failure", "updated_at": "2026-12-07T09:15:00Z"})
	case strings.HasPrefix(path, "/repos/"+repo+"/actions/runs/") && strings.Contains(path, "/attempts/") && strings.HasSuffix(path, "/jobs"):
		id, _ := strconv.ParseInt(strings.Split(strings.TrimPrefix(path, "/repos/"+repo+"/actions/runs/"), "/")[0], 10, 64)
		jobs := []map[string]any{}
		if page == "1" {
			for _, j := range failedRuns[id] {
				job := map[string]any{"id": j.id, "check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", repo, j.id),
					"name": j.name, "status": "completed", "conclusion": j.conclusion, "head_sha": group}
				if j.steps != nil {
					steps := []map[string]any{}
					for k, s := range j.steps {
						var conclusion any
						if s.conclusion != "" {
							conclusion = s.conclusion
						}
						steps = append(steps, map[string]any{"name": s.name, "status": s.status, "conclusion": conclusion, "number": k + 1})
					}
					job["steps"] = steps
				}
				jobs = append(jobs, job)
			}
		}
		g.encode(w, map[string]any{"total_count": len(failedRuns[id]), "jobs": jobs})
	case strings.HasPrefix(path, "/repos/"+repo+"/actions/runs/") && strings.HasSuffix(path, "/artifacts"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"+repo+"/actions/runs/"), "/artifacts"), 10, 64)
		artifact := func(artifactID int64, name string, zipped []byte) map[string]any {
			sum := sha256.Sum256(zipped)
			return map[string]any{"id": artifactID, "name": name, "size_in_bytes": len(zipped), "digest": "sha256:" + hex.EncodeToString(sum[:]), "workflow_run": map[string]any{"id": id}}
		}
		artifacts := []map[string]any{}
		if id == 21 {
			artifacts = append(artifacts, artifact(300, cievidence.FailedTargetsArtifactPrefix+"5000", g.earlier),
				map[string]any{"id": 302, "name": "bazel-bep-go-legs-1", "size_in_bytes": 10, "digest": "sha256:" + strings.Repeat("0", 64), "workflow_run": map[string]any{"id": 21}})
		}
		for _, j := range failedRuns[id] {
			if j.uploaded {
				zipped := g.zipped
				if j.id == 7001 || j.id == 7101 {
					zipped = g.readable
				}
				artifacts = append(artifacts, artifact(j.id, fmt.Sprintf("%s%d", cievidence.FailedTargetsArtifactPrefix, j.id), zipped))
			}
		}
		total := len(artifacts)
		if page != "1" {
			artifacts = []map[string]any{}
		}
		g.encode(w, map[string]any{"total_count": total, "artifacts": artifacts})
	case strings.HasPrefix(path, "/repos/"+repo+"/actions/artifacts/") && strings.HasSuffix(path, "/zip"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"+repo+"/actions/artifacts/"), "/zip")
		w.Header().Set("Location", g.base+"/storage/"+id)
		w.WriteHeader(http.StatusFound)
	case path == "/storage/7001", path == "/storage/7101":
		_, _ = w.Write(g.readable)
	case path == "/storage/300":
		_, _ = w.Write(g.earlier)
	case strings.HasPrefix(path, "/storage/"):
		_, _ = w.Write(g.zipped)
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// The bot's reads through the App decode what GitHub answers. A pull request's change takes each
// file by its status: a modified file in Files; an added or a copied one in Files and Added; a
// removed one in Removed; a renamed one's new path in Files and Added and its old path in Removed;
// and a list shorter than GitHub's changed_files is Truncated, while a pull request whose head
// moved is Truncated with no file and no read of its files. A merged pull request reads its head
// and when it merged. A merge group's runs read each run's attempt, whether it completed, its
// conclusion and when. A decode that drops a status or a field fails its case.
func TestTheBotsReadsDecodeWhatGitHubAnswers(t *testing.T) {
	t.Parallel()
	reads, g := newReads(t)
	ctx := t.Context()

	change, err := reads.Changes(ctx, repo, 7, head)
	want := mergebot.MemberChange{Number: 7, Files: []string{"a/a.go", "a/new.go", "a/copy.go", "c/now.go"},
		Added: []string{"a/new.go", "a/copy.go", "c/now.go"}, Removed: []string{"b/gone.go", "c/was.go"}}
	if err != nil || !reflect.DeepEqual(change, want) {
		t.Errorf("the change of #7 is %+v, %v; want %+v", change, err, want)
	}
	if g.pageSize != "100" {
		t.Errorf("the files were read %s to a page; want 100, GitHub's most", g.pageSize)
	}
	if change, err := reads.Changes(ctx, repo, 9, head); err != nil || !change.Truncated || !reflect.DeepEqual(change.Files, []string{"d/d.go"}) {
		t.Errorf("the change of #9, listed shorter than its changed_files, is %+v, %v; want d/d.go and Truncated", change, err)
	}
	if change, err := reads.Changes(ctx, repo, 8, head); err != nil || !change.Truncated || change.Files != nil || g.files8 != 0 {
		t.Errorf("the change of #8, whose head moved, is %+v, %v after %d reads of its files; want Truncated, no file, no read", change, err, g.files8)
	}

	pr, err := reads.PullRequest(ctx, repo, 7)
	if wantPR := (mergebot.PullRequestState{Head: head, Merged: true, Closed: true, MergedAt: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}); err != nil || pr != wantPR {
		t.Errorf("#7 reads %+v, %v; want %+v", pr, err, wantPR)
	}
	if open, err := reads.PullRequest(ctx, repo, 8); err != nil || open != (mergebot.PullRequestState{Head: other, Closed: false}) {
		t.Errorf("open #8 reads %+v, %v; want its current head and Closed false", open, err)
	}

	runs, err := reads.MergeGroupRuns(ctx, repo, group)
	wantRuns := []mergebot.GroupRun{
		{ID: 21, Attempt: 2, Completed: true, Conclusion: "failure", CompletedAt: time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)},
		{ID: 22, Attempt: 1},
		{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: time.Date(2026, 12, 7, 9, 15, 0, 0, time.UTC)},
	}
	if err != nil || !reflect.DeepEqual(runs, wantRuns) {
		t.Errorf("the merge group's runs read %+v, %v; want %+v", runs, err, wantRuns)
	}
}

// A failed run's failed-target files are one entry for each failed job of its attempt but ci-ok,
// in the jobs' order, each the artifact named for that job's check run id (the name's
// `job.check_run_id`): here the lint job, which timed out with no artifact, is a nil entry, so the
// cause is unknown and the group splits, and the go job's entry is its artifact's file. Neither
// the artifact of a job of the run's first attempt nor one of another name is any job's entry. A
// read that matches the artifacts to the failed jobs by count answers the go job's file first and
// fails, and so does one that counts ci-ok, or takes the first attempt's artifact.
func TestTheFailedTargetsOfARunAreEachFailedJobsArtifactByItsID(t *testing.T) {
	t.Parallel()
	reads, _ := newReads(t)

	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 21, Attempt: 2, Completed: true, Conclusion: "failure"})
	entries := failures.Jobs
	files := targetFiles(entries)

	if err != nil || len(files) != 2 || files[0] != nil || string(files[1]) != `{"version": 1}` {
		t.Fatalf("run 21's failed-target files are %q, %v; want nil for the lint job, which uploaded none, then the go job's file", files, err)
	}
	if verdict, _ := mergebot.FindCause(entries, nil).Verdict(); verdict != mergebot.CauseSplits {
		t.Fatalf("the cause of files with a failed job's entry nil is %q; want %q, an unknown cause", verdict, mergebot.CauseSplits)
	}
}

func TestFailedTargetsExplainsALegThatFailedInItsVerdict(t *testing.T) {
	for _, tc := range []struct {
		run       int64
		explained bool
	}{{52, true}, {53, false}, {54, false}} {
		reads, _ := newReads(t)
		result, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: tc.run, Attempt: 1})
		if err != nil || len(result.Jobs) != 1 || (result.Jobs[0].TargetsFile != nil) != tc.explained {
			t.Errorf("run %d: %+v, %v; explained = %t", tc.run, result.Jobs, err, tc.explained)
		}
	}
}

// A native leg of the envoy-go call (run 57) or the race-docs call (59) runs its tests in its own
// test step, so its file explains it where that step is its one failed step. One that failed in
// a setup step (58), in its test step and its events check (62), or in a step named as a Bazel
// leg's verdict (61) stays unexplained, and so does a job the native calls do not name whose one
// failed step carries a native test step's name (60). A rule that reads only the step's name
// explains 60; one that keeps the Bazel legs' step alone leaves 57 and 59 unexplained.
func TestFailedTargetsExplainsANativeLegThatFailedInItsTestStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		run       int64
		explained bool
	}{
		{"an envoy-go leg whose test step failed alone", 57, true},
		{"an envoy-go leg that failed in a setup step", 58, false},
		{"a race-docs leg whose test step failed alone", 59, true},
		{"another job whose one failed step has the test step's name", 60, false},
		{"an envoy-go leg whose failed step is a Bazel leg's verdict", 61, false},
		{"an envoy-go leg whose test step and events check failed", 62, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads, _ := newReads(t)
			result, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: tc.run, Attempt: 1, Completed: true, Conclusion: "failure"})
			if err != nil || len(result.Jobs) != 1 || (result.Jobs[0].TargetsFile != nil) != tc.explained {
				t.Fatalf("run %d: %+v, %v; want one entry, explained %t", tc.run, result.Jobs, err, tc.explained)
			}
		})
	}
}

func TestStagingFailedTargetsDropsTheStagingVerdictAlone(t *testing.T) {
	for _, tc := range []struct {
		run   int64
		count int
	}{{55, 1}, {56, 2}} {
		reads, _ := newReads(t)
		result, err := reads.ForStaging(nil).FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: tc.run, Attempt: 1})
		if err != nil || len(result.Jobs) != tc.count {
			t.Errorf("run %d: %+v, %v; want %d failed jobs", tc.run, result.Jobs, err, tc.count)
		}
	}
}

// A failed job's file explains its failure only where the job completed with the conclusion
// failure, its one failed step is the step that runs its configuration groups
// (mergebot.FailedTargetsStep), and no step was cancelled, timed out or did not complete; every
// other failed job is a nil entry, so the cause is unknown and the group splits. A job whose groups
// failed alone and that uploaded its file (run 31) is its file. A job whose groups failed and whose
// upload was cancelled (32), one cancelled at its time limit (33), one with no step data (34), one
// whose identity check failed beside its groups (35), one whose failed step is a renamed one (36),
// one that uploaded no file (37), one with a step not completed (38) and one with a step timed out
// (39) are each nil. A rule that reads only the failure of the other steps passes 32, 33 and 34
// and fails them; one that ignores the other steps passes 35 and fails it.
func TestAFailedJobsFileExplainsItOnlyWhereItsOneFailedStepRanTheGroups(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  int64
		file bool
	}{
		{"the groups' step failed alone", 31, true},
		{"the groups' step failed and another step was cancelled", 32, false},
		{"the job was cancelled at its time limit", 33, false},
		{"the job has no step data", 34, false},
		{"the groups' step and a second step failed", 35, false},
		{"the failed step is a renamed one", 36, false},
		{"the job uploaded no file", 37, false},
		{"a step did not complete", 38, false},
		{"a step timed out", 39, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads, _ := newReads(t)

			failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: row.run, Attempt: 1, Completed: true, Conclusion: "failure"})
			files := targetFiles(failures.Jobs)

			if err != nil || len(files) != 1 {
				t.Fatalf("run %d's failed-target files are %q, %v; want one entry, for its one failed job", row.run, files, err)
			}
			if row.file && string(files[0]) != `{"version": 1}` {
				t.Fatalf("run %d's entry is %q; want the job's file, which explains it", row.run, files[0])
			}
			if !row.file && files[0] != nil {
				t.Fatalf("run %d's entry is %q; want nil, a failure the file does not explain", row.run, files[0])
			}
		})
	}
}

// A job cancelled while another job of the run failed (fail-fast) is no entry and leaves the run
// explained, but it forbids the group to land; a cancelled job in a run where no job failed is an
// unexplained failure. In run 40 the go job failed in its groups' step alone and uploaded its file,
// and its sibling was cancelled: the files are the go job's file alone, with Cancelled set, so the
// member whose change reaches //a:a_test leaves, and with no member reaching it the group runs again
// rather than landing. In run 41 the one job was cancelled, though it uploaded a file: its entry is
// nil and the group splits. In run 31 no job was cancelled. A read that counts a cancelled job as
// a failed one adds a nil entry to run 40 and fails it; one that lets a cancelled job's file
// explain it runs run 41's group again and fails it.
func TestAJobCancelledBesideAFailedJobIsNoEntryAndForbidsLanding(t *testing.T) {
	t.Parallel()
	reads, g := newReads(t)
	readable, err := zipFile(g.readable)
	if err != nil {
		t.Fatal(err)
	}
	failed := func(run int64) mergebot.RunFailures {
		t.Helper()
		failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: run, Attempt: 1, Completed: true, Conclusion: "failure"})
		if err != nil {
			t.Fatalf("run %d's failures: %v", run, err)
		}
		return failures
	}
	verdict := func(failures mergebot.RunFailures, changes ...mergebot.MemberChange) (mergebot.CauseVerdict, []int) {
		cause := mergebot.FindCause(failures.Jobs, changes)
		cause.Cancelled = failures.Cancelled
		return cause.Verdict()
	}
	reaches := mergebot.MemberChange{Number: 3, Files: []string{"a/a.go"}}
	elsewhere := mergebot.MemberChange{Number: 2, Files: []string{"b/b.go"}}

	fastFailed := failed(40)
	fastFiles := targetFiles(fastFailed.Jobs)
	if !fastFailed.Cancelled || len(fastFiles) != 1 || string(fastFiles[0]) != string(readable) {
		t.Fatalf("run 40's failures are %d entries, cancelled %t; want the go job's file alone, and cancelled", len(fastFiles), fastFailed.Cancelled)
	}
	if got, leaving := verdict(fastFailed, elsewhere, reaches); got != mergebot.CauseLeaves || !slices.Equal(leaving, []int{3}) {
		t.Fatalf("run 40 with #3 reaching the failure: %q leaving %v; want #3 to leave", got, leaving)
	}
	if got, _ := verdict(fastFailed, elsewhere); got != mergebot.CauseRunsAgain {
		t.Fatalf("run 40 with no member reaching the failure: %q; want %q, not %q", got, mergebot.CauseRunsAgain, mergebot.CauseLands)
	}

	cancelledAlone := failed(41)
	cancelledFiles := targetFiles(cancelledAlone.Jobs)
	if !cancelledAlone.Cancelled || len(cancelledFiles) != 1 || cancelledFiles[0] != nil {
		t.Fatalf("run 41's failures are %q, cancelled %t; want one nil entry, an unexplained failure", cancelledFiles, cancelledAlone.Cancelled)
	}
	if got, _ := verdict(cancelledAlone, elsewhere); got != mergebot.CauseSplits {
		t.Fatalf("run 41, whose one job was cancelled: %q; want %q", got, mergebot.CauseSplits)
	}

	if failed(31).Cancelled {
		t.Fatal("run 31, which cancelled no job, reads as cancelled")
	}
}

func targetFiles(entries []mergebot.FailedJob) [][]byte {
	if entries == nil {
		return nil
	}
	files := make([][]byte, len(entries))
	for i, entry := range entries {
		files[i] = entry.TargetsFile
	}
	return files
}

// zipFile is the one file of zipped, an artifact's zip.
func zipFile(zipped []byte) ([]byte, error) {
	archive, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil || len(archive.File) != 1 {
		return nil, fmt.Errorf("the zip holds no one file: %v", err)
	}
	file, err := archive.File[0].Open()
	if err != nil {
		return nil, err
	}
	contents, err := io.ReadAll(file)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return contents, err
}
