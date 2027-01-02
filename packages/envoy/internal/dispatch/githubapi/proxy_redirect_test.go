package githubapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	redirectedFrom   = "acme/old"
	redirectedTo     = "acme/new"
	redirectedCommit = "0123456789abcdef0123456789abcdef01234567"
	redirectedWork   = "the work of the new name"
)

type redirectSights struct{ from, to Sight }

var redirectMember = redirectSights{}

type redirectedRead struct {
	name, path    string
	from, to      string
	answer, empty string
	movedTo       string
}

func renamedReads() []redirectedRead {
	return []redirectedRead{
		{name: "a pull request", path: "pulls/7", from: "7", to: "7",
			answer: `{"number":7,"state":"open","title":"` + redirectedWork + `","html_url":"https://github.com/acme/new/pull/7"}`},
		{name: "an issue", path: "issues/7", from: "7", to: "7",
			answer: `{"number":7,"state":"open","title":"` + redirectedWork + `","html_url":"https://github.com/acme/new/issues/7"}`},
		{name: "a pull request on the issues path", path: "issues/7", from: "7", to: "7",
			answer: `{"number":7,"state":"open","title":"` + redirectedWork + `","html_url":"https://github.com/acme/new/pull/7","pull_request":{"html_url":"https://github.com/acme/new/pull/7"}}`},
		{name: "a commit's check runs", path: "commits/" + redirectedCommit + "/check-runs", from: redirectedCommit, to: redirectedCommit,
			empty: `{"total_count":0,"check_runs":[]}`,
			answer: `{"total_count":1,"check_runs":[{"id":1,"name":"` + redirectedWork + `","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":2},` +
				`"html_url":"https://github.com/acme/new/actions/runs/3/job/1"}]}`},
		{name: "a commit's workflow runs", path: "actions/runs?head_sha=" + redirectedCommit, from: redirectedCommit, to: redirectedCommit,
			empty: `{"total_count":0,"workflow_runs":[]}`,
			answer: `{"total_count":1,"workflow_runs":[{"id":3,"check_suite_id":2,"event":"push","path":"` + redirectedWork + `",` +
				`"repository":{"id":9,"full_name":"acme/new"}}]}`},
	}
}

func movedIssueRead() redirectedRead {
	return redirectedRead{name: "an issue moved to another repository", path: "issues/7", from: "7", to: "12", movedTo: "/repos/acme/new/issues/12",
		answer: `{"number":12,"state":"open","title":"` + redirectedWork + `","html_url":"https://github.com/acme/new/issues/12"}`}
}

type redirectingGitHub struct {
	read redirectedRead

	mu          sync.Mutex
	direct      bool
	naming      http.HandlerFunc
	answer      http.HandlerFunc
	notModified int
	hold        chan struct{}
}

func (g *redirectingGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	direct, naming, answer, hold := g.direct, g.naming, g.answer, g.hold
	g.mu.Unlock()
	asked := r.URL.RequestURI()
	renamed := g.read.movedTo == ""
	switch {
	case asked == "/repositories/9" || asked == "/repos/"+redirectedTo:
		if naming != nil {
			naming(w, r)
			return
		}
		answering(`{"id":9,"full_name":"`+redirectedTo+`","name":"new","private":true}`)(w, r)
	case asked == "/repos/"+redirectedFrom && !renamed:
		answering(`{"id":8,"full_name":"`+redirectedFrom+`","name":"old","private":true}`)(w, r)
	case !direct && strings.HasPrefix(asked, "/repos/"+redirectedFrom):
		target := "/repositories/9" + strings.TrimPrefix(asked, "/repos/"+redirectedFrom)
		if !renamed {
			target = g.read.movedTo
		}
		w.Header().Set("Location", githubtest.URL(r, target))
		w.WriteHeader(http.StatusMovedPermanently)
		fmt.Fprint(w, `{"message":"Moved Permanently"}`)
	default:
		if hold != nil {
			<-hold
		}
		answer(w, r)
	}
}

func (g *redirectingGitHub) taggedAnswer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("If-None-Match") == `"v1"` {
			g.mu.Lock()
			g.notModified++
			g.mu.Unlock()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		answering(body)(w, r)
	}
}

func (g *redirectingGitHub) set(change func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change()
}

func (g *redirectingGitHub) unchangedAnswers() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.notModified
}

type redirectRig struct {
	read   redirectedRead
	client *githubapp.Client
	fake   *fakeGitHub
	github *redirectingGitHub
	now    atomic.Pointer[time.Time]
	cache  *responseCache
}

