package conflicts_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// Each field reaches a path or a git argument only after its check, so a request with a field
// outside its rule is refused 400 before the worker runs git or makes a directory.
func TestWorkerRefusesMalformedRequestsBeforeGit(t *testing.T) {
	t.Parallel()
	gitDir := t.TempDir()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, "file:///unreadable", 1))
	defer server.Close()
	sha := strings.Repeat("a", 40)
	request := func(repo, base string) string {
		return `{"repo":` + strconv.Quote(repo) + `,"base":` + strconv.Quote(base) + `}`
	}
	shared := []string{
		`{`,
		`{}`,
		request("../x", sha),
		request("o/..", sha),
		request("o/../x", sha),
		request("/abs/x", sha),
		request("o/r/x", sha),
		request(".home/x", sha),
		request("-o/r", sha),
		request("o/-r", sha),
		request("o/.r", sha),
		request("acme/.github", sha),
		request("acme/-widgets", sha),
		request("o/r", "--upload-pack=bad"),
		request("o/r", sha[:12]),
		request("o/r", strings.ToUpper(sha)),
		request("o/r", "HEAD"),
	}
	question := func(below, head, protected string) string {
		return `{"repo":"o/r","base":"` + sha + `","questions":[{"below":` + strconv.Quote(below) + `,"head":` + strconv.Quote(head) + `,"protected":` + strconv.Quote(protected) + `}]}`
	}
	pair := func(from, to string) string {
		return `{"repo":"o/r","base":"` + sha + `","pairs":[{"from":` + strconv.Quote(from) + `,"to":` + strconv.Quote(to) + `}]}`
	}
	for path, bodies := range map[string][]string{
		"/v1/conflicts": append(shared,
			question("", sha[:7], sha),
			question("", sha, "-"+sha[1:]),
			question("main", sha, sha),
			question(sha+"^", sha, sha),
		),
		"/v1/forward-merges": append(shared,
			pair(sha[:7], sha),
			pair(sha, "--output=/tmp/x"),
		),
	} {
		for _, body := range bodies {
			res, err := server.Client().Post(server.URL+path, "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s %s = %d, want 400", path, body, res.StatusCode)
			}
		}
	}
	if entries, err := os.ReadDir(gitDir); err != nil || len(entries) != 0 {
		t.Fatalf("the refused requests left %d entries in the git directory (%v), want none: no git ran", len(entries), err)
	}
	tooMany := conflicts.Request{Repo: "o/r", Base: sha, Questions: make([]conflicts.Question, 65)}
	for i := range tooMany.Questions {
		tooMany.Questions[i] = conflicts.Question{Head: sha, Protected: sha}
	}
	_, err := conflicts.NewClient(server.URL, server.Client()).Conflicts(t.Context(), tooMany)
	if err == nil || !strings.Contains(err.Error(), "at most 64 questions") {
		t.Fatalf("65 questions: %v", err)
	}
	// The client sends pairs 64 at a time, so 65 pairs in one request come straight to the server.
	tooManyPairs := conflicts.ForwardMergeRequest{Repo: "o/r", Base: sha, Pairs: make([]conflicts.ForwardMergePair, 65)}
	for i := range tooManyPairs.Pairs {
		tooManyPairs.Pairs[i] = conflicts.ForwardMergePair{From: sha, To: sha}
	}
	body, err := json.Marshal(tooManyPairs)
	if err != nil {
		t.Fatal(err)
	}
	refused, err := server.Client().Post(server.URL+"/v1/forward-merges", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	reason, _ := io.ReadAll(refused.Body)
	refused.Body.Close()
	if refused.StatusCode != http.StatusBadRequest || !strings.Contains(string(reason), "at most 64 pairs") {
		t.Fatalf("65 pairs in one request: %d %s", refused.StatusCode, reason)
	}
	res, err := server.Client().Get(server.URL + "/livez")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("livez status=%d", res.StatusCode)
	}
}

func TestWorkerAcceptsManagedUserRepository(t *testing.T) {
	t.Parallel()
	const repo = "mona-cat_octo/widgets"
	sha := strings.Repeat("a", 40)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), "file:///unreadable", 1))
	defer server.Close()
	response, err := server.Client().Post(server.URL+"/v1/conflicts", "application/json",
		strings.NewReader(fmt.Sprintf(`{"repo":%q,"base":%q,"questions":[]}`, repo, sha)))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("worker refused repository %q: %s", repo, response.Status)
	}
}

// The worker answers the questions of a repository whose objects GitHub names in SHA-256, whose
// commits are 64 hex digits, as it answers a SHA-1 repository's: its clone takes the origin's
// format, a conflicting head is a conflict and a clean one is clean. That holds also on a fresh
// worker whose first request about the repository names no commit, as the merge bot's delete of
// its staging refs does, which makes a clone only in the format of a ref it deletes.
func TestWorkerAnswersARepositoryOfEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			o := mergewindowtest.NewOriginFormat(t, format)
			for _, deleteFirst := range []bool{false, true} {
				server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 1))
				client := conflicts.NewClient(server.URL, server.Client())
				if deleteFirst {
					if err := client.DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{
						Repo: "o/r", Refs: []string{"automation/merge-bot/0192f3b4-5c6d-7e8f-9a0b-1c2d3e4f5a6b/1"}}); err != nil {
						server.Close()
						t.Fatalf("the staging-ref delete that comes first: %v", err)
					}
				}
				r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
					{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}, {Head: o.SHA("m_new"), Protected: o.SHA("p11")}}})
				server.Close()
				if err != nil {
					t.Fatalf("delete first %v: %v", deleteFirst, err)
				}
				if len(r.Answers) != 2 || r.Answers[0].Verdict != "conflict" || r.Answers[1].Verdict != "clean" {
					t.Fatalf("delete first %v: answers %+v, want a conflict and a clean head", deleteFirst, r.Answers)
				}
			}
		})
	}
}

// A request whose commits are all 40 digits about a SHA-256 repository, which the worker's API
// takes from its caller, fails, and leaves the clone as it is: only an empty clone is replaced for
// the other format (TestAnEmptyCloneIsReplacedForCommitsOfTheOtherFormat). Replacing a filled one
// would drop every commit and kept result it holds, so each such request would wipe the
// repository's work. The next question about commits the clone holds makes no repository.
func TestAFilledCloneIsNotReplacedForCommitsOfTheOtherFormat(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOriginFormat(t, "sha256")
	h := conflicts.NewHandler(t.TempDir(), o.URL(), 1)
	server := httptest.NewServer(h)
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
		{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}}})
	if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != "conflict" {
		t.Fatalf("the first question: %+v, %v; want a conflict", r, err)
	}
	before, _ := conflicts.Stats(h, "o/r")
	sha1 := func(digit string) string { return strings.Repeat(digit, 40) }
	r, err = client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: sha1("a"), Questions: []conflicts.Question{
		{Head: sha1("b"), Protected: sha1("c")}}})
	if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != "error" {
		t.Fatalf("the 40-digit question: %+v, %v; want an error answer", r, err)
	}
	r, err = client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
		{Head: o.SHA("m_new"), Protected: o.SHA("p11")}}})
	if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != "clean" {
		t.Fatalf("the question after it: %+v, %v; want a clean head", r, err)
	}
	after, _ := conflicts.Stats(h, "o/r")
	if after.Git["init"].Calls != before.Git["init"].Calls {
		t.Errorf("git init ran %d times after the first question, want 0: the clone was replaced", after.Git["init"].Calls-before.Git["init"].Calls)
	}
}

// A request whose commits are of the other format than its repository's, the first a fresh worker
// is asked about it, makes a clone of that format that holds nothing, and its question answers an
// error. The next request, in the repository's own format, replaces that empty clone and is
// answered, rather than refused as a commit of another format than the clone's.
func TestAnEmptyCloneIsReplacedForCommitsOfTheOtherFormat(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOriginFormat(t, "sha256")
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 1))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	sha1 := func(digit string) string { return strings.Repeat(digit, 40) }
	r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: sha1("a"), Questions: []conflicts.Question{
		{Head: sha1("b"), Protected: sha1("c")}}})
	if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != "error" {
		t.Fatalf("the 40-digit question: %+v, %v; want an error answer", r, err)
	}
	r, err = client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
		{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}}})
	if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != "conflict" {
		t.Fatalf("the 64-digit question after it: %+v, %v; want a conflict", r, err)
	}
}

// A worker that restarts over the clones of the one before it, as a container restarted in its pod
// does on the pod's volume, reads a kept clone's object format off the clone: it keeps a SHA-256
// repository's filled clone and makes its comparison repositories in SHA-256, so it answers that
// repository's questions with no new clone.
func TestARestartedWorkerReadsItsKeptCloneFormat(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOriginFormat(t, "sha256")
	gitDir := t.TempDir()
	ask := func(head string, verdict conflicts.Verdict) conflicts.RepositoryStats {
		h := conflicts.NewHandler(gitDir, o.URL(), 1)
		server := httptest.NewServer(h)
		defer server.Close()
		client := conflicts.NewClient(server.URL, server.Client())
		r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
			{Head: o.SHA(head), Protected: o.SHA("p11")}}})
		if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != verdict {
			t.Fatalf("%s: %+v, %v; want %s", head, r, err, verdict)
		}
		stats, _ := conflicts.Stats(h, "o/r")
		return stats
	}
	ask("m_conflict", "conflict")
	restarted := ask("m_new", "clean")
	if calls := restarted.Git["init"].Calls; calls != 1 {
		t.Errorf("the restarted worker ran git init %d times, want 1 (its one comparison repository)", calls)
	}
}

func TestWorkerCachesImmutableAnswersAndKeepsQuestionOrder(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 2))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	req := conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}, {Head: o.SHA("m_new"), Protected: o.SHA("p11")}}}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			r, err := client.Conflicts(t.Context(), req)
			if err != nil {
				t.Error(err)
				return
			}
			if r.Answers[0].Verdict != "conflict" || r.Answers[1].Verdict != "clean" {
				t.Errorf("answers %+v", r)
			}
		})
	}
	wg.Wait()
	// With the origin gone and the clone deleted, only the cache can answer.
	o.MoveAway(t)
	if err := os.RemoveAll(filepath.Join(gitDir, "o", "r")); err != nil {
		t.Fatal(err)
	}
	r, err := client.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if r.Answers[0].Verdict != "conflict" || r.Answers[1].Verdict != "clean" {
		t.Fatalf("cached answers %+v", r)
	}
	req.Base = strings.Repeat("0", 40)
	r, err = client.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range r.Answers {
		if a.Verdict != "error" || a.Error == "" || a.Method != 1 {
			t.Fatalf("unread commit became a verdict: %+v", a)
		}
	}
}

