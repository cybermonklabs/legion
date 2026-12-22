package main

// The fake GitHub of `loadgen ci-requested`: an HTTP server both Dispatch processes reach as their
// DISPATCH_GITHUB_API_BASE. It answers every call the CI reconcile and verify loops make with the
// App's key, as the real clients make them (internal/dispatch/githubapp):
//
//   - the App JWT routes: GET /app, GET /app/installations, GET /app/installations/{id},
//     POST /app/installations/{id}/access_tokens and GET /repos/{owner}/{repo}/installation, each
//     refused 401 unless the RS256 JWT verifies against the fixture App's public key, names the
//     App's client ID and is within its lifetime;
//   - the installation token routes: GET /installation/repositories and the three listings a head
//     is read by, GET /repos/{owner}/{repo}/commits/{sha}/check-runs, /check-suites and /status,
//     each refused 401 for a token the fake did not mint or one that has expired, and 403 for one
//     whose permissions lack checks (the check listings) or statuses (the status listing). A token
//     is minted with exactly the permissions asked for, each within the installation's grant, as
//     GitHub mints one, and lives an hour;
//   - GET /app/hook/deliveries, the redelivery sweep's read, answered with no delivery.
//
// The listings page as GitHub pages them (page and per_page, at most 100, a Link to the next and
// last page) and answer a weak ETag of the body; a GET whose If-None-Match names the current ETag
// is answered 304 with no body. Each answer of the three listings, 200, 304 or an injected 502,
// waits -github-latency first. A background-failing head's three listings answer 502 inside the
// injected-failure window (injectFailures), each such answer marked injected; no other answer is.
// Every other route is answered 404 at once and logged as unmodelled (the summary counts them by
// path).
//
// Each request is a line of github-requests.jsonl: when it arrived and was answered, its route,
// status, the delay it waited, whether it was a 304 or an injected failure, and for a listing the
// head, page and objects. Each head's state is a line of github-heads.jsonl when it is registered
// and when a run of it finishes without a webhook (complete), so the judge knows what GitHub held
// at every moment.

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The fixture's synthetic identities. No real owner, repository, App or installation is named.
const (
	crOwner          = "ci-requested-fixture"
	crRepo           = "fixture-repo"
	crRepoID         = 990010
	crInstallationID = 990001
	crAppID          = 990002
	crAppClientID    = "Iv1.cirequestedfixture"
	crAppSlug        = "ci-requested-fixture"
	// crVerdictAppID is the listener's ENVOY_VERDICT_APP_ID and Dispatch's DISPATCH_VERDICT_APP_ID:
	// an App that writes no run of the fixture, so no suite is left out as its own.
	crVerdictAppID = "990003"
	crHTMLBase     = "https://github.example.invalid/" + crOwner + "/" + crRepo
)

// crActionsAppID is GitHub Actions' App (contracts.GithubActionsAppID): every suite of the fixture
// is its, so a suite that has not completed holds its head, as an Actions suite does.
var crActionsAppID, _ = strconv.ParseInt(contracts.GithubActionsAppID, 10, 64)

// crInstallationGrant is the installation's permissions: every read Dispatch's client asks for
// (githubapp's readPermissions), statuses among them, so a verify read takes the head's commit
// statuses as production's three-request reads do.
var crInstallationGrant = map[string]string{
	"actions": "read", "checks": "read", "contents": "read", "issues": "read",
	"metadata": "read", "pull_requests": "read", "statuses": "read",
}

// crHeadKind is why a head is in the run.
type crHeadKind string

const (
	// crKindStamped and crKindUnread are the seeded rows of pull_request_heads: GitHub holds every
	// run of them finished.
	crKindStamped crHeadKind = "background-stamped"
	crKindUnread  crHeadKind = "background-unread"
	// crKindEmpty and crKindFailing are the background cohorts, seeded unread rows or pull
	// requests a pull_request webhook alone pushes: GitHub holds no check run or suite of them and
	// one pending commit status, and a failing head's three CI listings answer 502 inside the
	// injected-failure window. Only Dispatch's reconcile reads them; the listener holds no record
	// of them and asks nothing.
	crKindEmpty   crHeadKind = "background-empty"
	crKindFailing crHeadKind = "background-failing"
	// crKindSettled arrives with every run finished and a webhook for each.
	crKindSettled crHeadKind = "settled"
	// crKindWithheld arrives with its last run in progress; GitHub finishes it later and no
	// webhook says so.
	crKindWithheld crHeadKind = "withheld"
	// crKindPrepared is a stamped seeded row the listener-only preparation sends before measured
	// T0, shaped and finished as a withheld head.
	crKindPrepared crHeadKind = "prepared-withheld"
)

// withheld reports whether GitHub holds the kind's last run in progress when it is registered and
// finishes it later, sending no webhook.
func (k crHeadKind) withheld() bool { return k == crKindWithheld || k == crKindPrepared }

// background reports whether the kind is a background cohort's: GitHub holds no check run or suite
// of it and one pending commit status, whatever the inputs' shape.
func (k crHeadKind) background() bool { return k == crKindEmpty || k == crKindFailing }

