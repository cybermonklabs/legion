package prclose

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

const testRepo = "acme/widgets"

var fixtureActor = model.Actor{Kind: "system", ID: "rules-test"}
var fixtureKey = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

type rulesRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	broker *events.Broker
	envoy  envoy.Directory
	client *githubapp.Client
	github *rulesGitHub
	now    time.Time
}

func newRulesRig(t *testing.T) *rulesRig {
	t.Helper()
	pool := storetest.Open(t).Pool
	fake := &rulesGitHub{t: t, pulls: make(map[int]rulesPull), comments: make(map[int][]rulesComment),
		events: make(map[int][]rulesEvent), repos: map[string]rulesRepo{testRepo: {37, 7}}}
	return &rulesRig{t: t, ctx: t.Context(), pool: pool, broker: events.NewBroker(),
		github: fake, client: newRulesClient(t, fake), envoy: registry(t, ""), now: time.Now().UTC().Truncate(time.Second)}
}

func newRulesClient(t *testing.T, fake *rulesGitHub, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	server := githubtest.Serve(t, githubtest.Spec{Handle: fake.serve})
	key, err := fixtureKey()
	must(t, err)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: key}, server.URL, append(options, githubapp.WithHTTPClient(server.Client()))...)
	must(t, err)
	return client
}

func (r *rulesRig) exec(sql string, args ...any) {
	r.t.Helper()
	_, err := r.pool.Exec(r.ctx, sql, args...)
	must(r.t, err)
}

func (r *rulesRig) issue(project string, number int, parent *string, labels []string) string {
	r.t.Helper()
	r.exec(`insert into projects (key, name, default_assignee, default_repo) values ($1, $1, 'alex', $2) on conflict do nothing`, project, testRepo)
	key := fmt.Sprintf("%s-%d", project, number)
	r.exec(`insert into issues (key, project_key, number, title, status, labels, parent_key, created_by, rank)
		values ($1, $2, $3, $1, 'todo', coalesce($4::text[], '{}'), $5, $6, $1)`, key, project, number, labels, parent, fixtureActor)
	return key
}

func (r *rulesRig) move(key, status string, at time.Time, recorded bool) {
	r.t.Helper()
	must(r.t, r.moveIssue(key, status, at, recorded))
}

