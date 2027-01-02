//go:build testhooks

package github_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	githubwire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	githubroutes "github.com/sjawhar/envoy/internal/dispatch/github/routes"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type snippetRig struct {
	*testserver.SnippetRig
	handlers *githubroutes.Handlers
}

func newSnippetRig(t *testing.T) *snippetRig {
	t.Helper()
	rig := &snippetRig{}
	rig.SnippetRig = testserver.SnippetRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterWithGitHub(&rig.handlers)})
	return rig
}

func requireLines(t *testing.T, answer githubwire.GitHubSnippetAnswer, commit string, from, to int) {
	t.Helper()
	if answer.Snippet == nil {
		t.Fatalf("the answer holds no snippet, want lines %d to %d at %s", from, to, commit)
	}
	var want []string
	for line := from; line <= to; line++ {
		want = append(want, fmt.Sprintf("line %d", line))
	}
	if answer.Snippet.Commit != commit || !slices.Equal(answer.Snippet.Lines, want) {
		t.Fatalf("the snippet is %+v, want lines %d to %d at %s: %q", *answer.Snippet, from, to, commit, want)
	}
}

func requireNoSnippet(t *testing.T, what string, answer githubwire.GitHubSnippetAnswer, body string) {
	t.Helper()
	if answer.Snippet != nil || strings.Contains(body, "lines") || strings.Contains(body, "line ") {
		t.Fatalf("%s: the answer is %s, want {\"snippet\":null} with no line", what, body)
	}
}

func requireQueries(t *testing.T, github *apitest.SnippetGitHub, sent, want int, what string) {
	t.Helper()
	if asked := github.Since(sent); len(asked) != want || github.Queries(sent) != want {
		t.Errorf("%s asked GitHub %q, want %d GraphQL requests and nothing else", what, asked, want)
	}
}

func TestASnippetIsReadOnlyByAReaderOfAProjectThatNamesItsRepository(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)

	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 20)
	requireLines(t, answer, apitest.SnippetCommit, 10, 20)

	sent := rig.Github.Sent()
	for _, ref := range []string{apitest.SnippetCommit, "main", "feature/snippets"} {
		answer, body := rig.Snippet(t, "bob", apitest.SnippetRepository, ref, "main.go", 10, 20)
		requireNoSnippet(t, "bob's read at "+ref, answer, body)
	}
	requireQueries(t, rig.Github, sent, 0, "bob's reads")
}

func TestASnippetIsReadByAReaderOfAProjectWhoseIssueNamesItsRepository(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "OPEN", "name": "Open"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project OPEN: %d %s", created.Code, created.Body.String())
	}
	answer, body := rig.Snippet(t, "bob", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 3, 0)
	requireNoSnippet(t, "before any issue names the repository", answer, body)
	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OPEN", "title": "Widgets", "repo": apitest.SnippetRepository, "force": true,
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create an issue naming %s: %d %s", apitest.SnippetRepository, created.Code, created.Body.String())
	}
	answer, _ = rig.Snippet(t, "bob", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 3, 0)
	requireLines(t, answer, apitest.SnippetCommit, 3, 3)
}

func TestASnippetOfABranchIsReadAtTheCommitTheBranchNames(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, "main", "main.go", 10, 20)
	requireLines(t, answer, apitest.SnippetBranchHead, 10, 20)
	if answer.Snippet.Path != "main.go" {
		t.Errorf("the snippet of main/main.go names the path %q, want main.go", answer.Snippet.Path)
	}
	sent := rig.Github.Sent()
	answer, _ = rig.Snippet(t, "alice", apitest.SnippetRepository, "main", "main.go", 2, 3)
	requireLines(t, answer, apitest.SnippetBranchHead, 2, 3)
	requireQueries(t, rig.Github, sent, 0, "a second read of main within its fresh window")
}

