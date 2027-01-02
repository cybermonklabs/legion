package conflicts_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

type pathItem struct {
	Below string `json:"below"`
	Head  string `json:"head"`
}

type pathRequest struct {
	Repo  string     `json:"repo"`
	Base  string     `json:"base"`
	Items []pathItem `json:"items"`
}

type pathAnswer struct {
	Item        pathItem `json:"item"`
	State       string   `json:"state"`
	Paths       []string `json:"paths"`
	BaseRemoved bool     `json:"base_removed"`
	Reason      string   `json:"reason"`
	Method      int      `json:"method"`
}

// changedPaths posts the items to the worker's /v1/changed-paths as the wire carries them, and
// requires an answer for each item, in order.
func changedPaths(t *testing.T, server *httptest.Server, base string, items ...pathItem) []pathAnswer {
	t.Helper()
	body, err := json.Marshal(pathRequest{Repo: "o/r", Base: base, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	res, err := server.Client().Post(server.URL+"/v1/changed-paths", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/changed-paths answered %s: %s", res.Status, out)
	}
	var got struct {
		Answers []pathAnswer `json:"answers"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("read the answer %s: %v", out, err)
	}
	if len(got.Answers) != len(items) {
		t.Fatalf("the worker answered %d of %d items: %s", len(got.Answers), len(items), out)
	}
	for i, a := range got.Answers {
		if a.Item != items[i] {
			t.Fatalf("answer %d is about %+v, want %+v", i, a.Item, items[i])
		}
	}
	return got.Answers
}

// ancestors is each directory above a path of paths.
func ancestors(paths []string) map[string]bool {
	out := map[string]bool{}
	for _, p := range paths {
		for dir := path.Dir(p); dir != "." && dir != "/"; dir = path.Dir(dir) {
			out[dir] = true
		}
	}
	return out
}

// shareAPath is whether a path of a is a path of b, or a directory above one.
func shareAPath(a, b []string) bool {
	aboveA, aboveB := ancestors(a), ancestors(b)
	return slices.ContainsFunc(a, func(p string) bool { return slices.Contains(b, p) || aboveB[p] }) ||
		slices.ContainsFunc(b, func(p string) bool { return aboveA[p] })
}

// wouldClear is the window's rule: a run's question with a protected head is clear without the
// worker where both path sets are complete at the method, the protected head changes no path the
// base removed, and the sets share no path.
func wouldClear(run, protected pathAnswer) bool {
	return run.State == "complete" && protected.State == "complete" && run.Method == 1 && protected.Method == 1 &&
		!protected.BaseRemoved && !shareAPath(run.Paths, protected.Paths)
}

// commitTree commits on parent the moves, the removes and the edits in work, and pushes the
// commit to the origin.
func commitTree(t *testing.T, o *mergewindowtest.Origin, work, parent, message string, edits map[string]string, moves [][2]string, removes ...string) string {
	t.Helper()
	o.Git(t, work, "checkout", "--quiet", "--detach", parent)
	for _, m := range moves {
		o.Git(t, work, "mv", m[0], m[1])
	}
	for _, p := range removes {
		o.Git(t, work, "rm", "--quiet", "-r", p)
	}
	for p, text := range edits {
		file := filepath.Join(work, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		o.Git(t, work, "add", "--", p)
	}
	o.Git(t, work, "commit", "--quiet", "--allow-empty", "-m", message)
	sha := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, sha)
	return sha
}

// The worker names each item's changed paths: the paths the head changes since its merge base
// with the base, and the paths its landing on the base changes. A rename counts both paths, a
// removed directory counts itself and its files, an added directory counts its files only, and a
// stack layer's item counts the changes of the layers below it, since its merge base with the base
// is below them. An attributes file makes the set unsure, a set past the bounds is cut, and a
// landing that conflicts with the base or a stack not up to date gives no paths.
//
// Negative controls: a worker that lists only the new path of a rename fails "a rename"; one that
// lists the diff from the layer below fails "a stack layer"; one that drops tree entries fails "a
// removed directory"; one that answers a set past a bound in full fails the cut rows.
func TestTheWorkerNamesTheChangedPathsOfEachItem(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(server.Close)

	withDir := o.Commit(t, work, main, "main adds dd/inner.txt", map[string]string{"dd/inner.txt": "inner\n"})
	lower := o.Commit(t, work, main, "the lower layer edits x5", map[string]string{"x.txt": bodyLines("x", map[int]string{5: "x5 lower"})})
	upper := o.Commit(t, work, lower, "the upper layer edits q5", map[string]string{"q.txt": bodyLines("q", map[int]string{5: "q5 upper"})})
	baseEdit := o.Commit(t, work, main, "the base edits s5", map[string]string{"s.txt": bodyLines("s", map[int]string{5: "s5 base"})})
	headEdit := o.Commit(t, work, main, "the head edits s5", map[string]string{"s.txt": bodyLines("s", map[int]string{5: "s5 head"})})
	many := map[string]string{}
	for k := range 2001 {
		many[fmt.Sprintf("many/%04d.txt", k)] = fmt.Sprintf("%d\n", k)
	}
	long := map[string]string{}
	for k := range 400 {
		long[fmt.Sprintf("long/%s%04d.txt", strings.Repeat("l", 180), k)] = fmt.Sprintf("%d\n", k)
	}

	for _, row := range []struct {
		name  string
		base  string
		item  func() pathItem
		state string
		paths []string
	}{
		{name: "an edit", base: main, item: func() pathItem { return pathItem{Head: headEdit} }, state: "complete", paths: []string{"s.txt"}},
		{name: "a rename", base: main, item: func() pathItem {
			return pathItem{Head: commitTree(t, o, work, main, "rename o to g2", nil, [][2]string{{"o.txt", "g2.txt"}})}
		}, state: "complete", paths: []string{"g2.txt", "o.txt"}},
		{name: "a removed file", base: main, item: func() pathItem {
			return pathItem{Head: commitTree(t, o, work, main, "remove o", nil, nil, "o.txt")}
		}, state: "complete", paths: []string{"o.txt"}},
		{name: "a removed directory", base: withDir, item: func() pathItem {
			return pathItem{Head: commitTree(t, o, work, withDir, "remove dd", nil, nil, "dd")}
		}, state: "complete", paths: []string{"dd", "dd/inner.txt"}},
		{name: "an added directory", base: main, item: func() pathItem {
			return pathItem{Head: commitTree(t, o, work, main, "add ad/one.txt", map[string]string{"ad/one.txt": "one\n"}, nil)}
		}, state: "complete", paths: []string{"ad/one.txt"}},
		{name: "an empty change", base: main, item: func() pathItem {
			return pathItem{Head: commitTree(t, o, work, main, "change nothing", nil, nil)}
		}, state: "complete", paths: []string{}},
		{name: "a stack's lower layer", base: main, item: func() pathItem { return pathItem{Head: lower} }, state: "complete", paths: []string{"x.txt"}},
		{name: "a stack layer", base: main, item: func() pathItem { return pathItem{Below: lower, Head: upper} }, state: "complete", paths: []string{"q.txt", "x.txt"}},
		{name: "an attributes file", base: main, item: func() pathItem {
			return pathItem{Head: commitTree(t, o, work, main, "add sub/.gitattributes", map[string]string{"sub/.gitattributes": "*.txt merge=union\n"}, nil)}
		}, state: "unsure"},
		{name: "more paths than the bound", base: main, item: func() pathItem {
			head := o.Commit(t, work, main, "add 2001 files", many)
			return pathItem{Head: head}
		}, state: "cut"},
		{name: "more bytes than the bound", base: main, item: func() pathItem {
			head := o.Commit(t, work, main, "add 400 long paths", long)
			return pathItem{Head: head}
		}, state: "cut"},
		{name: "a landing that conflicts with the base", base: baseEdit, item: func() pathItem { return pathItem{Head: headEdit} }, state: "landing_conflicts"},
		{name: "a stack not up to date", base: main, item: func() pathItem { return pathItem{Below: headEdit, Head: upper} }, state: "stack_not_up_to_date"},
	} {
		item := row.item()
		a := changedPaths(t, server, row.base, item)[0]
		if a.State != row.state {
			t.Errorf("%s: the state is %q (%s), want %q", row.name, a.State, a.Reason, row.state)
			continue
		}
		if row.state != "complete" {
			if a.Reason == "" {
				t.Errorf("%s: the answer %+v gives no reason", row.name, a)
			}
			continue
		}
		if a.Method != 1 || a.BaseRemoved || !slices.Equal(a.Paths, row.paths) {
			t.Errorf("%s: the answer is %+v, want the paths %q at method 1 and nothing the base removed", row.name, a, row.paths)
		}
	}
}

// The window clears a question without the worker only where the worker would answer clean. Three
// pairs whose paths since their merge bases share nothing conflict all the same, through what the
// base changed since then: a rename on the base that the run's landing follows, a removal on the
// base and in the protected head of a file the run adds again, and a removal on the base of a
// directory the protected head adds to while the run adds its files again. The landing's paths and
// the protected head's paths the base removed keep each of them asked.
//
// Negative controls: without the landing's paths, "a rename on the base" clears; without the check
// of paths the base removed, the two removal rows clear. "Edits of two files" fails where the rule
// asks every pair.
func TestTheChangedPathsClearOnlyAPairTheWorkerFindsClean(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())

	type pair struct{ base, run, protected string }
	rows := map[string]func() pair{
		"edits of two files": func() pair {
			run := o.Commit(t, work, main, "the run edits s5", map[string]string{"s.txt": bodyLines("s", map[int]string{5: "s5 run"})})
			protected := o.Commit(t, work, main, "the protected head edits o5", map[string]string{"o.txt": bodyLines("o", map[int]string{5: "o5 protected"})})
			return pair{main, run, protected}
		},
		"a rename on the base after the run forked": func() pair {
			root := o.Commit(t, work, main, "add mv.txt", map[string]string{"mv.txt": bodyLines("mv", nil)})
			base := commitTree(t, o, work, root, "the base renames mv to mv2", nil, [][2]string{{"mv.txt", "mv2.txt"}})
			run := o.Commit(t, work, root, "the run edits mv5", map[string]string{"mv.txt": bodyLines("mv", map[int]string{5: "mv5 run"})})
			protected := o.Commit(t, work, base, "the protected head edits mv2 5", map[string]string{"mv2.txt": bodyLines("mv", map[int]string{5: "mv5 protected"})})
			return pair{base, run, protected}
		},
		"a file the base and the protected head remove, which the run adds again": func() pair {
			root := o.Commit(t, work, main, "add gone.txt", map[string]string{"gone.txt": bodyLines("gn", nil)})
			base := commitTree(t, o, work, root, "the base removes gone", nil, nil, "gone.txt")
			protected := commitTree(t, o, work, root, "the protected head removes gone", nil, nil, "gone.txt")
			run := o.Commit(t, work, base, "the run adds came, a copy of gone", map[string]string{"came.txt": bodyLines("gn", nil)})
			return pair{base, run, protected}
		},
		"a directory the base removes, which the protected head adds to and the run adds again": func() pair {
			files := map[string]string{"dd/f1.txt": bodyLines("fa", nil), "dd/f2.txt": bodyLines("fb", nil), "dd/f3.txt": bodyLines("fc", nil)}
			root := o.Commit(t, work, main, "add dd", files)
			base := commitTree(t, o, work, root, "the base removes dd", nil, nil, "dd")
			protected := o.Commit(t, work, root, "the protected head adds dd/new.txt", map[string]string{"dd/new.txt": "new\n"})
			copied := map[string]string{}
			for p, text := range files {
				copied["ee/"+path.Base(p)] = text
			}
			run := o.Commit(t, work, base, "the run adds ee, a copy of dd", copied)
			return pair{base, run, protected}
		},
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		p := rows[name]()
		got := changedPaths(t, server, p.base, pathItem{Head: p.run}, pathItem{Head: p.protected})
		res, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: p.base, Questions: []conflicts.Question{{Head: p.run, Protected: p.protected}}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		verdict := res.Answers[0].Verdict
		cleared := wouldClear(got[0], got[1])
		if cleared != (name == "edits of two files") || cleared && verdict != conflicts.VerdictClean || !cleared && verdict != conflicts.VerdictConflict {
			t.Errorf("%s: the rule clears %t on the run's paths %+v and the protected head's %+v; the worker answers %s", name, cleared, got[0], got[1], verdict)
		}
	}
}