func newRedirectRig(t *testing.T, read redirectedRead, answer http.HandlerFunc) *redirectRig {
	t.Helper()
	rig := &redirectRig{read: read, github: &redirectingGitHub{read: read, answer: answer}, cache: newResponseCache()}
	start := time.Now()
	rig.now.Store(&start)
	rig.cache.clock = func() time.Time { return *rig.now.Load() }
	rig.client, rig.fake = newProxyRig(t)
	rig.fake.installations[redirectedFrom] = 44
	rig.fake.read = rig.github.serve
	return rig
}

func (rig *redirectRig) after(d time.Duration) {
	next := rig.now.Load().Add(d)
	rig.now.Store(&next)
}

type redirectReader struct {
	read   redirectedRead
	sights func() redirectSights
}

func (r redirectReader) sightOf(repository, item string) (Sight, error) {
	switch {
	case strings.EqualFold(repository, redirectedTo) && item == r.read.to:
		return r.sights().to, nil
	case strings.EqualFold(repository, redirectedFrom) && item == r.read.from:
		return r.sights().from, nil
	}
	return HiddenRepository, nil
}

func (r redirectReader) Number(_ context.Context, repository string, number int) (Sight, error) {
	return r.sightOf(repository, strconv.Itoa(number))
}

func (r redirectReader) Commit(_ context.Context, repository, commit string) (Sight, error) {
	return r.sightOf(repository, commit)
}

func (redirectReader) Titled(context.Context, string, string) (Sight, error) { return Seen, nil }

func (rig *redirectRig) answerIn(ctx context.Context, sights func() redirectSights) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, Prefix+"repos/"+redirectedFrom+"/"+rig.read.path, nil).WithContext(ctx)
	proxyREST(response, request, rig.client, nil, redirectReader{read: rig.read, sights: sights}, rig.cache)
	return response
}

func (rig *redirectRig) answer(sights redirectSights) *httptest.ResponseRecorder {
	return rig.answerIn(context.Background(), func() redirectSights { return sights })
}

func requireSameProxyAnswer(t *testing.T, what string, got, want *httptest.ResponseRecorder) {
	t.Helper()
	if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
		t.Errorf("%s: answered %d %v %s, want %d %v %s", what, got.Code, got.Header(), got.Body.String(), want.Code, want.Header(), want.Body.String())
	}
}

func (rig *redirectRig) refusedByName(t *testing.T, named Sight) *httptest.ResponseRecorder {
	t.Helper()
	before := len(rig.fake.seen())
	refused := rig.answer(redirectSights{from: named})
	if reads := rig.fake.seen()[before:]; len(reads) != 0 {
		t.Fatalf("the refusal by name asked GitHub for %q", reads)
	}
	return refused
}

type hiddenRedirect struct {
	name      string
	to, named Sight
}

func (h hiddenRedirect) sights() redirectSights { return redirectSights{to: h.to} }

func hiddenRedirects(read redirectedRead) []hiddenRedirect {
	ofRepository := HiddenRepository
	if read.movedTo != "" {
		ofRepository = Hidden
	}
	return []hiddenRedirect{
		{"to a hidden repository", HiddenRepository, ofRepository},
		{"to a hidden item of a visible repository", Hidden, Hidden},
	}
}

type redirectedAnswer struct {
	name   string
	handle http.HandlerFunc
	timed  bool
}