func TestASnippetOfABranchWhoseNameHoldsASlashIsReadAtThatBranch(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"feature/snippets", "v1/fix"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetRig(t)
			rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
			answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, ref, "main.go", 2, 4)
			requireLines(t, answer, apitest.SnippetSlashHead, 2, 4)
			if answer.Snippet.Path != "main.go" {
				t.Errorf("the snippet of %s/main.go names the path %q, want main.go", ref, answer.Snippet.Path)
			}
			if queries := rig.Github.Queries(0); queries != 1 {
				t.Errorf("the read of %s/main.go asked GitHub %q, want one GraphQL request", ref, rig.Github.Since(0))
			}
		})
	}
}

func TestASnippetOfABranchOfTwentyNamesIsReadAtThatBranch(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	names := make([]string, 20)
	for index := range names {
		names[index] = "n" + strconv.Itoa(index)
	}
	branch := strings.Join(names, "/")
	rig.Github.Mu.Lock()
	rig.Github.Branches[apitest.SnippetRepository+"@"+branch] = apitest.SnippetSlashHead
	rig.Github.Mu.Unlock()
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, branch, "main.go", 2, 4)
	requireLines(t, answer, apitest.SnippetSlashHead, 2, 4)
	if answer.Snippet.Path != "main.go" {
		t.Errorf("the snippet of %s/main.go names the path %q, want main.go", branch, answer.Snippet.Path)
	}
	if queries := rig.Github.Queries(0); queries != 1 {
		t.Errorf("the read of %s/main.go asked GitHub %q, want one GraphQL request", branch, rig.Github.Since(0))
	}
}

func TestASnippetOfAPathThatHoldsASpaceIsRead(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	rig.Github.Mu.Lock()
	for _, commit := range []string{apitest.SnippetCommit, apitest.SnippetBranchHead} {
		rig.Github.Files[apitest.SnippetRepository+"@"+commit+":test data/main.go"] = apitest.SnippetLines(30)
	}
	rig.Github.Mu.Unlock()
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "test data/main.go", 5, 6)
	requireLines(t, answer, apitest.SnippetCommit, 5, 6)
	answer, _ = rig.Snippet(t, "alice", apitest.SnippetRepository, "main", "test data/main.go", 5, 6)
	requireLines(t, answer, apitest.SnippetBranchHead, 5, 6)
	if answer.Snippet.Path != "test data/main.go" {
		t.Errorf("the snippet of main/test data/main.go names the path %q, want test data/main.go", answer.Snippet.Path)
	}

	refused := apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
		apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "test\tdata/main.go", 1, 0), nil, "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "INVALID_QUERY") {
		t.Errorf("a blob holding a tab answered %d %s, want 400 INVALID_QUERY", refused.Code, refused.Body.String())
	}
}

func TestASnippetOfABranchIsReadAgainOnceItsAnswerIsNoLongerFresh(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC).UnixNano())
	*githubroutes.SnippetFilesNowForTest(githubroutes.HandlersSnippetsForTest(rig.handlers)) = func() time.Time { return time.Unix(0, clock.Load()) }
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, "main", "main.go", 1, 2)
	requireLines(t, answer, apitest.SnippetBranchHead, 1, 2)

	rig.Github.Mu.Lock()
	rig.Github.Branches[apitest.SnippetRepository+"@main"] = apitest.SnippetCommit
	rig.Github.Mu.Unlock()
	clock.Add(int64(dispatchgithub.SnippetBranchFresh - time.Second))
	sent := rig.Github.Sent()
	answer, _ = rig.Snippet(t, "alice", apitest.SnippetRepository, "main", "main.go", 1, 2)
	requireLines(t, answer, apitest.SnippetBranchHead, 1, 2)
	requireQueries(t, rig.Github, sent, 0, "a read of main within its fresh window")

	clock.Add(int64(time.Second))
	answer, _ = rig.Snippet(t, "alice", apitest.SnippetRepository, "main", "main.go", 1, 2)
	requireLines(t, answer, apitest.SnippetCommit, 1, 2)
	requireQueries(t, rig.Github, sent, 1, "a read of main once its answer is no longer fresh")
}