// TestWorkerMaintenanceKeepsWhatItFetched runs the worker with maintenance off, then on, then with
// the origin gone, each time with a new handler, whose first request moves the base and so moves
// aside the loose objects the comparisons before it wrote. The passes delete what that base move
// and a stopped pass left in the trash, delete none of the loose objects the comparisons wrote
// since, and leave only promisor packs; and a worker with an empty cache, whose first request
// moves those loose objects aside too, still answers every question from the packs the passes
// kept.
//
//nolint:paralleltest // it sets the package variable maintainEvery (conflicts.SetMaintainEvery).
func TestWorkerMaintenanceKeepsWhatItFetched(t *testing.T) {
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	objects := filepath.Join(gitDir, "o", "r", "objects")
	// A plain conflict, a stale Protected (step 3) and a rename (step 3's second try).
	req := conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
		{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")},
		{Head: o.SHA("m_moved"), Protected: o.SHA("p12")},
		{Head: o.SHA("m_samename"), Protected: o.SHA("p17")},
	}}
	// ask asks req of a new handler, whose first request moves the base. With lastPass, it then
	// lets every pass end, notes the loose objects in kept, and starts one more pass after all of
	// req's comparisons: passes run beside the comparisons, and one that falls due while another
	// runs starts none. A forward-merge answer counts as work and writes no object.
	var kept []string
	ask := func(lastPass bool) []conflicts.Answer {
		t.Helper()
		h := conflicts.NewHandler(gitDir, o.URL(), 1)
		server := httptest.NewServer(h)
		defer server.Close()
		defer conflicts.WaitMaintenance(h)
		client := conflicts.NewClient(server.URL, server.Client())
		r, err := client.Conflicts(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Answers {
			if a.Verdict == "error" {
				t.Fatalf("a question has no answer: %+v", a)
			}
		}
		if st, _ := conflicts.Stats(h, "o/r"); len(st.BaseMoves) != 1 || st.BaseMoves[0].Error != "" {
			t.Fatalf("base moves %+v, want the first request's one with no error", st.BaseMoves)
		}
		if lastPass {
			conflicts.WaitMaintenance(h)
			kept = looseObjects(t, objects)
			f, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: req.Base, Pairs: []conflicts.ForwardMergePair{{From: req.Base, To: req.Base}}})
			if err != nil {
				t.Fatal(err)
			}
			if f.Answers[0].Error != "" {
				t.Fatalf("the forward-merge answer that starts the last pass: %+v", f.Answers[0])
			}
			conflicts.WaitMaintenance(h)
			if st, _ := conflicts.Stats(h, "o/r"); len(st.Maintenance) == 0 {
				t.Fatal("no maintenance pass ran")
			}
		}
		return r.Answers
	}
	conflicts.SetMaintainEvery(t, 1<<62)
	want := ask(false)
	if n := count(t, objects, "[0-9a-f][0-9a-f]/*"); n == 0 {
		t.Fatal("the comparisons wrote no loose object, so this test cannot see a base move take them")
	}
	// What a pass that stopped before deleting its trash leaves.
	trashes := filepath.Join(gitDir, "o", "r", "maintenance-trash")
	leftover := filepath.Join(trashes, "loose-objects-left", "ab")
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, strings.Repeat("c", 38)), []byte("left"), 0o600); err != nil {
		t.Fatal(err)
	}
	conflicts.SetMaintainEvery(t, 1)
	if got := ask(true); !answersEqual(got, want) {
		t.Fatalf("answers with maintenance on: %+v, want %+v", got, want)
	}
	if len(kept) == 0 {
		t.Fatal("the comparisons with maintenance on left no loose object, so this test cannot see the last pass keep them")
	}
	if got := looseObjects(t, objects); !slices.Equal(got, kept) {
		t.Fatalf("%d loose objects after the last pass, want the %d before it: a pass deletes none", len(got), len(kept))
	}
	if packs, promisors := count(t, objects, "pack/*.pack"), count(t, objects, "pack/*.promisor"); packs == 0 || promisors != packs {
		t.Fatalf("%d packs and %d promisor marks after a maintenance pass, want only promisor packs", packs, promisors)
	}
	if _, err := os.Stat(filepath.Dir(leftover)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the trash an earlier pass left after the next pass: %v, want it gone", err)
	}
	if n := count(t, trashes, "*"); n != 0 {
		t.Fatalf("%d trash directories after the passes ended, want 0: they delete the base move's", n)
	}
	conflicts.SetMaintainEvery(t, 1<<62)
	o.MoveAway(t)
	if got := ask(false); !answersEqual(got, want) {
		t.Fatalf("answers from the maintained clone alone: %+v, want %+v", got, want)
	}
}

func TestAConflictWorkerHTTPErrorDoesNotExposeAClippedCredential(t *testing.T) {
	t.Parallel()
	const token = "ghs_boundary_fixture_credential_must_not_be_returned"
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, strings.Repeat("x", 512-len(token)/2)+token)
	}))
	t.Cleanup(worker.Close)
	client := conflicts.NewClient(worker.URL, worker.Client())
	_, err := client.Conflicts(t.Context(), conflicts.Request{
		Repo: "acme/widgets", FetchToken: token, Base: strings.Repeat("a", 40),
		Questions: []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
	})
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatal("worker HTTP error did not preserve its failure status")
	}
	if strings.Contains(err.Error(), token[:len(token)/2]) {
		t.Fatal("conflict client exposed a credential fragment clipped from the worker HTTP error")
	}
}

func TestAConflictWorkerHTTPErrorDoesNotExposeRepeatedCredentialsAtTheReadBoundary(t *testing.T) {
	t.Parallel()
	const token = "ghs_repeated_fixture_credential_must_not_be_returned"
	const diagnostic = "worker refused fetch"
	for _, tc := range []struct {
		echoes       int
		clippedBytes int
	}{
		{echoes: 2, clippedBytes: len(token) / 2},
		{echoes: 4, clippedBytes: len(token) - 1},
		{echoes: 8, clippedBytes: 3},
	} {
		t.Run(fmt.Sprintf("%d echoes and %d boundary bytes", tc.echoes, tc.clippedBytes), func(t *testing.T) {
			t.Parallel()
			prefix := diagnostic + ": " + strings.Repeat(token+" ", tc.echoes)
			// The last echo crosses the raw read bound, not just the 512-byte display bound.
			lastStart := 512 + len(token) - tc.clippedBytes
			body := prefix + strings.Repeat("x", lastStart-len(prefix)) + token
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req conflicts.Request
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("decode worker request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/conflicts" || req.FetchToken != token {
					t.Error("worker did not receive the conflict request's credential")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, body)
			}))
			t.Cleanup(worker.Close)
			client := conflicts.NewClient(worker.URL, worker.Client())
			_, err := client.Conflicts(t.Context(), conflicts.Request{
				Repo: "acme/widgets", FetchToken: token, Base: strings.Repeat("a", 40),
				Questions: []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
			})
			if err == nil {
				t.Fatal("worker HTTP error did not fail the conflict read")
			}
			_, tail, hasDiagnostic := strings.Cut(err.Error(), diagnostic)
			if !strings.Contains(err.Error(), "502") || !hasDiagnostic {
				t.Fatalf("worker error lost its failure status or safe diagnostic: %v", err)
			}
			if strings.Contains(err.Error(), token[:tc.clippedBytes]) {
				t.Fatal("conflict client exposed a credential fragment after repeated echoes shortened the worker error")
			}
			if len(diagnostic)+len(tail) > 512 {
				t.Fatalf("worker diagnostic has %d bytes, want at most 512", len(diagnostic)+len(tail))
			}
		})
	}
}

func TestAConflictWorkerHTTPErrorKeepsValidUTF8AtTheReadBoundary(t *testing.T) {
	t.Parallel()
	const token = "ghs_utf8_boundary_fixture_credential_not_in_body"
	const diagnostic = "worker refused fetch: "
	body := diagnostic + strings.Repeat("x", 511-len(diagnostic)) + "€" + "tail"
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(worker.Close)
	client := conflicts.NewClient(worker.URL, worker.Client())
	_, err := client.Conflicts(t.Context(), conflicts.Request{
		Repo: "acme/widgets", FetchToken: token, Base: strings.Repeat("a", 40),
		Questions: []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
	})
	if err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), diagnostic) {
		t.Fatalf("worker error = %v, want status 502 and safe leading diagnostic", err)
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("worker error contains invalid UTF-8: %q", err.Error())
	}
}

func TestAConflictWorkerClientScrubsConcurrentRequestsWithTheirOwnCredentials(t *testing.T) {
	t.Parallel()
	const conflictToken = "ghs_concurrent_conflict_fixture_credential"
	const forwardToken = "ghs_concurrent_forward_fixture_credential"
	const diagnostic = "fetch refused using"
	arrived := make(chan struct{})
	var calls atomic.Int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode worker request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1) == 2 {
			close(arrived)
		}
		select {
		case <-arrived:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprintf(w, "%s %s", diagnostic, req.FetchToken)
	}))
	t.Cleanup(worker.Close)
	client := conflicts.NewClient(worker.URL, worker.Client())
	results := make(chan error, 2)
	go func() {
		_, err := client.Conflicts(t.Context(), conflicts.Request{
			Repo: "acme/widgets", FetchToken: conflictToken, Base: strings.Repeat("a", 40),
			Questions: []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
		})
		results <- err
	}()
	go func() {
		_, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
			Repo: "acme/widgets", FetchToken: forwardToken, Base: strings.Repeat("a", 40),
			Pairs: []conflicts.ForwardMergePair{{From: strings.Repeat("1", 40), To: strings.Repeat("2", 40)}},
		})
		results <- err
	}()
	for range 2 {
		err := testwait.Receive(t, "both concurrent worker calls to return", results)
		if err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), diagnostic) {
			t.Errorf("concurrent worker error = %v, want status 502 and safe diagnostic", err)
		}
		if err != nil && (strings.Contains(err.Error(), conflictToken) || strings.Contains(err.Error(), forwardToken)) {
			t.Error("a shared client exposed a concurrent request's credential")
		}
	}
}

