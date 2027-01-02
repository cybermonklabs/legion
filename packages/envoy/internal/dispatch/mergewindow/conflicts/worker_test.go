package conflicts_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

//nolint:paralleltest // it sets the package variable maintainEvery (conflicts.SetMaintainEvery).
func TestWorkerMaintenanceKeepsWhatItFetched(t *testing.T) {
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	clone := filepath.Join(gitDir, "o", "r")
	objects := filepath.Join(clone, "objects")
	store := filepath.Join(clone, "comparison-objects")
	req := conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
		{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")},
		{Head: o.SHA("m_moved"), Protected: o.SHA("p12")},
		{Head: o.SHA("m_samename"), Protected: o.SHA("p17")},
	}}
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
			kept = looseObjects(t, store)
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
	if n := count(t, store, "[0-9a-f][0-9a-f]/*"); n == 0 {
		t.Fatal("the comparisons wrote no loose object into the comparison store, so this test cannot see a base move take them")
	}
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
	if got := looseObjects(t, store); !slices.Equal(got, kept) {
		t.Fatalf("%d loose objects in the comparison store after the last pass, want the %d before it: a pass within the budget deletes none", len(got), len(kept))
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

func TestWorkerKeepsTheFetchTokenOutOfItsFiles(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 1))
	defer server.Close()
	const token = "fetch-token-1f0c6a2b"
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

func TestWorkerFetchesOnlyWhatItLacks(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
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

func TestAnswersStayWithinTheirBounds(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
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
		name                      string
		cancelsSecond, holdsThird bool
		requests                  int
		third                     string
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
				whys := []string{row.third}
				if i < 128 {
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
	put(2, conflicts.ForwardMergeAnswer{Pair: pairs[2], Error: work.Err().Error()})
	deadline := time.Now().Add(time.Hour)
	got := take(pairs, deadline)
	if len(got) != len(pairs) {
		t.Fatalf("%d answers for %d pairs", len(got), len(pairs))
	}
	if !answersEqual(got[:2], timely) {
		t.Fatalf("the answers put while the pair work's context was live:\n  got:  %+v\n  want: %+v", got[:2], timely)
	}
	for k := 2; k < len(pairs); k++ {
		requireLateAnswer(t, got[k], pairs[k], deadline)
	}
}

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
	ask(conflicts.Question{Head: o.SHA("m_moved"), Protected: o.SHA("p12")}, conflicts.Question{Head: o.SHA("m_samename"), Protected: o.SHA("p17")})
	if n := passes(); n != 1 {
		t.Fatalf("%d passes after MaintainAfter(1) and one request, want 1", n)
	}
	ask(conflicts.Question{Head: o.SHA("m_new"), Protected: o.SHA("p11")})
	if n := passes(); n != 1 {
		t.Fatalf("%d passes after a further request, want still 1", n)
	}
}

func TestWorkerKeepsNoErrorOfTheMergeStep(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 1))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	base, head, protected := o.SHA("main"), o.SHA("m_conflict"), o.SHA("p11")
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

func answersEqual[T any](a, b []T) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

type forwardCall struct {
	res conflicts.ForwardMergeResponse
	err error
}

func requireLateAnswer(t *testing.T, a conflicts.ForwardMergeAnswer, pair conflicts.ForwardMergePair, deadline time.Time) {
	t.Helper()
	if a.Pair != pair || !strings.Contains(a.Error, deadline.Format(time.RFC3339Nano)) || a.ForwardMergeOnly || a.ConflictMerges != nil {
		t.Fatalf("the answer of a pair not finished by the deadline: %+v, want pair %+v with an error naming the deadline %s, not forward-merge-only, with no conflict merges", a, pair, deadline.Format(time.RFC3339Nano))
	}
}

