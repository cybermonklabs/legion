package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RequestLine is one request the stand-in answered: when (its clock), the request, its User-Agent,
// what it read (Kind: check_run, check_suite, suite_runs, workflow_run, attempt, statuses, token,
// installation, app or unplanned; the object's id, attempt and page), and the status it answered.
type RequestLine struct {
	At        time.Time `json:"at"`
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	Query     string    `json:"query,omitempty"`
	UserAgent string    `json:"user_agent"`
	Kind      string    `json:"kind"`
	Repo      string    `json:"repo,omitempty"`
	ID        int64     `json:"id,omitempty"`
	Attempt   int       `json:"attempt,omitempty"`
	Page      int       `json:"page,omitempty"`
	Status    int       `json:"status"`
}

// The Kinds of RequestLine that read a CI object: the repair's reads.
const (
	ReadCheckRun  = "check_run"
	ReadSuite     = "check_suite"
	ReadSuiteRuns = "suite_runs"
	ReadRun       = "workflow_run"
	ReadAttempt   = "attempt"
	ReadStatus    = "status"
)

// StandIn is the run's GitHub: it answers the repair's reads (a check run, a suite, a workflow run
// and one attempt of it, a suite's newest-attempt runs listed with filter=latest, and a status
// context's GraphQL read, Commit.status.context(name:)) from the world's true state at the moment of the read, never from what was
// delivered, so it knows what each read finds whatever the run withheld. It answers the App's own
// endpoints (its installation, a token mint) only to a JWT the App's key signed, a repository read
// only with a token it minted, and every other path 404, which it logs as unplanned. Each answer
// carries the core rate headers of a 15,000-an-hour installation.
type StandIn struct {
	key *rsa.PublicKey
	now func() time.Time

	mu     sync.Mutex
	world  *World
	tokens map[string]bool
	log    []RequestLine
	sink   func(RequestLine)
	hour   time.Time
	spent  int
}

// NewStandIn is the stand-in over w, which accepts JWTs signed by the private half of key and reads
// the time from now.
func NewStandIn(w *World, key *rsa.PublicKey, now func() time.Time) *StandIn {
	return &StandIn{world: w, key: key, now: now, tokens: map[string]bool{}}
}

// SetWorld makes w the truth the stand-in answers from: the run's world once it is generated, in
// place of the empty one it answers the App's endpoints from before.
func (s *StandIn) SetWorld(w *World) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.world = w
}

func (s *StandIn) currentWorld() *World {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.world
}

// Sink hands each request line to sink as well as keeping it.
func (s *StandIn) Sink(sink func(RequestLine)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sink = sink
}

// Requests are the lines of the requests the stand-in answered, in order.
func (s *StandIn) Requests() []RequestLine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

func (s *StandIn) keep(line RequestLine) {
	s.mu.Lock()
	s.log = append(s.log, line)
	sink := s.sink
	s.mu.Unlock()
	if sink != nil {
		sink(line)
	}
}

// rateHeaders sets the core rate headers: a limit of 15,000, less the requests of the real clock's
// hour, resetting at its end.
func (s *StandIn) rateHeaders(h http.Header) {
	s.mu.Lock()
	hour := time.Now().UTC().Truncate(time.Hour)
	if !hour.Equal(s.hour) {
		s.hour, s.spent = hour, 0
	}
	s.spent++
	remaining := max(0, 15000-s.spent)
	s.mu.Unlock()
	h.Set("X-RateLimit-Limit", "15000")
	h.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	h.Set("X-RateLimit-Used", strconv.Itoa(15000-remaining))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(hour.Add(time.Hour).Unix(), 10))
	h.Set("X-RateLimit-Resource", "core")
}

