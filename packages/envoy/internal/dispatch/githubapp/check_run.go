package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

type CheckRun struct {
	ID                 int64
	AppID              int64
	Name               string
	HeadSHA            string
	ExternalID         string
	Status, Conclusion string
}

func (c *Client) CheckRun(ctx context.Context, token, owner, repo string, id int64) (CheckRun, error) {
	if c == nil {
		return CheckRun{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), repoFull)
	if err != nil {
		return CheckRun{}, err
	}
	var answer struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		HeadSHA string `json:"head_sha"`
		App     *struct {
			ID int64 `json:"id"`
		} `json:"app"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return CheckRun{}, fmt.Errorf("decode check run %d of %s: %w", id, repoFull, err)
	}
	if answer.ID != id || answer.Name == "" || !commitid.Valid(answer.HeadSHA) {
		return CheckRun{}, fmt.Errorf("check run %d of %s: GitHub answered the run %d named %q at %q, not the run asked for with a name and a whole commit",
			id, repoFull, answer.ID, answer.Name, answer.HeadSHA)
	}
	var appID int64
	if answer.App != nil {
		appID = answer.App.ID
	}
	return CheckRun{ID: answer.ID, Name: answer.Name, HeadSHA: answer.HeadSHA, AppID: appID}, nil
}

func (c *Client) CheckRunAnnotationMessages(ctx context.Context, token, owner, repo string, id int64) ([]string, error) {
	annotations, err := c.checkRunAnnotations(ctx, token, owner, repo, id, false)
	if err != nil {
		return nil, err
	}
	messages := make([]string, len(annotations))
	for i, annotation := range annotations {
		messages[i] = annotation.Message
	}
	return messages, nil
}

// CheckRunAnnotation is one annotation of a check run, as GitHub lists it: its level (notice,
// warning or failure) and its message.
type CheckRunAnnotation struct {
	Level, Message string
}

// CheckRunAnnotations lists every annotation of check run id of owner/repo, in GitHub's order, via
// GET /repos/{owner}/{repo}/check-runs/{id}/annotations.
// It rejects a missing page so callers can prove no other failure was reported.
func (c *Client) CheckRunAnnotations(ctx context.Context, token, owner, repo string, id int64) ([]CheckRunAnnotation, error) {
	return c.checkRunAnnotations(ctx, token, owner, repo, id, true)
}

func (c *Client) checkRunAnnotations(ctx context.Context, token, owner, repo string, id int64, complete bool) ([]CheckRunAnnotation, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	if id <= 0 {
		return nil, errors.New("check run has no positive id")
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/check-runs/" + strconv.FormatInt(id, 10) + "/annotations"
	var annotations []CheckRunAnnotation
	var items int
	walk := pageWalk{perPage: 100, items: &items, consecutive: complete, complete: complete}
	err := c.walkPages(path, walk, func(target string, number int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: PollResponseLimit}, nil)
		if err == nil {
			err = checkRepositoryStatus(status, body, repoFull, target)
		}
		if err != nil {
			return nil, false, err
		}
		var page []struct {
			Level   string `json:"annotation_level"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, false, fmt.Errorf("decode check-run annotations: %w", ShownErr(err))
		}
		items = len(page)
		if complete && page == nil {
			return nil, false, fmt.Errorf("check-run annotations page %d is missing", number)
		}
		for _, annotation := range page {
			annotations = append(annotations, CheckRunAnnotation{Level: annotation.Level, Message: annotation.Message})
		}
		return response, !complete && items == 0, nil
	})
	if err != nil {
		return nil, err
	}
	return annotations, nil
}

type CheckRunPost struct {
	Name, HeadSHA, Conclusion, Title, Summary, ExternalID string
	Status, Text                                          string
}

type checkRunOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Text    string `json:"text,omitempty"`
}

func (c *Client) CreateCheckRun(ctx context.Context, token, owner, repo string, run CheckRunPost) (int64, error) {
	return c.createCheckRun(ctx, token, owner, repo, run, false)
}

// CreateCheckRunOnce sends one check creation request without following redirects.
func (c *Client) CreateCheckRunOnce(ctx context.Context, token, owner, repo string, run CheckRunPost) (int64, error) {
	return c.createCheckRun(ctx, token, owner, repo, run, true)
}

