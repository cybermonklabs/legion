package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Bodies builds GitHub's JSON for the world's objects: a webhook delivery's body, and the REST
// answers the stand-in gives. Each body starts from a recorded body of scripts/fixtures/github/
// recorded of its kind, so its members and its size are a GitHub body's, with the members the
// record reads set from the world.
type Bodies struct {
	world     *World
	templates map[string]map[string]any // by kind: the recorded body's object (check_run, ...)
	top       map[string]map[string]any // by kind: the recorded body's other members
}

var (
	bodiesOnce sync.Map // *World -> func() (*Bodies, error)
)

// BodiesOf is the world's Bodies, read once from its Config.Fixtures directory.
func BodiesOf(w *World) (*Bodies, error) {
	load, _ := bodiesOnce.LoadOrStore(w, sync.OnceValues(func() (*Bodies, error) { return newBodies(w) }))
	return load.(func() (*Bodies, error))()
}

func newBodies(w *World) (*Bodies, error) {
	b := &Bodies{world: w, templates: map[string]map[string]any{}, top: map[string]map[string]any{}}
	for kind, file := range map[string]string{
		KindCheckRun:    "check_run-completed.json",
		KindCheckSuite:  "check_suite-completed.json",
		KindWorkflowRun: "workflow_run-completed.json",
		KindWorkflowJob: "workflow_job-completed.json",
	} {
		raw, err := os.ReadFile(filepath.Join(w.Config.Fixtures, file))
		if err != nil {
			return nil, err
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		object, ok := body[kind].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s holds no %s object", file, kind)
		}
		delete(body, kind)
		delete(body, "action")
		b.templates[kind], b.top[kind] = object, body
	}
	return b, nil
}

// stamp is t as GitHub writes a time.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// nullable is s, or JSON null where it is empty.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// repository is GitHub's repository object of repo, from the recorded one: its id, names, owner
// and default branch "main".
func (b *Bodies) repository(repo string) map[string]any {
	recorded, _ := b.top[KindWorkflowRun]["repository"].(map[string]any)
	r := maps.Clone(recorded)
	owner, name := splitRepo(repo)
	r["id"] = b.world.RepoID(repo)
	r["node_id"] = "R_sim" + strconv.FormatInt(b.world.RepoID(repo), 10)
	r["name"], r["full_name"], r["default_branch"] = name, repo, "main"
	r["html_url"], r["url"] = "https://github.com/"+repo, "https://api.github.com/repos/"+repo
	r["owner"] = map[string]any{"login": owner, "id": 9001, "type": "Organization"}
	return r
}

// actionsApp is the App object of GitHub Actions.
func actionsApp() map[string]any {
	return map[string]any{"id": ActionsAppID, "slug": "github-actions", "name": "GitHub Actions", "node_id": "MDM6QXBwMTUzNjg=",
		"owner": map[string]any{"login": "github", "id": 9919}}
}

// pullRequests is the pull_requests member of an object of run: its head's pull request where the
// run is of a pull request.
func pullRequests(run *WorkflowRun) []any {
	h := run.Head
	if h.PR == nil || run.Default || run.Event == "merge_group" {
		return []any{}
	}
	return []any{map[string]any{
		"number": h.PR.Number, "url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", h.Repo, h.PR.Number),
		"head": map[string]any{"ref": run.Branch, "sha": h.SHA}, "base": map[string]any{"ref": "main", "sha": "0000000000000000000000000000000000000000"},
	}}
}