func TestASnippetPastTheFilesEndIsNoSnippet(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 25, 30)
	requireLines(t, answer, apitest.SnippetCommit, 25, 30)
	for _, lines := range [][2]int{{25, 31}, {31, 0}, {40, 50}} {
		answer, body := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", lines[0], lines[1])
		requireNoSnippet(t, fmt.Sprintf("lines %d to %d of 30", lines[0], lines[1]), answer, body)
	}
}

func TestASnippetOfAFileGitHubCannotReadIsNoSnippet(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	for _, link := range [][2]string{{apitest.SnippetCommit, "missing.go"}, {"main", "src/missing.go"}, {"no-such-branch", "main.go"}} {
		sent := rig.Github.Sent()
		answer, body := rig.Snippet(t, "alice", apitest.SnippetRepository, link[0], link[1], 1, 2)
		requireNoSnippet(t, link[0]+"/"+link[1], answer, body)
		if queries := rig.Github.Queries(sent); queries != 1 {
			t.Errorf("the read of %s/%s asked GitHub %q, want one GraphQL request", link[0], link[1], rig.Github.Since(sent))
		}
	}
}

func TestAFileMissingAtACommitIsReadOnceAndEveryOtherMissIsReadAgain(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	rig.PrivateProjectNaming(t, "GONE", "acme/gone")
	rig.Github.Mu.Lock()
	rig.Github.Gone["acme/gone"] = true
	rig.Github.Mu.Unlock()
	read := func(repository, ref, path string) int {
		t.Helper()
		sent := rig.Github.Sent()
		answer, body := rig.Snippet(t, "alice", repository, ref, path, 1, 2)
		requireNoSnippet(t, repository+" at "+ref+"/"+path, answer, body)
		return rig.Github.Queries(sent)
	}
	for _, row := range []struct {
		what              string
		repository, ref   string
		path              string
		first, afterwards int
	}{
		{"a file missing at a commit", apitest.SnippetRepository, apitest.SnippetCommit, "missing.go", 1, 0},
		{"a file missing at main's commit, read at main", apitest.SnippetRepository, "main", "src/missing.go", 1, 1},
		{"the same file at the commit main resolved to", apitest.SnippetRepository, apitest.SnippetBranchHead, "src/missing.go", 0, 0},
		{"a ref that names no commit", apitest.SnippetRepository, "no-such-branch", "main.go", 1, 1},
		{"a repository GitHub answers none of", "acme/gone", apitest.SnippetCommit, "main.go", 1, 1},
	} {
		if queries := read(row.repository, row.ref, row.path); queries != row.first {
			t.Errorf("%s: the first read sent %d GraphQL requests, want %d", row.what, queries, row.first)
		}
		if queries := read(row.repository, row.ref, row.path); queries != row.afterwards {
			t.Errorf("%s: the second read sent %d GraphQL requests, want %d", row.what, queries, row.afterwards)
		}
	}

	rig.Github.Mu.Lock()
	rig.Github.Failing = true
	rig.Github.Mu.Unlock()
	if queries := read(apitest.SnippetRepository, apitest.SnippetCommit, "main.go"); queries != 1 {
		t.Errorf("a read GitHub failed sent %d GraphQL requests, want 1", queries)
	}
	rig.Github.Mu.Lock()
	rig.Github.Failing = false
	rig.Github.Mu.Unlock()
	sent := rig.Github.Sent()
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 1, 2)
	requireLines(t, answer, apitest.SnippetCommit, 1, 2)
	requireQueries(t, rig.Github, sent, 1, "the read after GitHub answered again")
}

func TestASnippetOfAFileOverTheBoundIsNoSnippet(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	rig.Github.Mu.Lock()
	rig.Github.Oversize[apitest.SnippetRepository+"@"+apitest.SnippetCommit+":huge.go"] = true
	rig.Github.Mu.Unlock()
	sent := rig.Github.Sent()
	answer, body := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "huge.go", 1, 2)
	requireNoSnippet(t, "a file over 1 MiB", answer, body)
	if queries := rig.Github.Queries(sent); queries != 1 {
		t.Fatalf("the read of huge.go asked GitHub %q, want one GraphQL request", rig.Github.Since(sent))
	}
	sent = rig.Github.Sent()
	answer, body = rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "huge.go", 1, 2)
	requireNoSnippet(t, "a second read of a file over 1 MiB", answer, body)
	requireQueries(t, rig.Github, sent, 0, "the second read of huge.go")
}

func TestASecondSnippetAtACommitAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	sent := rig.Github.Sent()
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 20)
	requireLines(t, answer, apitest.SnippetCommit, 10, 20)
	if queries := rig.Github.Queries(sent); queries != 1 {
		t.Fatalf("the first read asked GitHub %q, want one GraphQL request", rig.Github.Since(sent))
	}
	sent = rig.Github.Sent()
	answer, _ = rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 20)
	requireLines(t, answer, apitest.SnippetCommit, 10, 20)
	answer, _ = rig.Snippet(t, "alice", apitest.SnippetRepository, strings.ToUpper(apitest.SnippetCommit), "main.go", 5, 0)
	requireLines(t, answer, apitest.SnippetCommit, 5, 5)
	requireQueries(t, rig.Github, sent, 0, "the second reads")
}

func TestASnippetAtTheCommitABranchWasReadAtAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, "main", "main.go", 10, 20)
	requireLines(t, answer, apitest.SnippetBranchHead, 10, 20)
	sent := rig.Github.Sent()
	answer, _ = rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetBranchHead, "main.go", 3, 4)
	requireLines(t, answer, apitest.SnippetBranchHead, 3, 4)
	requireQueries(t, rig.Github, sent, 0, "a read at the commit main resolved to")
}

func TestTwentySnippetsOfTwoFilesReadEachFileOnce(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{apitest.SnippetCommit, "main", "feature/snippets"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetRig(t)
			rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
			commit := rig.Github.CommitOf(apitest.SnippetRepository, ref)
			rig.Github.Mu.Lock()
			rig.Github.Files[apitest.SnippetRepository+"@"+commit+":other.go"] = apitest.SnippetLines(30)
			rig.Github.Files[apitest.SnippetRepository+"@"+apitest.SnippetTagHead+":warm.go"] = apitest.SnippetLines(1)
			rig.Github.Mu.Unlock()
			answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetTagHead, "warm.go", 1, 0)
			requireLines(t, answer, apitest.SnippetTagHead, 1, 1)

			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			testcleanup.Add(t, release)
			rig.Github.Mu.Lock()
			rig.Github.Hold = hold
			rig.Github.Mu.Unlock()
			sent := rig.Github.Sent()
			type answered struct {
				path     string
				response *httptest.ResponseRecorder
			}
			readers, answers := make(chan uint64, 20), make(chan answered, 20)
			for request := range 20 {
				path := []string{"main.go", "other.go"}[request%2]
				first := 1 + request/2
				r := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, ref, path, first, first+5), nil, "alice")
				go func() {
					readers <- goroutinetest.ID()
					response := httptest.NewRecorder()
					rig.Handler.ServeHTTP(response, r)
					answers <- answered{path: path, response: response}
				}()
			}
			for range 20 {
				reader := testwait.Receive(t, "a request to start", readers)
				apitest.AwaitParked(t, "a request", reader, "select", "(*snippetFiles).shared", func() string {
					if len(answers) > 0 {
						return "a request was answered while GitHub held each file's read"
					}
					return ""
				})
			}
			release()
			for range 20 {
				got := testwait.Receive(t, "a snippet's answer", answers)
				answer, _ := testserver.SnippetAnswer(t, got.response)
				if answer.Snippet == nil || answer.Snippet.Commit != commit || answer.Snippet.Path != got.path || len(answer.Snippet.Lines) != 6 {
					t.Errorf("a read of %s/%s answered %+v, want six lines of %s at %s", ref, got.path, answer.Snippet, got.path, commit)
				}
			}
			requireQueries(t, rig.Github, sent, 2, "the twenty requests")
		})
	}
}

