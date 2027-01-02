package mergewindow_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// overlapWorker is a conflict worker of the test's own, with the test in front of it. It records
// each conflict question a pass asks, and answers each question about a head in refused with a
// deadline error. It answers a read of changed paths with 503 where unread is set, gives the state
// cut to the answers about a head in cut and keeps their paths, and else answers as the worker
// does.
type overlapWorker struct {
	inner *httptest.Server
	proxy *httputil.ReverseProxy

	mu      sync.Mutex
	asked   []conflicts.Question
	refused map[string]bool
	cut     map[string]bool
	unread  bool
}

func newOverlapWorker(t *testing.T, r *verdictRig) *overlapWorker {
	t.Helper()
	w := &overlapWorker{inner: httptest.NewServer(conflicts.NewHandler(t.TempDir(), r.h.Origin.URL(), 4)), refused: map[string]bool{}, cut: map[string]bool{}}
	t.Cleanup(w.inner.Close)
	target, err := url.Parse(w.inner.URL)
	if err != nil {
		t.Fatal(err)
	}
	w.proxy = httputil.NewSingleHostReverseProxy(target)
	outer := httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(outer.Close)
	r.h.Evaluator.Worker = conflicts.NewClient(outer.URL, outer.Client())
	return w
}

func (w *overlapWorker) serve(rw http.ResponseWriter, req *http.Request) {
	switch req.URL.Path {
	case "/v1/conflicts":
		w.conflicts(rw, req)
	case "/v1/changed-paths":
		w.changedPaths(rw, req)
	default:
		w.proxy.ServeHTTP(rw, req)
	}
}

func (w *overlapWorker) conflicts(rw http.ResponseWriter, req *http.Request) {
	var asked conflicts.Request
	if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	w.asked = append(w.asked, asked.Questions...)
	w.mu.Unlock()
	res, err := conflicts.NewClient(w.inner.URL, w.inner.Client()).Conflicts(req.Context(), asked)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadGateway)
		return
	}
	w.mu.Lock()
	for k, a := range res.Answers {
		if w.refused[a.Question.Head] || w.refused[a.Question.Protected] {
			res.Answers[k] = deadlineError(a.Question)
		}
	}
	w.mu.Unlock()
	_ = json.NewEncoder(rw).Encode(res)
}

func (w *overlapWorker) changedPaths(rw http.ResponseWriter, req *http.Request) {
	w.mu.Lock()
	unread, cut := w.unread, maps.Clone(w.cut)
	w.mu.Unlock()
	if unread {
		http.Error(rw, "the test reads no changed paths", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	res, err := w.inner.Client().Post(w.inner.URL+req.URL.Path, "application/json", bytes.NewReader(body))
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadGateway)
		return
	}
	if res.StatusCode == http.StatusOK && len(cut) > 0 {
		var got map[string]any
		if err := json.Unmarshal(out, &got); err != nil {
			http.Error(rw, err.Error(), http.StatusBadGateway)
			return
		}
		answers, _ := got["answers"].([]any)
		for _, a := range answers {
			answer, _ := a.(map[string]any)
			item, _ := answer["item"].(map[string]any)
			if head, _ := item["head"].(string); answer != nil && cut[head] {
				answer["state"] = "cut"
			}
		}
		if out, err = json.Marshal(got); err != nil {
			http.Error(rw, err.Error(), http.StatusBadGateway)
			return
		}
	}
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(res.StatusCode)
	_, _ = rw.Write(out)
}

func (w *overlapWorker) refuse(head string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refused[head] = true
}

func (w *overlapWorker) readPaths(unread bool, cut ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unread = unread
	for _, head := range cut {
		w.cut[head] = true
	}
}

// questionsOf is each conflict question a pass asked that names both heads, one as its head and
// the other as the head it protects.
func (w *overlapWorker) questionsOf(a, b string) []conflicts.Question {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []conflicts.Question
	for _, q := range w.asked {
		if q.Head == a && q.Protected == b || q.Head == b && q.Protected == a {
			out = append(out, q)
		}
	}
	return out
}

func (w *overlapWorker) questions() []conflicts.Question {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.asked)
}