// CheckRun is check run c's object at t (GitHub's REST answer and a check_run delivery's object).
func (b *Bodies) CheckRun(c *CheckRun, t time.Time) map[string]any {
	run := c.Attempt.Run
	repo := run.Head.Repo
	o := maps.Clone(b.templates[KindCheckRun])
	status, conclusion, _ := c.StatusAt(t)
	o["id"], o["node_id"], o["head_sha"], o["external_id"], o["name"] = c.ID, "CR_sim"+formatID(c.ID), run.Head.SHA, "", c.Name
	o["url"] = fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", repo, c.ID)
	o["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repo, run.ID, c.ID)
	o["details_url"] = o["html_url"]
	o["status"], o["conclusion"] = status, nullable(conclusion)
	o["started_at"] = stamp(c.StartedField)
	o["completed_at"] = nil
	if status == "completed" {
		o["completed_at"] = stamp(c.CompletedField)
	}
	o["check_suite"] = map[string]any{"id": run.Suite.ID, "head_branch": run.Branch, "head_sha": run.Head.SHA}
	o["app"] = actionsApp()
	o["pull_requests"] = pullRequests(run)
	return o
}

// Suite is suite s's object at t, nil before its run's first attempt started.
func (b *Bodies) Suite(s *Suite, t time.Time) map[string]any {
	state := b.world.SuiteAt(s, t)
	if state.Attempt == nil {
		return nil
	}
	run := s.Run
	repo := run.Head.Repo
	o := maps.Clone(b.templates[KindCheckSuite])
	o["id"], o["node_id"], o["head_branch"], o["head_sha"] = s.ID, "CS_sim"+formatID(s.ID), run.Branch, run.Head.SHA
	o["status"], o["conclusion"] = state.Status, nullable(state.Conclusion)
	o["url"] = fmt.Sprintf("https://api.github.com/repos/%s/check-suites/%d", repo, s.ID)
	o["check_runs_url"] = fmt.Sprintf("https://api.github.com/repos/%s/check-suites/%d/check-runs", repo, s.ID)
	o["before"], o["after"] = "0000000000000000000000000000000000000000", run.Head.SHA
	o["pull_requests"] = pullRequests(run)
	o["app"] = actionsApp()
	o["created_at"], o["updated_at"] = stamp(run.Attempts[0].Start), stamp(state.UpdatedAt)
	o["latest_check_runs_count"] = state.LatestCount
	o["rerequestable"], o["runs_rerequestable"] = true, true
	return o
}

// WorkflowRun is run's attempt a's object at t.
func (b *Bodies) WorkflowRun(a *Attempt, t time.Time) map[string]any {
	run := a.Run
	repo := run.Head.Repo
	o := maps.Clone(b.templates[KindWorkflowRun])
	status, conclusion := a.RunStatusAt(t)
	name := fmt.Sprintf("workflow-%d", run.Workflow)
	o["id"], o["node_id"], o["name"], o["display_title"] = run.ID, "WFR_sim"+formatID(run.ID), name, name
	o["head_branch"], o["head_sha"], o["event"] = run.Branch, run.Head.SHA, run.Event
	o["path"] = fmt.Sprintf(".github/workflows/workflow-%d.yaml", run.Workflow)
	o["run_number"], o["run_attempt"] = run.Number, a.N
	o["workflow_id"] = 7000 + run.Workflow
	o["status"], o["conclusion"] = status, nullable(conclusion)
	o["check_suite_id"], o["check_suite_node_id"] = run.Suite.ID, "CS_sim"+formatID(run.Suite.ID)
	o["check_suite_url"] = fmt.Sprintf("https://api.github.com/repos/%s/check-suites/%d", repo, run.Suite.ID)
	base := fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", repo, run.ID)
	o["url"], o["html_url"] = base, fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, run.ID)
	o["jobs_url"], o["logs_url"] = base+"/jobs", base+"/logs"
	o["artifacts_url"], o["cancel_url"], o["rerun_url"] = base+"/artifacts", base+"/cancel", base+"/rerun"
	o["previous_attempt_url"] = nil
	if a.N > 1 {
		o["previous_attempt_url"] = fmt.Sprintf("%s/attempts/%d", base, a.N-1)
	}
	o["created_at"], o["run_started_at"] = stamp(run.Attempts[0].Start), stamp(a.Start)
	updated := a.Start
	if status != "queued" {
		updated = a.FirstStart
	}
	if status == "completed" {
		updated = a.RunDoneAt
	}
	o["updated_at"] = stamp(updated)
	o["pull_requests"] = pullRequests(run)
	o["repository"], o["head_repository"] = b.repository(repo), b.repository(repo)
	return o
}

// WorkflowJob is job c's object at t.
func (b *Bodies) WorkflowJob(c *CheckRun, t time.Time) map[string]any {
	run := c.Attempt.Run
	repo := run.Head.Repo
	o := maps.Clone(b.templates[KindWorkflowJob])
	status, conclusion, _ := c.StatusAt(t)
	o["id"], o["node_id"], o["run_id"], o["run_attempt"] = c.ID, "CR_sim"+formatID(c.ID), run.ID, c.Attempt.N
	o["run_url"] = fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", repo, run.ID)
	o["head_sha"], o["head_branch"], o["name"] = run.Head.SHA, run.Branch, c.Name
	o["url"] = fmt.Sprintf("https://api.github.com/repos/%s/actions/jobs/%d", repo, c.ID)
	o["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repo, run.ID, c.ID)
	o["check_run_url"] = fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", repo, c.ID)
	o["status"], o["conclusion"] = status, nullable(conclusion)
	o["created_at"], o["started_at"] = stamp(c.Created), stamp(c.StartedField)
	o["completed_at"] = nil
	if status == "completed" {
		o["completed_at"] = stamp(c.CompletedField)
	}
	o["workflow_name"] = fmt.Sprintf("workflow-%d", run.Workflow)
	return o
}

// Webhook is the body GitHub delivers for d: its action, its object at the moment it describes,
// and the repository, sender and installation.
func (b *Bodies) Webhook(d *Delivery) ([]byte, error) {
	t := d.EventAt()
	body := maps.Clone(b.top[d.Kind])
	body["action"] = d.Action
	switch d.Kind {
	case KindCheckRun:
		body[d.Kind] = b.CheckRun(d.Job, t)
	case KindWorkflowJob:
		body[d.Kind] = b.WorkflowJob(d.Job, t)
	case KindCheckSuite:
		body[d.Kind] = b.Suite(d.Run.Suite, t)
	case KindWorkflowRun:
		body[d.Kind] = b.WorkflowRun(d.Run.Attempts[d.Attempt-1], t)
	default:
		return nil, fmt.Errorf("no body for a %s delivery", d.Kind)
	}
	body["repository"] = b.repository(d.Head.Repo)
	body["installation"] = map[string]any{"id": InstallationID, "node_id": "MDIzOkludGVncmF0aW9uSW5zdGFsbGF0aW9uNw=="}
	return json.Marshal(body)
}

// splitRepo is owner/repo's owner and name.
func splitRepo(repo string) (owner, name string) {
	for i := range len(repo) {
		if repo[i] == '/' {
			return repo[:i], repo[i+1:]
		}
	}
	return repo, ""
}
