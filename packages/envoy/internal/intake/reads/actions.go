package reads

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
)

const (
	// ActionsQuiet is a policy margin for dependent jobs, not a bound on GitHub's delay.
	ActionsQuiet        = 2 * time.Minute
	ActionsAnsweredLine = "intake reads answered past a non-completed Actions suite"
	workflowLookupRoute = "/repos/{owner}/{repo}/actions/runs"
	workflowRunRoute    = "/repos/{owner}/{repo}/actions/runs/{run_id}"
	attemptJobsRoute    = "/repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}/jobs"
	workflowSearchCap   = 1000
)

// githubActionsAppID is the id of the GitHub App that GitHub Actions runs as, typed as a suite's
// decoded JSON holds it: only a suite of this App takes part in the quiet comparison.
const githubActionsAppID = float64(15368)

var errActionsHeld = errors.New("Actions evidence is incomplete or changed")

// Only the selected identity survives a response. No workflow/job tree is retained.
type workflowRun struct {
	ID         int64  `json:"id"`
	Suite      int64  `json:"check_suite_id"`
	Head       string `json:"head_sha"`
	Attempt    int64  `json:"run_attempt"`
	Status     string `json:"status"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type workflowJob struct {
	ID         int64  `json:"id"`
	Run        int64  `json:"run_id"`
	Attempt    int64  `json:"run_attempt"`
	Head       string `json:"head_sha"`
	RunURL     string `json:"run_url"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Completed  string `json:"completed_at"`
}

// actionsSnapshot is bounded by the base suite listing. Membership fingerprints hash sorted,
// unique provider IDs; job steps, names, logs and other unselected fields never enter it.
type actionsSnapshot struct {
	suite        int64
	run          workflowRun
	checks, jobs [sha256.Size]byte
	newest       time.Time
	jobCount     int
}

func providerTime(value any) (time.Time, error) {
	text, ok := value.(string)
	if !ok {
		return time.Time{}, errActionsHeld
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || at.IsZero() {
		return time.Time{}, errActionsHeld
	}
	return at, nil
}

func positiveID(value any) (int64, bool) {
	n, ok := value.(float64)
	if !ok || n <= 0 || n >= 1<<53 || math.Trunc(n) != n {
		return 0, false
	}
	return int64(n), true
}

func membership(ids []int64) ([sha256.Size]byte, error) {
	slices.Sort(ids)
	hash := sha256.New()
	var buf [8]byte
	for i, id := range ids {
		if id <= 0 || i > 0 && id == ids[i-1] {
			return [sha256.Size]byte{}, errActionsHeld
		}
		binary.BigEndian.PutUint64(buf[:], uint64(id))
		_, _ = hash.Write(buf[:])
	}
	var sum [sha256.Size]byte
	copy(sum[:], hash.Sum(nil))
	return sum, nil
}

// actionsCandidates keeps the old entry condition exactly. A known other-App hold or an
// unconcluded suite check is decided before any new GET, regardless of suite listing order.
func actionsCandidates(head contracts.CIHead, answer Answer) ([]actionsSnapshot, error) {
	if answer.statusesMissing {
		return nil, errActionsHeld
	}
	if len(answer.Suites) > maxPages*perPage || len(answer.Runs) > maxPages*perPage {
		return nil, errTooManyPages
	}
	candidates := make([]actionsSnapshot, 0, len(answer.Suites))
	seen := make(map[int64]bool, len(answer.Suites))
	ids := make([]int64, 0, len(answer.Runs))
	for _, suite := range answer.Suites {
		if !suiteStillRunning(suite) {
			continue
		}
		app, _ := suite["app"].(map[string]any)
		if app["id"] != githubActionsAppID {
			return nil, errActionsHeld
		}
		id, ok := positiveID(suite["id"])
		if !ok || seen[id] || suite["head_sha"] != head.SHA {
			return nil, errActionsHeld
		}
		seen[id] = true
		newest, err := providerTime(suite["updated_at"])
		if err != nil {
			return nil, err
		}
		ids = ids[:0]
		for _, check := range answer.Runs {
			identity, _ := check["check_suite"].(map[string]any)
			if checkSuite, found := positiveID(identity["id"]); found && checkSuite != id {
				continue
			}
			checkID, ok := positiveID(check["id"])
			conclusion, _ := check["conclusion"].(string)
			if !ok || check["head_sha"] != head.SHA || check["status"] != "completed" || conclusion == "" {
				return nil, errActionsHeld
			}
			at, err := providerTime(check["completed_at"])
			if err != nil {
				return nil, err
			}
			if at.After(newest) {
				newest = at
			}
			ids = append(ids, checkID)
		}
		checks, err := membership(ids)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, actionsSnapshot{suite: id, checks: checks, newest: newest})
	}
	return candidates, nil
}

