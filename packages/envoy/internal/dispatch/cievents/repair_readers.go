package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// suiteRunsPageSize is the runs GitHub lists to a full page of a suite's runs listing
// (githubapp.Client.SuiteCheckRunsPageJSON asks for 100).
const suiteRunsPageSize = 100

// suiteRunsMaxPages bounds one listing of a suite's runs: 3,000 runs, far over the runs any one
// workflow attempt makes, so a total_count GitHub got wrong costs a bounded read.
const suiteRunsMaxPages = 30

// Readers are the repair's readers of each object kind it reads (lanerepair.Publisher.Readers):
// a check run, a check suite, a workflow run at its newest attempt or at one attempt, a short
// suite's newest-attempt runs (lanerepair.SuiteRuns), and one commit status context's newest
// status.
func Readers() map[string]lanerepair.Reader {
	return map[string]lanerepair.Reader{
		contracts.GithubCheckRun:    lanerepair.ReadCheckRun,
		contracts.GithubCheckSuite:  readCheckSuite,
		contracts.GithubWorkflowRun: readWorkflowRun,
		contracts.GithubWorkflowJob: readWorkflowJob,
		lanerepair.SuiteRuns:        readSuiteRuns,
		contracts.GithubStatusKind:  readStatusContext,
	}
}

// readCheckSuite reads one check suite by its id.
func readCheckSuite(ctx context.Context, client *githubapp.Client, token string, o lanerepair.Object) ([]lanerepair.Answer, error) {
	return readOne(o, contracts.GithubCheckSuite, func(owner, repo string) ([]byte, int, error) {
		return client.CheckSuiteJSON(ctx, token, owner, repo, o.ID)
	})
}

// readWorkflowRun reads workflow run o.ID: at its newest attempt where o.Attempt is 0, else at
// attempt o.Attempt, which the workflow_run handler applies to that attempt's row.
func readWorkflowRun(ctx context.Context, client *githubapp.Client, token string, o lanerepair.Object) ([]lanerepair.Answer, error) {
	return readOne(o, contracts.GithubWorkflowRun, func(owner, repo string) ([]byte, int, error) {
		if o.Attempt == 0 {
			return client.WorkflowRunJSON(ctx, token, owner, repo, o.ID)
		}
		return client.WorkflowRunAttemptJSON(ctx, token, owner, repo, o.ID, o.Attempt)
	})
}

func readWorkflowJob(ctx context.Context, client *githubapp.Client, token string, o lanerepair.Object) ([]lanerepair.Answer, error) {
	return readOne(o, contracts.GithubWorkflowJob, func(owner, repo string) ([]byte, int, error) {
		return client.WorkflowJobJSON(ctx, token, owner, repo, o.ID)
	})
}

// readStatusContext reads the newest status of context o.Name at commit o.HeadSHA in one GraphQL
// request (Commit.status.context(name:)), and answers it as one status answer
// (contracts.StatusListAnswerBody): the status as the commit's status list would list it, its
// creator a Bot's login with "[bot]" and its databaseId as its id (null where GitHub names no
// creator or no databaseId); none where the commit holds no status of the context. A read
// GitHub answers with another status than 200 is the read's failed Answer.
func readStatusContext(ctx context.Context, client *githubapp.Client, token string, o lanerepair.Object) ([]lanerepair.Answer, error) {
	answers, err := readOne(o, contracts.GithubStatusKind, func(owner, repo string) ([]byte, int, error) {
		return client.StatusContextJSON(ctx, token, owner, repo, o.HeadSHA, o.Name)
	})
	if err != nil || answers[0].Status != http.StatusOK || answers[0].TooLarge {
		return answers, err
	}
	statuses, err := statusContextAsList(answers[0].Body)
	if err != nil {
		return nil, fmt.Errorf("cievents: decode the status %q of %s at %s: %w", o.Name, o.Repo, o.HeadSHA, err)
	}
	answers[0].Body = contracts.StatusListAnswerBody(statuses)
	return answers, nil
}