func (r *rulesRig) moveIssue(key, status string, at time.Time, recorded bool) error {
	var closedAt *time.Time
	kind := "issue.updated"
	if status == "done" {
		closedAt, kind = &at, "issue.closed"
	}
	tx, err := r.pool.Begin(r.ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(r.ctx)
	if err := store.LockOwner(r.ctx, tx, store.IssueOwner(key)); err != nil {
		return err
	}
	if _, err := tx.Exec(r.ctx, `update issues set status = $2, updated_at = $3, closed_at = $4 where key = $1`, key, status, at, closedAt); err != nil {
		return err
	}
	if recorded {
		event, err := r.broker.Append(r.ctx, tx, model.Event{Type: kind, IssueKey: &key, Actor: fixtureActor,
			Payload: model.NewIssueEventPayload(model.Issue{Key: key, Status: status}, model.ReferenceChanges{})})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(r.ctx, `update events set created_at = $2 where id = $1`, event.ID, at); err != nil {
			return err
		}
	}
	return tx.Commit(r.ctx)
}

func (r *rulesRig) priority(key string, gone bool) {
	r.t.Helper()
	tx, err := r.pool.Begin(r.ctx)
	must(r.t, err)
	defer tx.Rollback(r.ctx)
	const id = "ship-widgets"
	if _, exists, err := prioritystore.Read(r.ctx, tx, id); err != nil {
		must(r.t, err)
	} else if !exists {
		must(r.t, prioritystore.Create(r.ctx, tx, id, prioritystore.Attributes{Title: "Ship widgets"}, fixtureActor, r.now))
	}
	must(r.t, prioritystore.Advance(r.ctx, tx, key, id, fixtureActor, r.now))
	if gone {
		must(r.t, prioritystore.SetState(r.ctx, tx, id, prioritystore.StateGone, fixtureActor, r.now))
	}
	must(r.t, tx.Commit(r.ctx))
}

func (r *rulesRig) claim(key string, actor model.Actor) {
	r.t.Helper()
	r.exec(`update issues set claimed_by = $2, claimed_at = $3 where key = $1`, key, actor, r.now)
}

func (r *rulesRig) observe(key, field string, value any) {
	r.t.Helper()
	project, _, _ := strings.Cut(key, "-")
	_, err := legion.PutSettings(r.ctx, r.pool, project, "http://daemon.example/v1/state", fixtureActor)
	must(r.t, err)
	if field == legion.FieldAdmission {
		key = legion.AdmissionKey
	}
	raw, err := json.Marshal(value)
	must(r.t, err)
	r.exec(`insert into legion_observations (project, issue_key, field, value, observed_at) values ($1, $2, $3, $4::jsonb, $5)`, project, key, field, raw, r.now)
}

func (r *rulesRig) admission(key string, admission legion.Admission) {
	r.t.Helper()
	r.observe(key, legion.FieldAdmission, admission)
}

func (r *rulesRig) pull(number int, key string, storedAt, updatedAt time.Time, headRepo string) {
	r.t.Helper()
	r.pullInRepo(number, key, storedAt, updatedAt, testRepo, headRepo)
}

func (r *rulesRig) pullInRepo(number int, key string, storedAt, updatedAt time.Time, repo, headRepo string) {
	r.t.Helper()
	pull := rulesPull{number: number, key: key, repo: repo, headRepo: headRepo, updated: updatedAt, state: "open"}
	r.github.mu.Lock()
	r.github.pulls[number] = pull
	repositoryID := r.github.repos[repo].id
	r.github.mu.Unlock()
	r.exec(`insert into project_repository_ids (project, repo, repository_id)
		select project_key, lower($2), $3 from issues where key = $1
		on conflict (project, repo) do nothing`, key, repo, repositoryID)
	must(r.t, delivery.UpsertPullRequestHead(r.ctx, r.pool, r.broker, delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: pull.sha(), HeadRef: "work", BaseRef: "main", State: pull.state,
		PullRepositoryID: repositoryID, PullRequestID: int64(number),
		IssueKey: &key, AttributionSource: "title", AttributionReason: key + " mentioned in the title", AttributionComplete: true, Title: pull.title(), URL: pull.url(), EventAt: &storedAt,
	}))
}

func (r *rulesRig) pass() {
	r.t.Helper()
	must(r.t, r.closePass())
}

func (r *rulesRig) closePass() error {
	closer := New(r.pool, r.client, r.broker, delivery.NewAttributor(), r.envoy)
	return closer.ClosePass(r.ctx, r.now)
}

func (r *rulesRig) assertPull(number int, key string, closes bool) {
	r.t.Helper()
	var writes []rulesRequest
	for _, request := range r.github.requests() {
		if request.method == http.MethodPatch && request.path == pullPath(number) ||
			request.method == http.MethodPost && request.path == commentsPath(number) {
			writes = append(writes, request)
		}
	}
	want := 0
	if closes {
		want = 1
		if len(writes) == 2 {
			if writes[0].method != http.MethodPost || writes[1].method != http.MethodPatch || writes[1].body != `{"state":"closed"}` {
				r.t.Errorf("pull %d: writes = %+v; want comment POST then closed PATCH", number, writes)
			}
		}
	}
	if len(writes) != 2*want {
		r.t.Errorf("pull %d: got %d GitHub writes, want %d: %+v", number, len(writes), 2*want, writes)
	}
	var closed, closeEvents int
	must(r.t, r.pool.QueryRow(r.ctx, `select count(*) from pull_request_closes where repo = $1 and number = $2 and closed_at is not null`, testRepo, number).Scan(&closed))
	must(r.t, r.pool.QueryRow(r.ctx, `select count(*) from events where issue_key = $1 and type = 'issue.pull_request_closed'`, key).Scan(&closeEvents))
	if closed != want || closeEvents != want {
		r.t.Errorf("pull %d: closed rows = %d, close events = %d; want %d each", number, closed, closeEvents, want)
	}
}

func registry(t *testing.T, state string) *envoy.Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if state == "" || r.Method != http.MethodGet || r.URL.Path != "/v1/registry/holder" || r.URL.Query().Get("include") != "unresponsive" {
			t.Errorf("unexpected registry request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if state == "unavailable" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if state == envoy.StateGone {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		encodeFixture(t, w, map[string]string{"session_id": "holder", "state": state})
	}))
	t.Cleanup(s.Close)
	return envoy.New(s.URL)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func encodeFixture(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("write fixture: %v", err)
	}
}