func actionsPath(head contracts.CIHead) string {
	return "/repos/" + url.PathEscape(head.Owner) + "/" + url.PathEscape(head.Repo) + "/actions/runs"
}

func validWorkflow(run workflowRun, head contracts.CIHead, suite int64) bool {
	return run.ID > 0 && run.Suite == suite && run.Head == head.SHA && run.Attempt > 0 &&
		strings.EqualFold(run.Repository.FullName, head.Owner+"/"+head.Repo)
}

// borrowedActionsJSON is a validated member span of the response, not a RawMessage copy.
// It stays local to actionsPages while the response owns its bytes; no snapshot retains it.
type borrowedActionsJSON []byte

func (raw *borrowedActionsJSON) UnmarshalJSON(body []byte) error {
	*raw = body
	return nil
}

// actionsPages constructs every page from the original scoped path, never from a provider link.
// This keeps both lookup filters on every request. The next link controls termination; the
// complete wrapper and stable total_count must agree with the number of objects received.
// Refuse page maxPages+1 before sending it, including a page chain with short/empty pages.
func actionsPages[T any](ctx context.Context, client *github.Client, head contracts.CIHead, route, path, field string, visit func(T, int) error) error {
	total, received := -1, 0
	for page := 1; page <= maxPages; page++ {
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		response, err := client.Get(ctx, route, head.Owner, path+separator+"per_page=100&page="+strconv.Itoa(page))
		if err != nil {
			return err
		}
		if response.Status != http.StatusOK {
			return &github.StatusError{Status: response.Status}
		}
		var wrapper struct {
			Total *int                `json:"total_count"`
			Runs  borrowedActionsJSON `json:"workflow_runs"`
			Jobs  borrowedActionsJSON `json:"jobs"`
		}
		if json.Unmarshal(response.Body, &wrapper) != nil || wrapper.Total == nil || *wrapper.Total < 0 ||
			field == "workflow_runs" && *wrapper.Total >= workflowSearchCap || total >= 0 && *wrapper.Total != total {
			return errActionsHeld
		}
		total = *wrapper.Total
		if total > maxPages*perPage {
			return errTooManyPages
		}
		raw := wrapper.Jobs
		if field == "workflow_runs" {
			raw = wrapper.Runs
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
			return errActionsHeld
		}
		onPage := 0
		for decoder.More() {
			// Refuse before decoding an excess object, not after allocating an oversized page.
			if onPage >= perPage || received+onPage >= total {
				return errActionsHeld
			}
			var item T
			if decoder.Decode(&item) != nil {
				return errActionsHeld
			}
			if err := visit(item, total); err != nil {
				return err
			}
			onPage++
		}
		if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
			return errActionsHeld
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			return errActionsHeld
		}
		received += onPage
		if received > total {
			return errActionsHeld
		}
		next := false
		for part := range strings.SplitSeq(response.Header.Get("Link"), ",") {
			for param := range strings.SplitSeq(part, ";") {
				name, value, _ := strings.Cut(strings.TrimSpace(param), "=")
				if name == "rel" && strings.Contains(" "+strings.Trim(value, "\"")+" ", " next ") {
					next = true
				}
			}
		}
		if !next {
			if received != total {
				return errActionsHeld
			}
			return nil
		}
	}
	return errTooManyPages
}

func lookupWorkflow(ctx context.Context, client *github.Client, head contracts.CIHead, suite int64) (workflowRun, error) {
	path := actionsPath(head) + "?check_suite_id=" + strconv.FormatInt(suite, 10) + "&head_sha=" + url.QueryEscape(head.SHA)
	var selected workflowRun
	count := 0
	err := actionsPages(ctx, client, head, workflowLookupRoute, path, "workflow_runs", func(run workflowRun, _ int) error {
		if !validWorkflow(run, head, suite) {
			return errActionsHeld
		}
		count++
		if count > 1 {
			return errActionsHeld
		}
		selected = run
		return nil
	})
	if err != nil {
		return workflowRun{}, err
	}
	if count != 1 {
		return workflowRun{}, errActionsHeld
	}
	return selected, nil
}

func identifiedWorkflow(ctx context.Context, client *github.Client, head contracts.CIHead, pinned workflowRun) (workflowRun, error) {
	answer, err := client.Get(ctx, workflowRunRoute, head.Owner, actionsPath(head)+"/"+strconv.FormatInt(pinned.ID, 10))
	if err != nil {
		return workflowRun{}, err
	}
	if answer.Status != http.StatusOK {
		return workflowRun{}, &github.StatusError{Status: answer.Status}
	}
	var run workflowRun
	if json.Unmarshal(answer.Body, &run) != nil || !validWorkflow(run, head, pinned.Suite) || run.ID != pinned.ID || run.Attempt != pinned.Attempt {
		return workflowRun{}, errActionsHeld
	}
	if run.Status != "in_progress" && run.Status != "completed" {
		return workflowRun{}, errActionsHeld
	}
	return run, nil
}