func (c *Client) createCheckRun(ctx context.Context, token, owner, repo string, run CheckRunPost, once bool) (int64, error) {
	if c == nil {
		return 0, ErrNoAppKey
	}
	status := run.Status
	if status == "" {
		status = "completed"
	}
	if status != "completed" && status != "in_progress" {
		return 0, fmt.Errorf("unsupported check-run status %q", status)
	}
	payload := map[string]any{
		"name": run.Name, "head_sha": run.HeadSHA, "status": status, "external_id": run.ExternalID,
		"output": checkRunOutput{Title: run.Title, Summary: run.Summary, Text: run.Text},
	}
	if status == "completed" {
		payload["conclusion"] = run.Conclusion
		payload["completed_at"] = c.now().UTC().Format(time.RFC3339)
	}
	write := c.writeRepositoryJSON
	if once {
		write = c.writeCheckRunOnce
	}
	body, err := write(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/check-runs", http.StatusCreated, payload)
	if err != nil {
		return 0, err
	}
	var answer struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.ID == 0 || (once && answer.ID < 0) {
		return 0, fmt.Errorf("check run %q of %s/%s at %s: GitHub answered 201 with no run id (%v)", run.Name, owner, repo, run.HeadSHA, err)
	}
	return answer.ID, nil
}

func (c *Client) UpdateCheckRunOutput(ctx context.Context, token, owner, repo string, id int64, title, summary string) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPatch, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), http.StatusOK,
		map[string]any{"output": checkRunOutput{Title: title, Summary: summary}})
	return err
}

func (c *Client) CompleteCheckRun(ctx context.Context, token, owner, repo string, id int64, conclusion, title, summary string) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPatch, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), http.StatusOK,
		map[string]any{"status": "completed", "conclusion": conclusion, "completed_at": c.now().UTC().Format(time.RFC3339),
			"output": checkRunOutput{Title: title, Summary: summary}})
	return err
}

// CompleteCheckRunWithText completes an existing check run and explicitly replaces its output text.
func (c *Client) CompleteCheckRunWithText(ctx context.Context, token, owner, repo string, id int64, verdict CheckRunPost) error {
	if c == nil {
		return ErrNoAppKey
	}
	if id <= 0 || verdict.Conclusion == "" {
		return errors.New("check completion requires a positive ID and a conclusion")
	}
	_, err := c.writeCheckRunOnce(ctx, token, http.MethodPatch, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), http.StatusOK,
		map[string]any{"status": "completed", "conclusion": verdict.Conclusion, "completed_at": c.now().UTC().Format(time.RFC3339),
			"output": map[string]string{"title": verdict.Title, "summary": verdict.Summary, "text": verdict.Text}})
	return err
}

func (c *Client) writeCheckRunOnce(ctx context.Context, token, method, path string, want int, payload any) ([]byte, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode %s %s: %w", method, path, err)
	}
	target := c.base + path
	call, err := c.newRESTRequest(ctx, method, target, token, restOptions{
		scope: c.TokenScope(token), wantStatus: want, oneTrip: true,
	}, encoded)
	if err != nil {
		return nil, err
	}
	defer call.close()
	response, err := c.http.Transport.RoundTrip(call.request)
	var data []byte
	if response != nil {
		defer response.Body.Close()
		if err == nil && call.answer == nil {
			data, err = io.ReadAll(io.LimitReader(response.Body, call.limit+1))
			if err == nil && int64(len(data)) > call.limit {
				err = errors.New("check write response exceeds its size limit")
			}
		}
	}
	body, status, _, err := call.result(response, data, err)
	if err != nil {
		return nil, err
	}
	if status != want {
		return nil, fmt.Errorf("%s %s: %w", method, ShownBody(target), &StatusError{Status: status, Body: string(body)})
	}
	return body, nil
}

func (c *Client) CheckRunsAt(ctx context.Context, token, owner, repo, sha, name string) ([]CheckRun, error) {
	return c.checkRunsAt(ctx, token, owner, repo, sha, name, false)
}

// CheckRunsAtComplete reads every page and rejects an absent or inconsistent check-run listing.
func (c *Client) CheckRunsAtComplete(ctx context.Context, token, owner, repo, sha, name string) ([]CheckRun, error) {
	return c.checkRunsAt(Unconditional(ctx), token, owner, repo, sha, name, true)
}

