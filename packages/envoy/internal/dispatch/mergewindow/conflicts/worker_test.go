package conflicts_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	moveOriginAway(t, o)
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
	work := cloneFixture(t, o)
	// A chain of 200 commits on main, one tree, each pushed under a fixture ref.
	tree := gitTest(t, work, "rev-parse", o.SHA("main")+"^{tree}")
	chain := []string{o.SHA("main")}
	for i := range 200 {
		chain = append(chain, gitTest(t, work, "commit-tree", "-p", chain[len(chain)-1], "-m", fmt.Sprintf("chain %d", i), tree))
	}
	push := []string{"push", "--quiet", "origin"}
	for _, sha := range chain[1:] {
		push = append(push, sha+":refs/fixture/"+sha)
	}
	gitTest(t, work, push...)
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
		for _, line := range strings.Split(gitTest(t, clone, "count-objects", "-v"), "\n") {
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
			gitTest(t, filepath.Dir(dir), "init", "--bare", "--quiet", "--template=", "--", dir)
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
	work := cloneFixture(t, o)
	// conflicting commits the files names on a root of main, then on that root a base and a head
	// that each change every one of them, and answers the base and the head.
	conflicting := func(names []string) (base, head string) {
		t.Helper()
		commit := func(parent, text string) string {
			t.Helper()
			gitTest(t, work, "checkout", "--quiet", "--detach", parent)
			for _, name := range names {
				path := filepath.Join(work, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			gitTest(t, work, "add", "-A")
			gitTest(t, work, "commit", "--quiet", "-m", text)
			sha := gitTest(t, work, "rev-parse", "HEAD")
			gitTest(t, work, "push", "--quiet", "origin", sha+":refs/fixture/"+sha)
			return sha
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
	work := cloneFixture(t, o)
	main := o.SHA("main")
	tree := gitTest(t, work, "rev-parse", main+"^{tree}")
	dated := func(date, message string) string {
		t.Helper()
		sha := gitTestEnv(t, work, []string{"GIT_COMMITTER_DATE=" + date}, "commit-tree", "-p", main, "-m", message, tree)
		gitTest(t, work, "push", "--quiet", "origin", sha+":refs/fixture/"+sha)
		return sha
	}
	future := dated("2099-01-01T00:00:00Z", "dated 2099, fetched first")
	second := dated("2001-01-01T00:00:00Z", "fetched second")
	third := dated("2002-01-01T00:00:00Z", "fetched third")
	gitDir := t.TempDir()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 1))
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
	}
	got := strings.Fields(gitTest(t, filepath.Join(gitDir, "o", "r"), "for-each-ref", "--format=%(objectname)", "refs/fetched/"))
	want := []string{second, third}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("fetched refs after the passes: %q, want those of the last two fetches %q (2099's is %s)", got, want, future)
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
	moveOriginAway(t, o)
	r, err := client.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if a := r.Answers[0]; a.Verdict != conflicts.VerdictError || strings.Contains(a.Error, "not up to date") {
		t.Fatalf("a merge whose files the origin cannot serve: %+v, want a git error", a)
	}
	moveOriginBack(t, o)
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

// cloneFixture clones the origin into a work tree of the test's own, with the origin's fixture
// refs, which reach every commit the fixture names.
func cloneFixture(t *testing.T, o *mergewindowtest.Origin) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	gitTest(t, filepath.Dir(work), "clone", "--quiet", "--no-checkout", o.URL()+"/o/r.git", work)
	gitTest(t, work, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*")
	return work
}

// gitTest runs git in dir with none of the caller's git settings and the file protocol allowed.
func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return gitTestEnv(t, dir, nil, args...)
}

// gitTestEnv runs git as gitTest does, with env added to its environment.
func gitTestEnv(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=CI test", "-c", "user.email=ci-test@example.com", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Dir = dir
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func originPath(o *mergewindowtest.Origin) string {
	return filepath.Join(strings.TrimPrefix(o.URL(), "file://"), "o", "r.git")
}

func moveOriginAway(t *testing.T, o *mergewindowtest.Origin) {
	t.Helper()
	if err := os.Rename(originPath(o), originPath(o)+".away"); err != nil {
		t.Fatal(err)
	}
}

func moveOriginBack(t *testing.T, o *mergewindowtest.Origin) {
	t.Helper()
	if err := os.Rename(originPath(o)+".away", originPath(o)); err != nil {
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