func failing(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

func redirectedAnswers(read redirectedRead) []redirectedAnswer {
	answers := []redirectedAnswer{
		{name: "the item", handle: answering(read.answer)},
		{name: "a 404", handle: failing(http.StatusNotFound, `{"message":"Not Found","status":"404"}`)},
		{name: "a 500", handle: failing(http.StatusInternalServerError, `{"message":"Server Error"}`)},
		{name: "a body that is no JSON", handle: answering(`{`)},
		{name: "a rate limit", timed: true, handle: func(w http.ResponseWriter, _ *http.Request) { githubtest.WriteSecondaryLimit(w, "30") }},
	}
	if read.empty != "" {
		answers = append(answers, redirectedAnswer{name: "an empty list", handle: answering(read.empty)})
	}
	return answers
}

// GitHub sends a read under a repository's old name, or of an issue that moved, on to another address, and Dispatch need not
// know of the two. The reader is judged by the address that answered, and gets what a read refused before GitHub gets.
func TestProxyHoldsARedirectedReadToTheRepositoryThatAnswersIt(t *testing.T) {
	t.Parallel()
	for _, read := range append(renamedReads(), movedIssueRead()) {
		for _, upstream := range redirectedAnswers(read) {
			t.Run(read.name+"/"+upstream.name, func(t *testing.T) {
				t.Parallel()
				for _, hidden := range hiddenRedirects(read) {
					rig := newRedirectRig(t, read, upstream.handle)
					missing := rig.refusedByName(t, hidden.named)
					requireSameProxyAnswer(t, hidden.name, rig.answer(hidden.sights()), missing)
				}

				redirected, direct := newRedirectRig(t, read, upstream.handle), newRedirectRig(t, read, upstream.handle)
				direct.github.direct = true
				got, want := redirected.answer(redirectMember), direct.answer(redirectMember)
				if reads := strings.Join(direct.fake.seen(), "\n"); strings.Contains(reads, "/repositories/") {
					t.Errorf("a read that GitHub did not redirect asked it for the name of a repository:\n%s", reads)
				}
				if upstream.timed {
					if got.Code != want.Code {
						t.Errorf("a reader of the new name got %d %s, want %d", got.Code, got.Body.String(), want.Code)
					}
					return
				}
				requireSameProxyAnswer(t, "to a reader of the new name", got, want)
			})
		}
	}
}

func TestProxyJudgesEachReaderOfAKeptRedirectedAnswer(t *testing.T) {
	t.Parallel()
	for _, read := range append(renamedReads(), movedIssueRead()) {
		for _, hidden := range hiddenRedirects(read) {
			t.Run(read.name+"/"+hidden.name, func(t *testing.T) {
				t.Parallel()
				rig := newRedirectRig(t, read, nil)
				rig.github.answer = rig.github.taggedAnswer(read.answer)
				missing := rig.refusedByName(t, hidden.named)
				outside := func(when string) {
					t.Helper()
					requireSameProxyAnswer(t, when, rig.answer(hidden.sights()), missing)
				}
				member := func(when string) {
					t.Helper()
					if got := rig.answer(redirectMember); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), redirectedWork) {
						t.Errorf("%s: a reader of the new name got %d %s, want GitHub's answer", when, got.Code, got.Body.String())
					}
				}

				outside("before any other reader")
				member("after a refused read")
				outside("while another reader's answer is fresh")

				rig.after(proxyFreshWindow + time.Second)
				unchanged := rig.github.unchangedAnswers()
				outside("as GitHub says that nothing changed")
				if rig.github.unchangedAnswers() == unchanged {
					t.Fatal("the read after the fresh window was not conditional, so it proves nothing about a 304")
				}
				member("after a 304 to a refused reader")

				rig.after(proxyFreshWindow + time.Second)
				rig.github.set(func() {
					rig.github.answer = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
				})
				member("from the kept answer while GitHub fails")
				outside("while GitHub fails and an answer is kept")
			})
		}
	}
}

func TestProxyJudgesEachReaderWhoWaitsForOneRedirectedRead(t *testing.T) {
	t.Parallel()
	for _, read := range append(renamedReads(), movedIssueRead()) {
		for _, hidden := range hiddenRedirects(read) {
			t.Run(read.name+"/"+hidden.name, func(t *testing.T) {
				t.Parallel()
				rig := newRedirectRig(t, read, answering(read.answer))
				missing := rig.refusedByName(t, hidden.named)
				hold := make(chan struct{})
				rig.github.hold = hold
				release := sync.OnceFunc(func() { close(hold) })
				defer release()

				var left atomic.Bool
				readers := []struct {
					name   string
					sights func() redirectSights
					served bool
				}{
					{"the reader of the new name", func() redirectSights { return redirectMember }, true},
					{"the reader from whom it is hidden", func() redirectSights { return hidden.sights() }, false},
					{"the reader who loses it while they wait", func() redirectSights {
						if left.Load() {
							return hidden.sights()
						}
						return redirectMember
					}, false},
				}
				if _, err := rig.client.RepositoryToken(context.Background(), "acme", "old"); err != nil {
					t.Fatal(err)
				}
				answers := make([]chan *httptest.ResponseRecorder, len(readers))
				for index, reader := range readers {
					answers[index] = make(chan *httptest.ResponseRecorder, 1)
					joined := make(chan struct{})
					waiting := testwait.WaitedOn(context.Background(), func() { close(joined) })
					go func() { answers[index] <- rig.answerIn(waiting, reader.sights) }()
					testwait.Receive(t, reader.name+" to wait for the shared read", joined)
				}
				left.Store(true)
				release()
				for index, reader := range readers {
					got := testwait.Receive(t, reader.name+" to be answered", answers[index])
					if !reader.served {
						requireSameProxyAnswer(t, reader.name, got, missing)
					} else if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), redirectedWork) {
						t.Errorf("%s got %d %s, want GitHub's answer", reader.name, got.Code, got.Body.String())
					}
				}
			})
		}
	}
}