type crCheckRun struct {
	ID          uint64
	Name        string
	SuiteID     uint64
	Status      string
	Conclusion  string
	StartedAt   time.Time
	CompletedAt time.Time
}

type crSuite struct {
	ID         uint64
	Status     string
	Conclusion string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	Runs       int
}

type crStatus struct {
	ID        uint64
	Context   string
	State     string
	CreatedAt time.Time
}

// crHead is one pull request head as GitHub holds it.
type crHead struct {
	Kind      crHeadKind
	Number    int
	SHA       string
	CreatedAt time.Time
	Runs      []crCheckRun
	Suites    []crSuite
	Statuses  []crStatus
}

// crNewHead is the head number at sha of kind, in shape, as GitHub holds it at at: every run and
// suite finished successfully, but for a withheld kind's last run, in progress, with its suite, and
// only one pending commit status for a background cohort's kind. Run ids are number*10000+i and
// suite ids number*100+j, so no two heads share one (crMaxRuns, crMaxSuites).
func crNewHead(kind crHeadKind, number int, sha string, shape crShape, at time.Time) *crHead {
	if kind.background() {
		shape = crShape{}
	}
	at = at.UTC().Truncate(time.Second)
	started := at.Add(-5 * time.Minute)
	h := &crHead{Kind: kind, Number: number, SHA: sha, CreatedAt: at,
		Runs: make([]crCheckRun, 0, shape.Runs), Suites: make([]crSuite, 0, shape.Suites), Statuses: make([]crStatus, 0, shape.Statuses)}
	for j := range shape.Suites {
		h.Suites = append(h.Suites, crSuite{ID: uint64(number)*100 + uint64(j) + 1, Status: "completed", Conclusion: "success", CreatedAt: started, UpdatedAt: at})
	}
	for i := range shape.Runs {
		suite := i % shape.Suites
		h.Suites[suite].Runs++
		h.Runs = append(h.Runs, crCheckRun{
			ID: uint64(number)*10000 + uint64(i) + 1, Name: fmt.Sprintf("job-%04d", i+1), SuiteID: h.Suites[suite].ID,
			Status: "completed", Conclusion: "success", StartedAt: started, CompletedAt: at,
		})
	}
	for k := range shape.Statuses {
		h.Statuses = append(h.Statuses, crStatus{ID: uint64(number)*100 + uint64(k) + 1, Context: fmt.Sprintf("status-%02d", k+1), State: "success", CreatedAt: at})
	}
	// The reconcile stamps a head whose read answers nothing at all and does not read it again for
	// days (cireconcile's stampAnswered). A pending status keeps a cohort head on the reconcile's
	// wait, where the cohorts give it held and waiting heads, and adds nothing to the head's record.
	if kind.background() {
		h.Statuses = append(h.Statuses, crStatus{ID: uint64(number)*100 + 1, Context: "status-pending", State: "pending", CreatedAt: at})
	}
	if kind.withheld() {
		last := &h.Runs[len(h.Runs)-1]
		last.Status, last.Conclusion, last.StartedAt, last.CompletedAt = "in_progress", "", at, time.Time{}
		for j := range h.Suites {
			if h.Suites[j].ID == last.SuiteID {
				h.Suites[j].Status, h.Suites[j].Conclusion, h.Suites[j].UpdatedAt = "in_progress", "", at
			}
		}
	}
	return h
}

// unfinished is the ids of the head's runs and suites that have not completed.
func (h *crHead) unfinished() (runs, suites []uint64) {
	for _, run := range h.Runs {
		if run.Status != "completed" {
			runs = append(runs, run.ID)
		}
	}
	for _, suite := range h.Suites {
		if suite.Status != "completed" {
			suites = append(suites, suite.ID)
		}
	}
	return runs, suites
}

// complete finishes every unfinished run and suite of the head at at, successfully, and answers
// their ids.
func (h *crHead) complete(at time.Time) (runs, suites []uint64) {
	at = at.UTC().Truncate(time.Second)
	for i := range h.Runs {
		if h.Runs[i].Status != "completed" {
			h.Runs[i].Status, h.Runs[i].Conclusion, h.Runs[i].CompletedAt = "completed", "success", at
			runs = append(runs, h.Runs[i].ID)
		}
	}
	for j := range h.Suites {
		if h.Suites[j].Status != "completed" {
			h.Suites[j].Status, h.Suites[j].Conclusion, h.Suites[j].UpdatedAt = "completed", "success", at
			suites = append(suites, h.Suites[j].ID)
		}
	}
	return runs, suites
}

func (h *crHead) branch() string { return "ci-requested/" + strconv.Itoa(h.Number) }

func (h *crHead) pullRequests() []any {
	return []any{map[string]any{
		"number": h.Number,
		"head":   map[string]any{"sha": h.SHA, "ref": h.branch()},
		"base":   map[string]any{"ref": "main"},
	}}
}

func crTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func crNullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func crNullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return crTime(t)
}