const (
	rulesAppID   = 1234
	rulesAppSlug = "widgets-dispatch"
)

type rulesComment struct {
	githubapp.IssueComment
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	App *struct {
		ID int64 `json:"id"`
	} `json:"performed_via_github_app"`
}

func appComment(comment githubapp.IssueComment) rulesComment {
	c := rulesComment{IssueComment: comment}
	c.User.Login = rulesAppSlug + "[bot]"
	c.App = &struct {
		ID int64 `json:"id"`
	}{ID: rulesAppID}
	return c
}

type rulesEventActor struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type rulesEvent struct {
	Event     string          `json:"event"`
	Actor     rulesEventActor `json:"actor"`
	App       *int64          `json:"performed_via_github_app"`
	CreatedAt time.Time       `json:"created_at"`
}

type rulesRepo struct {
	id, installation int64
}

type rulesPull struct {
	number                     int
	key, repo, headRepo, state string
	updated                    time.Time
	missing                    bool
	locked, baseArchived       bool
	refuseClose                bool
	commitStatus               int
}

func (p rulesPull) sha() string   { return fmt.Sprintf("%040x", p.number) }
func (p rulesPull) title() string { return p.key + ": work" }
func (p rulesPull) url() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number)
}
func (p rulesPull) pullPath() string { return fmt.Sprintf("/repos/%s/pulls/%d", p.repo, p.number) }
func (p rulesPull) commentsPath() string {
	return fmt.Sprintf("/repos/%s/issues/%d/comments", p.repo, p.number)
}
func (p rulesPull) eventsPath() string {
	return fmt.Sprintf("/repos/%s/issues/%d/events", p.repo, p.number)
}
func pullPath(n int) string     { return fmt.Sprintf("/repos/%s/pulls/%d", testRepo, n) }
func commentsPath(n int) string { return fmt.Sprintf("/repos/%s/issues/%d/comments", testRepo, n) }

type rulesRequest struct {
	method, path, body, bearer, query string
}

type rulesGitHub struct {
	t                  *testing.T
	mu                 sync.Mutex
	pulls              map[int]rulesPull
	comments           map[int][]rulesComment
	events             map[int][]rulesEvent
	repos              map[string]rulesRepo
	noWriteOn          map[int64]bool
	eventRefusal       int
	log                []rulesRequest
	noWriteGrant       bool
	noInstallation     bool
	beforePullRead     func(int) error
	beforeRequest      func(method, path, body string)
	commentRefusal     int
	patchRefusal       int
	loseCommentAnswer  bool
	loseUnstoredAnswer bool
	loseCloseAnswer    bool
	commentCreatedAt   time.Time
}

func (f *rulesGitHub) requests() []rulesRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

func (f *rulesGitHub) amendPull(number int, change func(*rulesPull)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pull := f.pulls[number]
	change(&pull)
	f.pulls[number] = pull
}

func (f *rulesGitHub) pullState(number int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pulls[number].state
}

func (f *rulesGitHub) personEvent(number int, event string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events[number] = append(f.events[number], rulesEvent{Event: event, Actor: rulesEventActor{"someone", "User"}, CreatedAt: at})
	pull := f.pulls[number]
	pull.updated = at
	switch event {
	case "closed":
		pull.state = "closed"
	case "reopened":
		pull.state = "open"
	}
	f.pulls[number] = pull
}

func (f *rulesGitHub) appCloseEvent(number int, at time.Time) {
	f.events[number] = append(f.events[number], rulesEvent{Event: "closed",
		Actor: rulesEventActor{rulesAppSlug + "[bot]", "Bot"}, CreatedAt: at})
	pull := f.pulls[number]
	pull.state, pull.updated = "closed", at
	f.pulls[number] = pull
}

func (f *rulesGitHub) pullRequests(number int) []rulesRequest {
	var requests []rulesRequest
	for _, req := range f.requests() {
		if req.path == pullPath(number) || req.path == commentsPath(number) {
			requests = append(requests, req)
		}
	}
	return requests
}

