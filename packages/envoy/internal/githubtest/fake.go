package githubtest

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"
)

// Fake is GitHub's API as Dispatch's browser harness stands it up: an http.Handler serving the
// reads Dispatch's GitHub clients make of the App (githubapp, delivery, githubapi) - the
// installation lookup and token mint, the App's installations and an installation's
// repositories, the merged-pull-request search, the workflow runs, a pull request, a commit's
// check runs and pull requests, the compare, the exact branch read, the commits read, and the
// architecture directory's tree and blobs - which answer for no repository until a test seeds
// one through PUT /__fixture/repos, and /healthz, the harness's readiness probe.
//
// It replaces packages/dispatch/e2e/fake-github.ts and keeps that fake's routes, its control
// paths and JSON bodies, so e2e/fake-github-helpers.ts and the shell drivers send what they sent,
// with one change: a check-runs read is held open by a fault a row arms ({"hold": true}) until a
// reseed or Close releases it, not for a fixed time, and hold_ms is gone (plan.md, decision 12).
// The control body is decoded with unknown members refused, and a body that does not decode
// answers 400 naming the member, so a helper that drifts from this fake fails at once.
//
// Each answer is GitHub's shape as Dispatch's readers read it, and where fake-github.ts answered
// otherwise than GitHub the fake takes GitHub's answer: app_id in the installation answers,
// total_count in an installation's repositories and a null endCursor in the empty search.
// TestDispatchsGitHubClientReadsEachAnswerOfTheFake (contract_test.go) holds each answer to
// Dispatch's own readers, and TestTheFakeAnswersEachRouteInGitHubsShape (fake_test.go) to GitHub's
// answers captured under testdata/captured. Every answer the fake writes is declared in
// fakeAnswers (answers.go), each with the id of its row of testdata/answer-inventory.tsv.
//
// It verifies no caller: GitHub's App routes take a JWT the App signs, and this fake reads none;
// only GET /repos/{owner}/{repo} asks for one of the installation tokens it mints, as
// fake-github.ts asked.
type Fake struct {
	now func() time.Time

	mu     sync.Mutex
	state  fakeState
	closed bool
}

// FakeConfig is what NewFake builds a fake from. Its zero value is a fake on the wall clock.
type FakeConfig struct {
	// Now is the fake's clock, which a minted installation token expires an hour after. Nil is
	// time.Now.
	Now func() time.Time
}

// fakeState is every piece of fixture state the fake holds; PUT /__fixture/repos replaces it
// whole.
type fakeState struct {
	// repos is every seeded repository, in the order a JavaScript object of the seed held them.
	repos []seededRepo
	// checkRunReads counts the check-runs reads since the last seed, by "owner/repo" as the read's
	// path names it and then by commit.
	checkRunReads map[string]map[string]int
	// holds is every check-runs read held open now, oldest first.
	holds []*hold
}

// NewFake builds a fake GitHub that holds no repository: every repository read answers 404, the
// App is installed nowhere, and the search finds nothing.
func NewFake(cfg FakeConfig) *Fake {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Fake{now: now, state: fakeState{checkRunReads: map[string]map[string]int{}}}
}

// Close releases every check-runs read the fake holds open, so each answers what it would have
// answered. A read that arrives after Close is not held. The fake starts no goroutine, so that is
// all it releases; every Close after the first does nothing.
func (f *Fake) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	f.closed = true
	f.release(func(*hold) bool { return true })
}

// request is one request as the fake's handlers read it: the request itself, its path as the
// client sent it, percent-encoding kept (as fake-github.ts read url.pathname), and its whole body.
type request struct {
	*http.Request
	path string
	body []byte
}

// written is one answer, encoded: under the fake's lock, so no later request changes what it
// holds.
type written struct {
	status      int
	contentType string
	body        []byte
}

// contentTypeJSON is the Content-Type of every JSON answer, GitHub's own.
const contentTypeJSON = "application/json; charset=utf-8"

// jsonAnswer is status with body's JSON. Every body is one of the fake's own types, each of which
// marshals.
func jsonAnswer(status int, body any) written {
	encoded, _ := json.Marshal(body)
	return written{status: status, contentType: contentTypeJSON, body: encoded}
}

// ServeHTTP answers one request, matching its method and its path as fake-github.ts did: the
// fixture routes, then GitHub's routes, then /healthz for any method, and a plain-text 404 for
// everything else. A check-runs read its commit's fault holds (FakeCheckRunFault.Hold) waits
// with the fake's lock given back until its release, and writes nothing if its caller goes away
// first.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A body cut short is answered as what arrived of it: a seed that does not decode is refused,
	// and GitHub's routes read no body.
	body, _ := io.ReadAll(r.Body)
	answer, held := f.answer(request{Request: r, path: r.URL.EscapedPath(), body: body})
	if held != nil {
		select {
		case <-held.released:
		case <-r.Context().Done():
			f.mu.Lock()
			f.release(func(other *hold) bool { return other == held })
			f.mu.Unlock()
			return
		}
	}
	w.Header().Set("Content-Type", answer.contentType)
	w.WriteHeader(answer.status)
	// An error here is the connection's, which leaves nobody to answer.
	_, _ = w.Write(answer.body)
}

// answer is r's answer, encoded under the fake's lock, and the hold that holds it, nil for an
// answer written at once.
func (f *Fake) answer(r request) (written, *hold) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if answer, ok := f.fixture(r); ok {
		return answer, nil
	}
	if answer, held, ok := f.product(r); ok {
		return answer, held
	}
	if r.path == "/healthz" {
		return jsonAnswer(http.StatusOK, okBody{OK: true}), nil
	}
	return written{status: http.StatusNotFound, contentType: "text/plain;charset=utf-8", body: []byte("not found")}, nil
}