func (c *Client) checkRunsAt(ctx context.Context, token, owner, repo, sha, name string, complete bool) ([]CheckRun, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + "/check-runs?check_name=" + url.QueryEscape(name) + "&filter=all"
	var runs []CheckRun
	total := 0
	var items int
	var seen map[int64]bool
	if complete {
		seen = make(map[int64]bool)
	}
	walk := pageWalk{perPage: objectsPerPage, consecutive: complete, complete: complete}
	if complete {
		walk.items = &items
	}
	err := c.walkPages(path, walk, func(target string, page int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: PollResponseLimit}, nil)
		if err == nil {
			err = checkRepositoryStatus(status, body, repoFull, target)
		}
		if err != nil {
			return nil, false, err
		}
		var answer struct {
			Total *int `json:"total_count"`
			Runs  []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				HeadSHA    string `json:"head_sha"`
				ExternalID string `json:"external_id"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				App        struct {
					ID int64 `json:"id"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, false, err
		}
		items = len(answer.Runs)
		if complete && (answer.Total == nil || *answer.Total < 0 || answer.Runs == nil ||
			(page > 1 && *answer.Total != total)) {
			return nil, false, fmt.Errorf("invalid check-run listing at %s, page %d", sha, page)
		}
		for _, run := range answer.Runs {
			if run.ID <= 0 || run.HeadSHA != sha || run.Name != name {
				return nil, false, fmt.Errorf("check runs at %s: GitHub answered another check or commit", sha)
			}
			if complete {
				if seen[run.ID] {
					return nil, false, fmt.Errorf("duplicate check-run ID %d at %s", run.ID, sha)
				}
				seen[run.ID] = true
			}
			runs = append(runs, CheckRun{ID: run.ID, AppID: run.App.ID, Name: run.Name, HeadSHA: run.HeadSHA, ExternalID: run.ExternalID, Status: run.Status, Conclusion: run.Conclusion})
		}
		total = 0
		if answer.Total != nil {
			total = *answer.Total
		}
		if complete {
			if len(runs) > total {
				return nil, false, fmt.Errorf("inconsistent check-run count at %s", sha)
			}
			return response, false, nil
		}
		return response, len(runs) >= total || len(answer.Runs) == 0, nil
	})
	if err != nil {
		return nil, err
	}
	if len(runs) < total {
		return nil, fmt.Errorf("incomplete check-run listing at %s", sha)
	}
	return runs, nil
}

// CheckRunJSON reads one check run (`GET /repos/{owner}/{repo}/check-runs/{id}`). It and the raw
// CI reads below answer GitHub's body and status as GitHub answered them, except a refusal GitHub
// answered with a rate limit, which is its *RateLimitError.
func (c *Client) CheckRunJSON(ctx context.Context, token, owner, repo string, id int64) ([]byte, int, error) {
	return c.rawCIRead(ctx, token, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), responseLimit)
}

// CheckSuiteJSON reads one check suite (`GET /repos/{owner}/{repo}/check-suites/{id}`).
func (c *Client) CheckSuiteJSON(ctx context.Context, token, owner, repo string, id int64) ([]byte, int, error) {
	return c.rawCIRead(ctx, token, RepoPath(owner, repo)+"/check-suites/"+strconv.FormatInt(id, 10), responseLimit)
}

// WorkflowRunJSON reads one workflow run at its newest attempt
// (`GET /repos/{owner}/{repo}/actions/runs/{run_id}`).
func (c *Client) WorkflowRunJSON(ctx context.Context, token, owner, repo string, runID int64) ([]byte, int, error) {
	return c.rawCIRead(ctx, token, RepoPath(owner, repo)+"/actions/runs/"+strconv.FormatInt(runID, 10), responseLimit)
}

// WorkflowRunAttemptJSON reads one attempt of a workflow run
// (`GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt}`).
func (c *Client) WorkflowRunAttemptJSON(ctx context.Context, token, owner, repo string, runID int64, attempt int) ([]byte, int, error) {
	return c.rawCIRead(ctx, token, RepoPath(owner, repo)+"/actions/runs/"+strconv.FormatInt(runID, 10)+"/attempts/"+strconv.Itoa(attempt), responseLimit)
}

// WorkflowJobJSON reads one job by its job ID, not the jobs of its workflow run.
func (c *Client) WorkflowJobJSON(ctx context.Context, token, owner, repo string, jobID int64) ([]byte, int, error) {
	return c.rawCIRead(ctx, token, RepoPath(owner, repo)+"/actions/jobs/"+strconv.FormatInt(jobID, 10), responseLimit)
}

