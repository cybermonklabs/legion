package cievents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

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

// statusListPageSize is the statuses GitHub lists to a full page of a commit's status list
// (githubapp.Client.CommitStatusesPageJSON asks for 100).
const statusListPageSize = 100

// statusListMaxPages bounds one read of a commit's status list, as the backfill's read is bounded.
const statusListMaxPages = 10

// Readers are the repair's readers of each object kind it reads (lanerepair.Publisher.Readers):
// a check run, a check suite, a workflow run at its newest attempt or at one attempt, a short
// suite's newest-attempt runs (lanerepair.SuiteRuns), and one commit status context, each
// creator's newest status of it.
func Readers() map[string]lanerepair.Reader {
	return map[string]lanerepair.Reader{
		contracts.GithubCheckRun:    lanerepair.ReadCheckRun,
		contracts.GithubCheckSuite:  readCheckSuite,
		contracts.GithubWorkflowRun: readWorkflowRun,
		lanerepair.SuiteRuns:        readSuiteRuns,
		contracts.GithubStatusKind:  readStatusCreators,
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

// readStatusCreators reads the newest status of context o.Name by each creator at commit
// o.HeadSHA, from the commit's status list (GET …/commits/{sha}/statuses, newest first): page by
// page, to the list's end (a page shorter than 100) or statusListMaxPages, since a creator first
// seen on a later page has its newest status there. It answers one Answer of kind status whose body
// holds those statuses as GitHub listed them, creators included (a null creator is one creator,
// unknown), and whether the list was read to its end (contracts.StatusListAnswerBody). A first page
// GitHub answers with another status than 200, or past the client's limit, is the read's failed
// Answer; a later one ends the read with the statuses found, not complete.
func readStatusCreators(ctx context.Context, client *githubapp.Client, token string, o lanerepair.Object) ([]lanerepair.Answer, error) {
	owner, repo, err := o.OwnerRepo()
	if err != nil {
		return nil, err
	}
	var found []map[string]any
	seen := map[string]bool{}
	complete := false
	for page := 1; page <= statusListMaxPages; page++ {
		body, status, err := client.CommitStatusesPageJSON(ctx, token, owner, repo, o.HeadSHA, page)
		pageAnswer, err := lanerepair.AnswerOf(contracts.GithubStatusKind, 0, body, status, err)
		if err != nil {
			return nil, fmt.Errorf("cievents: list the statuses of %s at %s, page %d: %w", o.Repo, o.HeadSHA, page, err)
		}
		if pageAnswer.Status != http.StatusOK || pageAnswer.TooLarge {
			if page == 1 {
				return []lanerepair.Answer{pageAnswer}, nil
			}
			break
		}
		var statuses []map[string]any
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		if err := decoder.Decode(&statuses); err != nil {
			return nil, fmt.Errorf("cievents: decode the statuses of %s at %s, page %d: %w", o.Repo, o.HeadSHA, page, err)
		}
		for _, listed := range statuses {
			if listed["context"] != o.Name {
				continue
			}
			creator := ""
			if by, ok := listed["creator"].(map[string]any); ok {
				creator = fmt.Sprint(by["id"])
			}
			if seen[creator] {
				continue
			}
			seen[creator] = true
			found = append(found, listed)
		}
		if len(statuses) < statusListPageSize {
			complete = true
			break
		}
	}
	return []lanerepair.Answer{{Kind: contracts.GithubStatusKind, Status: http.StatusOK, Phase: contracts.RepairPhaseObject,
		Body: contracts.StatusListAnswerBody(found, complete)}}, nil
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
// read is recorded as the suite's failed read.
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
	return answers, nil
}
