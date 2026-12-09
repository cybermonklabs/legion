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
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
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
// Not parallel: it sets the package variable maintainEvery (conflicts.SetMaintainEvery).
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
	tree := o.Git(t, work, "rev-parse", o.SHA("main")+"^{tree}")
	chain := []string{o.SHA("main")}
	for i := range 200 {
		chain = append(chain, o.Git(t, work, "commit-tree", "-p", chain[len(chain)-1], "-m", fmt.Sprintf("chain %d", i), tree))
	}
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
		commit := func(parent, text string) string {
			t.Helper()
			files := make(map[string]string, len(names))
			for _, name := range names {
				files[name] = text + "\n"
			}
			return o.Commit(t, work, parent, text, files)
		}
		root := commit(o.SHA("main"), "root")
		return commit(root, "main"), commit(root, "head")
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

// TestMaintenanceKeepsTheRefsOfTheLatestFetches: with room for two fetched refs, a pass keeps the
// refs of the two commits fetched last, whatever their commit dates say: a commit dated 2099 and
// fetched first loses its ref.
//
// Not parallel: it sets the package variables maintainEvery and keepFetchedRefs.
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
// Not parallel: it sets the package variable maintainEvery and the repack pause.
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
	var stopped time.Time
	select {
	case <-reached:
		stopped = time.Now()
	case <-time.After(time.Minute):
		t.Fatal("no maintenance pass reached its repack")
	}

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
// Not parallel: it sets the package variable maintainEvery.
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
// Not parallel: it sets the package variables maintainEvery and repackPause.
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
// Not parallel: it sets the package variables maintainEvery and repackPause.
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
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

// looseObjects answers the names of the loose objects in the object directory objects, sorted.
func looseObjects(t *testing.T, objects string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(objects, "[0-9a-f][0-9a-f]", "*"))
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

func answersEqual(a, b []conflicts.Answer) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