// runObject is a check run as GitHub's listing and its check_run webhook both carry it, so the
// listener and Dispatch's read make the same observation of it (contracts.GithubCIObservation).
func (h *crHead) runObject(run crCheckRun) map[string]any {
	link := crHTMLBase + "/runs/" + strconv.FormatUint(run.ID, 10)
	return map[string]any{
		"id": run.ID, "name": run.Name, "head_sha": h.SHA, "external_id": "",
		"html_url": link, "details_url": link,
		"status": run.Status, "conclusion": crNullable(run.Conclusion),
		"started_at": crNullTime(run.StartedAt), "completed_at": crNullTime(run.CompletedAt),
		"check_suite":   map[string]any{"id": run.SuiteID},
		"app":           map[string]any{"id": crActionsAppID, "slug": "github-actions"},
		"pull_requests": h.pullRequests(),
	}
}

func (h *crHead) suiteObject(s crSuite) map[string]any {
	return map[string]any{
		"id": s.ID, "head_sha": h.SHA, "head_branch": h.branch(),
		"status": s.Status, "conclusion": crNullable(s.Conclusion),
		"app":           map[string]any{"id": crActionsAppID, "slug": "github-actions"},
		"pull_requests": h.pullRequests(),
		"created_at":    crTime(s.CreatedAt), "updated_at": crTime(s.UpdatedAt),
		"latest_check_runs_count": s.Runs,
	}
}

func (h *crHead) statusObject(s crStatus) map[string]any {
	return map[string]any{
		"id": s.ID, "context": s.Context, "state": s.State, "description": "fixture status",
		"target_url": crHTMLBase + "/statuses/" + s.Context,
		"created_at": crTime(s.CreatedAt), "updated_at": crTime(s.CreatedAt),
	}
}

// pullObject is the head's open pull request as GitHub's REST read and its pull_request webhook
// both carry it: opened five minutes before the head was registered, updated then.
func (h *crHead) pullObject() map[string]any {
	return map[string]any{
		"number": h.Number, "title": "synthetic CI head", "body": "", "html_url": crHTMLBase + "/pull/" + strconv.Itoa(h.Number),
		"user": map[string]any{"login": "fixture-user"}, "labels": []any{}, "state": "open", "merged": false, "draft": false,
		"created_at": crTime(h.CreatedAt.Add(-5 * time.Minute)), "updated_at": crTime(h.CreatedAt),
		"head": map[string]any{"sha": h.SHA, "ref": h.branch(), "repo": crRepositoryObject()},
		"base": map[string]any{"ref": "main", "repo": crRepositoryObject()},
	}
}

func crRepositoryObject() map[string]any {
	return map[string]any{
		"id": crRepoID, "name": crRepo, "full_name": crOwner + "/" + crRepo, "private": true, "default_branch": "main",
		"owner": map[string]any{"login": crOwner, "type": "Organization"},
	}
}

func crInstallationObject() map[string]any {
	return map[string]any{
		"id": crInstallationID, "app_id": crAppID, "app_slug": crAppSlug, "target_type": "Organization",
		"repository_selection": "all", "permissions": crInstallationGrant,
		"account": map[string]any{"login": crOwner, "type": "Organization"},
	}
}

// crDelivery is one webhook delivery: its X-GitHub-Event and its body.
type crDelivery struct {
	Event string
	Body  []byte
}