func TestAConflictWorkerAnswerReadErrorDoesNotExposeACredential(t *testing.T) {
	t.Parallel()
	const token = "ghs_answer_read_boundary_fixture_credential_must_not_leak"
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err == nil {
			_, _ = io.Copy(io.Discard, req.Body)
			_ = req.Body.Close()
		}
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n%s\r\n\r\n", token)
	}()

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := conflicts.NewClient("http://"+listener.Addr().String(), &http.Client{Transport: transport})
	_, err = client.Conflicts(t.Context(), conflicts.Request{
		Repo:       "acme/widgets",
		FetchToken: token,
		Base:       strings.Repeat("a", 40),
		Questions:  []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
	})
	testwait.Receive(t, "the peer to finish its malformed chunked trailer", served)
	if err == nil || !strings.Contains(err.Error(), "read the conflict worker's answer") {
		t.Fatalf("worker answer-read error = %v, want answer-read error", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatal("conflict client answer-read error exposed the request fetch credential")
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("worker answer-read error = %q, want [redacted] marker", err.Error())
	}
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		t.Fatalf("worker answer-read error unexpectedly unwrapped to %T", unwrapped)
	}
}

// TestWorkerKeepsTheFetchTokenOutOfItsFiles fetches with a token and finds it in no file the
// worker wrote, a failed fetch's answer included.
func TestWorkerKeepsTheFetchTokenOutOfItsFiles(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 1))
	defer server.Close()
	const token = "fetch-token-1f0c6a2b"
	// The token as git would write it: the value of the Authorization header the worker hands git.
	header := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	client := conflicts.NewClient(server.URL, server.Client())
	question := []conflicts.Question{{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}}
	r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", FetchToken: token, Base: o.SHA("main"), Questions: question})
	if err != nil {
		t.Fatal(err)
	}
	if r.Answers[0].Verdict != "conflict" {
		t.Fatalf("answer with a token: %+v", r.Answers[0])
	}
	r, err = client.Conflicts(t.Context(), conflicts.Request{Repo: "o/missing", FetchToken: token, Base: o.SHA("main"), Questions: question})
	if err != nil {
		t.Fatal(err)
	}
	if r.Answers[0].Verdict != "error" || strings.Contains(r.Answers[0].Error, token) || strings.Contains(r.Answers[0].Error, header) {
		t.Fatalf("answer of a failed fetch: %+v", r.Answers[0])
	}
	read := 0
	err = filepath.WalkDir(gitDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		if bytes.Contains(data, []byte(token)) || bytes.Contains(data, []byte(header)) {
			t.Errorf("%s holds the fetch token", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if read == 0 {
		t.Fatal("read no file of the worker's git directory")
	}
}

// TestWorkerFetchesOnlyWhatItLacks: a request's missing commits arrive in one fetch, and a fetch
// of commits just newer than one the clone holds transfers those commits alone, not their history.
func TestWorkerFetchesOnlyWhatItLacks(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	// A chain of 200 commits on main, one tree, each pushed under a fixture ref.
	links, parent := make([]mergewindowtest.ImportedCommit, 200), o.SHA("main")
	for i := range links {
		links[i] = mergewindowtest.ImportedCommit{Parent: parent, Message: fmt.Sprintf("chain %d", i)}
		parent = fmt.Sprintf("#%d", i)
	}
	chain := append([]string{o.SHA("main")}, o.Import(t, work, links...)...)
	o.Push(t, work, chain[1:]...)
	gitDir := t.TempDir()
	clone := filepath.Join(gitDir, "o", "r")
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 4))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	forward := func(base string, pairs ...conflicts.ForwardMergePair) {
		t.Helper()
		r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Answers {
			if a.Error != "" {
				t.Fatalf("pair %+v: %s", a.Pair, a.Error)
			}
		}
	}
	inPack := func() int {
		t.Helper()
		for _, line := range strings.Split(o.Git(t, clone, "count-objects", "-v"), "\n") {
			if value, ok := strings.CutPrefix(line, "in-pack: "); ok {
				n, err := strconv.Atoi(value)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		t.Fatal("git count-objects printed no in-pack line")
		return 0
	}
	last := len(chain) - 1
	forward(chain[last-3], conflicts.ForwardMergePair{From: chain[last-3], To: chain[last-3]})
	held := inPack()
	if held < 200 {
		t.Fatalf("the first fetch brought %d objects, want the chain's 200 commits and more: this test cannot see a fetch bring them again", held)
	}
	packs := count(t, clone, "objects/pack/*.pack")
	// Three pairs whose three newer commits the clone lacks: one fetch.
	forward(chain[last-3], conflicts.ForwardMergePair{From: chain[last-3], To: chain[last-2]}, conflicts.ForwardMergePair{From: chain[last-3], To: chain[last-1]}, conflicts.ForwardMergePair{From: chain[last-3], To: chain[last]})
	if got := count(t, clone, "objects/pack/*.pack"); got != packs+1 {
		t.Errorf("one request's three missing commits made %d packs, want 1", got-packs)
	}
	got := strings.Fields(o.Git(t, clone, "for-each-ref", "--format=%(objectname)", "refs/fetched/"))
	for _, sha := range chain[last-2:] {
		if !slices.Contains(got, sha) {
			t.Errorf("commit %s has no fetched ref: %v", sha, got)
		}
	}
	if got := inPack() - held; got > 10 {
		t.Errorf("fetching three commits just past what the clone holds brought %d objects, want those 3: the fetch sent the history again", got)
	}
}

// A clone whose setup stopped part of the way is answered from all the same: one whose git init
// ran and nothing after it, and a directory with no repository in it.
func TestWorkerRecoversAClonePartlyMade(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	req := conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}}}
	for name, partly := range map[string]func(t *testing.T, dir string){
		"init and no configuration": func(t *testing.T, dir string) {
			o.Git(t, filepath.Dir(dir), "init", "--bare", "--quiet", "--template=", "--", dir)
		},
		"a directory with no HEAD": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "config"), []byte("[core]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			gitDir := t.TempDir()
			dir := filepath.Join(gitDir, "o", "r")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			partly(t, dir)
			server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 1))
			defer server.Close()
			r, err := conflicts.NewClient(server.URL, server.Client()).Conflicts(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if a := r.Answers[0]; a.Verdict != conflicts.VerdictConflict {
				t.Fatalf("answer from a clone partly made: %+v, want conflict", a)
			}
		})
	}
}

// TestAnswersStayWithinTheirBounds: a Head that conflicts with Base in 5,000 files with
// 190-byte names answers with the first of them within 8 KiB of names (43 of them) and their
// count, and 64 such questions are read as one response; a Head that conflicts in 10 files with
// 2 KiB paths answers with the first of them within 8 KiB of names, and their count; and a Head
// that conflicts in 150 files with 8-byte names, 1,200 bytes in all, answers with exactly the
// first 100 and their count.
func TestAnswersStayWithinTheirBounds(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	// conflicting commits the files names on a root of main, then on that root a base and a head
	// that each change every one of them, and answers the base and the head.
	conflicting := func(names []string) (base, head string) {
		t.Helper()
		files := func(text string) map[string]string {
			files := make(map[string]string, len(names))
			for _, name := range names {
				files[name] = text + "\n"
			}
			return files
		}
		shas := o.Import(t, work,
			mergewindowtest.ImportedCommit{Parent: o.SHA("main"), Message: "root", Files: files("root")},
			mergewindowtest.ImportedCommit{Parent: "#0", Message: "main", Files: files("main")},
			mergewindowtest.ImportedCommit{Parent: "#0", Message: "head", Files: files("head")})
		root, base, head := shas[0], shas[1], shas[2]
		o.Push(t, work, root, base, head)
		return base, head
	}
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 8))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())

	long := strings.Repeat("x", 180)
	many := make([]string, 5000)
	for i := range many {
		many[i] = fmt.Sprintf("f%04d-%s.txt", i, long)
	}
	base, head := conflicting(many)
	questions := make([]conflicts.Question, 64)
	for i := range questions {
		questions[i] = conflicts.Question{Head: head, Protected: o.SHA("p11")}
	}
	r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: questions})
	if err != nil {
		t.Fatalf("64 questions with 5,000 files each: %v", err)
	}
	for _, a := range r.Answers {
		if a.Verdict != conflicts.VerdictChangeConflictsBase || a.FileCount != len(many) || len(a.Files) == 0 || len(a.Files) > 100 || a.Files[0] != many[0] {
			t.Fatalf("answer: %s with %d of %d files, first %q", a.Verdict, len(a.Files), a.FileCount, a.Files[:min(1, len(a.Files))])
		}
	}

	// Ten paths of about 2 KiB each: nine directories of 200 bytes, then the file.
	deep := strings.Repeat(strings.Repeat("d", 200)+"/", 9)
	wide := make([]string, 10)
	for i := range wide {
		wide[i] = fmt.Sprintf("%sf%02d-%s.txt", deep, i, long)
	}
	base, head = conflicting(wide)
	r, err = client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: o.SHA("p11")}}})
	if err != nil {
		t.Fatal(err)
	}
	a := r.Answers[0]
	size := 0
	for _, file := range a.Files {
		size += len(file)
	}
	if a.Verdict != conflicts.VerdictChangeConflictsBase || a.FileCount != len(wide) || len(a.Files) == 0 || size > 8<<10 || !slices.Equal(a.Files, wide[:len(a.Files)]) {
		t.Fatalf("answer: %s with %d of %d files in %d bytes, want the first of them within 8 KiB", a.Verdict, len(a.Files), a.FileCount, size)
	}

	// 150 names of 8 bytes, far within 8 KiB: only the 100-file cap keeps 100 of them.
	short := make([]string, 150)
	for i := range short {
		short[i] = fmt.Sprintf("s%03d.txt", i)
	}
	base, head = conflicting(short)
	r, err = client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: o.SHA("p11")}}})
	if err != nil {
		t.Fatal(err)
	}
	a = r.Answers[0]
	if a.Verdict != conflicts.VerdictChangeConflictsBase || a.FileCount != len(short) || !slices.Equal(a.Files, short[:100]) {
		t.Fatalf("answer: %s with %d of %d files, want exactly the first 100 of %d", a.Verdict, len(a.Files), a.FileCount, len(short))
	}
}