// ServeHTTP answers one request and logs it.
func (s *StandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	at := s.now().UTC()
	line := RequestLine{At: at, Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, UserAgent: r.UserAgent(), Kind: "unplanned"}
	_, _ = io.Copy(io.Discard, r.Body)
	s.rateHeaders(w.Header())
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	status, body := s.answer(r, at, &line)
	line.Status = status
	s.keep(line)
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

var notFound = map[string]any{"message": "Not Found", "documentation_url": "https://docs.github.com/rest"}

// answer is the status and body of r at at, and fills line's reading.
func (s *StandIn) answer(r *http.Request, at time.Time, line *RequestLine) (int, any) {
	world := s.currentWorld()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	auth = strings.TrimPrefix(auth, "token ")
	installation := map[string]any{"id": InstallationID, "app_id": AppID, "app_slug": "ci-repair-sim",
		"account": map[string]any{"login": world.Config.Owner, "id": 9001}, "target_type": "Organization",
		"permissions": map[string]any{"actions": "read", "checks": "read", "statuses": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}}
	switch {
	case parts[0] == "app" || len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		if !s.verifyJWT(auth) {
			line.Kind = "app"
			return http.StatusUnauthorized, map[string]any{"message": "A JSON web token could not be decoded"}
		}
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			line.Kind = "app"
			return http.StatusOK, map[string]any{"id": AppID, "slug": "ci-repair-sim", "name": "ci-repair-sim"}
		case len(parts) == 2 && parts[1] == "installations":
			line.Kind = "installation"
			return http.StatusOK, []any{installation}
		case len(parts) == 3 && parts[1] == "installations" && parts[2] == strconv.Itoa(InstallationID):
			line.Kind = "installation"
			return http.StatusOK, installation
		case len(parts) == 4 && parts[1] == "installations" && parts[3] == "access_tokens" && r.Method == http.MethodPost:
			line.Kind = "token"
			if parts[2] != strconv.Itoa(InstallationID) {
				return http.StatusNotFound, notFound
			}
			token := mint()
			s.mu.Lock()
			s.tokens[token] = true
			s.mu.Unlock()
			return http.StatusCreated, map[string]any{"token": token, "expires_at": stamp(time.Now().Add(time.Hour)),
				"permissions": installation["permissions"], "repository_selection": "all"}
		case len(parts) == 2 && parts[1] == "hook":
			return http.StatusNotFound, notFound
		case len(parts) == 3 && parts[1] == "hook" && parts[2] == "deliveries":
			line.Kind = "app"
			return http.StatusOK, []any{}
		case parts[0] == "repos":
			line.Kind = "installation"
			line.Repo = parts[1] + "/" + parts[2]
			if world.RepoID(line.Repo) == 0 {
				return http.StatusNotFound, notFound
			}
			return http.StatusOK, installation
		}
		return http.StatusNotFound, notFound
	}
	s.mu.Lock()
	minted := s.tokens[auth]
	s.mu.Unlock()
	if !minted {
		return http.StatusUnauthorized, map[string]any{"message": "Bad credentials"}
	}
	switch {
	case len(parts) == 1 && parts[0] == "rate_limit":
		return http.StatusOK, map[string]any{"resources": map[string]any{
			"core":    map[string]any{"limit": 15000, "remaining": 14000, "used": 1000, "reset": time.Now().Add(time.Hour).Unix()},
			"graphql": map[string]any{"limit": 12500, "remaining": 12500, "used": 0, "reset": time.Now().Add(time.Hour).Unix()},
		}}
	case len(parts) == 2 && parts[0] == "installation" && parts[1] == "repositories":
		var repos []any
		for repo, id := range world.Repos() {
			_, name := splitRepo(repo)
			repos = append(repos, map[string]any{"id": id, "name": name, "full_name": repo})
		}
		return http.StatusOK, map[string]any{"total_count": len(repos), "repositories": repos}
	case len(parts) == 1 && parts[0] == "graphql" && r.Method == http.MethodPost:
		// The repair's one GraphQL read is a status context's (cievents' readStatusContext). The
		// world sends no status, so no commit holds the context.
		line.Kind = ReadStatus
		return http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{"status": nil}}}}
	case len(parts) < 5 || parts[0] != "repos":
		return http.StatusNotFound, notFound
	}
	line.Repo = parts[1] + "/" + parts[2]
	if world.RepoID(line.Repo) == 0 {
		return http.StatusNotFound, notFound
	}
	bodies, err := BodiesOf(world)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"message": err.Error()}
	}
	rest := parts[3:]
	id, idErr := strconv.ParseInt(rest[len(rest)-1], 10, 64)
	switch {
	case len(rest) == 2 && rest[0] == "check-runs" && idErr == nil:
		line.Kind, line.ID = ReadCheckRun, id
		c := world.Check(id)
		if c == nil || c.Attempt.Run.Head.Repo != line.Repo || at.Before(c.Created) {
			return http.StatusNotFound, notFound
		}
		return http.StatusOK, bodies.CheckRun(c, at)
	case len(rest) == 2 && rest[0] == "check-suites" && idErr == nil:
		line.Kind, line.ID = ReadSuite, id
		suite := world.SuiteByID(id)
		if suite == nil || suite.Run.Head.Repo != line.Repo {
			return http.StatusNotFound, notFound
		}
		o := bodies.Suite(suite, at)
		if o == nil {
			return http.StatusNotFound, notFound
		}
		o["repository"] = bodies.repository(line.Repo)
		return http.StatusOK, o
	case len(rest) == 3 && rest[0] == "check-suites" && rest[2] == "check-runs":
		suiteID, err := strconv.ParseInt(rest[1], 10, 64)
		line.Kind, line.ID = ReadSuiteRuns, suiteID
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		page = max(page, 1)
		perPage, _ := strconv.Atoi(q.Get("per_page"))
		if perPage <= 0 || perPage > 100 {
			perPage = 30
		}
		line.Page = page
		suite := world.SuiteByID(suiteID)
		if err != nil || suite == nil || suite.Run.Head.Repo != line.Repo || q.Get("filter") != "latest" {
			return http.StatusNotFound, notFound
		}
		state := world.SuiteAt(suite, at)
		if state.Attempt == nil {
			return http.StatusNotFound, notFound
		}
		line.Attempt = state.Attempt.N
		var created []*CheckRun
		for _, c := range state.Attempt.Jobs {
			if !c.Created.After(at) {
				created = append(created, c)
			}
		}
		slices.SortFunc(created, func(a, b *CheckRun) int { return int(a.ID - b.ID) })
		runs := []any{}
		for i := (page - 1) * perPage; i < len(created) && i < page*perPage; i++ {
			runs = append(runs, bodies.CheckRun(created[i], at))
		}
		return http.StatusOK, map[string]any{"total_count": len(created), "check_runs": runs}
	case len(rest) == 3 && rest[0] == "actions" && rest[1] == "runs" && idErr == nil:
		line.Kind, line.ID = ReadRun, id
		run := world.Run(id)
		if run == nil || run.Head.Repo != line.Repo {
			return http.StatusNotFound, notFound
		}
		a := run.AttemptAt(at)
		if a == nil {
			return http.StatusNotFound, notFound
		}
		line.Attempt = a.N
		return http.StatusOK, bodies.WorkflowRun(a, at)
	case len(rest) == 5 && rest[0] == "actions" && rest[1] == "runs" && rest[3] == "attempts" && idErr == nil:
		runID, err := strconv.ParseInt(rest[2], 10, 64)
		line.Kind, line.ID, line.Attempt = ReadAttempt, runID, int(id)
		run := world.Run(runID)
		if err != nil || run == nil || run.Head.Repo != line.Repo || id < 1 || int(id) > len(run.Attempts) || at.Before(run.Attempts[id-1].Start) {
			return http.StatusNotFound, notFound
		}
		return http.StatusOK, bodies.WorkflowRun(run.Attempts[id-1], at)
	}
	return http.StatusNotFound, notFound
}

// verifyJWT says whether token is an RS256 JWT that the App's key signed.
func (s *StandIn) verifyJWT(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || s.key == nil {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return rsa.VerifyPKCS1v15(s.key, crypto.SHA256, digest[:], signature) == nil
}

// mint is a new installation token.
func mint() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return "ghs_" + hex.EncodeToString(b)
}