// deliveries is every webhook GitHub sends for the head as it now stands: a check_run for each
// run, completed or created, then a check_suite for each completed suite (GitHub sends none for a
// suite that has not completed, and the listener records none: contracts.GithubCIObservations).
// A background cohort's head has no check run or suite, so its only webhook is its pull request's
// opened event: the listener publishes it and records nothing, and Dispatch writes the head's
// unread row from it (delivery's recordPullRequestHead), which only the reconcile then reads. No
// status event is sent for its pending status: the listener records no commit status.
func (h *crHead) deliveries() ([]crDelivery, error) {
	if h.Kind.background() {
		body, err := json.Marshal(map[string]any{
			"action": "opened", "number": h.Number, "pull_request": h.pullObject(), "repository": crRepositoryObject(),
			"sender":       map[string]any{"login": "fixture-user", "type": "User"},
			"installation": map[string]any{"id": crInstallationID},
		})
		if err != nil {
			return nil, err
		}
		return []crDelivery{{Event: "pull_request", Body: body}}, nil
	}
	var out []crDelivery
	add := func(event, action string, object map[string]any) error {
		body, err := json.Marshal(map[string]any{
			"action": action, event: object, "repository": crRepositoryObject(),
			"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
			"installation": map[string]any{"id": crInstallationID},
		})
		if err != nil {
			return err
		}
		out = append(out, crDelivery{Event: event, Body: body})
		return nil
	}
	for _, run := range h.Runs {
		action := "completed"
		if run.Status != "completed" {
			action = "created"
		}
		if err := add("check_run", action, h.runObject(run)); err != nil {
			return nil, err
		}
	}
	for _, suite := range h.Suites {
		if suite.Status == "completed" {
			if err := add("check_suite", "completed", h.suiteObject(suite)); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// crHeadEvent is one line of github-heads.jsonl.
type crHeadEvent struct {
	T                time.Time `json:"t"`
	Event            string    `json:"event"`
	Kind             string    `json:"kind,omitempty"`
	Number           int       `json:"number"`
	SHA              string    `json:"sha"`
	Runs             int       `json:"runs,omitempty"`
	Suites           int       `json:"suites,omitempty"`
	Statuses         int       `json:"statuses,omitempty"`
	UnfinishedRuns   []uint64  `json:"unfinished_runs,omitempty"`
	UnfinishedSuites []uint64  `json:"unfinished_suites,omitempty"`
	CompletedRuns    []uint64  `json:"completed_runs,omitempty"`
	CompletedSuites  []uint64  `json:"completed_suites,omitempty"`
}

// crGitHubRequest is one line of github-requests.jsonl.
type crGitHubRequest struct {
	T           time.Time `json:"t"`
	Done        time.Time `json:"done"`
	Method      string    `json:"method"`
	Route       string    `json:"route"`
	Path        string    `json:"path"`
	Status      int       `json:"status"`
	DelayMs     float64   `json:"delay_ms"`
	NotModified bool      `json:"not_modified,omitempty"`
	Injected    bool      `json:"injected,omitempty"`
	Auth        string    `json:"auth,omitempty"`
	SHA         string    `json:"sha,omitempty"`
	Number      int       `json:"number,omitempty"`
	Page        int       `json:"page,omitempty"`
	PerPage     int       `json:"per_page,omitempty"`
	Objects     int       `json:"objects"`
	Total       int       `json:"total"`
	Note        string    `json:"note,omitempty"`
}

// crRouteUnmodelled is the route of every request the fake does not serve.
const crRouteUnmodelled = "unmodelled"

// The three listings a head is read by.
const (
	crRouteCheckRuns   = "/repos/{owner}/{repo}/commits/{sha}/check-runs"
	crRouteCheckSuites = "/repos/{owner}/{repo}/commits/{sha}/check-suites"
	crRouteStatus      = "/repos/{owner}/{repo}/commits/{sha}/status"
)

type crToken struct {
	expires time.Time
	perms   map[string]string
}

// crFake is the fake GitHub. delay is -github-latency, which each listing answer waits. A
// background-failing head's listings answer 502 from failFrom until failUntil (injectFailures).
type crFake struct {
	key     *rsa.PublicKey
	delay   time.Duration
	baseURL string

	mu        sync.Mutex
	heads     map[string]*crHead
	tokens    map[string]crToken
	failFrom  time.Time
	failUntil time.Time

	requests *crJSONL
	history  *crJSONL
}

func newCrFake(key *rsa.PublicKey, delay time.Duration, requests, history *crJSONL) *crFake {
	return &crFake{
		key: key, delay: delay,
		heads: map[string]*crHead{}, tokens: map[string]crToken{},
		requests: requests, history: history,
	}
}

// injectFailures makes every background-failing head's three CI listings answer 502 for a request
// that arrives from from until until, and no other head's.
func (f *crFake) injectFailures(from, until time.Time) {
	f.mu.Lock()
	f.failFrom, f.failUntil = from, until
	f.mu.Unlock()
}

// register makes h what GitHub holds for its commit from at on.
func (f *crFake) register(h *crHead, at time.Time) {
	f.mu.Lock()
	f.heads[h.SHA] = h
	runs, suites := h.unfinished()
	event := crHeadEvent{
		T: at, Event: "registered", Kind: string(h.Kind), Number: h.Number, SHA: h.SHA,
		Runs: len(h.Runs), Suites: len(h.Suites), Statuses: len(h.Statuses), UnfinishedRuns: runs, UnfinishedSuites: suites,
	}
	f.mu.Unlock()
	f.history.write(event)
}

// complete finishes the head at sha on GitHub at at, sending no webhook.
func (f *crFake) complete(sha string, at time.Time) error {
	f.mu.Lock()
	h, ok := f.heads[sha]
	if !ok {
		f.mu.Unlock()
		return fmt.Errorf("the fake holds no head %s", sha)
	}
	runs, suites := h.complete(at)
	event := crHeadEvent{T: at, Event: "completed", Kind: string(h.Kind), Number: h.Number, SHA: sha, CompletedRuns: runs, CompletedSuites: suites}
	f.mu.Unlock()
	f.history.write(event)
	return nil
}

// deliveriesOf is the webhooks of the head at sha as it now stands.
func (f *crFake) deliveriesOf(sha string) ([]crDelivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.heads[sha]
	if !ok {
		return nil, fmt.Errorf("the fake holds no head %s", sha)
	}
	return h.deliveries()
}

// crAnswer is one answer, and what its log line says of it.
type crAnswer struct {
	status      int
	body        []byte
	header      http.Header
	route       string
	auth        string
	sha         string
	number      int
	page        int
	perPage     int
	objects     int
	total       int
	delayed     bool
	notModified bool
	injected    bool
	note        string
}

func crJSON(status int, route string, v any) crAnswer {
	body, err := json.Marshal(v)
	if err != nil {
		return crAnswer{status: http.StatusInternalServerError, route: route, body: []byte(`{"message":"encode"}`), note: err.Error()}
	}
	return crAnswer{status: status, route: route, body: body, header: http.Header{}}
}

func crError(status int, route, message string) crAnswer {
	a := crJSON(status, route, map[string]any{"message": message, "documentation_url": "https://docs.github.com/rest"})
	a.note = message
	return a
}

func (f *crFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	a := f.answer(r, start)
	var delay time.Duration
	if a.delayed {
		delay = f.delay
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			a.note = "the client left during the delay"
		}
	}
	for name, values := range a.header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	if a.status != http.StatusNotModified {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(a.status)
	if a.status != http.StatusNotModified && len(a.body) > 0 {
		_, _ = w.Write(a.body)
	}
	f.requests.write(crGitHubRequest{
		T: start, Done: time.Now(), Method: r.Method, Route: a.route, Path: r.URL.RequestURI(), Status: a.status,
		DelayMs: float64(delay) / float64(time.Millisecond), NotModified: a.notModified, Injected: a.injected, Auth: a.auth,
		SHA: a.sha, Number: a.number, Page: a.page, PerPage: a.perPage, Objects: a.objects, Total: a.total, Note: a.note,
	})
}

func (f *crFake) answer(r *http.Request, now time.Time) crAnswer {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/app":
		return f.withApp(r, now, "/app", func() crAnswer {
			return crJSON(http.StatusOK, "/app", map[string]any{
				"id": crAppID, "slug": crAppSlug, "client_id": crAppClientID, "name": "ci-requested fixture App",
				"owner": map[string]any{"login": crOwner}, "permissions": crInstallationGrant,
				"events": []string{"check_run", "check_suite"},
			})
		})
	case r.Method == http.MethodGet && path == "/app/installations":
		return f.withApp(r, now, "/app/installations", func() crAnswer {
			page, _, err := crPaging(r.URL.Query())
			if err != nil {
				return crError(http.StatusUnprocessableEntity, "/app/installations", err.Error())
			}
			list := []any{}
			if page == 1 {
				list = append(list, crInstallationObject())
			}
			return crJSON(http.StatusOK, "/app/installations", list)
		})
	case r.Method == http.MethodGet && path == "/app/hook/deliveries":
		return f.withApp(r, now, "/app/hook/deliveries", func() crAnswer {
			return crJSON(http.StatusOK, "/app/hook/deliveries", []any{})
		})
	case strings.HasPrefix(path, "/app/installations/"):
		id, tail, _ := strings.Cut(strings.TrimPrefix(path, "/app/installations/"), "/")
		switch {
		case id == strconv.Itoa(crInstallationID) && tail == "" && r.Method == http.MethodGet:
			return f.withApp(r, now, "/app/installations/{installation}", func() crAnswer {
				return crJSON(http.StatusOK, "/app/installations/{installation}", crInstallationObject())
			})
		case id == strconv.Itoa(crInstallationID) && tail == "access_tokens" && r.Method == http.MethodPost:
			return f.mint(r, now)
		}
	case r.Method == http.MethodGet && path == "/installation/repositories":
		const route = "/installation/repositories"
		if a, ok := f.needToken(r, now, "metadata", route); !ok {
			return a
		}
		page, _, err := crPaging(r.URL.Query())
		if err != nil {
			return crError(http.StatusUnprocessableEntity, route, err.Error())
		}
		list := []any{}
		if page == 1 {
			list = append(list, crRepositoryObject())
		}
		a := crJSON(http.StatusOK, route, map[string]any{"total_count": 1, "repository_selection": "all", "repositories": list})
		a.auth = "token"
		return a
	case r.Method == http.MethodGet && path == "/rate_limit":
		if a, ok := f.needToken(r, now, "metadata", "/rate_limit"); !ok {
			return a
		}
		return crJSON(http.StatusOK, "/rate_limit", map[string]any{"resources": map[string]any{
			"graphql": map[string]any{"limit": 1_000_000_000, "used": 0, "remaining": 1_000_000_000, "reset": now.Truncate(time.Hour).Add(time.Hour).Unix()},
		}})
	case strings.HasPrefix(path, "/repos/"):
		parts := strings.Split(strings.TrimPrefix(path, "/repos/"), "/")
		if len(parts) < 2 || parts[0] != crOwner || parts[1] != crRepo || r.Method != http.MethodGet {
			break
		}
		if len(parts) == 2 {
			if a, ok := f.needToken(r, now, "metadata", "/repos/{owner}/{repo}"); !ok {
				return a
			}
			return crConditional(r, crJSON(http.StatusOK, "/repos/{owner}/{repo}", crRepositoryObject()))
		}
		if len(parts) >= 4 && parts[2] == "pulls" {
			return f.pullRequest(r, now, parts[3:])
		}
		if len(parts) == 4 && parts[2] == "actions" && parts[3] == "workflows" {
			const route = "/repos/{owner}/{repo}/actions/workflows"
			if a, ok := f.needToken(r, now, "actions", route); !ok {
				return a
			}
			a := crJSON(http.StatusOK, route, map[string]any{"total_count": 0, "workflows": []any{}})
			crUnlimitedCounterHeaders(a.header, now)
			return a
		}
		if len(parts) == 3 && parts[2] == "installation" {
			return f.withApp(r, now, "/repos/{owner}/{repo}/installation", func() crAnswer {
				return crJSON(http.StatusOK, "/repos/{owner}/{repo}/installation", crInstallationObject())
			})
		}
		if len(parts) == 5 && parts[2] == "commits" {
			switch parts[4] {
			case "check-runs":
				return f.listing(r, now, parts[3], crRouteCheckRuns)
			case "check-suites":
				return f.listing(r, now, parts[3], crRouteCheckSuites)
			case "status":
				return f.listing(r, now, parts[3], crRouteStatus)
			}
		}
	}
	a := crError(http.StatusNotFound, crRouteUnmodelled, "Not Found")
	a.note = "unmodelled route"
	return a
}

// withApp answers serve's answer for a request the App's JWT signs, and 401 for any other.
func (f *crFake) withApp(r *http.Request, now time.Time, route string, serve func() crAnswer) crAnswer {
	if err := f.appAuth(r, now); err != nil {
		a := crError(http.StatusUnauthorized, route, "A JSON web token could not be decoded")
		a.note = err.Error()
		return a
	}
	a := serve()
	a.auth = "jwt"
	return a
}

// appAuth checks that the request carries the fixture App's JWT, as GitHub does: RS256 over the
// App's key, the client ID as iss, issued no later than a minute ahead, not expired, and living at
// most GitHub's ten minutes (with a minute's slack for the backdated iat Dispatch signs).
func (f *crFake) appAuth(r *http.Request, now time.Time) error {
	token, ok := crBearer(r)
	if !ok {
		return errors.New("no bearer token")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("the bearer is no JWT")
	}
	var header struct {
		Alg string `json:"alg"`
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	for i, target := range []any{&header, &claims} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil {
			return fmt.Errorf("JWT part %d is not base64url: %w", i, err)
		}
		if err := json.Unmarshal(raw, target); err != nil {
			return fmt.Errorf("JWT part %d is not JSON: %w", i, err)
		}
	}
	if header.Alg != "RS256" {
		return fmt.Errorf("JWT alg %q, not RS256", header.Alg)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return fmt.Errorf("JWT signature is not base64url: %w", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(f.key, crypto.SHA256, digest[:], signature); err != nil {
		return errors.New("the JWT is not signed by the fixture App's key")
	}
	switch {
	case claims.Iss != crAppClientID:
		return fmt.Errorf("JWT iss %q is not the fixture App's client ID", claims.Iss)
	case claims.Iat > now.Unix()+60:
		return errors.New("JWT issued in the future")
	case claims.Exp <= now.Unix():
		return errors.New("JWT expired")
	case claims.Exp-claims.Iat > 11*60:
		return errors.New("JWT lives longer than GitHub allows")
	}
	return nil
}

func crBearer(r *http.Request) (string, bool) {
	auth := r.Header.Get("Authorization")
	if token, ok := strings.CutPrefix(auth, "Bearer "); ok && token != "" {
		return token, true
	}
	if token, ok := strings.CutPrefix(auth, "token "); ok && token != "" {
		return token, true
	}
	return "", false
}

// needToken checks the request's installation token holds perm; the answer is the refusal when it
// does not.
func (f *crFake) needToken(r *http.Request, now time.Time, perm, route string) (crAnswer, bool) {
	refuse := func(status int, message string) (crAnswer, bool) {
		a := crError(status, route, message)
		a.auth = "token"
		return a, false
	}
	token, ok := crBearer(r)
	if !ok {
		return refuse(http.StatusUnauthorized, "Requires authentication")
	}
	f.mu.Lock()
	held, known := f.tokens[token]
	f.mu.Unlock()
	switch {
	case !known:
		return refuse(http.StatusUnauthorized, "Bad credentials")
	case !now.Before(held.expires):
		return refuse(http.StatusUnauthorized, "Bad credentials (the token has expired)")
	case !crAccessWithin("read", held.perms[perm]):
		return refuse(http.StatusForbidden, "Resource not accessible by integration")
	}
	return crAnswer{}, true
}

// crAccessLevel orders GitHub's access words.
var crAccessLevel = map[string]int{"none": 0, "read": 1, "write": 2, "admin": 3}

// crAccessWithin reports whether access asks for no more than granted gives.
func crAccessWithin(access, granted string) bool {
	want, ok := crAccessLevel[access]
	if !ok {
		return false
	}
	return want <= crAccessLevel[granted]
}

// mint answers POST /app/installations/{id}/access_tokens: a token with exactly the permissions
// asked for, each within the installation's grant (422 otherwise), or the whole grant when none is
// asked for, as GitHub mints one.
func (f *crFake) mint(r *http.Request, now time.Time) crAnswer {
	const route = "/app/installations/{installation}/access_tokens"
	if err := f.appAuth(r, now); err != nil {
		a := crError(http.StatusUnauthorized, route, "A JSON web token could not be decoded")
		a.note = err.Error()
		return a
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return crError(http.StatusBadRequest, route, "the body could not be read")
	}
	var asked struct {
		Permissions map[string]string `json:"permissions"`
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &asked); err != nil {
			return crError(http.StatusBadRequest, route, "Problems parsing JSON")
		}
	}
	perms := map[string]string{}
	for name, access := range asked.Permissions {
		granted, ok := crInstallationGrant[name]
		if !ok || !crAccessWithin(access, granted) {
			return crError(http.StatusUnprocessableEntity, route, "The permissions requested are not granted to this installation.")
		}
		perms[name] = access
	}
	if len(perms) == 0 {
		for name, access := range crInstallationGrant {
			perms[name] = access
		}
	}
	secret := make([]byte, 18)
	if _, err := rand.Read(secret); err != nil {
		return crError(http.StatusInternalServerError, route, "no randomness")
	}
	token := "ghs_" + hex.EncodeToString(secret)
	expires := now.Add(time.Hour).UTC().Truncate(time.Second)
	f.mu.Lock()
	f.tokens[token] = crToken{expires: expires, perms: perms}
	f.mu.Unlock()
	a := crJSON(http.StatusCreated, route, map[string]any{
		"token": token, "expires_at": crTime(expires), "permissions": perms, "repository_selection": "all",
	})
	a.auth = "jwt"
	return a
}

// crPaging reads page and per_page as GitHub does: page from 1, per_page 30 by default and at
// most 100.
func crPaging(q url.Values) (page, perPage int, err error) {
	page, perPage = 1, 30
	if raw := q.Get("page"); raw != "" {
		if page, err = strconv.Atoi(raw); err != nil || page < 1 {
			return 0, 0, fmt.Errorf("page %q is not a whole number from 1", raw)
		}
	}
	if raw := q.Get("per_page"); raw != "" {
		if perPage, err = strconv.Atoi(raw); err != nil || perPage < 1 {
			return 0, 0, fmt.Errorf("per_page %q is not a whole number from 1", raw)
		}
		perPage = min(perPage, 100)
	}
	return page, perPage, nil
}

// listing answers one page of a head's check runs, check suites or commit statuses.
func (f *crFake) listing(r *http.Request, now time.Time, sha, route string) crAnswer {
	perm := "checks"
	if route == crRouteStatus {
		perm = "statuses"
	}
	if a, ok := f.needToken(r, now, perm, route); !ok {
		a.sha = sha
		return a
	}
	page, perPage, err := crPaging(r.URL.Query())
	if err != nil {
		return crError(http.StatusUnprocessableEntity, route, err.Error())
	}
	f.mu.Lock()
	h, ok := f.heads[sha]
	if !ok {
		f.mu.Unlock()
		a := crError(http.StatusUnprocessableEntity, route, "No commit found for SHA: "+sha)
		a.auth, a.sha, a.note = "token", sha, "unknown head"
		return a
	}
	number := h.Number
	if h.Kind == crKindFailing && !now.Before(f.failFrom) && now.Before(f.failUntil) {
		f.mu.Unlock()
		a := crError(http.StatusBadGateway, route, "Server Error")
		a.auth, a.sha, a.number, a.delayed, a.injected = "token", sha, number, true, true
		a.note = "injected 502: a background-failing head inside the injected-failure window"
		return a
	}
	total := len(h.Runs)
	if route == crRouteCheckSuites {
		total = len(h.Suites)
	}
	pending := false
	if route == crRouteStatus {
		total = len(h.Statuses)
		pending = total == 0 || slices.ContainsFunc(h.Statuses, func(s crStatus) bool { return s.State == "pending" })
	}
	from, to := crPageBounds(total, page, perPage)
	pageObjects := make([]any, 0, to-from)
	switch route {
	case crRouteCheckRuns:
		for _, run := range h.Runs[from:to] {
			pageObjects = append(pageObjects, h.runObject(run))
		}
	case crRouteCheckSuites:
		for _, suite := range h.Suites[from:to] {
			pageObjects = append(pageObjects, h.suiteObject(suite))
		}
	case crRouteStatus:
		for _, status := range h.Statuses[from:to] {
			pageObjects = append(pageObjects, h.statusObject(status))
		}
	}
	f.mu.Unlock()
	var body map[string]any
	switch route {
	case crRouteCheckRuns:
		body = map[string]any{"total_count": total, "check_runs": pageObjects}
	case crRouteCheckSuites:
		body = map[string]any{"total_count": total, "check_suites": pageObjects}
	default:
		state := "success"
		if pending {
			state = "pending"
		}
		body = map[string]any{"state": state, "sha": sha, "total_count": total, "statuses": pageObjects, "repository": crRepositoryObject()}
	}
	a := crJSON(http.StatusOK, route, body)
	a.auth, a.sha, a.number, a.page, a.perPage, a.objects, a.total, a.delayed = "token", sha, number, page, perPage, len(pageObjects), total, true
	etag := crETag(a.body)
	a.header.Set("ETag", etag)
	if to < total {
		last := (total + perPage - 1) / perPage
		a.header.Set("Link", fmt.Sprintf(`<%s>; rel="next", <%s>; rel="last"`, f.pageURL(r, page+1, perPage), f.pageURL(r, last, perPage)))
	}
	if crETagMatches(r.Header.Get("If-None-Match"), etag) {
		a.status, a.notModified = http.StatusNotModified, true
		a.header.Del("Link")
	}
	return a
}

func crPageBounds(total, page, perPage int) (int, int) {
	from := total
	if page-1 <= total/perPage {
		from = (page - 1) * perPage
	}
	return from, min(from+perPage, total)
}

func crETag(body []byte) string { return `W/"` + sha256Hex(body)[:40] + `"` }

func crConditional(r *http.Request, a crAnswer) crAnswer {
	etag := crETag(a.body)
	a.header.Set("ETag", etag)
	a.auth = "token"
	if crETagMatches(r.Header.Get("If-None-Match"), etag) {
		a.status, a.notModified = http.StatusNotModified, true
	}
	return a
}

// Counter probes must not create rate limits in this fixture. This is an explicitly unbounded
// synthetic budget, not a measured production grant. CI answer delays alone model the input.
func crUnlimitedCounterHeaders(h http.Header, now time.Time) {
	h.Set("X-RateLimit-Resource", "core")
	h.Set("X-RateLimit-Limit", "1000000000")
	h.Set("X-RateLimit-Used", "1")
	h.Set("X-RateLimit-Remaining", "999999999")
	h.Set("X-RateLimit-Reset", strconv.FormatInt(now.Truncate(time.Hour).Add(time.Hour).Unix(), 10))
}

// The ordinary delivery reconciler also refreshes seeded open PR rows, even without delivery
// settings. Serve their real synthetic identities rather than manufacturing missing-PR failures.
func (f *crFake) pullRequest(r *http.Request, now time.Time, tail []string) crAnswer {
	const route = "/repos/{owner}/{repo}/pulls/{number}"
	if a, ok := f.needToken(r, now, "pull_requests", route); !ok {
		return a
	}
	number, err := strconv.Atoi(tail[0])
	if err != nil {
		return crError(http.StatusNotFound, route, "Not Found")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.heads[crHeadSHA(number)]
	if h == nil {
		return crError(http.StatusNotFound, route, "Not Found")
	}
	if len(tail) == 2 && tail[1] == "commits" {
		page, _, err := crPaging(r.URL.Query())
		if err != nil {
			return crError(http.StatusUnprocessableEntity, route+"/commits", err.Error())
		}
		list := []any{}
		if page == 1 {
			list = append(list, map[string]any{"sha": h.SHA, "commit": map[string]any{
				"message": "synthetic CI fixture commit",
				"author":  map[string]any{"date": crTime(h.CreatedAt)}, "committer": map[string]any{"date": crTime(h.CreatedAt)},
			}})
		}
		return crConditional(r, crJSON(http.StatusOK, route+"/commits", list))
	}
	if len(tail) != 1 {
		return crError(http.StatusNotFound, crRouteUnmodelled, "Not Found")
	}
	return crConditional(r, crJSON(http.StatusOK, route, h.pullObject()))
}

// pageURL is the URL of page of the request's listing.
func (f *crFake) pageURL(r *http.Request, page, perPage int) string {
	q := r.URL.Query()
	q.Set("page", strconv.Itoa(page))
	q.Set("per_page", strconv.Itoa(perPage))
	return f.baseURL + r.URL.Path + "?" + q.Encode()
}

// crETagMatches is If-None-Match's weak comparison: any listed tag, W/ or not, names etag.
func crETagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" {
		return false
	}
	want := strings.TrimPrefix(etag, "W/")
	for _, tag := range strings.Split(ifNoneMatch, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" || strings.TrimPrefix(tag, "W/") == want {
			return true
		}
	}
	return false
}

// crGitHubServer is the fake listening.
type crGitHubServer struct {
	server *http.Server
	ln     net.Listener
	done   chan error
}

// startCrGitHub serves fake on addr.
func startCrGitHub(fake *crFake, addr string) (*crGitHubServer, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("the fake GitHub cannot listen on %s: %w", addr, err)
	}
	fake.baseURL = "http://" + ln.Addr().String()
	s := &crGitHubServer{
		server: &http.Server{Handler: fake, ReadHeaderTimeout: 10 * time.Second},
		ln:     ln,
		done:   make(chan error, 1),
	}
	go func() {
		err := s.server.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		s.done <- err
	}()
	return s, nil
}

func (s *crGitHubServer) close() error {
	err := s.server.Close()
	if serveErr := <-s.done; serveErr != nil && err == nil {
		err = serveErr
	}
	return err
}