// commitChange commits on parent the moves (old path, new path), the removes and the edits, and
// pushes the commit to the origin. With no move and no remove it is the harness's Commit.
func commitChange(t *testing.T, r *verdictRig, parent, message string, edits map[string]string, moves [][2]string, removes ...string) string {
	t.Helper()
	if len(moves) == 0 && len(removes) == 0 {
		return r.h.Commit(parent, message, edits)
	}
	work := r.h.Work()
	r.h.Origin.Git(t, work, "checkout", "--quiet", "--detach", parent)
	for _, m := range moves {
		r.h.Origin.Git(t, work, "mv", m[0], m[1])
	}
	for _, p := range removes {
		r.h.Origin.Git(t, work, "rm", "--quiet", "-r", p)
	}
	for path, text := range edits {
		file := filepath.Join(work, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		r.h.Origin.Git(t, work, "add", "--", path)
	}
	r.h.Origin.Git(t, work, "commit", "--quiet", "-m", message)
	sha := r.h.Origin.Git(t, work, "rev-parse", "HEAD")
	r.h.Origin.Push(t, work, sha)
	return sha
}

// openHead opens pull request n at head on main, as the rig's open does with a commit of its own.
func openHead(r *verdictRig, n int, issue, head, headRef, baseRef string) {
	r.h.OpenLinked(n, issue, head, headRef, baseRef)
	r.h.Settle(n, head)
	r.h.Approve(n, head)
	r.h.GitHub.Edit(n, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
}

// The run of #2, below #1, lands a change whose paths share none with #1's head, so the pass asks
// the worker no conflict question about the two and #2 is free. #1 then gets a new head that edits
// only its own file again, and the worker answers no question about that head: #2 still asks no
// question, and its success stays past GitHubReadBound.
//
// Negative control: without the overlap filter the pass asks the question of #2 with each head of
// #1, the worker does not answer the one with the new head, and at GitHubReadBound #2's check says
// Not judged.
func TestARunWhosePathsShareNothingAsksNoQuestionAndKeepsItsSuccess(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	w := newOverlapWorker(t, r)
	r.issue("ACME-1", "ACME", 1, "0010")
	r.issue("ACME-2", "ACME", 2, "0020")
	one := r.open(1, "ACME-1", true, "s.txt")
	two := r.open(2, "ACME-2", true, "o.txt")
	r.pass(true)
	r.requireRun(t, "the first pass", two, "success", freeTitle(2))

	next := r.h.Commit(r.base, "#1 edits s.txt again", map[string]string{"s.txt": "#1 again\n"})
	w.refuse(next)
	r.h.Push(1, next)
	r.h.Settle(1, next)
	r.h.Approve(1, next)
	r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	r.later(time.Second)
	r.later(mergewindow.GitHubReadBound)
	if asked := append(w.questionsOf(two, one), w.questionsOf(two, next)...); len(asked) > 0 {
		t.Fatalf("the passes asked the conflict questions %+v of #2 with #1, whose changed paths share none with #2's", asked)
	}
	r.requireFree(t, "at the bound", 2)
	r.requireRun(t, "at the bound", two, "success", freeTitle(2))
}

type overlapChange struct {
	edits   []string
	moves   [][2]string
	removes []string
}

func pathEdits(paths ...string) overlapChange { return overlapChange{edits: paths} }

func pathMove(from, to string) overlapChange { return overlapChange{moves: [][2]string{{from, to}}} }

func pathRemove(paths ...string) overlapChange { return overlapChange{removes: paths} }

// A pass asks the conflict question of #2's run with #1's head unless both changed path sets are
// read in full and share no path, where a path that is a directory of the other's path counts as
// shared. Where the question is asked, #2's verdict is the worker's: held where the worker finds a
// conflict.
//
// Negative controls: "the paths share nothing" fails without the overlap filter (the question is
// asked). A filter that takes a rename's new path alone fails "a rename's old path"; one that takes
// its old path alone fails "a rename's new path"; one that compares paths only as whole strings
// fails the two directory rows; one that counts only added or edited paths fails "a removed file";
// one that clears a pair on a path set the worker did not read in full, or whose state is not
// complete, fails the unread and cut rows.
func TestAQuestionIsAskedUnlessTheChangedPathsShareNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		one, two overlapChange
		unread   bool
		cut      []int
		asked    bool
		verdict  string
	}{
		{name: "the paths share nothing", one: pathEdits("s.txt"), two: pathEdits("o.txt"), verdict: "free"},
		{name: "the same file", one: pathEdits("s.txt"), two: pathEdits("s.txt"), asked: true, verdict: "held"},
		{name: "a rename's old path", one: pathEdits("o.txt"), two: pathMove("o.txt", "g2.txt"), asked: true},
		{name: "a rename's new path", one: pathEdits("g2.txt"), two: pathMove("o.txt", "g2.txt"), asked: true},
		{name: "a file at the path of the other's directory", one: pathEdits("d"), two: pathEdits("d/inner.txt"), asked: true, verdict: "held"},
		{name: "a directory at the path of the other's file", one: pathEdits("d/inner.txt"), two: pathEdits("d"), asked: true, verdict: "held"},
		{name: "a removed file", one: pathEdits("o.txt"), two: pathRemove("o.txt"), asked: true, verdict: "held"},
		{name: "the paths share nothing, and no path set is read", one: pathEdits("s.txt"), two: pathEdits("o.txt"), unread: true, asked: true, verdict: "free"},
		{name: "the paths share nothing, and the higher pull request's path set is cut", one: pathEdits("s.txt"), two: pathEdits("o.txt"), cut: []int{1}, asked: true, verdict: "free"},
		{name: "the paths share nothing, and the run's path set is cut", one: pathEdits("s.txt"), two: pathEdits("o.txt"), cut: []int{2}, asked: true, verdict: "free"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := factWaitRig(t)
			w := newOverlapWorker(t, r)
			r.issue("ACME-1", "ACME", 1, "0010")
			r.issue("ACME-2", "ACME", 2, "0020")
			heads := map[int]string{}
			for n, c := range map[int]overlapChange{1: row.one, 2: row.two} {
				files := map[string]string{}
				for _, p := range c.edits {
					files[p] = fmt.Sprintf("#%d\n", n)
				}
				heads[n] = commitChange(t, r, r.base, fmt.Sprintf("#%d", n), files, c.moves, c.removes...)
			}
			var cut []string
			for _, n := range row.cut {
				cut = append(cut, heads[n])
			}
			w.readPaths(row.unread, cut...)
			openHead(r, 1, "ACME-1", heads[1], "b1", "main")
			openHead(r, 2, "ACME-2", heads[2], "b2", "main")
			r.pass(true)
			if asked := w.questionsOf(heads[2], heads[1]); len(asked) > 0 != row.asked {
				t.Fatalf("the pass asked the conflict questions %+v of #2 with #1; want a question asked %t", asked, row.asked)
			}
			switch row.verdict {
			case "held":
				r.requireHeld(t, "the pass", 2, 1)
			case "free":
				r.requireFree(t, "the pass", 2)
			}
		})
	}
}

