//go:build testhooks

package github_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (g *snippetAuthorityGitHub) holdNextToken() (asked <-chan struct{}, letGo func()) {
	arrived, gate := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	g.mu.Lock()
	defer g.mu.Unlock()
	g.slow = func(path string) {
		if strings.HasSuffix(path, "/access_tokens") && held.CompareAndSwap(false, true) {
			close(arrived)
			<-gate
		}
	}
	return arrived, sync.OnceFunc(func() { close(gate) })
}

func (g *snippetAuthorityGitHub) turn(visibility string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.visibility = visibility
}

func (g *snippetAuthorityGitHub) failAfterNextRequest() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failsAfter = len(g.arrivals) + 1
}

func (g *snippetAuthorityGitHub) omitRepositoryID() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repositoryID = 0
}

const laterRepositoryID = 4141

func (g *snippetAuthorityGitHub) answerFrom(repositoryID int64, visibility string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repositoryID, g.visibility = repositoryID, visibility
}

func (g *snippetAuthorityGitHub) passNameOn() {
	g.answerFrom(laterRepositoryID, "PUBLIC")
}

func (g *snippetAuthorityGitHub) deny(token string, denied bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.denied[token] = denied
}

func (rig *snippetAuthorityRig) begin(t *testing.T, process int, person, ref, path string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answered, _ := rig.beginOn(t, process, person, ref, path)
	return answered
}

// beginOn is begin, which also answers the goroutine that serves the request.
func (rig *snippetAuthorityRig) beginOn(t *testing.T, process int, person, ref, path string) (<-chan *httptest.ResponseRecorder, uint64) {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, ref, path, 10, 12), nil, person)
	answered, serving := make(chan *httptest.ResponseRecorder, 1), make(chan uint64, 1)
	go func() {
		serving <- goroutinetest.ID()
		response := httptest.NewRecorder()
		rig.handlers[process].ServeHTTP(response, request)
		answered <- response
	}()
	return answered, <-serving
}

func (rig *snippetAuthorityRig) requireNoLinesForAnyone(t *testing.T, ref, path string) {
	t.Helper()
	for process := range rig.handlers {
		answer, body := testserver.SnippetAnswer(t, rig.response(t, process, "carol", ref, path))
		requireNoSnippet(t, "a later reader with no GitHub account", answer, body)
	}
}

func TestAReadThatLearnsItsRepositoryIsPrivateSendsNobodyWithoutAccessItsLines(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                     string
		ref, otherRef, otherPath string
		stored, invalidated      bool
		then                     func(*snippetAuthorityGitHub)
	}{
		{name: "beside a read of another file", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go"},
		{name: "beside a read of the same file at its branch", ref: apitest.SnippetBranchHead, otherRef: "main", otherPath: "private.go"},
		{name: "after an event ended the evidence", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go", invalidated: true},
		{name: "as a recheck of a stored file", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go", stored: true},
		{name: "and GitHub fails afterwards", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go",
			then: (*snippetAuthorityGitHub).failAfterNextRequest},
		{name: "as a recheck of a stored file, and GitHub fails afterwards", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go",
			stored: true, then: (*snippetAuthorityGitHub).failAfterNextRequest},
		{name: "from an answer without the repository's id", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go",
			then: (*snippetAuthorityGitHub).omitRepositoryID},
		{name: "as a recheck of a stored file, from an answer without the repository's id", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go",
			stored: true, then: (*snippetAuthorityGitHub).omitRepositoryID},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetAuthorityRig(t, "PUBLIC")
			if row.stored {
				answer, _ := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", row.ref, "private.go"))
				requireLines(t, answer, apitest.SnippetBranchHead, 10, 12)
				apitest.SeedExec(t, rig.database, "expired visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
			}
			asked, letGo := rig.github.holdNextToken()
			defer letGo()
			private := rig.begin(t, 0, "bob", row.ref, "private.go")
			testwait.Receive(t, "the first read, which has its claim, to ask for its token", asked)
			if row.invalidated {
				endSnippetAuthority(t, rig, dispatchgithub.AuthorityChange{RepositoryIDs: []int64{3130}}, false)
			}
			public, _ := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", row.otherRef, row.otherPath))
			requireLines(t, public, apitest.SnippetBranchHead, 10, 12)
			rig.github.turn("PRIVATE")
			if row.then != nil {
				row.then(rig.github)
			}
			letGo()
			answer, body := testserver.SnippetAnswer(t, testwait.Receive(t, "the first read's answer", private))
			requireNoSnippet(t, "the reader whose read learned that the repository is private", answer, body)
			rig.requireNoLinesForAnyone(t, row.ref, "private.go")
		})
	}
}

func TestALinkedReadersReadThatLearnsPrivateOpensNoStoredFile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path   string
		repositoryID int64
	}{
		{"a recheck of the stored file", "private.go", 3130},
		{"a recheck of the stored file, from an answer without the repository's id", "private.go", 0},
		{"a read of another file, from an answer without the repository's id", "other.go", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetAuthorityRig(t, "PRIVATE")
			rig.Connect(t, "alice", 10)
			rig.Connect(t, "bob", 11)
			answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "private.go"))
			requireLines(t, answer, apitest.SnippetCommit, 10, 12)
			rig.github.answerFrom(row.repositoryID, "PRIVATE")
			answered, deliver := rig.github.Hold("ghu_bob")
			defer deliver()
			private := rig.begin(t, 0, "bob", apitest.SnippetCommit, row.path)
			testwait.Receive(t, "GitHub's private answer to the linked reader", answered)
			rig.github.answerFrom(3130, "PUBLIC")
			apitest.SeedExec(t, rig.database, "expired visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
			answer, _ = testserver.SnippetAnswer(t, rig.response(t, 1, "carol", apitest.SnippetCommit, "public.go"))
			requireLines(t, answer, apitest.SnippetCommit, 10, 12)
			rig.github.turn("PRIVATE")
			deliver()
			testwait.Receive(t, "the linked reader's answer", private)
			rig.requireNoLinesForAnyone(t, apitest.SnippetCommit, "private.go")
		})
	}
}

