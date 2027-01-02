package cancel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/mergegroupcancel"
)

const (
	runsPageSize = 10
	resultCap    = 1000
	runLifetime  = 35 * 24 * time.Hour
	listSkew     = 10 * time.Minute
	readAttempts = 3
)

var activeStatuses = []string{"requested", "pending", "waiting", "queued", "in_progress"}

var queueBranch = strings.TrimPrefix(QueueRefPrefix, "refs/heads/")

type runItem struct {
	ID           int64     `json:"id"`
	HeadBranch   string    `json:"head_branch"`
	HeadSHA      string    `json:"head_sha"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	Event        string    `json:"event"`
	DisplayTitle string    `json:"display_title"`
	Path         string    `json:"path"`
	Actor        *struct {
		Login string `json:"login"`
	} `json:"actor"`
}

func (item runItem) run() mergegroupcancel.Run {
	run := mergegroupcancel.Run{
		ID: item.ID, HeadBranch: item.HeadBranch, HeadSha: item.HeadSHA, Status: item.Status,
		CreatedAt: item.CreatedAt, Event: item.Event, DisplayTitle: item.DisplayTitle,
	}
	if item.Actor != nil {
		run.Actor = item.Actor.Login
	}
	return run
}

type runsPage struct {
	TotalCount   int       `json:"total_count"`
	WorkflowRuns []runItem `json:"workflow_runs"`
}

type runQuery struct {
	event, status, branch, headSHA string
}

func (q runQuery) String() string {
	parts := []string{"event " + q.event}
	if q.status != "" {
		parts = append(parts, "status "+q.status)
	}
	if q.branch != "" {
		parts = append(parts, "branch "+q.branch)
	}
	if q.headSHA != "" {
		parts = append(parts, "head "+q.headSHA)
	}
	return strings.Join(parts, ", ")
}

func (p *pass) repoPath() string {
	return githubapp.RepoPath(p.owner, p.name)
}

func (p *pass) runsPath(q runQuery, since, until time.Time) string {
	values := url.Values{}
	values.Set("event", q.event)
	if q.status != "" {
		values.Set("status", q.status)
	}
	if q.branch != "" {
		values.Set("branch", q.branch)
	}
	if q.headSHA != "" {
		values.Set("head_sha", q.headSHA)
	}
	values.Set("created", since.UTC().Format(time.RFC3339)+".."+until.UTC().Format(time.RFC3339))
	values.Set("exclude_pull_requests", "true")
	return p.repoPath() + "/actions/workflows/" + url.PathEscape(p.ev.Workflow) + "/runs?" + values.Encode()
}

func (p *pass) listRuns(ctx context.Context, kind string, q runQuery) ([]mergegroupcancel.Run, error) {
	now := p.clock.Now()
	return p.listWindow(ctx, kind, q, now.Add(-runLifetime).Truncate(time.Second), now.Add(listSkew).Truncate(time.Second))
}

func (p *pass) listWindow(ctx context.Context, kind string, q runQuery, since, until time.Time) ([]mergegroupcancel.Run, error) {
	var runs []mergegroupcancel.Run
	var total int
	retry := func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
		return p.retryRead(ctx, kind, ask)
	}
	err := p.w.GitHub.ReadListPages(ctx, p.owner, p.name, p.runsPath(q, since, until), runsPageSize, retry, func(body []byte, page int) (bool, error) {
		var decoded runsPage
		if err := json.Unmarshal(body, &decoded); err != nil {
			return false, fmt.Errorf("decode the runs of %s, page %d: %w", q, page, githubapp.ShownErr(err))
		}
		if page == 1 {
			total = decoded.TotalCount
			if total > resultCap {
				return true, nil
			}
		}
		if len(decoded.WorkflowRuns) > runsPageSize {
			return false, fmt.Errorf("list the runs of %s, page %d: GitHub answered %d runs, more than the %d asked for", q, page, len(decoded.WorkflowRuns), runsPageSize)
		}
		for _, item := range decoded.WorkflowRuns {
			runs = append(runs, item.run())
		}
		return false, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the runs of %s: %w", q, err)
	}
	if total <= resultCap {
		return runs, nil
	}
	if until.Sub(since) < 2*time.Second {
		return nil, fmt.Errorf("list the runs of %s: %d runs created in [%s, %s], past GitHub's %d-result limit, in a window too narrow to split",
			q, total, since.UTC().Format(time.RFC3339), until.UTC().Format(time.RFC3339), resultCap)
	}
	middle := since.Add(until.Sub(since) / 2).Truncate(time.Second)
	older, err := p.listWindow(ctx, kind, q, since, middle)
	if err != nil {
		return nil, err
	}
	newer, err := p.listWindow(ctx, kind, q, middle.Add(time.Second), until)
	if err != nil {
		return nil, err
	}
	return append(older, newer...), nil
}

func (p *pass) readRun(ctx context.Context, kind string, id int64) (runItem, bool, error) {
	body, status, _, err := p.get(ctx, kind, p.repoPath()+"/actions/runs/"+strconv.FormatInt(id, 10))
	switch {
	case err != nil:
		return runItem{}, false, fmt.Errorf("read run %d: %w", id, err)
	case status == http.StatusNotFound:
		return runItem{}, false, nil
	case status != http.StatusOK:
		return runItem{}, false, fmt.Errorf("read run %d: GitHub answered %d", id, status)
	}
	var item runItem
	if err := json.Unmarshal(body, &item); err != nil || item.ID != id {
		return runItem{}, false, fmt.Errorf("read run %d: GitHub's answer names another run or does not decode", id)
	}
	return item, true, nil
}

func (p *pass) readRef(ctx context.Context, kind, branch string) (string, error) {
	segments := strings.Split(branch, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	body, status, _, err := p.get(ctx, kind, p.repoPath()+"/git/ref/heads/"+strings.Join(segments, "/"))
	switch {
	case err != nil:
		return "", fmt.Errorf("read refs/heads/%s: %w", branch, err)
	case status == http.StatusNotFound:
		return "", nil
	case status != http.StatusOK:
		return "", fmt.Errorf("read refs/heads/%s: GitHub answered %d", branch, status)
	}
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal(body, &ref); err != nil || ref.Ref != "refs/heads/"+branch || ref.Object.SHA == "" {
		return "", fmt.Errorf("read refs/heads/%s: GitHub's answer names another ref or no commit", branch)
	}
	return ref.Object.SHA, nil
}

func (p *pass) readRefs(ctx context.Context, branch, base string) (RefSnapshot, error) {
	snapshot, err := p.readBranch(ctx, branch)
	if err != nil {
		return RefSnapshot{}, err
	}
	if snapshot.Base, err = p.readBase(ctx, base); err != nil {
		return RefSnapshot{}, err
	}
	return snapshot, nil
}

func (p *pass) readBranch(ctx context.Context, branch string) (RefSnapshot, error) {
	snapshot := RefSnapshot{At: p.clock.Now()}
	var err error
	if snapshot.Branch, err = p.readRef(ctx, "branch_ref", branch); err != nil {
		return RefSnapshot{}, err
	}
	return snapshot, nil
}

func (p *pass) readBase(ctx context.Context, base string) (string, error) {
	sha, err := p.readRef(ctx, "base_ref", base)
	if err != nil {
		if _, limited := githubapp.AsRateLimit(err); limited || errors.Is(err, errStopped) || errors.Is(err, errDeadline) || errors.Is(err, errShutdown) {
			return "", err
		}
		p.log.Warn("dispatch: merge group cancel: the base read failed, so this snapshot's base is unknown", "base", base, "error", err)
	}
	return sha, nil
}

func (p *pass) merged(ctx context.Context, head, base string) (bool, error) {
	body, status, _, err := p.getWithin(ctx, "compare", p.repoPath()+"/compare/"+url.PathEscape(head)+"..."+url.PathEscape(base)+"?per_page=1&page=2", githubapp.PollResponseLimit)
	switch {
	case err != nil:
		return false, fmt.Errorf("compare %s with %s: %w", head, base, err)
	case status != http.StatusOK:
		return false, fmt.Errorf("compare %s with %s: GitHub answered %d", head, base, status)
	}
	var compared struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &compared); err != nil || compared.Status == "" {
		return false, fmt.Errorf("compare %s with %s: GitHub's answer names no status", head, base)
	}
	return compared.Status == "identical" || compared.Status == "ahead", nil
}

func (p *pass) get(ctx context.Context, kind, path string) ([]byte, int, http.Header, error) {
	return p.retryRead(ctx, kind, func(ctx context.Context) ([]byte, int, http.Header, error) {
		return p.w.GitHub.Read(ctx, p.owner, p.name, path, "")
	})
}

func (p *pass) getWithin(ctx context.Context, kind, path string, limit int64) ([]byte, int, http.Header, error) {
	return p.retryRead(ctx, kind, func(ctx context.Context) ([]byte, int, http.Header, error) {
		return p.w.GitHub.ReadWithin(ctx, p.owner, p.name, path, "", limit)
	})
}

func (p *pass) retryRead(ctx context.Context, kind string, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
	for attempt := 1; ; attempt++ {
		attemptCtx, cancel, err := p.request(ctx, kind)
		if err != nil {
			return nil, 0, nil, err
		}
		body, status, header, err := ask(attemptCtx)
		cancel()
		if err != nil {
			if ended := p.ended(); ended != nil {
				return nil, 0, nil, ended
			}
			if _, limited := githubapp.AsRateLimit(err); limited || attempt == readAttempts || !retried(err) {
				return nil, 0, nil, err
			}
			continue
		}
		if limited := githubapp.RateLimit(status, header, body); limited != nil {
			return nil, status, header, limited
		}
		if (status == http.StatusRequestTimeout || status >= 500) && attempt < readAttempts {
			continue
		}
		return body, status, header, nil
	}
}

func retried(err error) bool {
	var tooLarge *githubapp.ResponseTooLargeError
	return !errors.As(err, &tooLarge) && !errors.Is(err, githubapp.ErrNoActionsRead) &&
		!errors.Is(err, githubapp.ErrNoContentsRead) && !errors.Is(err, githubapp.ErrNoAppKey)
}

func (p *pass) request(ctx context.Context, kind string) (context.Context, context.CancelFunc, error) {
	end, err := p.requestEnd()
	if err != nil {
		return nil, nil, err
	}
	bounded, cancel := p.clock.WithDeadline(ctx, end)
	return githubapp.WithRequestObserver(bounded, p.requestLine(kind)), cancel, nil
}

func (p *pass) ended() error {
	_, err := p.requestEnd()
	return err
}

func (p *pass) requestEnd() (time.Time, error) {
	if p.stopping() {
		return time.Time{}, errShutdown
	}
	now := p.clock.Now()
	end, ok := p.hold.live(now)
	switch {
	case !ok:
		return time.Time{}, errStopped
	case !now.Before(p.deadline):
		return time.Time{}, errDeadline
	case p.deadline.Before(end):
		end = p.deadline
	}
	return end, nil
}

func (p *pass) requestLine(kind string) func(githubapp.RequestAnswer) {
	return func(answer githubapp.RequestAnswer) {
		rate := answer.Rate
		p.log.Info("dispatch: merge group cancel request",
			"app_id", known(answer.AppID, answer.AppID != 0),
			"installation", known(answer.Installation, answer.Installation != 0),
			"auth", authKind(answer.PathTemplate), "call", kind,
			"method", answer.Method, "template", answer.PathTemplate,
			"answer", known(int64(answer.Answer), answer.Answer != 0),
			"rate_resource", known(rate.Resource, rate.HasResource),
			"rate_limit", known(rate.Limit, rate.HasLimit),
			"rate_remaining", known(rate.Remaining, rate.HasRemaining),
			"rate_used", known(rate.Used, rate.HasUsed),
			"rate_reset", known(rate.Reset, rate.HasReset))
	}
}

func known[T any](value T, has bool) any {
	if !has {
		return "unknown"
	}
	return value
}

func authKind(template string) string {
	switch {
	case template == "/app" || strings.HasPrefix(template, "/app/") || strings.HasSuffix(template, "/installation"):
		return "app_jwt"
	case template == "/installation/repositories" || strings.HasPrefix(template, "/repos/"):
		return "installation_token"
	}
	return "unknown"
}