// statusContextAsList is GitHub's GraphQL answer of one status context as the statuses a status
// answer holds: the one status in the REST list's names, or none where the answer names no context.
func statusContextAsList(body []byte) ([]map[string]any, error) {
	var answer struct {
		Data *struct {
			Repository *struct {
				Object *struct {
					Status *struct {
						Context *struct {
							Context     string  `json:"context"`
							State       string  `json:"state"`
							Description *string `json:"description"`
							TargetURL   *string `json:"targetUrl"`
							CreatedAt   string  `json:"createdAt"`
							Creator     *struct {
								Typename   string `json:"__typename"`
								Login      string `json:"login"`
								DatabaseID *int64 `json:"databaseId"`
							} `json:"creator"`
						} `json:"context"`
					} `json:"status"`
				} `json:"object"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, err
	}
	if answer.Data == nil || answer.Data.Repository == nil || answer.Data.Repository.Object == nil ||
		answer.Data.Repository.Object.Status == nil || answer.Data.Repository.Object.Status.Context == nil {
		return nil, nil
	}
	context := answer.Data.Repository.Object.Status.Context
	status := map[string]any{"context": context.Context, "state": strings.ToLower(context.State), "created_at": context.CreatedAt,
		"description": context.Description, "target_url": context.TargetURL, "creator": nil}
	if creator := context.Creator; creator != nil && creator.DatabaseID != nil && creator.Login != "" {
		login := creator.Login
		if creator.Typename == "Bot" && !strings.HasSuffix(login, "[bot]") {
			login += "[bot]"
		}
		status["creator"] = map[string]any{"login": login, "id": *creator.DatabaseID}
	}
	return []map[string]any{status}, nil
}

// readOne is the read of o that GitHub answers in one request, read, as one Answer of kind under
// o's id (lanerepair.AnswerOf).
func readOne(o lanerepair.Object, kind string, read func(owner, repo string) ([]byte, int, error)) ([]lanerepair.Answer, error) {
	owner, repo, err := o.OwnerRepo()
	if err != nil {
		return nil, err
	}
	body, status, err := read(owner, repo)
	answer, err := lanerepair.AnswerOf(kind, o.ID, body, status, err)
	if err != nil {
		return nil, fmt.Errorf("cievents: read %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
	}
	return []lanerepair.Answer{answer}, nil
}

// readSuiteRuns lists suite o.ID's runs of its newest attempt with filter=latest, one Answer of
// kind check_run for each run, its body the run's JSON as GitHub listed it. It reads page 1, then
// the pages page 1's total_count needs (GitHub's count of the suite's newest-attempt runs, its
// latest_check_runs_count), stopping after a page shorter than 100 and at suiteRunsMaxPages. A
// page GitHub answers with another status than 200, or past the client's limit, ends the listing:
// the runs listed before it, then that page's Answer under the suite (lanerepair.AnswerOf), so the
// read is recorded as the suite's failed read. A listing that lists no run answers the suite's read,
// 200 with no body, so the read is recorded and the need waits.
func readSuiteRuns(ctx context.Context, client *githubapp.Client, token string, o lanerepair.Object) ([]lanerepair.Answer, error) {
	owner, repo, err := o.OwnerRepo()
	if err != nil {
		return nil, err
	}
	var answers []lanerepair.Answer
	pages := 1
	for page := 1; page <= pages; page++ {
		body, status, err := client.SuiteCheckRunsPageJSON(ctx, token, owner, repo, o.ID, page)
		pageAnswer, err := lanerepair.AnswerOf(contracts.GithubCheckSuite, o.ID, body, status, err)
		if err != nil {
			return nil, fmt.Errorf("cievents: list the runs of check suite %d of %s, page %d: %w", o.ID, o.Repo, page, err)
		}
		if pageAnswer.Status != http.StatusOK || pageAnswer.TooLarge {
			return append(answers, pageAnswer), nil
		}
		var listing struct {
			Total int               `json:"total_count"`
			Runs  []json.RawMessage `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &listing); err != nil {
			return nil, fmt.Errorf("cievents: decode the runs of check suite %d of %s, page %d: %w", o.ID, o.Repo, page, err)
		}
		for _, run := range listing.Runs {
			var id struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(run, &id); err != nil || id.ID <= 0 {
				return nil, fmt.Errorf("cievents: check suite %d of %s, page %d, lists a run with no id: %s", o.ID, o.Repo, page, run)
			}
			answers = append(answers, lanerepair.Answer{
				Kind: contracts.GithubCheckRun, ID: id.ID, Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: run,
			})
		}
		if page == 1 {
			pages = min(max(1, (listing.Total+suiteRunsPageSize-1)/suiteRunsPageSize), suiteRunsMaxPages)
		}
		if len(listing.Runs) < suiteRunsPageSize {
			break
		}
	}
	if len(answers) == 0 {
		answers = append(answers, lanerepair.Answer{
			Kind: contracts.GithubCheckSuite, ID: o.ID, Status: http.StatusOK, Phase: contracts.RepairPhaseObject,
		})
	}
	return answers, nil
}
