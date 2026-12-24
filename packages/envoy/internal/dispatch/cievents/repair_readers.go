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

const suiteRunsPageSize = 100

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

func readCheckSuite(ctx context.Context, client *githubapp.Client, token string, o lanerepair.Object) ([]lanerepair.Answer, error) {
	return readOne(o, contracts.GithubCheckSuite, func(owner, repo string) ([]byte, int, error) {
		return client.CheckSuiteJSON(ctx, token, owner, repo, o.ID)
	})
}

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
		"description": context.Description, "target_url": context.TargetURL}
	return []map[string]any{status}, nil
}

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