// TestClientSendsForwardMergePairs64AtATime: 130 pairs reach the worker as three requests of at most
// 64, and their answers come back in the pairs' order.
func TestClientSendsForwardMergePairs64AtATime(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	handler := conflicts.NewHandler(t.TempDir(), o.URL(), 4)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	names := []string{"main", "p11", "p12", "p14", "x_one", "p50", "m_conflict"}
	pairs := make([]conflicts.ForwardMergePair, 130)
	for i := range pairs {
		pairs[i] = conflicts.ForwardMergePair{From: o.SHA(names[i%len(names)]), To: o.SHA(names[(i/len(names))%len(names)])}
	}
	r, err := conflicts.NewClient(server.URL, server.Client()).ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: o.SHA("main"), Pairs: pairs})
	if err != nil {
		t.Fatalf("130 pairs: %v", err)
	}
	if got := requests.Load(); got != 3 {
		t.Errorf("130 pairs made %d requests, want 3", got)
	}
	if len(r.Answers) != len(pairs) {
		t.Fatalf("%d answers for %d pairs", len(r.Answers), len(pairs))
	}
	for i, a := range r.Answers {
		if a.Pair != pairs[i] || a.Error != "" {
			t.Fatalf("answer %d: %+v, want pair %+v answered", i, a, pairs[i])
		}
	}
}

// TestForwardMergesKeepsTheAnswersOfEveryRequestThatCompleted: 150 pairs make three requests, each
// carrying the call's deadline, and the worker refuses the second (503). The first's pairs keep
// their answers, each pair of the second has an error answer, and the call returns an error beside
// them. Where the worker answers the third, its pairs keep their answers too. Where the call's
// context ends while the worker holds the third, that request ends at once, and where it ends
// during the second, the third is never sent: either way each of the third's pairs has an error
// answer that says why, and no pair's answer is missing.
func TestForwardMergesKeepsTheAnswersOfEveryRequestThatCompleted(t *testing.T) {
	t.Parallel()
	pairs := make([]conflicts.ForwardMergePair, 150)
	for i := range pairs {
		pairs[i] = conflicts.ForwardMergePair{From: fmt.Sprintf("%040x", i), To: fmt.Sprintf("%040x", len(pairs)+i)}
	}
	answered := func(p conflicts.ForwardMergePair) conflicts.ForwardMergeAnswer {
		return conflicts.ForwardMergeAnswer{Pair: p, ForwardMergeOnly: true, ConflictMerges: []string{}}
	}
	for _, row := range []struct {
		name string
		// cancelsSecond: the worker ends the call's context as it refuses the second request.
		// holdsThird: the worker holds the third request until its context ends, which the test
		// then ends by ending the call's.
		cancelsSecond, holdsThird bool
		requests                  int
		// third is what each error answer of the third request's pairs says, "" where the worker
		// answers them.
		third string
	}{
		{name: "the worker answers the third", requests: 3},
		{name: "the context ends while the worker holds the third", holdsThird: true, requests: 3, third: context.Canceled.Error()},
		{name: "the context ends during the second", cancelsSecond: true, requests: 2, third: "sent no request"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			deadline := time.Now().Add(time.Hour)
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			defer cancel()
			var mu sync.Mutex
			var asked []conflicts.ForwardMergeRequest
			held := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req conflicts.ForwardMergeRequest
				err := json.NewDecoder(r.Body).Decode(&req)
				// Read to the body's end, so the server sees the client close the connection.
				_, _ = io.Copy(io.Discard, r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				asked = append(asked, req)
				n := len(asked)
				mu.Unlock()
				switch {
				case n == 2:
					if row.cancelsSecond {
						cancel()
					}
					http.Error(w, "the worker is busy", http.StatusServiceUnavailable)
					return
				case n == 3 && row.holdsThird:
					held <- struct{}{}
					<-r.Context().Done()
					return
				}
				res := conflicts.ForwardMergeResponse{Answers: make([]conflicts.ForwardMergeAnswer, 0, len(req.Pairs))}
				for _, p := range req.Pairs {
					res.Answers = append(res.Answers, answered(p))
				}
				_ = json.NewEncoder(w).Encode(res)
			}))
			t.Cleanup(server.Close)
			done := make(chan forwardCall, 1)
			go func() {
				res, err := conflicts.NewClient(server.URL, server.Client()).ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: "o/r", Base: strings.Repeat("a", 40), Pairs: pairs})
				done <- forwardCall{res, err}
			}()
			if row.holdsThird {
				testwait.Receive(t, "the third request to reach the worker", held)
				cancel()
			}
			got := testwait.Receive(t, "the call to return", done)
			if got.err == nil {
				t.Fatal("a call whose second request the worker refused returned no error")
			}
			if !row.cancelsSecond && !strings.Contains(got.err.Error(), "503") {
				t.Errorf("the call's error %q does not name the second request's 503", got.err)
			}
			if row.third != "" && !errors.Is(got.err, context.Canceled) {
				t.Errorf("the call's error %q is not its context's end", got.err)
			}
			if len(got.res.Answers) != len(pairs) {
				t.Fatalf("the call answered %d of %d pairs", len(got.res.Answers), len(pairs))
			}
			for i, a := range got.res.Answers {
				if i < 64 || i >= 128 && row.third == "" {
					if want := answered(pairs[i]); !answersEqual([]conflicts.ForwardMergeAnswer{a}, []conflicts.ForwardMergeAnswer{want}) {
						t.Fatalf("answer %d: %+v, want the worker's %+v", i, a, want)
					}
					continue
				}
				// whys holds what the answer's error may say, one of them at least.
				whys := []string{row.third}
				if i < 128 {
					// The second request's error is its 503, or, where the context ends during
					// it, either that or the context's end.
					whys = []string{"503"}
					if row.cancelsSecond {
						whys = append(whys, context.Canceled.Error())
					}
				}
				says := slices.ContainsFunc(whys, func(why string) bool { return strings.Contains(a.Error, why) })
				if a.Pair != pairs[i] || a.Error == "" || !says || a.ForwardMergeOnly || a.ConflictMerges != nil {
					t.Fatalf("answer %d: %+v, want pair %+v with an error saying one of %q, not forward-merge-only, with no conflict merges", i, a, pairs[i], whys)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) != row.requests {
				t.Fatalf("the call sent %d requests, want %d", len(asked), row.requests)
			}
			for i, req := range asked {
				if !req.Deadline.Equal(deadline) {
					t.Errorf("request %d carries the deadline %s, want the call's %s", i, req.Deadline, deadline)
				}
				if want := min(64, len(pairs)-64*i); len(req.Pairs) != want {
					t.Errorf("request %d carries %d pairs, want %d", i, len(req.Pairs), want)
				}
			}
		})
	}
}

// workerArrival is the moment the worker's clock in a deadline test, a clocktest.Fake
// (conflicts.NewHandlerOn), reads as the test's request with a deadline arrives.
var workerArrival = time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)

// deadlineAhead is how far past workerArrival the deadline of a deadline test's request is: past
// conflicts.DeadlineMargin, so the worker still has a moment to answer by and runs the pair work
// under a context that ends there. No time passes on the fake until the test moves it to that
// moment, once what the test holds is held and the pairs it holds nothing of have answered.
const deadlineAhead = time.Minute