func TestAPublicAnswerThatIsStoredLateOpensNoFileOfARepositoryThatTurnedPrivate(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	rig.Connect(t, "alice", 10)
	asked, letGo := rig.github.holdNextToken()
	defer letGo()
	private := rig.begin(t, 0, "bob", apitest.SnippetCommit, "private.go")
	testwait.Receive(t, "the first read, which has its claim, to ask for its token", asked)
	answered, deliver := rig.github.Hold("ghu_alice")
	defer deliver()
	public := rig.begin(t, 1, "alice", apitest.SnippetCommit, "public.go")
	testwait.Receive(t, "GitHub's public answer to the second read", answered)
	rig.github.turn("PRIVATE")
	letGo()
	answer, body := testserver.SnippetAnswer(t, testwait.Receive(t, "the first read's answer", private))
	requireNoSnippet(t, "the reader whose read learned that the repository is private", answer, body)
	deliver()
	answer, _ = testserver.SnippetAnswer(t, testwait.Receive(t, "the second read's answer", public))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	rig.requireNoLinesForAnyone(t, apitest.SnippetCommit, "private.go")
	rig.requireNoLinesForAnyone(t, apitest.SnippetCommit, "public.go")
}

func TestAReadThatLearnsItsRepositoryIsPublicSendsItsLinesThoughAnotherReadStoredPrivate(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	asked, letGo := rig.github.holdNextToken()
	defer letGo()
	opened := rig.begin(t, 0, "bob", apitest.SnippetCommit, "main.go")
	testwait.Receive(t, "the first read, which has its claim, to ask for its token", asked)
	answer, body := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", apitest.SnippetCommit, "other.go"))
	requireNoSnippet(t, "the reader of the repository while it is private", answer, body)
	rig.github.turn("PUBLIC")
	letGo()
	answer, _ = testserver.SnippetAnswer(t, testwait.Receive(t, "the first read's answer", opened))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
}

func TestAPublicAnswerStoredAfterTwoPrivateReadsOpensNeitherFile(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	asked, letGo := rig.github.holdNextToken()
	defer letGo()
	private := rig.begin(t, 0, "bob", apitest.SnippetCommit, "private.go")
	testwait.Receive(t, "the first read, which has its claim, to ask for its token", asked)
	answer, body := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", apitest.SnippetCommit, "other.go"))
	requireNoSnippet(t, "the reader of the private repository", answer, body)
	rig.github.turn("PUBLIC")
	answered, deliver := rig.github.Hold("ghu_alice")
	defer deliver()
	public := rig.begin(t, 1, "alice", apitest.SnippetCommit, "public.go")
	testwait.Receive(t, "GitHub's public answer to the third read", answered)
	rig.github.turn("PRIVATE")
	letGo()
	answer, body = testserver.SnippetAnswer(t, testwait.Receive(t, "the first read's answer", private))
	requireNoSnippet(t, "the reader whose read learned that the repository is private", answer, body)
	deliver()
	answer, _ = testserver.SnippetAnswer(t, testwait.Receive(t, "the third read's answer", public))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	for _, path := range []string{"private.go", "other.go", "public.go"} {
		rig.requireNoLinesForAnyone(t, apitest.SnippetCommit, path)
	}
}

