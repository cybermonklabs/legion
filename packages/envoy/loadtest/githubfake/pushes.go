package githubfake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// StagingRunTimeDefault is how long the run of a staging push takes where no other time is given
// (Options.StagingRunTime of `loadgen github-fake`): a chosen value, since no record of production's
// staged runs was read for it.
const StagingRunTimeDefault = 10 * time.Minute

// ci.yaml's push trigger is this prefix and main alone, so a push of any other ref starts no run.
const stagingBranches = "automation/merge-bot/"

// Push is a push of the merge bot's staging the fake is told of (TellPush), since it holds no
// repository a push could reach: its repository (owner/name), the branch without refs/heads/, the
// commit it put there and the login GitHub names as the actor of the run the push starts.
type Push struct {
	Repository string `json:"repo"`
	Ref        string `json:"ref"`
	SHA        string `json:"sha"`
	Actor      string `json:"actor"`
}

type workflowRun struct {
	id                             int64
	repository, sha, event, branch string
	actor                          string
	began, ends                    time.Time
}

func (r workflowRun) state(now time.Time) (status string, conclusion, completed any) {
	if now.Before(r.ends) {
		return "in_progress", nil, nil
	}
	return "completed", "success", r.ends
}

func (r workflowRun) payload(now time.Time) map[string]any {
	status, conclusion, _ := r.state(now)
	updated := r.ends
	if now.Before(updated) {
		updated = r.began
	}
	repository := map[string]any{"id": repositoryID(r.repository), "full_name": r.repository}
	run := map[string]any{
		"id": r.id, "name": "ci", "path": headWorkflowPath, "run_attempt": 1, "check_suite_id": r.id,
		"head_sha": r.sha, "head_branch": nil, "event": r.event, "status": status, "conclusion": conclusion,
		"created_at": r.began, "run_started_at": r.began, "updated_at": updated,
		"html_url":   "https://github.com/" + r.repository + "/actions/runs/" + strconv.FormatInt(r.id, 10),
		"repository": repository, "head_repository": repository, "pull_requests": []any{},
	}
	if r.branch != "" {
		run["head_branch"] = r.branch
	}
	if r.actor != "" {
		run["actor"] = map[string]string{"login": r.actor}
	}
	return run
}

func (r workflowRun) job(now time.Time) map[string]any {
	status, conclusion, completed := r.state(now)
	check := r.id * 1000
	return map[string]any{
		"id": check, "run_id": r.id, "run_attempt": 1, "name": "ci", "head_sha": r.sha, "status": status, "conclusion": conclusion,
		"started_at": r.began, "completed_at": completed, "steps": []any{},
		"check_run_url": "https://api.github.com/repos/" + r.repository + "/check-runs/" + strconv.FormatInt(check, 10),
	}
}

func (f *Fake) takePush(r *http.Request) answer {
	var told Push
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&told); err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: a push's body is no Push: " + err.Error()})
	}
	if err := f.push(told); err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": err.Error()})
	}
	return noContent()
}

func (f *Fake) push(told Push) error {
	if _, err := ownerOf(told.Repository); err != nil {
		return err
	}
	switch {
	case told.Ref == "":
		return fmt.Errorf("githubfake: a push to %s names no ref", told.Repository)
	case !wholeSHA.MatchString(told.SHA):
		return fmt.Errorf("githubfake: a push of %s to %s names %q, which is no whole commit", told.Ref, told.Repository, told.SHA)
	case told.Actor == "":
		return fmt.Errorf("githubfake: a push of %s to %s names no actor", told.Ref, told.Repository)
	}
	if !strings.HasPrefix(told.Ref, stagingBranches) {
		return nil
	}
	began := time.Now().UTC().Truncate(time.Second)
	sum := sha256.Sum256([]byte(told.Repository + "@" + told.SHA + ":" + told.Ref))
	run := workflowRun{
		id: int64(binary.BigEndian.Uint64(sum[:8]) >> 24), repository: told.Repository, sha: told.SHA, event: "push",
		branch: told.Ref, actor: told.Actor, began: began, ends: began.Add(f.stagingRunTime),
	}
	f.runsMu.Lock()
	defer f.runsMu.Unlock()
	if _, pushed := f.runs[run.id]; pushed {
		return nil
	}
	f.runs[run.id] = run
	key := stagedCommit{strings.ToLower(told.Repository), told.SHA}
	f.staged[key] = append(f.staged[key], run.id)
	return nil
}

type stagedCommit struct{ repository, sha string }

func (f *Fake) stagedRuns(repository, sha string) []workflowRun {
	f.runsMu.Lock()
	defer f.runsMu.Unlock()
	runs := []workflowRun{}
	for _, id := range slices.Backward(f.staged[stagedCommit{strings.ToLower(repository), sha}]) {
		runs = append(runs, f.runs[id])
	}
	return runs
}

func (f *Fake) runOf(repository, id string) (workflowRun, bool) {
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return workflowRun{}, false
	}
	f.runsMu.Lock()
	defer f.runsMu.Unlock()
	run, ok := f.runs[number]
	return run, ok && strings.EqualFold(run.repository, repository)
}

func (c *call) attemptJobs() answer {
	jobs := []any{}
	if run, ok := c.fake.runOf(c.repository(), c.params["run"]); ok && c.params["attempt"] == "1" {
		jobs = append(jobs, run.job(time.Now()))
	}
	from, to, link := paginate(c.request, len(jobs))
	return withLink(jsonAnswer(http.StatusOK, map[string]any{"total_count": len(jobs), "jobs": jobs[from:to]}), link)
}

// TellPush tells the fake at base of p with client (POST PushesPath), and refuses any answer but
// 204, quoting the fake's.
func TellPush(ctx context.Context, client *http.Client, base string, p Push) error {
	return tell(ctx, client, strings.TrimSuffix(base, "/")+PushesPath, p, fmt.Sprintf("push of %s to %s", p.Ref, p.Repository))
}

func tell(ctx context.Context, client *http.Client, url string, fact any, name string) error {
	body, err := json.Marshal(fact)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("tell the GitHub fake of the %s: %w", name, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusNoContent {
		answer, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("tell the GitHub fake of the %s: it answered %s %s", name, response.Status, bytes.TrimSpace(answer))
	}
	return nil
}