func TestFileListBaseProofUsesOnlyCachedHistory(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	old := o.Commit(t, work, o.SHA("main"), "old base", map[string]string{"protected.txt": "original\n"})
	live := o.Commit(t, work, old, "live base incorporated the first pull commit", map[string]string{"protected.txt": "changed\n"})
	reverted := o.Commit(t, work, live, "pull head reverts that change", map[string]string{"protected.txt": "original\n", "ordinary.txt": "new\n"})
	independent := o.Commit(t, work, old, "pull head on independent history", map[string]string{"ordinary.txt": "new\n"})
	orphaned := o.Commit(t, work, old, "previous rewritten base", map[string]string{"outdated.txt": "old\n"})
	o.Git(t, work, "merge-base", "--is-ancestor", old, live)
	if fromOld, fromLive := o.Git(t, work, "diff", "--name-only", old+"..."+reverted), o.Git(t, work, "diff", "--name-only", live+"..."+reverted); fromOld != "ordinary.txt" || fromLive != "ordinary.txt\nprotected.txt" {
		t.Fatalf("protected-path control gave old paths %q and live paths %q", fromOld, fromLive)
	}
	tree := o.Git(t, work, "rev-parse", old+"^{tree}")
	crossBase := o.Git(t, work, "commit-tree", tree, "-p", live, "-p", orphaned, "-m", "cross base")
	crossHead := o.Git(t, work, "commit-tree", tree, "-p", orphaned, "-p", live, "-m", "cross head")
	o.Push(t, work, crossBase)
	o.Push(t, work, crossHead)
	gitDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(gitDir, "o"), 0o700); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(gitDir, "o", "r")
	o.Git(t, gitDir, "clone", "--quiet", "--mirror", o.Repository(), cache)
	var contacted atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted.Add(1)
		http.NotFound(w, r)
	}))
	defer remote.Close()
	missing := strings.Repeat("f", 40)
	o.Git(t, cache, "config", "remote.origin.url", remote.URL+"/o/r.git")
	o.Git(t, cache, "config", "remote.origin.promisor", "true")
	o.Git(t, cache, "config", "remote.origin.partialclonefilter", "blob:none")
	unprotected := exec.CommandContext(t.Context(), "git", "-C", cache, "merge-base", "--all", "--", live, missing)
	unprotected.Env = o.Environment()
	out, err := unprotected.CombinedOutput()
	if attempts := contacted.Swap(0); err == nil || attempts == 0 {
		t.Fatalf("an unguarded read of the missing commit must contact the promisor and fail: %v\n%s", err, out)
	}
	h := conflicts.NewHandler(gitDir, remote.URL, 1)
	for _, tc := range []struct {
		name, live, base, head, want string
	}{
		{"forward move preserves the merge base", live, old, independent, "same_merge_base"},
		{"forward move changes the merge base and omits an owned path", live, old, reverted, "merge_base_changed"},
		{"the returned base was rewritten away", live, orphaned, independent, "base_not_ancestor"},
		{"the cached head is missing", live, old, missing, "git_unavailable"},
		{"the cached returned base is missing", live, missing, independent, "git_unavailable"},
		{"even an exact live tip needs a unique merge base", crossBase, crossBase, crossHead, "merge_base_ambiguous"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body bytes.Buffer
			if err := json.NewEncoder(&body).Encode(map[string]any{
				"repo": "o/r", "live_base": tc.live, "pulls": []map[string]string{{"base": tc.base, "head": tc.head}},
			}); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/file-list-bases", &body))
			if w.Code != http.StatusOK {
				t.Fatalf("worker answered %d %s", w.Code, w.Body)
			}
			var answer struct {
				Answers []struct {
					Status string `json:"status"`
				} `json:"answers"`
			}
			if err := json.NewDecoder(w.Body).Decode(&answer); err != nil {
				t.Fatal(err)
			}
			if len(answer.Answers) != 1 || answer.Answers[0].Status != tc.want {
				t.Fatalf("worker answered %+v, want one %q", answer, tc.want)
			}
		})
	}
	t.Run("a cache without the live base can retry later", func(t *testing.T) {
		server := httptest.NewServer(h)
		defer server.Close()
		client := conflicts.NewClient(server.URL, server.Client())
		_, err := client.FileListBases(t.Context(), conflicts.FileListBaseRequest{
			Repo: "o/r", LiveBase: missing, Pulls: []conflicts.FileListBasePair{{Base: old, Head: independent}},
		})
		if err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("a missing live base returned %v, want a temporary request failure", err)
		}
	})
	if n := contacted.Load(); n != 0 {
		t.Fatalf("the worker contacted the remote %d times, want zero", n)
	}
}

