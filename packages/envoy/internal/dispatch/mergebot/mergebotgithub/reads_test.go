package mergebotgithub_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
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

// fakeGitHub answers the App's installation and token mint and the reads the bot makes of
// acme/widgets: pull request #7 at head with its files, #8 at another head, the runs of one merge
// group, run 21's jobs and artifacts, and the download of each failed-target file: zipped, the go
// job's, and earlier, that of a job of the run's first attempt. It counts the reads of #8's files,
// which a head that moved makes none of.
type fakeGitHub struct {
	t        *testing.T
	base     string
	zipped   []byte
	earlier  []byte
	files8   int
	pageSize string
}

// zipOf is a zip holding the one file mergebot.FailedTargetsName, with data.
func zipOf(t *testing.T, data string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	file, err := archive.Create(mergebot.FailedTargetsName)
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
	g := &fakeGitHub{t: t, zipped: zipOf(t, `{"version": 1}`), earlier: zipOf(t, `{"version": 1, "attempt": 1}`)}
	g.base = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	_, pemText := githubapptest.Key(t)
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
	case path == "/repos/"+repo+"/actions/runs":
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
	case path == "/repos/"+repo+"/actions/runs/21/attempts/2/jobs":
		jobs := []map[string]any{}
		if page == "1" {
			for _, j := range []struct {
				id               int64
				name, conclusion string
			}{{5001, "lint", "timed_out"}, {5002, "go (leg 1)", "failure"}, {5003, mergebot.CIOKCheck, "failure"}, {5004, "go (leg 2)", "success"}} {
				jobs = append(jobs, map[string]any{"id": j.id, "check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", repo, j.id),
					"name": j.name, "conclusion": j.conclusion, "head_sha": group, "steps": []any{}})
			}
		}
		g.encode(w, map[string]any{"total_count": 4, "jobs": jobs})
	case path == "/repos/"+repo+"/actions/runs/21/artifacts":
		artifacts := []map[string]any{}
		if page == "1" {
			artifact := func(id int64, name string, zipped []byte) map[string]any {
				sum := sha256.Sum256(zipped)
				return map[string]any{"id": id, "name": name, "size_in_bytes": len(zipped), "digest": "sha256:" + hex.EncodeToString(sum[:]), "workflow_run": map[string]any{"id": 21}}
			}
			artifacts = []map[string]any{
				artifact(300, mergebot.FailedTargetsArtifactPrefix+"5000", g.earlier),
				artifact(301, mergebot.FailedTargetsArtifactPrefix+"5002", g.zipped),
				{"id": 302, "name": "bazel-bep-go-legs-1", "size_in_bytes": 10, "digest": "sha256:" + strings.Repeat("0", 64), "workflow_run": map[string]any{"id": 21}},
			}
		}
		g.encode(w, map[string]any{"total_count": 3, "artifacts": artifacts})
	case strings.HasPrefix(path, "/repos/"+repo+"/actions/artifacts/") && strings.HasSuffix(path, "/zip"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"+repo+"/actions/artifacts/"), "/zip")
		w.Header().Set("Location", g.base+"/storage/"+id)
		w.WriteHeader(http.StatusFound)
	case path == "/storage/300":
		_, _ = w.Write(g.earlier)
	case path == "/storage/301":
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
	if wantPR := (mergebot.PullRequestState{Head: head, Merged: true, MergedAt: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}); err != nil || pr != wantPR {
		t.Errorf("#7 reads %+v, %v; want %+v", pr, err, wantPR)
	}

	runs, err := reads.MergeGroupRuns(ctx, repo, group)
	wantRuns := []mergebot.GroupRun{
		{ID: 21, Attempt: 2, Completed: true, Conclusion: "failure", CompletedAt: time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)},
		{ID: 22, Attempt: 1},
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

	files, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 21, Attempt: 2, Completed: true, Conclusion: "failure"})

	if err != nil || len(files) != 2 || files[0] != nil || string(files[1]) != `{"version": 1}` {
		t.Fatalf("run 21's failed-target files are %q, %v; want nil for the lint job, which uploaded none, then the go job's file", files, err)
	}
	if verdict, _ := mergebot.FindCause(files, nil).Verdict(); verdict != mergebot.CauseSplits {
		t.Fatalf("the cause of files with a failed job's entry nil is %q; want %q, an unknown cause", verdict, mergebot.CauseSplits)
	}
}
