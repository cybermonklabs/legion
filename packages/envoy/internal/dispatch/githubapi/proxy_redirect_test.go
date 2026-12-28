package githubapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	redirectedFrom   = "acme/old"
	redirectedTo     = "acme/new"
	redirectedCommit = "0123456789abcdef0123456789abcdef01234567"
	redirectedWork   = "the work of the new name"
)

// redirectRights are what a reader sees of the name they ask for, and of the repository and item GitHub answers from.
type redirectRights struct {
	from, to         refs.RepositoryUse
	fromItem, toItem api.RepositoryItemUse
}

var (
	visibleRepository = refs.RepositoryUse{Used: true, Readable: true}
	hiddenRepository  = refs.RepositoryUse{Used: true}
	redirectMember    = redirectRights{to: visibleRepository}
)

type redirectedRead struct {
	name, path    string
	from, to      api.RepositoryItem
	answer, empty string
	pull          bool
	// movedTo is where GitHub redirects an issue that was transferred, "" where the repository was renamed.
	movedTo string
}

func numberedItem(number string) api.RepositoryItem {
	return api.RepositoryItem{Kind: api.RepositoryItemNumber, ID: number}
}

func renamedReads() []redirectedRead {
	seventh, commit := numberedItem("7"), api.RepositoryItem{Kind: api.RepositoryItemCommit, ID: redirectedCommit}
	return []redirectedRead{
		{name: "a pull request", path: "pulls/7", from: seventh, to: seventh, pull: true,
			answer: `{"number":7,"state":"open","title":"` + redirectedWork + `","html_url":"https://github.com/acme/new/pull/7"}`},
		{name: "an issue", path: "issues/7", from: seventh, to: seventh,
			answer: `{"number":7,"state":"open","title":"` + redirectedWork + `","html_url":"https://github.com/acme/new/issues/7"}`},
		{name: "a pull request on the issues path", path: "issues/7", from: seventh, to: seventh, pull: true,
			answer: `{"number":7,"state":"open","title":"` + redirectedWork + `","html_url":"https://github.com/acme/new/pull/7","pull_request":{"html_url":"https://github.com/acme/new/pull/7"}}`},
		{name: "a commit's check runs", path: "commits/" + redirectedCommit + "/check-runs", from: commit, to: commit,
			empty: `{"total_count":0,"check_runs":[]}`,
			answer: `{"total_count":1,"check_runs":[{"id":1,"name":"` + redirectedWork + `","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":2},` +
				`"html_url":"https://github.com/acme/new/actions/runs/3/job/1"}]}`},
		{name: "a commit's workflow runs", path: "actions/runs?head_sha=" + redirectedCommit, from: commit, to: commit,
			empty: `{"total_count":0,"workflow_runs":[]}`,
			answer: `{"total_count":1,"workflow_runs":[{"id":3,"check_suite_id":2,"event":"push","path":"` + redirectedWork + `",` +
				`"repository":{"id":9,"full_name":"acme/new"}}]}`},
	}
}

func movedIssueRead() redirectedRead {
	return redirectedRead{name: "an issue moved to another repository", path: "issues/7", from: numberedItem("7"), to: numberedItem("12"), movedTo: "/repos/acme/new/issues/12",
		answer: `{"number":12,"state":"open","title":"` + redirectedWork + `","html_url":"https://github.com/acme/new/issues/12"}`}
}

// redirectingGitHub answers as GitHub does after acme/old became acme/new, or after one of its issues moved there. A
// renamed repository is redirected to by its ID, and only a read of that ID gives the name for certain, since an empty
// list, a refusal and a failure name no repository. A moved issue is redirected to under the new repository's name.
type redirectingGitHub struct {
	read redirectedRead

	mu          sync.Mutex
	direct      bool
	unnamed     bool
	answer      http.HandlerFunc
	notModified int
	hold        chan struct{}
}

func (g *redirectingGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	direct, unnamed, answer, hold := g.direct, g.unnamed, g.answer, g.hold
	g.mu.Unlock()
	asked := r.URL.RequestURI()
	renamed := g.read.movedTo == ""
	switch {
	case asked == "/repositories/9" || asked == "/repos/"+redirectedTo:
		if unnamed {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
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

// taggedAnswer answers a conditional read of the same body with a 304, which names no repository either.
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

func (rig *redirectRig) answerIn(ctx context.Context, rights func() redirectRights) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, Prefix+"repos/"+redirectedFrom+"/"+rig.read.path, nil).WithContext(ctx)
	proxyREST(response, request, rig.client, nil,
		func(_ context.Context, name string) (refs.RepositoryUse, error) {
			if strings.EqualFold(name, redirectedTo) {
				return rights().to, nil
			}
			return rights().from, nil
		},
		func(_ context.Context, name string, item api.RepositoryItem) (api.RepositoryItemUse, error) {
			switch {
			case strings.EqualFold(name, redirectedTo) && item == rig.read.to:
				return rights().toItem, nil
			case strings.EqualFold(name, redirectedFrom) && item == rig.read.from:
				return rights().fromItem, nil
			}
			return api.RepositoryItemUse{}, nil
		}, rig.cache)
	return response
}

func (rig *redirectRig) answer(rights redirectRights) *httptest.ResponseRecorder {
	return rig.answerIn(context.Background(), func() redirectRights { return rights })
}

func requireSameProxyAnswer(t *testing.T, what string, got, want *httptest.ResponseRecorder) {
	t.Helper()
	if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
		t.Errorf("%s: answered %d %v %s, want %d %v %s", what, got.Code, got.Header(), got.Body.String(), want.Code, want.Header(), want.Body.String())
	}
}