// Where GitHub fails to name the repository that answered, a reader from whom it is hidden and one who sees it get that failure,
// with nothing of what was answered. The next read asks for the name again and is judged by it.
func TestProxyAnswersTheFailureToNameTheRepositoryThatAnswered(t *testing.T) {
	t.Parallel()
	limited := func(w http.ResponseWriter, _ *http.Request) { githubtest.WriteSecondaryLimit(w, "30") }
	for _, read := range renamedReads() {
		for _, failure := range []struct {
			name   string
			naming http.HandlerFunc
			code   string
			again  bool
		}{
			{"a 502", failing(http.StatusBadGateway, `{"message":"Server Error"}`), "GITHUB_UPSTREAM", true},
			{"an answer cut short", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "GITHUB_UPSTREAM", true},
			{"a rate limit", limited, "GITHUB_RATE_LIMITED", false},
		} {
			t.Run(read.name+"/"+failure.name, func(t *testing.T) {
				t.Parallel()
				hidden := hiddenRedirects(read)[0]
				var failed []*httptest.ResponseRecorder
				for _, sights := range []redirectSights{hidden.sights(), redirectMember} {
					rig := newRedirectRig(t, read, answering(read.answer))
					missing := rig.refusedByName(t, hidden.named)
					rig.github.naming = failure.naming
					got := rig.answer(sights)
					if code := errorCode(t, got); code != failure.code || strings.Contains(got.Body.String(), "repositories/9") {
						t.Errorf("as GitHub fails to name the repository: answered %d %s, want %s without the repository's number", got.Code, got.Body.String(), failure.code)
					}
					failed = append(failed, got)
					if !failure.again {
						continue
					}
					rig.github.set(func() { rig.github.naming = nil })
					if next := rig.answer(sights); sights != redirectMember {
						requireSameProxyAnswer(t, "after the name is there", next, missing)
					} else if next.Code != http.StatusOK || !strings.Contains(next.Body.String(), redirectedWork) {
						t.Errorf("after the name is there, a reader of it got %d %s, want GitHub's answer", next.Code, next.Body.String())
					}
				}
				if failure.again {
					requireSameProxyAnswer(t, "to a reader of the new name", failed[1], failed[0])
				}
			})
		}
	}
}

// The read of the name can take as long as the read before it, and the request waits for both.
func TestProxyGivesTheReadOfARepositorysNameATimeOfItsOwn(t *testing.T) {
	t.Parallel()
	read := renamedReads()[0]
	fake := clocktest.New(time.Now())
	slowly := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			fake.Advance(proxySharedReadTimeout - time.Second)
			answering(body)(w, r)
		}
	}
	rig := newRedirectRig(t, read, slowly(read.answer))
	rig.github.naming = slowly(`{"id":9,"full_name":"` + redirectedTo + `"}`)
	response := httptest.NewRecorder()
	httpanswer.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyREST(w, r, rig.client, nil, redirectReader{read: read, sights: func() redirectSights { return redirectMember }}, rig.cache)
	}), httpanswer.Options{Clock: fake}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, Prefix+"repos/"+redirectedFrom+"/"+read.path, nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), redirectedWork) {
		t.Errorf("a read and a name that each nearly took the time of one read answered %d %s, want GitHub's answer", response.Code, response.Body.String())
	}
}

// A redirect that ends at an ID whose name GitHub does not give can end at a hidden repository, so it is not relayed.
//
//nolint:paralleltest // it swaps the default logger (captureProxyLog, logtest.SetDefault).
func TestProxyRelaysAndLogsNothingOfARepositoryItCannotName(t *testing.T) {
	for _, read := range append(renamedReads(), movedIssueRead()) {
		for _, upstream := range redirectedAnswers(read) {
			for _, unnamed := range []bool{true, false} {
				logged := captureProxyLog(t)
				rig := newRedirectRig(t, read, upstream.handle)
				if unnamed {
					rig.github.naming = failing(http.StatusNotFound, `{"message":"Not Found"}`)
				}
				redirect := hiddenRedirects(read)[0]
				missing := rig.refusedByName(t, redirect.named)
				got := rig.answer(redirect.sights())
				if unnamed {
					requireSameProxyAnswer(t, read.name+" with "+upstream.name+" from a repository without a name", got, missing)
				}
				if lines := logged.String(); strings.Contains(lines, redirectedTo) {
					t.Errorf("%s with %s: the log names the hidden repository: %s", read.name, upstream.name, lines)
				}
			}
		}
	}
}