// TestADeadlineAnswersARemergeStillRunningWithAnError: a forward-merge request whose deadline comes
// while the re-merge of one of its three pairs is held (conflicts.PauseRemerge) is answered once the
// worker's clock, a clocktest.Fake, reaches the deadline less the margin, before the deadline
// itself. The test moves the fake there only once the held re-merge has reached its hold and the
// other two pairs' answers have counted. The held pair has an error answer that names the deadline
// and lists no conflict merges, and the other two have the answers a request with no deadline gets,
// in the request's order. Once the hold is let go, the held pair's answer counts for nothing, and
// the stopped re-merge keeps no verdict: the next request for that pair re-merges it again and gets
// its answer.
//
//nolint:paralleltest // it sets the package variable remergePause (conflicts.PauseRemerge).
func TestADeadlineAnswersARemergeStillRunningWithAnError(t *testing.T) {
	// The test logs where its time goes, the shared fixture's span and the rest's: the worker's own
	// log lines mark no end of the fixture, and go test -json gives a parallel test other tests' lines.
	start := time.Now()
	o := mergewindowtest.NewOrigin(t)
	fixture := time.Since(start)
	base := o.SHA("main")
	pairs := deadlinePairs(t, o)
	want := forwardWithNoDeadline(t, o, base, pairs)
	fake := clocktest.New(workerArrival)
	puts := make(chan pairPut, len(pairs))
	h := conflicts.NewHandlerOn(t.TempDir(), o.URL(), len(pairs), fake, observePuts(puts))
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	// The clone takes every pair's commits and keeps the first and third pairs' re-merges; the
	// held pair's range here is empty, so nothing re-merges its merge yet.
	forwardAnswered(t, client, base, []conflicts.ForwardMergePair{pairs[0], {From: pairs[1].To, To: pairs[1].To}, pairs[2]})
	reached, release := conflicts.PauseRemerge(t, pairs[1].To)
	// Before PauseRemerge restores the shared pause: let the held re-merge go, end the requests,
	// then join the pair work, which WaitForwardMerges does once h answers no request.
	t.Cleanup(func() {
		release()
		server.Close()
		conflicts.WaitForwardMerges(h)
	})
	deadline := workerArrival.Add(deadlineAhead)
	called := forwardWithDeadline(t, client, base, pairs, deadline)
	testwait.Receive(t, "the re-merge of "+pairs[1].To+" to reach its hold", reached)
	counted := make(map[int]bool)
	for range 2 {
		put := testwait.Receive(t, "the answers of the pairs the test holds nothing of to count", puts)
		counted[put.k] = put.kept
	}
	if !counted[0] || !counted[2] {
		t.Fatalf("the answers put, by pair, and whether each counted, before the worker's clock reached the moment to answer by: %v, want those of pairs 0 and 2, each counted", counted)
	}
	respondBy := deadline.Add(-conflicts.DeadlineMargin)
	fake.AwaitArmedAt(t, "the pair work's deadline, the request's less the margin", respondBy)
	fake.Set(respondBy)
	got := testwait.Receive(t, "the response, once the worker's clock reached the moment to answer by", called)
	if got.err != nil {
		t.Fatalf("the request with a deadline: %v", got.err)
	}
	if len(got.res.Answers) != len(pairs) {
		t.Fatalf("%d answers for %d pairs", len(got.res.Answers), len(pairs))
	}
	requireLateAnswer(t, got.res.Answers[1], pairs[1], deadline)
	if kept := []conflicts.ForwardMergeAnswer{got.res.Answers[0], got.res.Answers[2]}; !answersEqual(kept, []conflicts.ForwardMergeAnswer{want[0], want[2]}) {
		t.Fatalf("the answers of the pairs held nothing of:\n  got:  %+v\n  want: %+v", kept, []conflicts.ForwardMergeAnswer{want[0], want[2]})
	}
	release()
	if put := testwait.Receive(t, "the held pair's answer, once its re-merge was let go", puts); put.k != 1 || put.kept {
		t.Fatalf("pair %d's answer, put once the held re-merge was let go, counted: %t; want pair 1's, not counted, since the pair work's context had ended", put.k, put.kept)
	}
	again := forwardAnswered(t, client, base, pairs[1:2])
	select {
	case <-reached:
	default:
		t.Fatal("the next request for the held pair re-merged nothing: the stopped re-merge kept a verdict")
	}
	if !answersEqual(again, want[1:2]) {
		t.Fatalf("the held pair's answer once let go: %+v, want %+v", again, want[1:2])
	}
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

// TestADeadlineAnswersAPairBehindTheFetchLock: a forward-merge request whose pair waits for the
// repository's fetch lock, which the test holds (conflicts.HoldFetch) from before the request until
// after its response, is answered once the worker's clock, a clocktest.Fake, reaches the deadline
// less the margin, before the deadline itself, with an error answer that names it. Nothing on the
// pair work's way to that lock reads its context, so the work waits there whether the test's move
// of the fake comes before it gets there or after. Once the test lets the lock go, the pair's work
// ends with no fetch, since its context ended with the move, and the next request for the pair
// fetches its commits and gets its answer.
func TestADeadlineAnswersAPairBehindTheFetchLock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	o := mergewindowtest.NewOrigin(t)
	fixture := time.Since(start)
	base := o.SHA("main")
	fake := clocktest.New(workerArrival)
	h := conflicts.NewHandlerOn(t.TempDir(), o.URL(), 1, fake, nil)
	// Its cleanup runs after the lock's, which lets the held work go, and the server's close.
	t.Cleanup(func() { conflicts.WaitForwardMerges(h) })
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	// The repository, whose fetch lock the test holds, and its clone.
	forwardAnswered(t, client, base, []conflicts.ForwardMergePair{{From: base, To: base}})
	fetches := func() int64 {
		st, _ := conflicts.Stats(h, "o/r")
		return st.Git["fetch"].Calls
	}
	fetched := fetches()
	release := conflicts.HoldFetch(t, h, "o/r")
	// The clone lacks m_far, so the pair's work waits for the lock to fetch it.
	pair := conflicts.ForwardMergePair{From: base, To: o.SHA("m_far")}
	deadline := workerArrival.Add(deadlineAhead)
	called := forwardWithDeadline(t, client, base, []conflicts.ForwardMergePair{pair}, deadline)
	respondBy := deadline.Add(-conflicts.DeadlineMargin)
	fake.AwaitArmedAt(t, "the pair work's deadline, the request's less the margin", respondBy)
	fake.Set(respondBy)
	got := testwait.Receive(t, "the response, once the worker's clock reached the moment to answer by", called)
	if got.err != nil {
		t.Fatalf("the request with a deadline: %v", got.err)
	}
	if len(got.res.Answers) != 1 {
		t.Fatalf("%d answers for 1 pair", len(got.res.Answers))
	}
	requireLateAnswer(t, got.res.Answers[0], pair, deadline)
	release()
	testwait.Returns(t, "the pair's work, let go of the fetch lock, to end", func() { conflicts.WaitForwardMerges(h) })
	if n := fetches() - fetched; n != 0 {
		t.Fatalf("the pair's work ran %d fetches once the lock was let go, want none: its context had ended", n)
	}
	forwardAnswered(t, client, base, []conflicts.ForwardMergePair{pair})
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

// TestAGitWhoseChildHoldsItsOutputReturnsWithinItsWaitDelay: a forward-merge pair whose re-merge
// needs file contents the blobless clone lacks starts a lazy fetch, whose upload-pack is a stub the
// clone's configuration names (remote.origin.uploadpack): the stub holds the output that git
// merge-tree and that fetch share, and waits on a fifo the test holds. Once the stub has started,
// the test moves the worker's clock, a clocktest.Fake, to the deadline less the margin: that move
// ends the pair work's context, which kills git merge-tree, and the request is answered with an
// error answer that names the deadline. git merge-tree returns once its wait for that output has
// run its bound (conflicts.SetGitWaitDelay), no sooner and not much later, while the stub still
// holds it, and the stopped re-merge keeps no verdict: once the stub is let go, the next request
// for the pair runs git merge-tree again and gets its answer.
//
//nolint:paralleltest // it sets the package variable gitWaitDelay, and it bounds on the wall clock the span from the move to git merge-tree's return, against that wait.
func TestAGitWhoseChildHoldsItsOutputReturnsWithinItsWaitDelay(t *testing.T) {
	start := time.Now()
	// os/exec's wait for the output runs on the wall clock, so the test shortens the worker's 10 s.
	const gitWaitDelay = 100 * time.Millisecond
	conflicts.SetGitWaitDelay(t, gitWaitDelay)
	o := mergewindowtest.NewOrigin(t)
	fixture := time.Since(start)
	work := o.Clone(t)
	main := o.SHA("main")
	// Two edits of s.txt far apart merge cleanly.
	from := o.Commit(t, work, main, "edit s1", map[string]string{"s.txt": bodyLines("s", map[int]string{1: "s1 from"})})
	base := o.Commit(t, work, main, "edit s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	// to merges base into from, so re-merging its parents merges the contents of s.txt.
	o.Git(t, work, "checkout", "--quiet", "--detach", from)
	o.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
	to := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, to)
	pair := conflicts.ForwardMergePair{From: from, To: to}

	fake := clocktest.New(workerArrival)
	puts := make(chan pairPut, 1)
	gitDir := t.TempDir()
	h := conflicts.NewHandlerOn(gitDir, o.URL(), 1, fake, observePuts(puts))
	server := httptest.NewServer(h)
	// Every git of h reads gitWaitDelay, so this cleanup, which runs after the fifo's close lets the
	// stub go and before SetGitWaitDelay's restore, ends each goroutine of h that can still run
	// git: the requests, then the pair work that outlives its response, then the maintenance passes
	// either starts.
	t.Cleanup(func() {
		server.Close()
		conflicts.WaitForwardMerges(h)
		conflicts.WaitMaintenance(h)
	})
	client := conflicts.NewClient(server.URL, server.Client())
	// The clone takes the pair's commits and trees and no file contents: a range of no commits
	// re-merges nothing.
	forwardAnswered(t, client, base, []conflicts.ForwardMergePair{{From: to, To: to}})

	dir := t.TempDir()
	started, ended, fifo := filepath.Join(dir, "started"), filepath.Join(dir, "ended"), filepath.Join(dir, "go-ahead")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	// The test holds the fifo open for writing, so the stub's open of it returns and its read
	// waits until the test closes it.
	hold, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	letGo := sync.OnceFunc(func() { _ = hold.Close() })
	t.Cleanup(letGo)
	stub := filepath.Join(dir, "upload-pack")
	script := fmt.Sprintf("#!/bin/sh\n: > %s\nread -r line < %s\n: > %s\nexit 1\n", shellword.Word(started), shellword.Word(fifo), shellword.Word(ended))
	if err := testexec.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(gitDir, "o", "r")
	o.Git(t, clone, "config", "remote.origin.uploadpack", shellword.Word(stub))
	mergeTrees := func() int64 {
		st, _ := conflicts.Stats(h, "o/r")
		return st.Git["merge-tree"].Calls
	}
	before := mergeTrees()

	deadline := workerArrival.Add(deadlineAhead)
	called := forwardWithDeadline(t, client, base, []conflicts.ForwardMergePair{pair}, deadline)
	testwait.Until(t, "the re-merge's lazy fetch to start its upload-pack, which holds git merge-tree's output", func() (string, bool) {
		_, err := os.Stat(started)
		return fmt.Sprint(err), err == nil
	})
	respondBy := deadline.Add(-conflicts.DeadlineMargin)
	fake.AwaitArmedAt(t, "the pair work's deadline, the request's less the margin", respondBy)
	// The meter starts here, and OnTimeWithin counts only the stalls between moved and git
	// merge-tree's return, none of the setup's. moved is read before the move ends the context,
	// and os/exec arms its wait for the output only once it sees that end.
	meter := testwait.StartStallMeter(t)
	moved := time.Now()
	fake.Set(respondBy)
	// From the move on the test waits here first, so it reads the end where the pair's answer is
	// put, the step after git merge-tree returned, with no poll.
	if put := testwait.Receive(t, "the held pair's answer, once git merge-tree returned", puts); put.k != 0 || put.kept {
		t.Fatalf("pair %d's answer, put once git merge-tree returned, counted: %t; want pair 0's, not counted, since the move had ended the pair work's context", put.k, put.kept)
	}
	// Between the move and that put, the context's end reaching os/exec, the kill, the wait's
	// timer, the close of the pipes and the pair's return each wait for a goroutine to run: a few
	// ms in all, each wait shorter than the meter's 5 ms tick, which it does not count. 20 ms of
	// slack covers them, a fifth of the 100 ms that a wait of twice its bound adds.
	took := testwait.OnTimeWithin(t, meter, "git merge-tree, once the move ended its context", moved, gitWaitDelay, 20*time.Millisecond)
	// A git merge-tree whose output was held the whole wait returns no sooner than gitWaitDelay
	// after moved, since its wait begins after moved: a sooner return waited less than its bound,
	// or for no held output.
	if took < gitWaitDelay {
		t.Fatalf("git merge-tree returned %s after the move ended its context, before its %s wait for its output ran out: its wait is shorter than its bound, or nothing held that output", took, gitWaitDelay)
	}
	if _, err := os.Stat(ended); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the stub had ended before git merge-tree returned (%v): this test held no output", err)
	}
	got := testwait.Receive(t, "the response, once the worker's clock reached the moment to answer by", called)
	if got.err != nil {
		t.Fatalf("the request with a deadline: %v", got.err)
	}
	if len(got.res.Answers) != 1 {
		t.Fatalf("%d answers for 1 pair", len(got.res.Answers))
	}
	requireLateAnswer(t, got.res.Answers[0], pair, deadline)
	letGo()
	testwait.Until(t, "the stub, let go, to end", func() (string, bool) {
		_, err := os.Stat(ended)
		return fmt.Sprint(err), err == nil
	})
	o.Git(t, clone, "config", "--unset", "remote.origin.uploadpack")
	again := forwardAnswered(t, client, base, []conflicts.ForwardMergePair{pair})
	if a := again[0]; !a.ForwardMergeOnly || len(a.ConflictMerges) != 0 {
		t.Fatalf("the pair once the stub is gone: %+v, want one that only merges the base, with no conflict merges", a)
	}
	if n := mergeTrees() - before; n != 2 {
		t.Fatalf("git merge-tree ran %d times, want 2: the stopped re-merge and the next request's, since the stopped one kept no verdict", n)
	}
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

// TestAForwardMergeRequestWithNoDeadlineWaitsForEveryPair: a forward-merge request with no
// deadline, and one whose deadline has passed when it arrives, are answered once every pair is, as
// a worker that reads no deadline answers them. With the re-merge of one pair held
// (conflicts.PauseRemerge) until the test lets it go, the response holds that pair's answer, which
// the worker has only after the hold, beside the others', each the answer a worker with nothing
// held gives.
//
//nolint:paralleltest // it sets the package variable remergePause (conflicts.PauseRemerge).
func TestAForwardMergeRequestWithNoDeadlineWaitsForEveryPair(t *testing.T) {
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	pairs := deadlinePairs(t, o)
	want := forwardWithNoDeadline(t, o, base, pairs)
	for _, row := range []struct {
		name     string
		deadline time.Time
	}{
		{name: "with no deadline"},
		{name: "with a deadline already past", deadline: time.Now().Add(-time.Hour)},
	} {
		t.Run(row.name, func(t *testing.T) {
			reached, release := conflicts.PauseRemerge(t, pairs[1].To)
			server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), len(pairs)))
			// Release and finish the request before PauseRemerge restores the shared pause.
			t.Cleanup(func() {
				release()
				server.Close()
			})
			body, err := json.Marshal(conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs, Deadline: row.deadline})
			if err != nil {
				t.Fatal(err)
			}
			if carries := bytes.Contains(body, []byte(`"deadline"`)); carries == row.deadline.IsZero() {
				t.Fatalf("the request %s carries a deadline: %v, want %v", body, carries, !row.deadline.IsZero())
			}
			type response struct {
				answers []conflicts.ForwardMergeAnswer
				err     error
			}
			responded := make(chan response, 1)
			go func() {
				res, err := server.Client().Post(server.URL+"/v1/forward-merges", "application/json", bytes.NewReader(body))
				if err != nil {
					responded <- response{err: err}
					return
				}
				defer res.Body.Close()
				if res.StatusCode != http.StatusOK {
					responded <- response{err: fmt.Errorf("the worker answered %s", res.Status)}
					return
				}
				var got conflicts.ForwardMergeResponse
				err = json.NewDecoder(res.Body).Decode(&got)
				responded <- response{answers: got.Answers, err: err}
			}()
			testwait.Receive(t, "the re-merge of "+pairs[1].To+" to reach its hold", reached)
			release()
			got := testwait.Receive(t, "the response", responded)
			if got.err != nil {
				t.Fatal(got.err)
			}
			if !answersEqual(got.answers, want) {
				t.Fatalf("answers:\n  got:  %+v\n  want: %+v", got.answers, want)
			}
		})
	}
}

