package conflicts_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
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
	res, err := server.Client().Get(server.URL + "/livez")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("livez status=%d", res.StatusCode)
	}
}

func TestWorkerCachesImmutableAnswersAndKeepsQuestionOrder(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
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
	moveOriginAway(t, o)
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
// the origin gone: the pass deletes every loose object the comparisons wrote and leaves one pack,
// and a worker with an empty cache still answers every question from what the pass kept.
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
	ask := func() []conflicts.Answer {
		t.Helper()
		server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 1))
		defer server.Close()
		r, err := conflicts.NewClient(server.URL, server.Client()).Conflicts(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Answers {
			if a.Verdict == "error" {
				t.Fatalf("a question has no answer: %+v", a)
			}
		}
		return r.Answers
	}
	conflicts.SetMaintainEvery(t, 1<<62)
	want := ask()
	if n := count(t, objects, "[0-9a-f][0-9a-f]/*"); n == 0 {
		t.Fatal("the comparisons wrote no loose object, so this test cannot see a pass delete them")
	}
	if n := count(t, objects, "pack/*.pack"); n < 2 {
		t.Fatalf("the fetches left %d pack(s), so this test cannot see a pass join them", n)
	}
	conflicts.SetMaintainEvery(t, 1)
	if got := ask(); !answersEqual(got, want) {
		t.Fatalf("answers with maintenance on: %+v, want %+v", got, want)
	}
	if n := count(t, objects, "[0-9a-f][0-9a-f]/*"); n != 0 {
		t.Fatalf("%d loose objects after a maintenance pass, want 0", n)
	}
	if packs, promisors := count(t, objects, "pack/*.pack"), count(t, objects, "pack/*.promisor"); packs != 1 || promisors != 1 {
		t.Fatalf("%d packs and %d promisor marks after a maintenance pass, want one promisor pack", packs, promisors)
	}
	conflicts.SetMaintainEvery(t, 1<<62)
	moveOriginAway(t, o)
	if got := ask(); !answersEqual(got, want) {
		t.Fatalf("answers from the maintained clone alone: %+v, want %+v", got, want)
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
	if r.Answers[0].Verdict != "error" || strings.Contains(r.Answers[0].Error, token) {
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
		if bytes.Contains(data, []byte(token)) {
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

func moveOriginAway(t *testing.T, o *mergewindowtest.Origin) {
	t.Helper()
	origin := filepath.Join(strings.TrimPrefix(o.URL(), "file://"), "o", "r.git")
	if err := os.Rename(origin, origin+".away"); err != nil {
		t.Fatal(err)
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

func answersEqual(a, b []conflicts.Answer) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