func TestConflictResponseDecodingScreen(t *testing.T) {
	const questions = 64
	expected := conflicts.Response{Answers: make([]conflicts.Answer, questions)}
	for i := range expected.Answers {
		answer := conflicts.Answer{
			Question: conflicts.Question{Head: fmt.Sprintf("%040x", i+1), Protected: fmt.Sprintf("%040x", i+101)},
			Verdict:  conflicts.VerdictClean, Method: conflicts.MethodVersion,
		}
		if i%16 == 0 {
			answer.Verdict, answer.Files, answer.FileCount = conflicts.VerdictConflict, []string{"internal/conflict.go"}, 1
		}
		expected.Answers[i] = answer
	}
	payload, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	legacy := func(in io.Reader, out *conflicts.Response) error { return json.NewDecoder(in).Decode(out) }
	stream := func(in io.Reader, out *conflicts.Response) error {
		return jsonv2.UnmarshalDecode(jsontext.NewDecoder(in, json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false)), out)
	}
	for _, edge := range []struct {
		name, body string
		wantError  bool
	}{
		{"case and unknown field", `{"ANSWERS":[{"question":{"head":"known"},"verdict":"clean"}],"extra":[1,2]}`, false},
		{"duplicate answer member", `{"answers":[],"answers":[{"question":{"head":"known"},"verdict":"clean"}]}`, false},
		{"one value from a stream", `{"answers":null} {"answers":[]}`, false},
		{"empty array", `{"answers":[]}`, false},
		{"empty response", `{}`, false},
		{"truncated array", `{"answers":[`, true},
		{"wrong type", `{"answers":"no"}`, true},
	} {
		var before, after conflicts.Response
		a, b := legacy(strings.NewReader(edge.body), &before), stream(strings.NewReader(edge.body), &after)
		if (a != nil) != edge.wantError || (b != nil) != edge.wantError || !edge.wantError && !reflect.DeepEqual(before, after) {
			t.Fatalf("%s: legacy %v (%v), streaming %v (%v), want_error=%t", edge.name, before, a, after, b, edge.wantError)
		}
		if edge.name == "case and unknown field" && (len(after.Answers) != 1 || after.Answers[0].Question.Head != "known") {
			t.Fatalf("case and unknown field: got %+v", after)
		}
	}
	t.Log("verified seven conflict response wire shapes")
	for _, arm := range []struct {
		name    string
		decode  func(io.Reader, *conflicts.Response) error
		reserve bool
	}{
		{"legacy", legacy, false},
		{"legacy_reserved", legacy, true},
		{"streaming", stream, false},
		{"streaming_reserved", stream, true},
	} {
		var decoded conflicts.Response
		if arm.reserve {
			decoded.Answers = make([]conflicts.Answer, 0, questions)
		}
		if err := arm.decode(bytes.NewReader(payload), &decoded); err != nil || !reflect.DeepEqual(decoded, expected) {
			t.Fatalf("%s: did not decode all %d exact answers: %v", arm.name, questions, err)
		}
		result := testing.Benchmark(func(b *testing.B) {
			for b.Loop() {
				var response conflicts.Response
				if arm.reserve {
					response.Answers = make([]conflicts.Answer, 0, questions)
				}
				if err := arm.decode(bytes.NewReader(payload), &response); err != nil || len(response.Answers) != questions {
					b.Fatalf("%s: decoded %d answers: %v", arm.name, len(response.Answers), err)
				}
			}
		})
		t.Logf("conflict response screen: arm=%s answers=%d wire_bytes=%d iterations=%d ns_per_op=%d bytes_per_op=%d allocs_per_op=%d",
			arm.name, questions, len(payload), result.N, result.NsPerOp(), result.AllocedBytesPerOp(), result.AllocsPerOp())
	}
}
