package githubfake

import (
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"path"
	"strconv"
	"time"
)

const headWorkflowPath = ".github/workflows/ci.yaml"

const ciTook = time.Minute

type headCI struct {
	repository, sha string
	suite           int64
	made            time.Time
	runs            []CheckRun
}

func (f *Fake) headCI(repository, sha string) headCI {
	seed := sha256.Sum256([]byte(repository + "@" + sha))
	ci := headCI{
		repository: repository, sha: sha, suite: int64(binary.BigEndian.Uint64(seed[:8]) >> 24),
		made: time.Unix(f.ciMade.Load(), 0).UTC(),
	}
	count := drawCount(f.checkRuns, sha)
	ci.runs = make([]CheckRun, 0, count)
	for i := range count {
		name := "check-" + strconv.Itoa(i+1)
		ci.runs = append(ci.runs, CheckRun{
			ID: ci.suite*1000 + int64(i+1), Name: name, Status: "completed", Conclusion: "success",
			StartedAt: ci.made, CompletedAt: ci.completedAt(), URL: ci.runURL(),
			CheckSuiteID: ci.suite, AppID: actionsAppID, AppSlug: actionsAppSlug, Title: name,
		})
	}
	return ci
}

func (ci headCI) runURL() string {
	return "https://github.com/" + ci.repository + "/actions/runs/" + strconv.FormatInt(ci.suite, 10)
}

func (ci headCI) completedAt() time.Time {
	return ci.made.Add(ciTook)
}

func (ci headCI) repositoryPayload() map[string]any {
	return map[string]any{"id": repositoryID(ci.repository), "full_name": ci.repository}
}

func actionsApp() map[string]any {
	return map[string]any{"id": actionsAppID, "slug": actionsAppSlug, "name": "GitHub Actions"}
}

func (c *call) checkSuites() answer {
	ci := c.fake.headCI(c.repository(), c.params["sha"])
	suites := []any{}
	if len(ci.runs) > 0 {
		suites = append(suites, map[string]any{
			"id": ci.suite, "head_sha": ci.sha, "head_branch": nil, "after": ci.sha, "status": "completed", "conclusion": "success",
			"app": actionsApp(), "latest_check_runs_count": len(ci.runs), "pull_requests": []any{},
			"created_at": ci.made, "updated_at": ci.completedAt(), "repository": ci.repositoryPayload(),
		})
	}
	from, to, link := paginate(c.request, len(suites))
	return withLink(jsonAnswer(http.StatusOK, map[string]any{"total_count": len(suites), "check_suites": suites[from:to]}), link)
}

func (f *Fake) headRuns(repository, sha string) []workflowRun {
	ci := f.headCI(repository, sha)
	if len(ci.runs) == 0 {
		return nil
	}
	run := workflowRun{id: ci.suite, repository: repository, sha: sha, event: "pull_request", began: ci.made, ends: ci.completedAt()}
	f.runsMu.Lock()
	defer f.runsMu.Unlock()
	f.runs[run.id] = run
	return []workflowRun{run}
}

func (c *call) listRuns(runs []workflowRun) answer {
	now := time.Now()
	from, to, link := paginate(c.request, len(runs))
	page := []any{}
	for _, run := range runs[from:to] {
		page = append(page, run.payload(now))
	}
	return withLink(jsonAnswer(http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": page}), link)
}

func (c *call) commitWorkflowRuns() answer {
	head := c.request.URL.Query().Get("head_sha")
	if head == "" {
		return c.listRuns(nil)
	}
	return c.listRuns(c.fake.headRuns(c.repository(), head))
}

func (c *call) workflowRuns() answer {
	q := c.request.URL.Query()
	head, branch, event := q.Get("head_sha"), q.Get("branch"), q.Get("event")
	status := q.Get("status")
	if head != "" && branch == "" && status == "" && path.Base(headWorkflowPath) == c.params["workflow"] {
		switch event {
		case "pull_request":
			return c.listRuns(c.fake.headRuns(c.repository(), head))
		case "push":
			return c.listRuns(c.fake.stagedRuns(c.repository(), head))
		}
	}
	if head == "" || branch == "" || (status != "" && status != "in_progress") {
		return emptyListOf("workflow_runs")(c)
	}
	if event == "" {
		event = "merge_group"
	}
	sum := sha256.Sum256([]byte(c.repository() + "/" + c.params["workflow"] + "@" + head))
	id := int64(binary.BigEndian.Uint32(sum[:4]))
	return jsonAnswer(http.StatusOK, map[string]any{"total_count": 1, "workflow_runs": []any{map[string]any{
		"id": id, "head_branch": branch, "head_sha": head, "status": "in_progress", "event": event,
		"created_at": time.Now().UTC().Add(-time.Minute).Truncate(time.Second), "display_title": "Merge group " + head[:min(7, len(head))],
		"path": ".github/workflows/" + c.params["workflow"], "actor": map[string]string{"login": "github-actions[bot]"},
	}}})
}
