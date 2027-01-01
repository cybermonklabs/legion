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

func (rig *snippetAuthorityRig) begin(t *testing.T, process int, person, ref, path string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, ref, path, 10, 12), nil, person)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handlers[process].ServeHTTP(response, request)
		answered <- response
	}()
	return answered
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
	}{
		{name: "beside a read of another file", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go"},
		{name: "beside a read of the same file at its branch", ref: apitest.SnippetBranchHead, otherRef: "main", otherPath: "private.go"},
		{name: "after an event ended the evidence", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go", invalidated: true},
		{name: "as a recheck of a stored file", ref: apitest.SnippetBranchHead, otherRef: apitest.SnippetBranchHead, otherPath: "public.go", stored: true},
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
				apitest.SeedExec(t, rig.database, "repository invalidation", `update github_repository_generations set generation = generation + 1 where repository = $1`, apitest.SnippetRepository)
			}
			public, _ := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", row.otherRef, row.otherPath))
			requireLines(t, public, apitest.SnippetBranchHead, 10, 12)
			rig.github.turn("PRIVATE")
			letGo()
			answer, body := testserver.SnippetAnswer(t, testwait.Receive(t, "the first read's answer", private))
			requireNoSnippet(t, "the reader whose read learned that the repository is private", answer, body)
			rig.requireNoLinesForAnyone(t, row.ref, "private.go")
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