// TestAnAnswerPutOnceThePairWorkEndedCountsAsNone: the collector of a forward-merge request's
// answers (conflicts.ForwardAnswers) keeps each answer put while the pair work's context is live,
// an error answer among them, and drops one put once that context has ended, even where it comes
// before the answers are taken: a pair whose work that end stopped answers the context's error,
// which must not stand in for the answer that names the deadline. Each pair with no answer kept
// has that answer, and every answer stands in the request's order.
func TestAnAnswerPutOnceThePairWorkEndedCountsAsNone(t *testing.T) {
	t.Parallel()
	pairs := make([]conflicts.ForwardMergePair, 4)
	for i := range pairs {
		pairs[i] = conflicts.ForwardMergePair{From: fmt.Sprintf("%040x", i), To: fmt.Sprintf("%040x", len(pairs)+i)}
	}
	work, end := context.WithCancel(t.Context())
	defer end()
	put, take := conflicts.ForwardAnswers(work, len(pairs))
	timely := []conflicts.ForwardMergeAnswer{
		{Pair: pairs[0], ForwardMergeOnly: true, ConflictMerges: []string{}},
		{Pair: pairs[1], Error: "the fetch of the pair's commits failed"},
	}
	put(0, timely[0])
	put(1, timely[1])
	end()
	// What a pair's work that the context's end stopped answers (execute): the context's error.
	put(2, conflicts.ForwardMergeAnswer{Pair: pairs[2], Error: work.Err().Error()})
	deadline := time.Now().Add(time.Hour)
	got := take(pairs, deadline)
	if len(got) != len(pairs) {
		t.Fatalf("%d answers for %d pairs", len(got), len(pairs))
	}
	if !answersEqual(got[:2], timely) {
		t.Fatalf("the answers put while the pair work's context was live:\n  got:  %+v\n  want: %+v", got[:2], timely)
	}
	// The third pair's answer came once the context had ended, and the fourth has none.
	for k := 2; k < len(pairs); k++ {
		requireLateAnswer(t, got[k], pairs[k], deadline)
	}
}

// TestMaintenanceKeepsTheRefsOfTheLatestFetches: with room for two fetched refs, a pass keeps the
// refs of the two commits fetched last, whatever their commit dates say: a commit dated 2099 and
// fetched first loses its ref.
//
//nolint:paralleltest // it sets the package variables maintainEvery and keepFetchedRefs.
func TestMaintenanceKeepsTheRefsOfTheLatestFetches(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1)
	conflicts.SetKeepFetchedRefs(t, 2)
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	tree := o.Git(t, work, "rev-parse", main+"^{tree}")
	dated := func(date, message string) string {
		t.Helper()
		sha := o.GitWithEnv(t, work, []string{"GIT_COMMITTER_DATE=" + date}, "commit-tree", "-p", main, "-m", message, tree)
		o.Push(t, work, sha)
		return sha
	}
	future := dated("2099-01-01T00:00:00Z", "dated 2099, fetched first")
	second := dated("2001-01-01T00:00:00Z", "fetched second")
	third := dated("2002-01-01T00:00:00Z", "fetched third")
	gitDir := t.TempDir()
	h := conflicts.NewHandler(gitDir, o.URL(), 1)
	t.Cleanup(func() { conflicts.WaitMaintenance(h) })
	server := httptest.NewServer(h)
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	for _, sha := range []string{future, second, third} {
		r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: main, Pairs: []conflicts.ForwardMergePair{{From: sha, To: sha}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Answers[0].Error != "" {
			t.Fatalf("pair %s: %s", sha, r.Answers[0].Error)
		}
		// A pass that falls due while another runs starts none, so each fetch waits for the passes
		// before it to end: the pass the last fetch starts then prunes after that fetch.
		conflicts.WaitMaintenance(h)
	}
	got := strings.Fields(o.Git(t, filepath.Join(gitDir, "o", "r"), "for-each-ref", "--format=%(objectname)", "refs/fetched/"))
	want := []string{second, third}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("fetched refs after the passes: %q, want those of the last two fetches %q (2099's is %s)", got, want, future)
	}
}

// TestAPassInItsRepackHoldsNoQuestionOff: while a maintenance pass is stopped in its repack, a new
// request at the same base, whose commits the clone lacks, gets the answers NewUnchangedHandler
// gives. Once the pass ends, Stats lists it, counting the stop in the time it ran and not in the
// time it held the questions off.
//
//nolint:paralleltest // it sets the package variable maintainEvery and the repack pause.
func TestAPassInItsRepackHoldsNoQuestionOff(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	changed := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
	changedServer := httptest.NewServer(changed)
	t.Cleanup(changedServer.Close)
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	// Its cleanup runs first and lets a stopped pass go, so the servers can close.
	reached, release := conflicts.PauseRepack(t)
	askBoth := func(qs ...conflicts.Question) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		req := conflicts.Request{Repo: "o/r", Base: base, Questions: qs}
		got, err := changedClient.Conflicts(ctx, req)
		if err != nil {
			t.Fatalf("the changed handler: %v", err)
		}
		want, err := unchangedClient.Conflicts(ctx, req)
		if err != nil {
			t.Fatalf("the unchanged handler: %v", err)
		}
		if !answersEqual(got.Answers, want.Answers) {
			t.Fatalf("answers:\n  changed:   %+v\n  unchanged: %+v", got.Answers, want.Answers)
		}
	}

	// Loose objects and kept landings, which the pass keeps.
	askBoth(conflicts.Question{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}, conflicts.Question{Head: o.SHA("m_moved"), Protected: o.SHA("p12")})
	if err := conflicts.MaintainAfter(changed, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	f, err := changedClient.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: base, To: base}}})
	if err != nil {
		t.Fatal(err)
	}
	if f.Answers[0].Error != "" {
		t.Fatalf("the forward-merge answer that starts the pass: %+v", f.Answers[0])
	}
	testwait.Receive(t, "a maintenance pass to reach its repack", reached)
	stopped := time.Now()

	// A fetch and comparisons while the pass is stopped in its repack.
	askBoth(conflicts.Question{Head: o.SHA("m_samename"), Protected: o.SHA("p17")}, conflicts.Question{Head: o.SHA("m_apart"), Protected: o.SHA("p12")})
	if st, _ := conflicts.Stats(changed, "o/r"); len(st.Maintenance) != 0 {
		t.Fatalf("Stats lists %+v before the stopped pass ends", st.Maintenance)
	}
	// Stop the pass for a second at least, far longer than it holds the store.
	time.Sleep(time.Second - time.Since(stopped))
	blocked := time.Since(stopped)
	release()
	conflicts.WaitMaintenance(changed)

	st, ok := conflicts.Stats(changed, "o/r")
	if !ok {
		t.Fatal("Stats has no o/r")
	}
	if len(st.Maintenance) != 1 {
		t.Fatalf("Stats lists %d passes, want 1: %+v", len(st.Maintenance), st.Maintenance)
	}
	p := st.Maintenance[0]
	if p.Error != "" || p.Started.After(stopped) {
		t.Fatalf("pass %+v, want one without error that started before it stopped at %s", p, stopped)
	}
	if p.HeldSeconds > p.TotalSeconds {
		t.Fatalf("pass held the questions off %gs of the %gs it ran", p.HeldSeconds, p.TotalSeconds)
	}
	if p.TotalSeconds < p.HeldSeconds+blocked.Seconds() || p.HeldSeconds >= blocked.Seconds() {
		t.Fatalf("pass held %gs and ran %gs, want the %gs stop in the time it ran and not in the time it held", p.HeldSeconds, p.TotalSeconds, blocked.Seconds())
	}
	if c := st.Git["pack-objects"]; c.Calls != 1 || c.Seconds <= 0 {
		t.Fatalf("git pack-objects stats %+v, want the pass's one roll-up", c)
	}
	if c := st.Git["fetch"]; c.Calls < 2 || c.Seconds <= 0 {
		t.Fatalf("git fetch stats %+v, want the two requests' fetches", c)
	}
}