func (f *rulesGitHub) patches() []int {
	var numbers []int
	for _, request := range f.requests() {
		if request.method == http.MethodPatch {
			number, _ := strconv.Atoi(strings.TrimPrefix(request.path, "/repos/"+testRepo+"/pulls/"))
			numbers = append(numbers, number)
		}
	}
	return numbers
}

func (f *rulesGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("read fixture request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if f.beforeRequest != nil {
		f.beforeRequest(r.Method, r.URL.Path, string(body))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, rulesRequest{method: r.Method, path: r.URL.Path, body: string(body), bearer: r.Header.Get("Authorization"), query: r.URL.RawQuery})
	if r.Method == http.MethodGet && r.URL.Path == "/app" {
		encodeFixture(f.t, w, map[string]any{"id": rulesAppID, "slug": rulesAppSlug})
		return
	}
	for name, repo := range f.repos {
		path := "/repos/" + name
		switch r.Method + " " + r.URL.Path {
		case "GET " + path + "/installation":
			if f.noInstallation {
				w.WriteHeader(http.StatusNotFound)
			} else {
				encodeFixture(f.t, w, f.installation(repo.installation))
			}
			return
		case "GET " + path:
			encodeFixture(f.t, w, map[string]any{"id": repo.id, "full_name": name})
			return
		}
	}
	if idPath, ok := strings.CutPrefix(r.URL.Path, "/app/installations/"); ok {
		idText, route, _ := strings.Cut(idPath, "/")
		id, _ := strconv.ParseInt(idText, 10, 64)
		switch r.Method + " " + route {
		case "GET ":
			encodeFixture(f.t, w, f.installation(id))
			return
		case "POST access_tokens":
			var mint struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.Unmarshal(body, &mint); err != nil {
				f.t.Errorf("decode token request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if len(mint.RepositoryIDs) == 0 {
				w.WriteHeader(http.StatusCreated)
				encodeFixture(f.t, w, map[string]any{"token": rulesTokenName("read-token", id), "expires_at": time.Now().Add(time.Hour), "permissions": mint.Permissions})
				return
			}
			for name, repo := range f.repos {
				if repo.installation == id && slices.Equal(mint.RepositoryIDs, []int64{repo.id}) {
					w.WriteHeader(http.StatusCreated)
					encodeFixture(f.t, w, map[string]any{"token": rulesTokenName("close-token", id), "expires_at": time.Now().Add(time.Hour),
						"permissions": mint.Permissions, "repositories": []any{map[string]any{"id": repo.id, "full_name": name}}})
					return
				}
			}
			f.t.Errorf("unexpected repositories for installation %d: %v", id, mint.RepositoryIDs)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	for n, pull := range f.pulls {
		switch r.Method + " " + r.URL.Path {
		case "GET " + pull.pullPath():
			if f.noInstallation || pull.missing {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if f.beforePullRead != nil {
				if err := f.beforePullRead(n); err != nil {
					f.t.Errorf("before reading pull %d: %v", n, err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
			state, merged := pull.state, pull.state == "merged"
			if merged {
				state = "closed"
			}
			encodeFixture(f.t, w, map[string]any{"id": n, "number": n, "title": pull.title(), "html_url": pull.url(), "state": state,
				"merged": merged, "locked": pull.locked, "updated_at": pull.updated,
				"head": map[string]any{"ref": "work", "sha": pull.sha(), "repo": map[string]any{"id": f.repos[pull.headRepo].id, "full_name": pull.headRepo}},
				"base": map[string]any{"ref": "main", "repo": map[string]any{"id": f.repos[pull.repo].id, "full_name": pull.repo, "archived": pull.baseArchived}}})
			return
		case "GET " + pull.pullPath() + "/commits":
			if pull.commitStatus != 0 {
				w.WriteHeader(pull.commitStatus)
				return
			}
			if rulesPage(r) != 1 {
				githubtest.Unexpected(f.t, w, r)
				return
			}
			encodeFixture(f.t, w, []map[string]any{{
				"sha":    pull.sha(),
				"commit": map[string]string{"message": "Update the pull request"},
			}})
			return
		case "GET " + pull.eventsPath():
			f.serveEvents(w, r, n)
			return
		case "GET " + pull.commentsPath():
			since, err := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
			if err != nil {
				f.t.Errorf("decode comments since: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			comments := []rulesComment{}
			for _, comment := range f.comments[n] {
				if comment.CreatedAt.After(since) {
					comments = append(comments, comment)
				}
			}
			page := rulesPage(r)
			pages := 0
			if len(comments) > 0 {
				pages = 1
			}
			if page < 1 || page > pages+1 {
				githubtest.Unexpected(f.t, w, r)
				return
			}
			if page > pages {
				comments = []rulesComment{}
			}
			encodeFixture(f.t, w, comments)
			return
		case "POST " + pull.commentsPath():
			if f.loseUnstoredAnswer {
				f.loseUnstoredAnswer = false
				panic(http.ErrAbortHandler)
			}
			if f.commentRefusal != 0 {
				w.WriteHeader(f.commentRefusal)
				f.commentRefusal = 0
				return
			}
			var comment githubapp.IssueComment
			if err := json.Unmarshal(body, &comment); err != nil || comment.Body == "" {
				f.t.Errorf("invalid comment POST body %q: %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			comment.ID, comment.CreatedAt = int64(n)+900+1000*int64(len(f.comments[n])), time.Now().UTC().Truncate(time.Second)
			if !f.commentCreatedAt.IsZero() {
				comment.CreatedAt = f.commentCreatedAt
			}
			comment.HTMLURL = fmt.Sprintf("%s#issuecomment-%d", pull.url(), comment.ID)
			stored := appComment(comment)
			f.comments[n] = append(f.comments[n], stored)
			pull.updated = comment.CreatedAt
			f.pulls[n] = pull
			if f.loseCommentAnswer {
				f.loseCommentAnswer = false
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
			encodeFixture(f.t, w, stored)
			return
		case "PATCH " + pull.pullPath():
			if pull.refuseClose {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if f.patchRefusal != 0 {
				w.WriteHeader(f.patchRefusal)
				f.patchRefusal = 0
				return
			}
			f.appCloseEvent(n, pull.updated)
			if f.loseCloseAnswer {
				f.loseCloseAnswer = false
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			encodeFixture(f.t, w, map[string]string{"state": "closed"})
			return
		}
	}
	githubtest.Unexpected(f.t, w, r)
}

func (f *rulesGitHub) installation(id int64) map[string]any {
	permissions := map[string]string{"pull_requests": "write", "contents": "read", "actions": "read", "issues": "read"}
	if f.noWriteGrant || f.noWriteOn[id] {
		permissions["pull_requests"] = "read"
	}
	return map[string]any{"id": id, "permissions": permissions}
}

func rulesTokenName(base string, installation int64) string {
	if installation == 7 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, installation)
}

func (f *rulesGitHub) serveEvents(w http.ResponseWriter, r *http.Request, number int) {
	if f.eventRefusal != 0 {
		w.WriteHeader(f.eventRefusal)
		return
	}
	query := r.URL.Query()
	perPage, err := strconv.Atoi(query.Get("per_page"))
	if err != nil || perPage < 1 || perPage > 100 {
		f.t.Errorf("issue events per_page = %q, want 1–100", query.Get("per_page"))
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	page := rulesPage(r)
	events := f.events[number]
	pages := (len(events) + perPage - 1) / perPage
	if page < 1 || page > pages+1 {
		githubtest.Unexpected(f.t, w, r)
		return
	}
	last := max(1, pages)
	link := func(rel string, target int) string {
		return fmt.Sprintf(`<%s?per_page=%d&page=%d>; rel="%s"`, githubtest.URL(r, r.URL.Path), perPage, target, rel)
	}
	if page > last {
		w.Header().Set("Link", strings.Join([]string{link("prev", last), link("last", last), link("first", 1)}, ", "))
		encodeFixture(f.t, w, []rulesEvent{})
		return
	}
	var links []string
	if page < last {
		links = append(links, link("next", page+1), link("last", last))
	}
	if page > 1 {
		links = append(links, link("prev", page-1), link("first", 1))
	}
	if len(links) != 0 {
		w.Header().Set("Link", strings.Join(links, ", "))
	}
	if len(events) == 0 {
		events = []rulesEvent{}
	}
	encodeFixture(f.t, w, events[(page-1)*perPage:min(page*perPage, len(events))])
}

func rulesPage(r *http.Request) int {
	query := r.URL.Query()
	if !query.Has("page") {
		return 1
	}
	page, _ := strconv.Atoi(query.Get("page"))
	return page
}