func TestTwoReadsOfOneSnippetFileShareOneFetch(t *testing.T) {
	t.Parallel()
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	testcleanup.Add(t, release)
	want := githubroutes.NewSnippetFileForTest(apitest.SnippetCommit, "main.go", apitest.SnippetLines(1))
	files := githubroutes.NewSnippetFilesForTest(t.Context(), core.ErrShuttingDown, core.OnContextEnd)
	var fetches atomic.Int32
	type answered struct {
		file githubroutes.SnippetFileForTest
		err  error
	}
	readers, answers := make(chan uint64, 2), make(chan answered, 2)
	for range 2 {
		go func() {
			readers <- goroutinetest.ID()
			file, err := githubroutes.SnippetFilesSharedForTest(files, t.Context(), "main.go",
				func() (githubroutes.SnippetFileForTest, bool, error) {
					return githubroutes.SnippetFileForTest{}, false, nil
				},
				func(githubroutes.SnippetFileForTest, error) {},
				func(context.Context) (githubroutes.SnippetFileForTest, error) {
					fetches.Add(1)
					<-hold
					return want, nil
				})
			answers <- answered{file: file, err: err}
		}()
	}
	for range 2 {
		reader := testwait.Receive(t, "a read to start", readers)
		apitest.AwaitParked(t, "a read", reader, "select", "(*snippetFiles).shared", func() string { return "" })
	}
	release()
	for range 2 {
		if got := testwait.Receive(t, "a read's answer", answers); got.err != nil || got.file != want {
			t.Errorf("a read answered %+v, %v; want the file that the one fetch gave", got.file, got.err)
		}
	}
	if n := fetches.Load(); n != 1 {
		t.Errorf("two reads of one file at once fetched it %d times, want 1", n)
	}
}

func TestASnippetReadGoesOnWhenItsReaderLeaves(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	testcleanup.Add(t, release)
	rig.Github.Mu.Lock()
	rig.Github.Hold = hold
	rig.Github.Mu.Unlock()
	sent := rig.Github.Sent()
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	r := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 20), nil, "alice").WithContext(ctx)
	left := make(chan struct{})
	go func() {
		defer close(left)
		rig.Handler.ServeHTTP(httptest.NewRecorder(), r)
	}()
	testwait.Until(t, "the reader's request to reach GitHub (the GraphQL requests)", func() (int, bool) {
		queries := rig.Github.Queries(sent)
		return queries, queries == 1
	})
	leave()
	testwait.Receive(t, "the reader that left to return while GitHub holds its read", left)
	release()
	answer, _ := rig.Snippet(t, "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 20)
	requireLines(t, answer, apitest.SnippetCommit, 10, 20)
	if queries := rig.Github.Queries(sent); queries != 1 {
		t.Errorf("the reader that left and the next one asked GitHub %q, want one GraphQL request", rig.Github.Since(sent))
	}
}

func TestASnippetReadThatBeginsAfterAnotherKeptItsFileFetchesNothing(t *testing.T) {
	t.Parallel()
	want := githubroutes.NewSnippetFileForTest(apitest.SnippetCommit, "main.go", apitest.SnippetLines(1))
	looks := 0
	kept := func() (githubroutes.SnippetFileForTest, bool, error) {
		looks++
		return want, looks > 1, nil
	}
	var fetches atomic.Int32
	fetch := func(context.Context) (githubroutes.SnippetFileForTest, error) {
		fetches.Add(1)
		return want, nil
	}
	files := githubroutes.NewSnippetFilesForTest(t.Context(), core.ErrShuttingDown, core.OnContextEnd)
	file, err := githubroutes.SnippetFilesSharedForTest(files, t.Context(), "main.go", kept, func(githubroutes.SnippetFileForTest, error) {}, fetch)
	if err != nil || file != want {
		t.Errorf("the late reader read %+v, %v; want the kept %+v", file, err, want)
	}
	if got := fetches.Load(); got != 0 {
		t.Errorf("the late reader fetched the file %d times, want 0: it was kept when the reader's read began", got)
	}
}
