package githubfake

import (
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"strconv"
	"time"
)

const headWorkflowPath = ".github/workflows/ci.yaml"

const ciTook = time.Minute

// HeadCI is the CI the fake answers for one head: one completed GitHub Actions check suite, whose
// id is also its workflow run's, the workflow run's one attempt, and the suite's check runs, all
// made at Made and completed a minute later. A head that draws no check run has no suite.
type HeadCI struct {
	Repository, SHA string
	Suite           int64
	WorkflowPath    string
	Made, Completed time.Time
	Runs            []CheckRun
}

// HeadCIOf is the CI the fake answers for the head at sha of repository (owner/name) when every
// head's CI was made at made (CIMadePath): the check-run count is sample's (Sample.CheckRunCount),
// so a load test that feeds a head's CI as events feeds exactly the runs the fake answers.
func HeadCIOf(sample *Sample, repository, sha string, made time.Time) HeadCI {
	return headCIOf(sample.checkRunCounts(), repository, sha, made)
}

func headCIOf(counts []int, repository, sha string, made time.Time) HeadCI {
	seed := sha256.Sum256([]byte(repository + "@" + sha))
	ci := HeadCI{
		Repository: repository, SHA: sha, Suite: int64(binary.BigEndian.Uint64(seed[:8]) >> 24), WorkflowPath: headWorkflowPath,
		Made: made.UTC(), Completed: made.UTC().Add(ciTook),
	}
	count := drawCount(counts, sha)
	ci.Runs = make([]CheckRun, 0, count)
	for i := range count {
		name := "check-" + strconv.Itoa(i+1)
		ci.Runs = append(ci.Runs, CheckRun{
			ID: ci.Suite*1000 + int64(i+1), Name: name, Status: "completed", Conclusion: "success",
			StartedAt: ci.Made, CompletedAt: ci.Completed, URL: ci.RunURL(),
			CheckSuiteID: ci.Suite, AppID: actionsAppID, AppSlug: actionsAppSlug, Title: name,
		})
	}
	return ci
}

func (f *Fake) headCI(repository, sha string) HeadCI {
	return headCIOf(f.checkRuns, repository, sha, time.Unix(f.ciMade.Load(), 0))
}

// RunURL is the html_url of the head's workflow run, which each of its check runs names as its
// details_url.
func (ci HeadCI) RunURL() string {
	return "https://github.com/" + ci.Repository + "/actions/runs/" + strconv.FormatInt(ci.Suite, 10)
}

func (ci HeadCI) repositoryPayload() map[string]any {
	return map[string]any{"id": repositoryID(ci.Repository), "full_name": ci.Repository}
}

func actionsApp() map[string]any {
	return map[string]any{"id": actionsAppID, "slug": actionsAppSlug, "name": "GitHub Actions"}
}

func (c *call) checkSuites() answer {
	ci := c.fake.headCI(c.repository(), c.params["sha"])
	suites := []any{}
	if len(ci.Runs) > 0 {
		suites = append(suites, map[string]any{
			"id": ci.Suite, "head_sha": ci.SHA, "head_branch": nil, "after": ci.SHA, "status": "completed", "conclusion": "success",
			"app": actionsApp(), "latest_check_runs_count": len(ci.Runs), "pull_requests": []any{},
			"created_at": ci.Made, "updated_at": ci.Completed, "repository": ci.repositoryPayload(),
		})
	}
	from, to, link := paginate(c.request, len(suites))
	return withLink(jsonAnswer(http.StatusOK, map[string]any{"total_count": len(suites), "check_suites": suites[from:to]}), link)
}

func (c *call) commitWorkflowRuns() answer {
	runs := []any{}
	if head := c.request.URL.Query().Get("head_sha"); head != "" {
		if ci := c.fake.headCI(c.repository(), head); len(ci.Runs) > 0 {
			runs = append(runs, map[string]any{
				"id": ci.Suite, "name": "ci", "path": ci.WorkflowPath, "run_attempt": 1, "check_suite_id": ci.Suite,
				"head_sha": ci.SHA, "head_branch": nil, "event": "pull_request", "status": "completed", "conclusion": "success",
				"created_at": ci.Made, "run_started_at": ci.Made, "updated_at": ci.Completed, "html_url": ci.RunURL(),
				"repository": ci.repositoryPayload(), "head_repository": ci.repositoryPayload(), "pull_requests": []any{},
			})
		}
	}
	from, to, link := paginate(c.request, len(runs))
	return withLink(jsonAnswer(http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": runs[from:to]}), link)
}

func (c *call) workflowRuns() answer {
	q := c.request.URL.Query()
	head, branch := q.Get("head_sha"), q.Get("branch")
	status := q.Get("status")
	if head == "" || branch == "" || (status != "" && status != "in_progress") {
		return emptyListOf("workflow_runs")(c)
	}
	event := q.Get("event")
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
