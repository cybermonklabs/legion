package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
)

// The GitHub REST API's answers that the upload reads: a workflow run
// (GET /repos/{owner}/{repo}/actions/runs/{run_id}), one of its attempts
// (…/runs/{run_id}/attempts/{attempt_number}, a run's resource as that attempt left it) and its
// artifacts (…/runs/{run_id}/artifacts). tools/bazelci/testdata/github holds GitHub's own answers.

type apiRepository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

type apiRun struct {
	ID   int64  `json:"id"`
	Path string `json:"path"`
	// DisplayTitle is the run's title: an upload run's run-name, which names its source.
	DisplayTitle string    `json:"display_title"`
	CreatedAt    time.Time `json:"created_at"`
	Event        string    `json:"event"`
	HeadBranch   string    `json:"head_branch"`
	HeadSHA      string    `json:"head_sha"`
	RunAttempt   int       `json:"run_attempt"`
	Status       string    `json:"status"`
	// Conclusion is empty while the attempt runs (null).
	Conclusion     string         `json:"conclusion"`
	RunStartedAt   time.Time      `json:"run_started_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	Repository     apiRepository  `json:"repository"`
	HeadRepository *apiRepository `json:"head_repository"`
}

type apiArtifact struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	SizeInBytes int64     `json:"size_in_bytes"`
	Expired     bool      `json:"expired"`
	CreatedAt   time.Time `json:"created_at"`
	WorkflowRun struct {
		ID int64 `json:"id"`
	} `json:"workflow_run"`
}

// errNotFound is the API's 404.
var errNotFound = errors.New("not found")

// github reads one repository's runs through the REST API at base with token.
type github struct {
	base  string
	repo  string
	token string
	http  *http.Client
}

func (g *github) request(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+"/repos/"+g.repo+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, fmt.Errorf("GET /repos/%s%s: %w", g.repo, path, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		return nil, fmt.Errorf("GET /repos/%s%s: %s: %s", g.repo, path, resp.Status, body)
	}
	return resp, nil
}

func (g *github) get(ctx context.Context, path string, v any) error {
	resp, err := g.request(ctx, path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return fmt.Errorf("GET /repos/%s%s: %w", g.repo, path, err)
	}
	return nil
}

func (g *github) run(ctx context.Context, id int64) (*apiRun, error) {
	var run apiRun
	if err := g.get(ctx, "/actions/runs/"+strconv.FormatInt(id, 10), &run); err != nil {
		return nil, err
	}
	return &run, nil
}

func (g *github) attempt(ctx context.Context, id int64, attempt int) (*apiRun, error) {
	var run apiRun
	if err := g.get(ctx, fmt.Sprintf("/actions/runs/%d/attempts/%d", id, attempt), &run); err != nil {
		return nil, err
	}
	return &run, nil
}

// artifacts lists every artifact of the run, of every attempt: GitHub lists them for the run.
func (g *github) artifacts(ctx context.Context, id int64) ([]apiArtifact, error) {
	var all []apiArtifact
	for page := 1; ; page++ {
		var list struct {
			TotalCount int           `json:"total_count"`
			Artifacts  []apiArtifact `json:"artifacts"`
		}
		if err := g.get(ctx, fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100&page=%d", id, page), &list); err != nil {
			return nil, err
		}
		all = append(all, list.Artifacts...)
		if len(list.Artifacts) == 0 || len(all) >= list.TotalCount {
			return all, nil
		}
	}
}

// workflowRuns lists the runs of a workflow file of the repository that the query selects
// (status, created, event, branch: GitHub's filters), every page of it.
func (g *github) workflowRuns(ctx context.Context, workflow string, query url.Values) ([]apiRun, error) {
	var all []apiRun
	for page := 1; ; page++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("per_page", "100")
		q.Set("page", strconv.Itoa(page))
		var list struct {
			TotalCount   int      `json:"total_count"`
			WorkflowRuns []apiRun `json:"workflow_runs"`
		}
		if err := g.get(ctx, "/actions/workflows/"+url.PathEscape(workflow)+"/runs?"+q.Encode(), &list); err != nil {
			return nil, err
		}
		all = append(all, list.WorkflowRuns...)
		if len(list.WorkflowRuns) == 0 || len(all) >= list.TotalCount {
			return all, nil
		}
	}
}

// dispatch starts a workflow_dispatch run of the workflow file on ref with the inputs given;
// GitHub answers 204 and no run id.
func (g *github) dispatch(ctx context.Context, workflow, ref string, inputs map[string]string) error {
	body, err := json.Marshal(map[string]any{"ref": ref, "inputs": inputs})
	if err != nil {
		return err
	}
	path := "/actions/workflows/" + url.PathEscape(workflow) + "/dispatches"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.base+"/repos/"+g.repo+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("POST /repos/%s%s: %s: %s", g.repo, path, resp.Status, msg)
	}
	return nil
}

// download writes the artifact's zip archive into the file dst.
func (g *github) download(ctx context.Context, a apiArtifact, dst string) error {
	resp, err := g.request(ctx, fmt.Sprintf("/actions/artifacts/%d/zip", a.ID))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return fmt.Errorf("download of artifact %s (%d): %w", a.Name, a.ID, err)
	}
	return f.Close()
}
