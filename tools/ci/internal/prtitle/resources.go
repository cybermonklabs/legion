package prtitle

import (
	"time"
)

// The legacy workflow, its one job's check name and the event its rows come from.
const (
	workflowFile     = "pr-title.yaml"
	workflowPath     = ".github/workflows/" + workflowFile
	checkName        = "pr-title"
	pullRequestEvent = "pull_request"
)

// pullRequest is the part of a pull request the selection reads.
type pullRequest struct {
	Number int
	Open   bool
	Head   string
	Base   string
}

// restPull is a pull request as the REST API answers it.
type restPull struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (p restPull) pull() pullRequest {
	return pullRequest{Number: p.Number, Open: p.State == "open", Head: p.Head.SHA, Base: p.Base.Ref}
}

// workflowRun is a workflow run as the Actions API answers it, a run's attempt among them: its
// run_attempt, status, conclusion and run_started_at are those of its newest attempt, and its
// created_at the run's own, which a re-run keeps.
type workflowRun struct {
	ID           int64     `json:"id"`
	RunAttempt   int       `json:"run_attempt"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	Event        string    `json:"event"`
	Path         string    `json:"path"`
	HeadSHA      string    `json:"head_sha"`
	HeadBranch   string    `json:"head_branch"`
	CheckSuiteID int64     `json:"check_suite_id"`
	CreatedAt    time.Time `json:"created_at"`
	RunStartedAt time.Time `json:"run_started_at"`
	Repository   struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	HeadRepository *struct {
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"head_repository"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
}

// legacy holds a run to the legacy workflow: this repository's pr-title.yaml, run on a pull
// request.
func (w workflowRun) legacy(repository string) bool {
	return w.Repository.FullName == repository && w.Path == workflowPath && w.Event == pullRequestEvent
}

// of holds a run to one pull request's head. A run that names no pull request (a fork's, or one
// whose pull request GitHub no longer lists) is taken as the head's.
func (w workflowRun) of(number int, head string) bool {
	if w.HeadSHA != head {
		return false
	}
	if len(w.PullRequests) == 0 {
		return true
	}
	for _, p := range w.PullRequests {
		if p.Number == number {
			return true
		}
	}
	return false
}

// runList is one page of a runs list. Its total_count counts every run the query selects, past
// the 1000 GitHub lists, and a page without one is refused rather than read as none.
type runList struct {
	TotalCount   *int          `json:"total_count"`
	WorkflowRuns []workflowRun `json:"workflow_runs"`
}

// checkRun is a check run as the Checks API answers it: a row of the head's checks.
type checkRun struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	StartedAt  *time.Time `json:"started_at"`
	CheckSuite struct {
		ID int64 `json:"id"`
	} `json:"check_suite"`
}

type checkRunList struct {
	CheckRuns []checkRun `json:"check_runs"`
}

// editsQuery reads a pull request's newest body edit (userContentEdits lists the newest first)
// and its newest title rename (a timeline lists the oldest first).
const editsQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){number state headRefOid userContentEdits(first:1){nodes{editedAt}} timelineItems(itemTypes:[RENAMED_TITLE_EVENT],last:1){nodes{...on RenamedTitleEvent{createdAt}}}}}}`

type editHistory struct {
	Repository struct {
		PullRequest *struct {
			UserContentEdits struct {
				Nodes []*struct {
					EditedAt time.Time `json:"editedAt"`
				} `json:"nodes"`
			} `json:"userContentEdits"`
			TimelineItems struct {
				Nodes []*struct {
					CreatedAt time.Time `json:"createdAt"`
				} `json:"nodes"`
			} `json:"timelineItems"`
		} `json:"pullRequest"`
	} `json:"repository"`
}

// openQuery lists the open pull requests, whatever their base, a page at a time.
const openQuery = `query($owner:String!,$name:String!,$after:String){repository(owner:$owner,name:$name){pullRequests(states:OPEN,first:100,after:$after){pageInfo{hasNextPage endCursor} nodes{number state baseRefName headRefOid}}}}`

type openPage struct {
	Repository struct {
		PullRequests struct {
			PageInfo struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Nodes []struct {
				Number      int    `json:"number"`
				State       string `json:"state"`
				BaseRefName string `json:"baseRefName"`
				HeadRefOid  string `json:"headRefOid"`
			} `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}