// The run of a stack's top layer lands the layers below it too, so the question of the top layer
// with a higher pull request is asked where the higher pull request's paths share a path with any
// layer's change, not only with the top layer's own.
//
// Negative control: a filter that takes the top layer's own change alone (the diff from the layer
// below to its head) fails "a lower layer's path"; without the overlap filter, "no layer's path"
// fails.
func TestAStackLayersQuestionCountsTheChangesOfTheLayersBelowIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		file  string
		asked bool
	}{
		{name: "a lower layer's path", file: "x.txt", asked: true},
		{name: "no layer's path", file: "s.txt"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := factWaitRig(t)
			w := newOverlapWorker(t, r)
			r.issue("ACME-1", "ACME", 1, "0010")
			r.issue("ACME-5", "ACME", 3, "0050")
			r.issue("ACME-6", "ACME", 3, "0060")
			one := r.open(1, "ACME-1", true, row.file)
			lower := r.h.Commit(r.base, "the lower layer edits x.txt", map[string]string{"x.txt": "lower layer\n"})
			upper := r.h.Commit(lower, "the upper layer edits q.txt", map[string]string{"q.txt": "upper layer\n"})
			openHead(r, 10, "ACME-5", lower, "l1", "main")
			openHead(r, 11, "ACME-6", upper, "l2", "l1")
			r.h.Stack(10, 7, "main")
			r.h.Stack(11, 7, "main")
			r.pass(true)
			want := conflicts.Question{Below: lower, Head: upper, Protected: one}
			if got := slices.Contains(w.questions(), want); got != row.asked {
				t.Fatalf("the pass asked %+v: %t, want %t; it asked %+v", want, got, row.asked, w.questions())
			}
		})
	}
}
