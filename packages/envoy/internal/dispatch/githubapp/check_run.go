package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// CheckRun is one check run of a commit: CompletedAt is zero before it completes, and where
// GitHub gave no time.
type CheckRun struct {
	ID                     int64
	AppID                  int64
	Name                   string
	HeadSHA                string
	ExternalID             string
	Status, Conclusion     string
	StartedAt, CompletedAt time.Time
	CheckSuiteID           int64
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
	Status                                                string
}

type checkRunOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

type checkRunCreation struct {
	CompletedAt string         `json:"completed_at,omitempty"`
	Conclusion  *string        `json:"conclusion,omitempty"`
	ExternalID  string         `json:"external_id"`
	HeadSHA     string         `json:"head_sha"`
	Name        string         `json:"name"`
	Output      checkRunOutput `json:"output"`
	Status      string         `json:"status"`
}

type checkRunOutputUpdate struct {
	Output checkRunOutput `json:"output"`
}

type checkRunCompletion struct {
	CompletedAt string         `json:"completed_at"`
	Conclusion  string         `json:"conclusion"`
	Output      checkRunOutput `json:"output"`
	Status      string         `json:"status"`
}

func (c *Client) CreateCheckRun(ctx context.Context, token, owner, repo string, run CheckRunPost) (int64, error) {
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
	payload := checkRunCreation{
		ExternalID: run.ExternalID,
		HeadSHA:    run.HeadSHA,
		Name:       run.Name,
		Output:     checkRunOutput{Title: run.Title, Summary: run.Summary},
		Status:     status,
	}
	if status == "completed" {
		payload.CompletedAt = c.now().UTC().Format(time.RFC3339)
		payload.Conclusion = &run.Conclusion
	}
	body, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/check-runs", http.StatusCreated, payload)
	if err != nil {
		return 0, err
	}
	var answer struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.ID == 0 {
		return 0, fmt.Errorf("check run %q of %s/%s at %s: GitHub answered 201 with no run id (%v)", run.Name, owner, repo, run.HeadSHA, err)
	}
	return answer.ID, nil
}

func (c *Client) UpdateCheckRunOutput(ctx context.Context, token, owner, repo string, id int64, title, summary string) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPatch, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), http.StatusOK,
		checkRunOutputUpdate{Output: checkRunOutput{Title: title, Summary: summary}})
	return err
}

func (c *Client) CompleteCheckRun(ctx context.Context, token, owner, repo string, id int64, conclusion, title, summary string) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPatch, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), http.StatusOK,
		checkRunCompletion{
			CompletedAt: c.now().UTC().Format(time.RFC3339),
			Conclusion:  conclusion,
			Output:      checkRunOutput{Title: title, Summary: summary},
			Status:      "completed",
		})
	return err
}