// TestMaintainAfterPlacesOnePass: MaintainAfter refuses a handler of another kind, a repository
// the handler does not hold and fewer than one unit. Placed one unit ahead, it makes the next
// request start exactly one pass, which Stats lists once it ends.
//
//nolint:paralleltest // it sets the package variable maintainEvery.
func TestMaintainAfterPlacesOnePass(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	h := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(h) })
	server := httptest.NewServer(h)
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	ask := func(qs ...conflicts.Question) {
		t.Helper()
		r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: qs})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Answers {
			if a.Verdict == conflicts.VerdictError {
				t.Fatalf("a question has no answer: %+v", a)
			}
		}
	}
	passes := func() int {
		t.Helper()
		conflicts.WaitMaintenance(h)
		st, ok := conflicts.Stats(h, "o/r")
		if !ok {
			t.Fatal("Stats has no o/r")
		}
		return len(st.Maintenance)
	}

	if err := conflicts.MaintainAfter(h, "o/r", 1); err == nil {
		t.Fatal("MaintainAfter placed a pass in a repository the handler does not hold yet")
	}
	if _, ok := conflicts.Stats(h, "o/r"); ok {
		t.Fatal("Stats answered a repository the handler does not hold yet")
	}
	ask(conflicts.Question{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")})
	if n := passes(); n != 0 {
		t.Fatalf("%d passes before MaintainAfter, want 0", n)
	}
	for _, units := range []int64{0, -1} {
		if err := conflicts.MaintainAfter(h, "o/r", units); err == nil {
			t.Fatalf("MaintainAfter accepted %d units", units)
		}
	}
	if err := conflicts.MaintainAfter(h, "o/x", 1); err == nil {
		t.Fatal("MaintainAfter accepted a repository the handler does not hold")
	}
	if err := conflicts.MaintainAfter(http.NotFoundHandler(), "o/r", 1); err == nil {
		t.Fatal("MaintainAfter accepted a handler of another kind")
	}
	if _, ok := conflicts.Stats(http.NotFoundHandler(), "o/r"); ok {
		t.Fatal("Stats answered a handler of another kind")
	}
	if n := passes(); n != 0 {
		t.Fatalf("%d passes after refused MaintainAfter calls, want 0", n)
	}

	if err := conflicts.MaintainAfter(h, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	// One request of several units: a fetch and two comparisons.
	ask(conflicts.Question{Head: o.SHA("m_moved"), Protected: o.SHA("p12")}, conflicts.Question{Head: o.SHA("m_samename"), Protected: o.SHA("p17")})
	if n := passes(); n != 1 {
		t.Fatalf("%d passes after MaintainAfter(1) and one request, want 1", n)
	}
	ask(conflicts.Question{Head: o.SHA("m_new"), Protected: o.SHA("p11")})
	if n := passes(); n != 1 {
		t.Fatalf("%d passes after a further request, want still 1", n)
	}
}

// TestMaintenanceRepackKeepsEmptyObjectDirsWhileComparisonsRun pins the race between a lock-free
// maintenance repack and a concurrent comparison writing a loose object: git's create_tmpfile
// creates an empty objects/<xx> fanout directory before opening tmp_obj_XXXXXX inside it, so a
// repack that runs prune-packed (rmdir) without holding the object store's write lock removes
// that directory under the comparison and makes git merge-tree fail with
// "unable to create temporary file: No such file or directory". A forward-merge answer on p14
// before the pass fetches a second small pack, so the pass has packs to roll up.
//
//nolint:paralleltest // it sets the package variables maintainEvery and repackPause.
func TestMaintenanceRepackKeepsEmptyObjectDirsWhileComparisonsRun(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	gitDir := t.TempDir()
	h := conflicts.NewHandler(gitDir, o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(h) })
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	reached, releaseRepack := conflicts.PauseRepack(t)

	res, err := client.Conflicts(t.Context(), conflicts.Request{
		Repo:      "o/r",
		Base:      base,
		Questions: []conflicts.Question{{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Answers[0].Verdict == conflicts.VerdictError {
		t.Fatalf("setup question failed: %+v", res.Answers[0])
	}
	fetched, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
		Repo:  "o/r",
		Base:  base,
		Pairs: []conflicts.ForwardMergePair{{From: o.SHA("p14"), To: o.SHA("p14")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fetched.Answers[0].Error != "" {
		t.Fatalf("forward-merge answer that fetches a second small pack: %+v", fetched.Answers[0])
	}

	objectsDir := filepath.Join(gitDir, "o", "r", "objects")
	var emptyDir string
	for b := range 256 {
		cand := filepath.Join(objectsDir, fmt.Sprintf("%02x", b))
		if _, err := os.Stat(cand); errors.Is(err, fs.ErrNotExist) {
			emptyDir = cand
			break
		}
	}
	if emptyDir == "" {
		t.Fatal("every objects/<xx> fanout directory already exists before test setup")
	}

	if err := conflicts.MaintainAfter(h, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	f, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
		Repo:  "o/r",
		Base:  base,
		Pairs: []conflicts.ForwardMergePair{{From: base, To: base}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.Answers[0].Error != "" {
		t.Fatalf("forward-merge answer that starts the pass: %+v", f.Answers[0])
	}
	testwait.Receive(t, "maintenance pass reaching its repack", reached)

	releaseStore := conflicts.HoldObjectStore(t, h, "o/r")
	if err := os.Mkdir(emptyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	releaseRepack()

	testwait.Until(t, "lock-free roll-up finishing while a comparison holds the object-store read lock", func() (int64, bool) {
		st, ok := conflicts.Stats(h, "o/r")
		if !ok {
			return 0, false
		}
		calls := st.Git["pack-objects"].Calls
		return calls, calls >= 1
	})

	if _, err := os.Stat(emptyDir); err != nil {
		releaseStore()
		t.Fatalf("lock-free repack removed empty loose-object directory %s while a comparison held the object-store read lock: %v", filepath.Base(emptyDir), err)
	}
	releaseStore()
	conflicts.WaitMaintenance(h)

	st, ok := conflicts.Stats(h, "o/r")
	if !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error != "" {
		t.Fatalf("maintenance stats after pass = %+v (ok=%v), want 1 pass with no error", st.Maintenance, ok)
	}
}

// TestMaintenanceReplacesOldPacksAndKeepsConcurrentFetchPacks checks that a maintenance pass on a
// clone with several fetched packs writes one new promisor pack, removes every pack it rolled up
// of those listed before its roll-up and keeps the others' files, preserves a pack added by a
// fetch while the pass was paused before its roll-up, deletes no loose object, and still answers
// every question from the maintained clone alone (origin moved away), whose first request moves
// the loose objects aside, identically to NewUnchangedHandler.
//
//nolint:paralleltest // it sets the package variables maintainEvery and repackPause.
func TestMaintenanceReplacesOldPacksAndKeepsConcurrentFetchPacks(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	gitDir := t.TempDir()
	changed := conflicts.NewHandler(gitDir, o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
	changedServer := httptest.NewServer(changed)
	t.Cleanup(changedServer.Close)
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	reached, releaseRepack := conflicts.PauseRepack(t)

	objectsDir := filepath.Join(gitDir, "o", "r", "objects")
	packDir := filepath.Join(objectsDir, "pack")

	ask := func(client *conflicts.Client, qs ...conflicts.Question) []conflicts.Answer {
		t.Helper()
		r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: qs})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Answers {
			if a.Verdict == conflicts.VerdictError {
				t.Fatalf("question failed: %+v", a)
			}
		}
		return r.Answers
	}

	q1 := conflicts.Question{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}
	q2 := conflicts.Question{Head: o.SHA("m_moved"), Protected: o.SHA("p12")}
	q3 := conflicts.Question{Head: o.SHA("m_samename"), Protected: o.SHA("p17")}
	q4 := conflicts.Question{Head: o.SHA("m_apart"), Protected: o.SHA("p12")}
	allQuestions := []conflicts.Question{q1, q2, q3, q4}

	// Two separate fetches before maintenance so the clone holds several packs.
	ask(changedClient, q1)
	ask(changedClient, q2)
	oldPacks := clonePacks(t, packDir)
	checkPromisors(t, packDir, oldPacks)
	rolled := rolledPacks(oldPacks)
	if len(rolled) < 2 {
		t.Fatalf("the %d packs the fetches before maintenance left roll %d, so this test cannot see a pass roll them", len(oldPacks), len(rolled))
	}

	// Start a pass and stop it just before stage b's roll-up (after stage a listed oldPacks).
	if err := conflicts.MaintainAfter(changed, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	f, err := changedClient.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
		Repo:  "o/r",
		Base:  base,
		Pairs: []conflicts.ForwardMergePair{{From: base, To: base}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.Answers[0].Error != "" {
		t.Fatalf("forward-merge answer that starts the pass: %+v", f.Answers[0])
	}
	testwait.Receive(t, "maintenance pass reaching its repack", reached)

	// Fetch commits the clone lacks while the pass is paused before its roll-up.
	ask(changedClient, q3, q4)
	added := addedPacks(clonePacks(t, packDir), oldPacks)
	if len(added) == 0 {
		t.Fatal("fetch while paused before the roll-up added no new pack")
	}
	loose := looseObjects(t, objectsDir)
	if len(loose) == 0 {
		t.Fatal("the comparisons left no loose object, so this test cannot see the pass keep them")
	}

	releaseRepack()
	conflicts.WaitMaintenance(changed)

	st, ok := conflicts.Stats(changed, "o/r")
	if !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error != "" {
		t.Fatalf("maintenance stats = %+v (ok=%v), want 1 pass with no error", st.Maintenance, ok)
	}
	if got := looseObjects(t, objectsDir); !slices.Equal(got, loose) {
		t.Fatalf("%d loose objects after the maintenance pass, want the %d before it: a pass deletes none", len(got), len(loose))
	}

	afterPacks := clonePacks(t, packDir)
	checkPromisors(t, packDir, afterPacks)
	checkRemoved(t, packDir, rolled)
	for stem, old := range oldPacks {
		if p, ok := afterPacks[stem]; !rolled[stem] && (!ok || !os.SameFile(p.info, old.info)) {
			t.Fatalf("old pack %s the pass did not roll after the pass: present %v, want the same file", stem, ok)
		}
	}
	for _, stem := range added {
		if _, ok := afterPacks[stem]; !ok {
			t.Fatalf("pack %s added by fetch during the pass was removed", stem)
		}
	}
	var newPacks []string
	for _, stem := range addedPacks(afterPacks, oldPacks) {
		if !slices.Contains(added, stem) {
			newPacks = append(newPacks, stem)
		}
	}
	if len(newPacks) != 1 {
		t.Fatalf("the pass wrote packs %v, want one; fetched during the pass: %v", newPacks, added)
	}
	checkRollUp(t, afterPacks[newPacks[0]], oldPacks, rolled)

	// Record NewUnchangedHandler's answers while the origin is still reachable, then move the
	// origin away and verify a fresh handler on the maintained clone alone answers identically.
	want := ask(unchangedClient, allQuestions...)
	o.MoveAway(t)
	fresh := conflicts.NewHandler(gitDir, o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(fresh) })
	freshServer := httptest.NewServer(fresh)
	t.Cleanup(freshServer.Close)
	freshClient := conflicts.NewClient(freshServer.URL, freshServer.Client())
	got := ask(freshClient, allQuestions...)
	if !answersEqual(got, want) {
		t.Fatalf("answers from maintained clone alone:\n  got:  %+v\n  want: %+v", got, want)
	}
}

// TestWorkerKeepsNoErrorOfTheMergeStep: a question whose commits the clone holds, but whose merge
// needs file contents the origin cannot serve, answers error; once the origin serves them, the same
// question is judged. Of the merge step's errors, only a stack that is not up to date is kept.
func TestWorkerKeepsNoErrorOfTheMergeStep(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 1))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	base, head, protected := o.SHA("main"), o.SHA("m_conflict"), o.SHA("p11")
	// A forward-merge question fetches the commits, their history and their trees, and reads no
	// file contents.
	fetched, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: head, To: head}, {From: protected, To: protected}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range fetched.Answers {
		if a.Error != "" {
			t.Fatalf("the forward-merge call that fetches the commits: %+v", a)
		}
	}
	req := conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: protected}}}
	o.MoveAway(t)
	r, err := client.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if a := r.Answers[0]; a.Verdict != conflicts.VerdictError || strings.Contains(a.Error, "not up to date") {
		t.Fatalf("a merge whose files the origin cannot serve: %+v, want a git error", a)
	}
	o.MoveBack(t)
	r, err = client.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if a := r.Answers[0]; a.Verdict != conflicts.VerdictConflict || !slices.Equal(a.Files, []string{"s.txt"}) {
		t.Fatalf("the same question once the origin serves its files: %+v, want conflict [s.txt]", a)
	}
}

// TestOneUnservedCommitFailsOnlyItsQuestion: one request asks a question whose commits the origin
// serves and one whose head it does not. The request's one fetch fails, each question then fetches
// its own commits, and the first is judged while the second answers its fetch error.
func TestOneUnservedCommitFailsOnlyItsQuestion(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	unserved := strings.Repeat("1", 40)
	r, err := conflicts.NewClient(server.URL, server.Client()).Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
		{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")},
		{Head: unserved, Protected: o.SHA("p11")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if a := r.Answers[0]; a.Verdict != conflicts.VerdictConflict || !slices.Equal(a.Files, []string{"s.txt"}) {
		t.Fatalf("the question whose commits the origin serves: %+v, want conflict [s.txt]", a)
	}
	if a := r.Answers[1]; a.Verdict != conflicts.VerdictError || !strings.Contains(a.Error, unserved) {
		t.Fatalf("the question whose head the origin does not serve: %+v, want the fetch error naming %s", a, unserved)
	}
}

func count(t *testing.T, dir, pattern string) int {
	t.Helper()
	matches, err := fs.Glob(os.DirFS(dir), filepath.ToSlash(pattern))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

// looseObjects answers the names of the loose objects in the object directory objects, sorted.
func looseObjects(t *testing.T, objects string) []string {
	t.Helper()
	paths, err := fs.Glob(os.DirFS(objects), "[0-9a-f][0-9a-f]/*")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(paths))
	for i, path := range paths {
		names[i] = filepath.Base(filepath.Dir(path)) + filepath.Base(path)
	}
	slices.Sort(names)
	return names
}

// answersEqual compares the exact JSON of a and b, including empty slices versus null.
func answersEqual[T any](a, b []T) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// deadlinePairs answers three forward-merge pairs of o at main, each of whose ranges holds one
// merge of main to re-merge: the first, from m_new's head to its merge, only merges main in; the
// second and third add m_conflict's and m_far's heads, so they do not. A test holds the second's
// re-merge, of m_conflict.
func deadlinePairs(t *testing.T, o *mergewindowtest.Origin) []conflicts.ForwardMergePair {
	t.Helper()
	work := o.Clone(t)
	return []conflicts.ForwardMergePair{
		{From: o.Git(t, work, "rev-parse", o.SHA("m_new")+"^2"), To: o.SHA("m_new")},
		{From: o.SHA("main"), To: o.SHA("m_conflict")},
		{From: o.SHA("main"), To: o.SHA("m_far")},
	}
}

// forwardWithNoDeadline answers pairs at base as a worker of its own, with nothing held, answers a
// request with no deadline.
func forwardWithNoDeadline(t *testing.T, o *mergewindowtest.Origin, base string, pairs []conflicts.ForwardMergePair) []conflicts.ForwardMergeAnswer {
	t.Helper()
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), len(pairs)))
	defer server.Close()
	return forwardAnswered(t, conflicts.NewClient(server.URL, server.Client()), base, pairs)
}

// forwardAnswered asks client about pairs of o/r at base with no deadline and answers the
// answers, failing t on an error or an error answer.
func forwardAnswered(t *testing.T, client *conflicts.Client, base string, pairs []conflicts.ForwardMergePair) []conflicts.ForwardMergeAnswer {
	t.Helper()
	r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range r.Answers {
		if a.Error != "" || a.ConflictMerges == nil {
			t.Fatalf("answer %+v, want one with no error", a)
		}
	}
	return r.Answers
}

// forwardCall is what a call of Client.ForwardMerges answered.
type forwardCall struct {
	res conflicts.ForwardMergeResponse
	err error
}

// forwardWithDeadline asks client, on a goroutine of its own, about pairs of o/r at base in a
// request whose deadline is deadline, a moment of the worker's fake clock, and answers the channel
// the call's result comes on. The call runs under t.Context(), which reports no deadline: on a
// context that reports one, Client.ForwardMerges sends that deadline in place of the request's, and
// a moment of the wall clock would reach the worker in place of the fake's. The call ends with t,
// and the test's wait for its result is the wait the tests share (testwait.Receive).
func forwardWithDeadline(t *testing.T, client *conflicts.Client, base string, pairs []conflicts.ForwardMergePair, deadline time.Time) <-chan forwardCall {
	ctx := t.Context()
	called := make(chan forwardCall, 1)
	go func() {
		res, err := client.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs, Deadline: deadline})
		called <- forwardCall{res, err}
	}()
	return called
}

// pairPut is one answer the collector of a request's answers was handed (conflicts.NewHandlerOn's
// observe): the pair's index, and whether the answer counted.
type pairPut struct {
	k    int
	kept bool
}

// observePuts is an observe for conflicts.NewHandlerOn that sends each put on puts, and drops one
// puts has no room for, so it returns at once and never holds up the pair work that calls it.
func observePuts(puts chan<- pairPut) func(k int, kept bool) {
	return func(k int, kept bool) {
		select {
		case puts <- pairPut{k, kept}:
		default:
		}
	}
}

// requireLateAnswer fails t unless a is the answer of pair, which the worker had not finished by
// the request's deadline: an error that names deadline, not forward-merge-only, and no list of
// conflict merges, not even an empty one.
func requireLateAnswer(t *testing.T, a conflicts.ForwardMergeAnswer, pair conflicts.ForwardMergePair, deadline time.Time) {
	t.Helper()
	if a.Pair != pair || !strings.Contains(a.Error, deadline.Format(time.RFC3339Nano)) || a.ForwardMergeOnly || a.ConflictMerges != nil {
		t.Fatalf("the answer of a pair not finished by the deadline: %+v, want pair %+v with an error naming the deadline %s, not forward-merge-only, with no conflict merges", a, pair, deadline.Format(time.RFC3339Nano))
	}
}
