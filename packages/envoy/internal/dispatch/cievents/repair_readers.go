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
	answers, err := readOne(o, contracts.GithubWorkflowRun, func(owner, repo string) ([]byte, int, error) {
		if o.Attempt == 0 {
			return client.WorkflowRunJSON(ctx, token, owner, repo, o.ID)
		}
		return client.WorkflowRunAttemptJSON(ctx, token, owner, repo, o.ID, o.Attempt)
	})
	if runs, noted := ctx.Value(runsNoted{}).(knownRuns); noted && err == nil && answers[0].Status == http.StatusOK {
		runs.noteRun(answers[0].Body)
	}
	return answers, err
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

func statusContextAsList(body []byte) ([]contracts.StatusListEntry, error) {
	var answer struct {
		Data struct {
			Repository struct {
				Object struct {
					Status struct {
						Context json.RawMessage `json:"context"`
					} `json:"status"`
				} `json:"object"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, err
	}
	return statusListEntries(answer.Data.Repository.Object.Status.Context)
}

func statusListEntries(found json.RawMessage) ([]contracts.StatusListEntry, error) {
	var context *struct {
		Context     string  `json:"context"`
		State       string  `json:"state"`
		Description *string `json:"description"`
		TargetURL   *string `json:"targetUrl"`
		CreatedAt   string  `json:"createdAt"`
	}
	if len(found) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(found, &context); err != nil || context == nil {
		return nil, err
	}
	return []contracts.StatusListEntry{{
		Context: &context.Context, State: new(strings.ToLower(context.State)), CreatedAt: &context.CreatedAt,
		Description: &context.Description, TargetURL: &context.TargetURL,
	}}, nil
}

func readStatusContexts(ctx context.Context, client *githubapp.Client, token string, objects []lanerepair.Object) ([][]lanerepair.Answer, error) {
	asked := make([]githubapp.StatusContext, len(objects))
	for i, o := range objects {
		owner, repo, err := o.OwnerRepo()
		if err != nil {
			return nil, err
		}
		asked[i] = githubapp.StatusContext{Owner: owner, Repo: repo, SHA: o.HeadSHA, Context: o.Name}
	}
	found, status, err := client.StatusContextsJSON(ctx, token, asked)
	if err != nil {
		return nil, fmt.Errorf("cievents: read %d statuses: %w", len(objects), err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("cievents: read %d statuses: GitHub answered HTTP %d", len(objects), status)
	}
	answers := make([][]lanerepair.Answer, len(objects))
	for i, o := range objects {
		statuses, err := statusListEntries(found[i])
		if err != nil {
			return nil, fmt.Errorf("cievents: decode the status %q of %s at %s: %w", o.Name, o.Repo, o.HeadSHA, err)
		}
		if statuses != nil {
			answers[i] = []lanerepair.Answer{{Kind: contracts.GithubStatusKind, ID: o.ID, Status: http.StatusOK,
				Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody(statuses)}}
		}
	}
	return answers, nil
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
	var failed error
	page := 0
	err = client.ListSuiteCheckRuns(ctx, token, owner, repo, o.ID, suiteRunsMaxPages, func(body []byte, status int, readErr error) (bool, error) {
		page++
		pageAnswer, err := lanerepair.AnswerOf(contracts.GithubCheckSuite, o.ID, body, status, readErr)
		if err != nil {
			failed = fmt.Errorf("cievents: list the runs of check suite %d of %s, page %d: %w", o.ID, o.Repo, page, err)
			return false, failed
		}
		if pageAnswer.Status != http.StatusOK || pageAnswer.TooLarge {
			answers = append(answers, pageAnswer)
			return true, nil
		}
		var listing struct {
			Runs []json.RawMessage `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &listing); err != nil {
			failed = fmt.Errorf("cievents: decode the runs of check suite %d of %s, page %d: %w", o.ID, o.Repo, page, err)
			return false, failed
		}
		for i, run := range listing.Runs {
			var id struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(run, &id); err != nil || id.ID <= 0 {
				failed = fmt.Errorf("cievents: check suite %d of %s, page %d, lists a run with no id as its entry %d", o.ID, o.Repo, page, i+1)
				return false, failed
			}
			answers = append(answers, lanerepair.Answer{
				Kind: contracts.GithubCheckRun, ID: id.ID, Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: run,
			})
		}
		return false, nil
	})
	if failed != nil {
		return nil, failed
	}
	if err != nil {
		return nil, fmt.Errorf("cievents: list the runs of check suite %d of %s: %w", o.ID, o.Repo, err)
	}
	if len(answers) == 0 {
		answers = append(answers, lanerepair.Answer{
			Kind: contracts.GithubCheckSuite, ID: o.ID, Status: http.StatusOK, Phase: contracts.RepairPhaseObject,
		})
	}
	return answers, nil
}