func (c *Client) CheckRunsAt(ctx context.Context, token, owner, repo, sha, name string) ([]CheckRun, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + "/check-runs?check_name=" + url.QueryEscape(name) + "&filter=all"
	var runs []CheckRun
	total := 0
	err := c.walkPages(path, pageWalk{perPage: objectsPerPage}, func(target string, _ int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: PollResponseLimit}, nil)
		if err == nil {
			err = checkRepositoryStatus(status, body, repoFull, target)
		}
		if err != nil {
			return nil, false, err
		}
		var answer struct {
			Total int `json:"total_count"`
			Runs  []struct {
				ID          int64      `json:"id"`
				Name        string     `json:"name"`
				HeadSHA     string     `json:"head_sha"`
				ExternalID  string     `json:"external_id"`
				Status      string     `json:"status"`
				Conclusion  string     `json:"conclusion"`
				StartedAt   *time.Time `json:"started_at"`
				CompletedAt *time.Time `json:"completed_at"`
				App         struct {
					ID int64 `json:"id"`
				} `json:"app"`
				CheckSuite struct {
					ID int64 `json:"id"`
				} `json:"check_suite"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, false, err
		}
		for _, run := range answer.Runs {
			if run.ID <= 0 || run.HeadSHA != sha || run.Name != name {
				return nil, false, fmt.Errorf("check runs at %s: GitHub answered another check or commit", sha)
			}
			check := CheckRun{ID: run.ID, AppID: run.App.ID, Name: run.Name, HeadSHA: run.HeadSHA, ExternalID: run.ExternalID, Status: run.Status, Conclusion: run.Conclusion, CheckSuiteID: run.CheckSuite.ID}
			if run.StartedAt != nil {
				check.StartedAt = *run.StartedAt
			}
			if run.CompletedAt != nil {
				check.CompletedAt = *run.CompletedAt
			}
			runs = append(runs, check)
		}
		total = answer.Total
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

// RerunFailedJobs asks GitHub to run the failed jobs of run runID once more, with the jobs that
// depend on them, as the run's next attempt
// (`POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs`), with token, which must
// hold Actions write. GitHub's 201 alone is success; any other status is a *StatusError.
func (c *Client) RerunFailedJobs(ctx context.Context, token, owner, repo string, runID int64) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/actions/runs/"+strconv.FormatInt(runID, 10)+"/rerun-failed-jobs",
		http.StatusCreated, struct{}{})
	return err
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

// ListPage is one page of a list, from 1, and how many entries a page has.
type ListPage struct{ Page, PerPage int }

func (p ListPage) of(path string) string {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + "page=" + strconv.Itoa(p.Page) + "&per_page=" + strconv.Itoa(p.PerPage)
}

// CreatedWorkflowRunsJSON reads one page of the workflow runs that a repository created from from to to,
// the newest first (`GET /repos/{owner}/{repo}/actions/runs?created=`). Each is at its newest attempt.
// GitHub answers at most 1,000 runs of one range.
func (c *Client) CreatedWorkflowRunsJSON(ctx context.Context, token, owner, repo string, from, to time.Time, page ListPage) ([]byte, int, error) {
	created := from.UTC().Format(time.RFC3339) + ".." + to.UTC().Format(time.RFC3339)
	return c.rawCIRead(ctx, token, page.of(RepoPath(owner, repo)+"/actions/runs?created="+url.QueryEscape(created)), PollResponseLimit)
}

// CommitCheckSuitesJSON reads one page of a commit's check suites, the oldest first
// (`GET /repos/{owner}/{repo}/commits/{sha}/check-suites`).
func (c *Client) CommitCheckSuitesJSON(ctx context.Context, token, owner, repo, sha string, page ListPage) ([]byte, int, error) {
	return c.rawCIRead(ctx, token, page.of(RepoPath(owner, repo)+"/commits/"+url.PathEscape(sha)+"/check-suites"), PollResponseLimit)
}

// CommitCheckRunsJSON reads one page of a commit's check runs of every attempt, the newest first
// (`GET /repos/{owner}/{repo}/commits/{sha}/check-runs?filter=all`). GitHub answers those of the
// commit's newest 1,000 suites.
func (c *Client) CommitCheckRunsJSON(ctx context.Context, token, owner, repo, sha string, page ListPage) ([]byte, int, error) {
	return c.rawCIRead(ctx, token, page.of(RepoPath(owner, repo)+"/commits/"+url.PathEscape(sha)+"/check-runs?filter=all"), PollResponseLimit)
}

// WorkflowRunJobsJSON reads one page of a workflow run's jobs of every attempt, the oldest first
// (`GET /repos/{owner}/{repo}/actions/runs/{run_id}/jobs?filter=all`).
func (c *Client) WorkflowRunJobsJSON(ctx context.Context, token, owner, repo string, runID int64, page ListPage) ([]byte, int, error) {
	return c.rawCIRead(ctx, token, page.of(RepoPath(owner, repo)+"/actions/runs/"+strconv.FormatInt(runID, 10)+"/jobs?filter=all"), PollResponseLimit)
}

const statusContextQuery = `query($owner:String!,$name:String!,$oid:GitObjectID!,$context:String!){repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{status{context(name:$context){context state description targetUrl createdAt}}}}}rateLimit{cost}}`

type statusContextVariables struct {
	Context string `json:"context"`
	Name    string `json:"name"`
	OID     string `json:"oid"`
	Owner   string `json:"owner"`
}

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
	body, status, _, err := c.GraphQL(ctx, token, statusContextQuery, statusContextVariables{Context: statusContext, Name: repo, OID: sha, Owner: owner})
	if err != nil {
		if !answeredAtLimit(body, status, err) || !answersStatusContext(body) {
			return nil, 0, err
		}
		held.Drop()
	}
	return body, status, nil
}

func answeredAtLimit(body []byte, status int, err error) bool {
	limited, ok := AsRateLimit(err)
	return ok && !limited.Held && status/100 == 2 && readGraphQLLimitEvidence(status, body).kind == githubrate.NoLimit
}

func answersStatusContext(body []byte) bool {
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
	return json.Unmarshal(body, &answer) == nil && holdsStatus(answer.Data.Repository.Object.Status.Context)
}

func holdsStatus(context json.RawMessage) bool {
	var found struct {
		Name        string    `json:"context"`
		State       string    `json:"state"`
		Description string    `json:"description"`
		TargetURL   string    `json:"targetUrl"`
		CreatedAt   time.Time `json:"createdAt"`
	}
	return json.Unmarshal(context, &found) == nil && found.Name != "" && found.State != "" && !found.CreatedAt.IsZero()
}

// StatusContext is one status context at one commit of a repository.
type StatusContext struct {
	Owner, Repo, SHA, Context string
}

// StatusContextsJSON reads the newest status of each context of asked in one GraphQL request, as
// StatusContextJSON reads one. It answers GitHub's HTTP status and, in the order of asked, the context
// object that GitHub gave for each, nil where it gave none. token's installation must hold every
// repository that asked names. An answer of 200 that holds no data at all is an error.
func (c *Client) StatusContextsJSON(ctx context.Context, token string, asked []StatusContext) ([]json.RawMessage, int, error) {
	ctx, held := githubreads.Hold(ctx)
	defer held.Keep()
	query, variables, paths := statusContextsQuery(asked)
	body, status, _, err := c.GraphQL(ctx, token, query, variables)
	if err != nil && !answeredAtLimit(body, status, err) {
		return nil, 0, err
	}
	if status != http.StatusOK {
		return nil, status, nil
	}
	found, decodeErr := statusContextsIn(body, paths)
	if err != nil {
		if decodeErr != nil || !slices.ContainsFunc(found, holdsStatus) {
			return nil, 0, err
		}
		held.Drop()
	}
	return found, status, decodeErr
}

type statusPath struct{ repo, commit, context string }

func statusContextsQuery(asked []StatusContext) (query string, variables map[string]string, paths []statusPath) {
	type commit struct {
		sha      string
		contexts []int
	}
	type repository struct {
		owner, name string
		commits     []commit
	}
	var repositories []repository
	for i, of := range asked {
		r := slices.IndexFunc(repositories, func(r repository) bool { return r.owner == of.Owner && r.name == of.Repo })
		if r < 0 {
			r, repositories = len(repositories), append(repositories, repository{owner: of.Owner, name: of.Repo})
		}
		commits := &repositories[r].commits
		c := slices.IndexFunc(*commits, func(c commit) bool { return c.sha == of.SHA })
		if c < 0 {
			c, *commits = len(*commits), append(*commits, commit{sha: of.SHA})
		}
		(*commits)[c].contexts = append((*commits)[c].contexts, i)
	}
	variables, paths = map[string]string{}, make([]statusPath, len(asked))
	var declared []string
	declare := func(name, kind, value string) string {
		variables[name] = value
		declared = append(declared, "$"+name+":"+kind+"!")
		return "$" + name
	}
	var body strings.Builder
	commits := 0
	for r, of := range repositories {
		number := strconv.Itoa(r)
		fmt.Fprintf(&body, "r%s:repository(owner:%s,name:%s){", number, declare("o"+number, "String", of.owner), declare("n"+number, "String", of.name))
		for _, at := range of.commits {
			sha := "h" + strconv.Itoa(commits)
			commits++
			fmt.Fprintf(&body, "%s:object(oid:%s){... on Commit{status{", sha, declare(sha, "GitObjectID", at.sha))
			for _, i := range at.contexts {
				name := "c" + strconv.Itoa(i)
				fmt.Fprintf(&body, "%s:context(name:%s){context state description targetUrl createdAt}", name, declare(name, "String", asked[i].Context))
				paths[i] = statusPath{repo: "r" + number, commit: sha, context: name}
			}
			body.WriteString("}}}")
		}
		body.WriteString("}")
	}
	return "query(" + strings.Join(declared, ",") + "){" + body.String() + "rateLimit{cost}}", variables, paths
}

func statusContextsIn(body []byte, paths []statusPath) ([]json.RawMessage, error) {
	var answer struct {
		Data map[string]map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("decode %d statuses: %w", len(paths), ShownErr(err))
	}
	if answer.Data == nil {
		return nil, fmt.Errorf("GitHub answered a query for %d statuses with no data", len(paths))
	}
	found := make([]json.RawMessage, len(paths))
	for i, path := range paths {
		var commit struct {
			Status map[string]json.RawMessage `json:"status"`
		}
		at := answer.Data[path.repo][path.commit]
		if len(at) == 0 {
			continue
		}
		if err := json.Unmarshal(at, &commit); err != nil {
			return nil, fmt.Errorf("decode %d statuses: %w", len(paths), ShownErr(err))
		}
		if context := commit.Status[path.context]; string(context) != "null" {
			found[i] = context
		}
	}
	return found, nil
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