// refusedByName is the answer to a repository, or to an item of it, that is hidden under the very name that is asked for.
func (rig *redirectRig) refusedByName(t *testing.T, rights redirectRights) *httptest.ResponseRecorder {
	t.Helper()
	before := len(rig.fake.seen())
	refused := rig.answer(rights)
	if reads := rig.fake.seen()[before:]; len(reads) != 0 {
		t.Fatalf("the refusal by name asked GitHub for %q", reads)
	}
	return refused
}

type hiddenRedirect struct {
	name          string
	rights, named redirectRights
}

func hiddenRedirects(read redirectedRead) []hiddenRedirect {
	missingRepository := redirectRights{from: hiddenRepository}
	missingItem := redirectRights{fromItem: api.RepositoryItemUse{Hidden: true}}
	if read.movedTo != "" {
		return []hiddenRedirect{
			{"to a hidden repository", redirectRights{from: visibleRepository, to: hiddenRepository}, missingItem},
			{"to a hidden item", redirectRights{from: visibleRepository, to: visibleRepository, toItem: api.RepositoryItemUse{Hidden: true}}, missingItem},
		}
	}
	redirects := []hiddenRedirect{
		{"to a hidden repository", redirectRights{to: hiddenRepository}, missingRepository},
		{"to a hidden repository whose old name a visible project gives", redirectRights{from: visibleRepository, to: hiddenRepository}, missingRepository},
		{"to a hidden item of a visible repository", redirectRights{to: visibleRepository, toItem: api.RepositoryItemUse{Hidden: true}}, missingItem},
	}
	if read.pull {
		redirects = append(redirects, hiddenRedirect{"to a pull request whose words are unread",
			redirectRights{to: visibleRepository, toItem: api.RepositoryItemUse{UnobservedKind: true}}, missingItem})
	}
	return redirects
}

type redirectedAnswer struct {
	name   string
	handle http.HandlerFunc
	// timed says that the answer counts down, so two of them can differ by a second.
	timed bool
}

func redirectedAnswers(read redirectedRead) []redirectedAnswer {
	failing := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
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

// GitHub follows a repository's old name to the repository it became, where Dispatch stores nothing under the old name.
// So a proxy that asks who may read the old name alone relays what the new one hides.
func TestProxyHoldsARedirectedReadToTheRepositoryThatAnswersIt(t *testing.T) {
	t.Parallel()
	for _, read := range append(renamedReads(), movedIssueRead()) {
		for _, upstream := range redirectedAnswers(read) {
			t.Run(read.name+"/"+upstream.name, func(t *testing.T) {
				t.Parallel()
				for _, hidden := range hiddenRedirects(read) {
					rig := newRedirectRig(t, read, upstream.handle)
					missing := rig.refusedByName(t, hidden.named)
					requireSameProxyAnswer(t, hidden.name, rig.answer(hidden.rights), missing)
				}

				redirected, direct := newRedirectRig(t, read, upstream.handle), newRedirectRig(t, read, upstream.handle)
				direct.github.direct = true
				got, want := redirected.answer(redirectMember), direct.answer(redirectMember)
				if reads := direct.fake.seen(); len(reads) != 1 {
					t.Errorf("a read that GitHub did not redirect asked it for %q, want one read", reads)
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
					requireSameProxyAnswer(t, when, rig.answer(hidden.rights), missing)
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
					rights func() redirectRights
					served bool
				}{
					{"the reader of the new name", func() redirectRights { return redirectMember }, true},
					{"the reader from whom it is hidden", func() redirectRights { return hidden.rights }, false},
					{"the reader who loses it while they wait", func() redirectRights {
						if left.Load() {
							return hidden.rights
						}
						return redirectRights{from: hidden.rights.from, to: visibleRepository}
					}, false},
				}
				answers := make([]chan *httptest.ResponseRecorder, len(readers))
				for index, reader := range readers {
					answers[index] = make(chan *httptest.ResponseRecorder, 1)
					waiting := &joinedCacheContext{Context: context.Background(), joined: make(chan struct{})}
					go func() { answers[index] <- rig.answerIn(waiting, reader.rights) }()
					testwait.Receive(t, reader.name+" to wait for the shared read", waiting.joined)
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

// A redirect that ends at an ID whose name GitHub does not give can end at a hidden repository, so it is not relayed.
//
//nolint:paralleltest // it swaps the default logger (captureProxyLog, logtest.SetDefault).
func TestProxyRelaysAndLogsNothingOfARepositoryItCannotName(t *testing.T) {
	for _, read := range append(renamedReads(), movedIssueRead()) {
		for _, upstream := range redirectedAnswers(read) {
			for _, unnamed := range []bool{true, false} {
				logged := captureProxyLog(t)
				rig := newRedirectRig(t, read, upstream.handle)
				rig.github.unnamed = unnamed
				redirect := hiddenRedirects(read)[0]
				missing := rig.refusedByName(t, redirect.named)
				got := rig.answer(redirect.rights)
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