func snapshotJobs(ctx context.Context, client *github.Client, head contracts.CIHead, snapshot *actionsSnapshot) error {
	run := snapshot.run
	runPath := actionsPath(head) + "/" + strconv.FormatInt(run.ID, 10)
	path := runPath + "/attempts/" + strconv.FormatInt(run.Attempt, 10) + "/jobs"
	var ids []int64
	err := actionsPages(ctx, client, head, attemptJobsRoute, path, "jobs", func(job workflowJob, total int) error {
		if job.ID <= 0 || job.Run != run.ID || job.Attempt != run.Attempt || job.Head != head.SHA ||
			job.Status != "completed" || job.Conclusion == "" {
			return errActionsHeld
		}
		identity, err := url.Parse(job.RunURL)
		if err != nil || identity.Scheme != "https" || identity.Host != "api.github.com" ||
			!strings.EqualFold(identity.Path, runPath) {
			return errActionsHeld
		}
		at, err := providerTime(job.Completed)
		if err != nil {
			return err
		}
		if at.After(snapshot.newest) {
			snapshot.newest = at
		}
		if ids == nil {
			ids = make([]int64, 0, total)
		}
		ids = append(ids, job.ID)
		return nil
	})
	if err != nil {
		return err
	}
	if len(ids) == 0 && run.Status != "completed" {
		return errActionsHeld
	}
	snapshot.jobs, err = membership(ids)
	snapshot.jobCount = len(ids)
	return err
}

// compareActions returns only after a fresh complete pair. Its state is local to one answer;
// a retry/restart has no earlier snapshot to reuse, and quiet holds never sleep in a worker.
func (r *Reads) compareActions(ctx context.Context, writer Writer, client *github.Client, head contracts.CIHead, first *Answer) ([]actionsSnapshot, error) {
	before, err := actionsCandidates(head, *first)
	if err != nil {
		return nil, err
	}
	// Release the caller's generic trees too, retaining only the selected comparison fields.
	*first = Answer{}
	for i := range before {
		selected, err := lookupWorkflow(ctx, client, head, before[i].suite)
		if err != nil {
			return nil, err
		}
		before[i].run, err = identifiedWorkflow(ctx, client, head, selected)
		if err != nil {
			return nil, err
		}
		if err := snapshotJobs(ctx, client, head, &before[i]); err != nil {
			return nil, err
		}
		if r.config.Clock.Now().Sub(before[i].newest) < ActionsQuiet {
			return nil, errActionsHeld
		}
	}
	second, err := r.heads.ReadWhole(ctx, client, head, writer, r.config.Clock.Now)
	if err != nil {
		return nil, err
	}
	if _, ok := r.heads.Record(ctx, writer, head, second); !ok {
		return nil, errWriteNotLanded
	}
	after, err := actionsCandidates(head, second)
	if err != nil {
		return nil, err
	}
	for _, old := range before {
		at := slices.IndexFunc(second.Suites, func(suite Object) bool {
			id, ok := positiveID(suite["id"])
			return ok && id == old.suite
		})
		if at < 0 {
			return nil, errActionsHeld
		}
		suite := second.Suites[at]
		app, _ := suite["app"].(map[string]any)
		if suite["head_sha"] != head.SHA || app["id"] != githubActionsAppID ||
			!suiteStillRunning(suite) && suite["status"] != "completed" {
			return nil, errActionsHeld
		}
	}
	for i := range after {
		at := slices.IndexFunc(before, func(old actionsSnapshot) bool { return old.suite == after[i].suite })
		if at < 0 || after[i].checks != before[at].checks {
			return nil, errActionsHeld
		}
		after[i].run = before[at].run
		if err := snapshotJobs(ctx, client, head, &after[i]); err != nil {
			return nil, err
		}
		// Last: a rerun started while jobs were paged cannot borrow the old attempt's jobs.
		final, err := identifiedWorkflow(ctx, client, head, after[i].run)
		if err != nil {
			return nil, err
		}
		if final.Status != "completed" && after[i].jobCount == 0 {
			return nil, errActionsHeld
		}
		if after[i].jobs != before[at].jobs || r.config.Clock.Now().Sub(after[i].newest) < ActionsQuiet {
			return nil, errActionsHeld
		}
	}
	return after, nil
}

func (snapshot actionsSnapshot) fields(request contracts.CIVerifyRequest) []any {
	return append(retirementFields(request), "claim_id", request.ClaimID, "suite", strconv.FormatInt(snapshot.suite, 10),
		"run", snapshot.run.ID, "attempt", snapshot.run.Attempt, "newest_change", snapshot.newest.UTC(), "quiet_interval", ActionsQuiet.String())
}