func TestAReadOfAReopenedRepositorySendsItsLinesThoughAnEarlierReadOfTheSameFileStoredPrivate(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answered, deliver := rig.github.Hold("ghu_alice")
	defer deliver()
	private := rig.begin(t, 0, "alice", "main", "main.go")
	testwait.Receive(t, "GitHub's private answer to the branch read", answered)
	asked, letGo := rig.github.holdNextToken()
	defer letGo()
	public := rig.begin(t, 1, "bob", apitest.SnippetBranchHead, "main.go")
	testwait.Receive(t, "the later read, which has its claim, to ask for its token", asked)
	rig.github.turn("PUBLIC")
	deliver()
	answer, _ := testserver.SnippetAnswer(t, testwait.Receive(t, "the branch read's answer", private))
	requireLines(t, answer, apitest.SnippetBranchHead, 10, 12)
	letGo()
	answer, _ = testserver.SnippetAnswer(t, testwait.Receive(t, "the later read's answer", public))
	requireLines(t, answer, apitest.SnippetBranchHead, 10, 12)
}

func TestALinkGivesNoLineOfTheRepositoryThatHadTheNameBefore(t *testing.T) {
	t.Parallel()
	requireNoOldLine := func(t *testing.T, rig *snippetAuthorityRig, process int) {
		t.Helper()
		for range 2 {
			if _, body := testserver.SnippetAnswer(t, rig.response(t, process, "bob", apitest.SnippetCommit, "private.go")); strings.Contains(body, `"line `) {
				t.Errorf("process %d gives a reader with no GitHub account a line of the private repository that had the name before: %s", process, body)
			}
		}
	}
	learnTheLaterRepository := func(t *testing.T, rig *snippetAuthorityRig) {
		t.Helper()
		endSnippetAuthority(t, rig, dispatchgithub.AuthorityChange{RepositoryIDs: []int64{3130}}, false)
		rig.github.passNameOn()
		if _, body := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", apitest.SnippetCommit, "public.go")); !strings.Contains(body, `"later 10"`) {
			t.Fatalf("the reader of the repository that has the name now gets %s, want its lines", body)
		}
	}
	for _, row := range []struct {
		name    string
		process int
		between func(t *testing.T, rig *snippetAuthorityRig)
	}{
		{name: "from the database", process: 1},
		{name: "from the memory of a process", process: 0},
		{name: "from the database, after the name was free for a time", process: 1, between: func(t *testing.T, rig *snippetAuthorityRig) {
			endSnippetAuthority(t, rig, dispatchgithub.AuthorityChange{RepositoryIDs: []int64{3130}}, false)
			rig.github.deny("ghs_authority", true)
			answer, body := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", apitest.SnippetCommit, "private.go"))
			requireNoSnippet(t, "a reader while no repository has the name", answer, body)
			rig.github.deny("ghs_authority", false)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetAuthorityRig(t, "PRIVATE")
			rig.Connect(t, "alice", 10)
			answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "private.go"))
			requireLines(t, answer, apitest.SnippetCommit, 10, 12)
			if row.between != nil {
				row.between(t, rig)
			}
			learnTheLaterRepository(t, rig)
			requireNoOldLine(t, rig, row.process)
		})
	}
	t.Run("held by a request while the name passes on", func(t *testing.T) {
		t.Parallel()
		rig := newSnippetAuthorityRig(t, "PRIVATE")
		rig.Connect(t, "alice", 10)
		answered, deliver := rig.github.Hold("ghs_authority")
		defer deliver()
		held := rig.begin(t, 0, "bob", apitest.SnippetCommit, "private.go")
		testwait.Receive(t, "GitHub's answer on the private repository", answered)
		rig.github.passNameOn()
		if _, body := testserver.SnippetAnswer(t, rig.response(t, 1, "alice", apitest.SnippetCommit, "public.go")); !strings.Contains(body, `"later 10"`) {
			t.Fatalf("the reader of the repository that has the name now gets %s, want its lines", body)
		}
		deliver()
		answer, body := testserver.SnippetAnswer(t, testwait.Receive(t, "the held request's answer", held))
		requireNoSnippet(t, "the request that held a file of the private repository", answer, body)
		for process := range rig.handlers {
			requireNoOldLine(t, rig, process)
		}
	})
}

func TestAReadSendsItsLinesThoughItsEvidenceEndsAtEveryRequestToGitHub(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	arrived, release := rig.github.Hold("*")
	defer func() { release() }()
	read := rig.begin(t, 0, "bob", apitest.SnippetCommit, "main.go")
	for range 4 {
		testwait.Receive(t, "the read's next request to GitHub", arrived)
		endSnippetAuthority(t, rig, dispatchgithub.AuthorityChange{RepositoryIDs: []int64{3130}}, false)
		nextArrived, releaseNext := rig.github.Hold("*")
		release()
		arrived, release = nextArrived, releaseNext
	}
	release()
	answer, _ := testserver.SnippetAnswer(t, testwait.Receive(t, "the read's answer", read))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
}