// ListSuiteCheckRuns lists a check suite's runs of its newest attempt, 100 to a page
// (`GET /repos/{owner}/{repo}/check-suites/{suite}/check-runs?filter=latest`), following the next
// page GitHub names in Link, at most maxPages pages. filter=latest lists only the runs of the
// suite's newest attempt, which is what the repair counts. Each page is read as ReadWithin reads it,
// within PollResponseLimit, since a page of 100 runs at GitHub's output caps is about 13 MB, and
// visit gets GitHub's body and status, or the read's error; a page GitHub refused with a rate limit
// is its *RateLimitError, as for the raw CI reads. A page that is not a 200, a read that failed, or
// visit's stop ends the listing, and so does maxPages, with no error.
func (c *Client) ListSuiteCheckRuns(ctx context.Context, token, owner, repo string, suite int64, maxPages int, visit func(body []byte, status int, err error) (bool, error)) error {
	if c == nil {
		return ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/check-suites/" + strconv.FormatInt(suite, 10) + "/check-runs?filter=latest"
	return c.walkPages(path, pageWalk{perPage: objectsPerPage, maxPages: maxPages}, func(target string, _ int) (*github.Response, bool, error) {
		body, status, header, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: PollResponseLimit, raw: true}, nil)
		body, status, err = c.ciReadAnswer(body, status, header, err)
		stop, visitErr := visit(body, status, err)
		if visitErr != nil {
			return nil, false, visitErr
		}
		if err != nil || status != http.StatusOK || stop {
			return nil, true, nil
		}
		return response, false, nil
	})
}

const statusContextQuery = `query($owner:String!,$name:String!,$oid:GitObjectID!,$context:String!){repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{status{context(name:$context){context state description targetUrl createdAt}}}}}rateLimit{cost}}`

// StatusContextJSON reads the newest status of the context statusContext at commit sha in one
// GraphQL request, and answers GitHub's whole GraphQL answer. REST lists a commit's statuses with
// no filter by context, so one context can sit pages deep there. The query asks for its own cost
// (rateLimit cost), so the request's receipt is priced from its own answer, not from the change in
// the installation's observed total, which another caller's queries move too. A query GitHub
// answered with the requested status while asking for a wait before the next query, as it answers
// the query that spends the last point, is that answer; the client has recorded the wait for the
// next query.
func (c *Client) StatusContextJSON(ctx context.Context, token, owner, repo, sha, statusContext string) ([]byte, int, error) {
	ctx, held := githubreads.Hold(ctx)
	defer held.Keep()
	body, status, _, err := c.GraphQL(ctx, token, statusContextQuery, map[string]any{
		"owner": owner, "name": repo, "oid": sha, "context": statusContext,
	})
	if err != nil {
		if !statusAnsweredAtLimit(body, status, err) {
			return nil, 0, err
		}
		held.Drop()
	}
	return body, status, nil
}

func statusAnsweredAtLimit(body []byte, status int, err error) bool {
	limited, ok := AsRateLimit(err)
	return ok && !limited.Held && status/100 == 2 &&
		readGraphQLLimitEvidence(status, body).kind == githubrate.NoLimit && answersStatusContext(body)
}

func answersStatusContext(body []byte) bool {
	var answer struct {
		Data struct {
			Repository struct {
				Object struct {
					Status struct {
						Context struct {
							Name        string    `json:"context"`
							State       string    `json:"state"`
							Description string    `json:"description"`
							TargetURL   string    `json:"targetUrl"`
							CreatedAt   time.Time `json:"createdAt"`
						} `json:"context"`
					} `json:"status"`
				} `json:"object"`
			} `json:"repository"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return false
	}
	found := answer.Data.Repository.Object.Status.Context
	return found.Name != "" && found.State != "" && !found.CreatedAt.IsZero()
}

func (c *Client) rawCIRead(ctx context.Context, token, path string, limit int64) ([]byte, int, error) {
	body, status, header, err := c.ReadWithin(ctx, token, path, limit)
	return c.ciReadAnswer(body, status, header, err)
}

func (c *Client) ciReadAnswer(body []byte, status int, header http.Header, err error) ([]byte, int, error) {
	if err != nil {
		return nil, 0, err
	}
	if limited := rateLimitAt(status, header, body, c.limitNow()); limited != nil {
		return nil, 0, limited
	}
	return body, status, nil
}
