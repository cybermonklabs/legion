package conflicts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/testexec"
)

const (
	planted  = "--upload-pack=touch"
	planted2 = "--output=x"
)

//nolint:paralleltest // t.Setenv puts the stand-in git first on the test process's PATH, where execute's exec.CommandContext looks git up, and two rows move the process's working directory (t.Chdir).
func TestGitArgvGuardsEveryOutsideValue(t *testing.T) {
	git := newStandInGit(t)
	sha := strings.Repeat("a", 40)
	other := strings.Repeat("b", 40)
	atBase := func(repo, base string) []refusal {
		return []refusal{
			{path: "/v1/conflicts", body: Request{Repo: repo, Base: base, Questions: []Question{{Head: sha, Protected: sha}}}},
			{path: "/v1/forward-merges", body: ForwardMergeRequest{Repo: repo, Base: base, Pairs: []ForwardMergePair{{From: sha, To: sha}}}},
		}
	}
	asked := func(q Question) refusal {
		return refusal{path: "/v1/conflicts", body: Request{Repo: "o/r", Base: sha, Questions: []Question{q}}}
	}
	paired := func(p ForwardMergePair) refusal {
		return refusal{path: "/v1/forward-merges", body: ForwardMergeRequest{Repo: "o/r", Base: sha, Pairs: []ForwardMergePair{p}}}
	}
	head := asked(Question{Head: planted, Protected: sha})
	protected := asked(Question{Head: sha, Protected: planted})
	below := asked(Question{Below: planted, Head: sha, Protected: sha})
	from := paired(ForwardMergePair{From: planted, To: sha})
	to := paired(ForwardMergePair{From: sha, To: planted})
	commits := append(atBase("o/r", planted), head, protected, below, from, to)
	prefetch := refusal{path: "/v1/conflicts", body: Request{Repo: "o/r", Base: sha, Questions: []Question{{Head: sha, Protected: sha}}, Prefetch: []string{planted}}}
	commits = append(commits, prefetch)

	rows := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"gitrepo.go/execute/-c remote.origin.url", func(t *testing.T) {
			git.refusedBeforeGit(t, slices.Concat(atBase(planted+"/r", sha), atBase("o/"+planted, sha))...)
		}},
		{"gitrepo.go/fetchMissing/cat-file -e", func(t *testing.T) {
			git.refusedBeforeGit(t, commits...)
			r := argvClone(t)
			git.plant(t, plantedAnswer{pattern: "--batch-check=%(objecttype)", code: 1})
			_, _ = r.fetchMissing(t.Context(), remote{}, []string{planted})
			afterMarker(t, git.calls(t), "cat-file", planted)
		}},
		{"gitrepo.go/fetchMissing/fetch", func(t *testing.T) {
			git.refusedBeforeGit(t, commits...)
			r := argvClone(t)
			git.plant(t)
			_, _ = r.fetchMissing(t.Context(), remote{}, []string{planted})
			afterMarker(t, git.calls(t), "fetch", planted)
		}},
		{"gitrepo.go/precedes/merge-base --is-ancestor", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			_, _ = r.precedes(t.Context(), planted, planted2)
			afterMarker(t, git.calls(t), "merge-base", planted, planted2)
		}},
		{"gitrepo.go/forwardMergeOnly/rev-list --no-commit-header", func(t *testing.T) {
			git.refusedBeforeGit(t, append(atBase("o/r", planted), from, to)...)
			r := argvClone(t)
			git.plant(t, plantedAnswer{pattern: "merge-base\x1f--is-ancestor"})
			_, _ = r.forwardMergeOnly(t.Context(), remote{}, planted2, ForwardMergePair{From: planted, To: other})
			afterMarker(t, git.calls(t), "rev-list", planted, planted2)
		}},
		{"gitrepo.go/forwardMergeOnly/rev-list of what To adds", func(t *testing.T) {
			git.refusedBeforeGit(t, append(atBase("o/r", planted), to)...)
			r := argvClone(t)
			git.plant(t,
				plantedAnswer{pattern: "merge-base\x1f--is-ancestor"},
				plantedAnswer{pattern: "rev-list\x1f--no-commit-header", stdout: other + " " + sha + " " + sha + " " + other + "\n"},
			)
			_, _ = r.forwardMergeOnly(t.Context(), remote{}, planted2, ForwardMergePair{From: sha, To: planted})
			calls := slices.DeleteFunc(git.calls(t), func(args []string) bool { return slices.Contains(args, "--no-commit-header") })
			afterMarker(t, calls, "rev-list", planted, planted2)
		}},
		{"gitrepo.go/forwardMergeOnly/merge-tree --write-tree", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t,
				plantedAnswer{pattern: "merge-base\x1f--is-ancestor"},
				plantedAnswer{pattern: "rev-list\x1f--no-commit-header", stdout: other + " " + sha + " " + planted + " " + planted2 + "\n"},
				plantedAnswer{pattern: "rev-list"},
			)
			_, _ = r.forwardMergeOnly(t.Context(), remote{}, sha, ForwardMergePair{From: sha, To: other})
			afterMarker(t, git.calls(t), "merge-tree", planted, planted2)
		}},
		{"gitrepo.go/writeRollUp/pack-objects", func(t *testing.T) {
			r := argvClone(t)
			t.Chdir(t.TempDir())
			if err := os.Mkdir(planted, 0o700); err != nil {
				t.Fatal(err)
			}
			pack := func(name string) listedPack {
				return listedPack{base: filepath.Join(r.dir, "objects", "pack", name), promisor: true, objects: 1}
			}
			git.plant(t)
			_, _ = r.writeRollUp(t.Context(), gitRunner{repo: r, dir: r.dir}, planted, []listedPack{pack("pack-" + sha), pack("pack-" + other)})
			afterMarker(t, git.calls(t), "pack-objects", planted)
		}},
		{"gitrepo.go/isAncestor/merge-base --is-ancestor", func(t *testing.T) {
			git.refusedBeforeGit(t, from, to, below, head)
			r := argvClone(t)
			git.plant(t)
			_, _ = (&gitRunner{repo: r, dir: r.dir}).isAncestor(t.Context(), planted, planted2)
			afterMarker(t, git.calls(t), "merge-base", planted, planted2)
		}},
		{"gitrepo.go/initBare/init --bare", func(t *testing.T) {
			r := argvClone(t)
			t.Chdir(t.TempDir())
			if err := os.Mkdir(planted, 0o700); err != nil {
				t.Fatal(err)
			}
			git.plant(t)
			_ = (&gitRunner{repo: r, dir: planted}).initBare(t.Context())
			afterMarker(t, git.calls(t), "init", planted)
		}},
		{"method.go/merge/update-ref", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t, plantedAnswer{pattern: "\x1frefs/heads/"})
			_, _ = (&gitRunner{repo: r, dir: r.dir, unchanged: true}).merge(t.Context(), nil, "change", planted, "priority", planted2)
			afterMarker(t, git.calls(t), "update-ref", planted, planted2)
		}},
		{"method.go/merge/merge-tree --write-tree", func(t *testing.T) {
			git.refusedBeforeGit(t, below)
		}},
		{"method.go/squash/commit-tree", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			_, _ = (&gitRunner{repo: r, dir: r.dir}).squash(t.Context(), planted, planted2)
			calls := git.calls(t)
			afterMarker(t, calls, "commit-tree", planted2)
			follows(t, calls, "commit-tree", "-p", planted)
		}},
		{"method.go/entry/ls-tree", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			c := &comparison{g: &gitRunner{repo: r, dir: r.dir}, entries: make(map[treePath]treeEntry)}
			_, _ = c.entry(t.Context(), planted, planted2)
			afterMarker(t, git.calls(t), "ls-tree", planted, planted2)
		}},
		{"method.go/unlabelled/cat-file blob", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			key := treePath{tree: sha, path: "argv.txt"}
			c := &comparison{
				g:       &gitRunner{repo: r, dir: r.dir},
				entries: map[treePath]treeEntry{key: {kind: "blob", oid: planted}},
				blobs:   make(map[string][]byte),
			}
			_, _ = c.unlabelled(t.Context(), key.tree, key.path)
			afterMarker(t, git.calls(t), "cat-file", planted)
		}},
		{"method.go/readRenames/diff --find-renames", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			_, _ = (&gitRunner{repo: r, dir: r.dir}).readRenames(t.Context(), planted, planted2)
			afterMarker(t, git.calls(t), "diff", planted, planted2)
		}},
		{"method.go/diffTreeRaw/diff-tree", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			_, _ = (&gitRunner{repo: r, dir: r.dir}).diffTreeRaw(t.Context(), planted, planted2)
			afterMarker(t, git.calls(t), "diff-tree", planted, planted2)
		}},
		{"method.go/prepareLandingDiffs/rev-parse", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			r.prepareLandingDiffs(t.Context(), &gitRunner{repo: r, dir: r.dir}, planted, []string{sha})
			afterMarker(t, git.calls(t), "rev-parse", planted+"^{tree}")
		}},
		{"method.go/protSummary/merge-base --all", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			_, _ = r.protSummary(t.Context(), &gitRunner{repo: r, dir: r.dir}, planted, planted2)
			afterMarker(t, git.calls(t), "merge-base", planted, planted2)
		}},
		{"method.go/compareUnchanged/diff --no-renames", func(t *testing.T) {
			r := argvClone(t)
			git.plant(t)
			c := &comparison{g: &gitRunner{repo: r, dir: r.dir, unchanged: true}}
			_, _ = c.compareUnchanged(t.Context(), sha, other, mergeResult{tree: planted}, mergeResult{}, mergeResult{tree: planted2})
			afterMarker(t, git.calls(t), "diff", planted, planted2)
		}},
	}
	for _, row := range rows {
		t.Run(row.name, row.run)
	}

	t.Run("a valid commit id and a valid ref still run", func(t *testing.T) {
		o := newArgvOrigin(t, git.real)
		text := func(edits map[int]string) string {
			var b strings.Builder
			for i := 1; i <= 9; i++ {
				line, ok := edits[i]
				if !ok {
					line = "a" + strconv.Itoa(i)
				}
				b.WriteString(line + "\n")
			}
			return b.String()
		}
		root := o.commit(t, "root", map[string]string{"argv.txt": text(nil)}, nil)
		base := o.commit(t, "base edits a5", map[string]string{"argv.txt": text(map[int]string{5: "a5 base"})}, []string{root})
		protected := o.commit(t, "protected edits a5", map[string]string{"argv.txt": text(map[int]string{5: "a5 protected"})}, []string{root})
		edited := text(map[int]string{2: "a2 head", 5: "a5 base"})
		head := o.commit(t, "head edits a2", map[string]string{"argv.txt": edited}, []string{base})
		upper := o.commit(t, "upper adds a file", map[string]string{"argv.txt": edited, "upper.txt": "upper\n"}, []string{head})
		from := o.commit(t, "from adds a file", map[string]string{"argv.txt": text(nil), "from.txt": "from\n"}, []string{root})
		to := o.commit(t, "to merges base into from", map[string]string{"argv.txt": text(map[int]string{5: "a5 base"}), "from.txt": "from\n"}, []string{from, base})
		ids := []string{base, protected, head, upper, from, to}

		git.plant(t)
		questions := []Question{{Head: head, Protected: protected}, {Below: head, Head: upper, Protected: protected}}
		for _, unchanged := range []bool{false, true} {
			h := newHandler(t.TempDir(), o.url(), 1, unchanged)
			var conflicted Response
			answered(t, h, "/v1/conflicts", Request{Repo: "o/r", Base: base, Questions: questions}, &conflicted)
			if len(conflicted.Answers) != len(questions) {
				t.Fatalf("unchanged %v: %d answers for %d questions", unchanged, len(conflicted.Answers), len(questions))
			}
			for _, a := range conflicted.Answers {
				if a.Verdict == VerdictError || a.Error != "" {
					t.Errorf("unchanged %v: answer %+v, want one with no error", unchanged, a)
				}
			}
			if unchanged {
				continue
			}
			var forwarded ForwardMergeResponse
			answered(t, h, "/v1/forward-merges", ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []ForwardMergePair{{From: from, To: to}}}, &forwarded)
			if len(forwarded.Answers) != 1 || forwarded.Answers[0].Error != "" || !forwarded.Answers[0].ForwardMergeOnly {
				t.Errorf("forward-merge answers %+v, want one that only merges the base, with no error", forwarded.Answers)
			}
		}

		carried := make(map[string]bool)
		for _, args := range git.calls(t) {
			marker := slices.IndexFunc(args, isMarker)
			for i, arg := range args {
				if strings.HasPrefix(arg, "remote.origin.url=") && (i == 0 || args[i-1] != "-c") {
					t.Errorf("git %q: %q follows no -c", withoutConfig(args), arg)
				}
				k := slices.IndexFunc(ids, func(id string) bool { return strings.Contains(arg, id) })
				if k < 0 {
					continue
				}
				carried[ids[k]] = true
				switch {
				case marker >= 0 && i > marker:
				case strings.HasPrefix(arg, "--merge-base="):
				case i > 0 && args[i-1] == "-p":
				default:
					t.Errorf("git %q: %q carries commit %s before any -- or --end-of-options, attached to no option", withoutConfig(args), arg, ids[k])
				}
			}
		}
		for _, id := range ids {
			if !carried[id] {
				t.Errorf("no git call carried commit %s", id)
			}
		}
	})
}

type standInGit struct {
	script, log, real string
}

type plantedAnswer struct {
	pattern, stdout string
	code            int
}

func newStandInGit(t *testing.T) *standInGit {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	g := &standInGit{script: filepath.Join(bin, "git"), log: filepath.Join(t.TempDir(), "calls"), real: real}
	g.plant(t)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return g
}

func (g *standInGit) plant(t *testing.T, answers ...plantedAnswer) {
	t.Helper()
	script := "#!/bin/sh\n" +
		"line=$(printf '%s\\037' \"$@\")\n" +
		"printf '%s\\n' \"$line\" >> " + shellword.Word(g.log) + "\n"
	if len(answers) > 0 {
		script += "case \"$line\" in\n"
		for _, a := range answers {
			script += "*" + shellword.Word(a.pattern) + "*) printf '%s' " + shellword.Word(a.stdout) + "; exit " + strconv.Itoa(a.code) + " ;;\n"
		}
		script += "esac\n"
	}
	script += "exec " + shellword.Word(g.real) + " \"$@\"\n"
	written := g.script + ".new"
	if err := testexec.WriteFile(written, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(written, g.script); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *standInGit) calls(t *testing.T) [][]string {
	t.Helper()
	data, err := os.ReadFile(g.log)
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for line := range strings.Lines(string(data)) {
		calls = append(calls, strings.Split(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\x1f"), "\x1f"))
	}
	return calls
}

type refusal struct {
	path string
	body any
}

func (g *standInGit) refusedBeforeGit(t *testing.T, requests ...refusal) {
	t.Helper()
	g.plant(t)
	h := newHandler(t.TempDir(), "file:///unreadable", 1, false)
	for _, req := range requests {
		if rec := postJSON(t, h, req.path, req.body); rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s %+v = %d %s, want 400", req.path, req.body, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
	}
	if calls := g.calls(t); len(calls) != 0 {
		t.Errorf("the requests to refuse ran git %d times, want none: %q", len(calls), shown(calls))
	}
}

func afterMarker(t *testing.T, calls [][]string, subcommand string, values ...string) {
	t.Helper()
	for _, value := range values {
		carried := false
		for _, args := range calls {
			at := slices.IndexFunc(args, func(arg string) bool { return strings.Contains(arg, value) })
			if at < 0 {
				continue
			}
			carried = carried || gitSubcommand(withoutConfig(args)) == subcommand
			if marker := slices.IndexFunc(args, isMarker); marker < 0 || at < marker {
				t.Errorf("git %q: %q stands before any -- or --end-of-options, where git reads it as an option", withoutConfig(args), args[at])
			}
		}
		if !carried {
			t.Errorf("no git %s call carried %q; calls: %q", subcommand, value, shown(calls))
		}
	}
}

func follows(t *testing.T, calls [][]string, subcommand, option, value string) {
	t.Helper()
	for _, args := range calls {
		if at := slices.Index(args, value); gitSubcommand(withoutConfig(args)) == subcommand && at > 0 && args[at-1] == option {
			return
		}
	}
	t.Errorf("no git %s call carried %q right after %s; calls: %q", subcommand, value, option, shown(calls))
}

func isMarker(arg string) bool { return arg == "--" || arg == "--end-of-options" }

func withoutConfig(args []string) []string {
	for len(args) >= 2 && args[0] == "-c" {
		args = args[2:]
	}
	return args
}

func shown(calls [][]string) [][]string {
	out := make([][]string, len(calls))
	for i, args := range calls {
		out[i] = withoutConfig(args)
	}
	return out
}

func argvClone(t *testing.T) *repository {
	t.Helper()
	r, err := newHandler(t.TempDir(), "file:///unreadable", 1, false).repository("o/r")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.fetchMissing(t.Context(), remote{}, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

func postJSON(t *testing.T, h http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(data)))
	return rec
}

func answered(t *testing.T, h http.Handler, path string, body, answer any) {
	t.Helper()
	rec := postJSON(t, h, path, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s = %d %s, want 200", path, rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if err := json.Unmarshal(rec.Body.Bytes(), answer); err != nil {
		t.Fatalf("POST %s answered %s: %v", path, rec.Body, err)
	}
}

type argvOrigin struct {
	root, real string
	env        []string
}

func newArgvOrigin(t *testing.T, real string) *argvOrigin {
	t.Helper()
	o := &argvOrigin{root: t.TempDir(), real: real, env: []string{
		"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=CI test", "GIT_AUTHOR_EMAIL=ci-test@example.com", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=CI test", "GIT_COMMITTER_EMAIL=ci-test@example.com", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
	}}
	if err := os.MkdirAll(o.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	o.git(t, "", "init", "--quiet", "--bare")
	o.git(t, "", "config", "uploadpack.allowFilter", "true")
	o.git(t, "", "config", "uploadpack.allowAnySHA1InWant", "true")
	return o
}

func (o *argvOrigin) dir() string { return filepath.Join(o.root, "o", "r.git") }

func (o *argvOrigin) url() string { return "file://" + o.root }

func (o *argvOrigin) commit(t *testing.T, message string, files map[string]string, parents []string) string {
	t.Helper()
	var tree strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(&tree, "100644 blob %s\t%s\n", o.git(t, files[name], "hash-object", "-w", "--stdin"), name)
	}
	args := []string{"commit-tree", "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	commit := o.git(t, "", append(args, o.git(t, tree.String(), "mktree"))...)
	o.git(t, "", "update-ref", "refs/fixture/"+commit, commit)
	return commit
}

func (o *argvOrigin) git(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), o.real, args...)
	cmd.Dir = o.dir()
	cmd.Env = o.env
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, stderr.Bytes())
	}
	return strings.TrimSpace(string(out))
}

//nolint:paralleltest // t.Setenv selects the command-failure fixture on PATH.
func TestLandingBatchKeepsOnlyCompleteCleanResults(t *testing.T) {
	git := newStandInGit(t)
	o := newArgvOrigin(t, git.real)
	root := o.commit(t, "root", map[string]string{"f.txt": "root\n"}, nil)
	base := o.commit(t, "base", map[string]string{"f.txt": "base\n"}, []string{root})
	first := o.commit(t, "first", map[string]string{"f.txt": "root\n", "a.txt": "a\n"}, []string{root})
	conflict := o.commit(t, "conflict", map[string]string{"f.txt": "head\n"}, []string{root})
	last := o.commit(t, "last", map[string]string{"f.txt": "root\n", "b.txt": "b\n"}, []string{root})
	protected := o.commit(t, "protected", map[string]string{"f.txt": "root\n", "p.txt": "p\n"}, []string{root})
	keys := []landingKey{{base: base, head: first}, {base: base, head: conflict}, {base: base, head: last}}
	req := Request{Repo: "o/r", Base: base}
	for _, key := range keys {
		req.Questions = append(req.Questions, Question{Head: key.head, Protected: protected})
	}
	var want Response
	answered(t, NewUnchangedHandler(t.TempDir(), o.url(), 2), "/v1/conflicts", req, &want)
	partial := "1\x00" + o.git(t, "", "rev-parse", base+"^{tree}") + "\x00\x00"
	for _, tc := range []struct {
		name      string
		answer    *batchAnswer
		cancelled bool
		kept      int
	}{
		{name: "clean and conflicted merges", kept: 2},
		{name: "command failure", answer: &batchAnswer{code: 128}},
		{name: "failed command with a complete prefix", answer: &batchAnswer{stdout: partial, code: 128}},
		{name: "successful command with missing records", answer: &batchAnswer{stdout: partial}},
		{name: "cancelled context", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git.plant(t)
			h := newHandler(t.TempDir(), o.url(), 2, false)
			t.Cleanup(func() { WaitMaintenance(h) })
			r, err := h.repository("o/r")
			if err != nil {
				t.Fatal(err)
			}
			shas := []string{base, first, conflict, last, protected}
			if err := r.prepare(t.Context(), remote{}, shas); err != nil {
				t.Fatal(err)
			}
			r.enterBase(t.Context(), base)
			if tc.answer != nil {
				git.plantBatch(t, *tc.answer)
			}
			ctx, cancel := context.WithCancel(t.Context())
			if tc.cancelled {
				cancel()
			}
			r.landBatch(ctx, "", keys)
			cancel()
			r.landings.mu.Lock()
			kept, flights := len(r.landings.items), len(r.landings.inflight)
			r.landings.mu.Unlock()
			if kept != tc.kept || flights != 0 {
				t.Fatalf("batch kept %d landings and %d flights, want %d landings and no flights", kept, flights, tc.kept)
			}
			git.plant(t)
			var got Response
			answered(t, h, "/v1/conflicts", req, &got)
			if !slices.EqualFunc(got.Answers, want.Answers, func(a, b Answer) bool {
				return a.Question == b.Question && a.Verdict == b.Verdict && slices.Equal(a.Files, b.Files) &&
					a.FileCount == b.FileCount && a.Error == b.Error && a.Method == b.Method
			}) {
				t.Fatalf("answers after batch preparation:\n  got:  %+v\n  want: %+v", got.Answers, want.Answers)
			}
		})
	}
}

type batchAnswer struct {
	stdout string
	code   int
}

func (g *standInGit) plantBatch(t *testing.T, answer batchAnswer) {
	t.Helper()
	output := filepath.Join(t.TempDir(), "batch-output")
	if err := os.WriteFile(output, []byte(answer.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \" $* \" in\n" +
		"*' merge-tree --write-tree -z --stdin '*) cat " + shellword.Word(output) + "; exit " + strconv.Itoa(answer.code) + ";;\n" +
		"esac\nexec " + shellword.Word(g.real) + " \"$@\"\n"
	written := g.script + ".new"
	if err := testexec.WriteFile(written, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(written, g.script); err != nil {
		t.Fatal(err)
	}
}

func TestLandingCommitIsWrittenOnlyWhenNeededAndMatchesGit(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	o := newArgvOrigin(t, real)
	base := o.commit(t, "base", map[string]string{"base.txt": "base\n"}, nil)
	head := o.commit(t, "head", map[string]string{"base.txt": "base\n", "head.txt": "head\n"}, []string{base})
	protected := o.commit(t, "protected", map[string]string{"base.txt": "base\n", "protected.txt": "protected\n"}, []string{base})
	h := newHandler(t.TempDir(), o.url(), 2, false)
	t.Cleanup(func() { WaitMaintenance(h) })
	req := Request{Repo: "o/r", Base: base, Questions: []Question{{Head: head, Protected: protected}}}
	var got Response
	answered(t, h, "/v1/conflicts", req, &got)
	if len(got.Answers) != 1 || got.Answers[0].Verdict != VerdictClean {
		t.Fatalf("disjoint question: %+v, want clean", got.Answers)
	}
	r, err := h.repository("o/r")
	if err != nil {
		t.Fatal(err)
	}
	if calls := r.gitStats["commit-tree"].Calls; calls != 0 {
		t.Fatalf("disjoint question ran commit-tree %d times, want 0", calls)
	}
	key := landingKey{base: base, head: head}
	kept, _ := r.landings.lookupBatch([]landingKey{key})
	l, ok := kept[key]
	if !ok {
		t.Fatal("the disjoint question kept no landing")
	}
	expected := o.git(t, "priority-conflicts\n", "commit-tree", "-p", base, "--", l.tree)
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := r.borrowComparison(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, shared: true}
	for range 2 {
		actual, err := r.landingCommit(t.Context(), g, l.parent, l.tree)
		if err != nil || actual != expected {
			t.Fatalf("materialized landing commit: %s, %v; want %s", actual, err, expected)
		}
	}
	if calls := r.gitStats["commit-tree"].Calls; calls != 1 {
		t.Fatalf("two materializations ran commit-tree %d times, want 1", calls)
	}
}

func TestOlderBaseMemoKeepsNewerBasesAndDoesNotMemoizeFailures(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	o := newArgvOrigin(t, real)
	first := o.commit(t, "first", map[string]string{"f": "first\n"}, nil)
	second := o.commit(t, "second", map[string]string{"f": "second\n"}, []string{first})
	third := o.commit(t, "third", map[string]string{"f": "third\n"}, []string{second})
	h := newHandler(t.TempDir(), o.url(), 2, false)
	r, err := h.repository("o/r")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.prepare(t.Context(), remote{}, []string{first, second, third}); err != nil {
		t.Fatal(err)
	}
	r.enterBase(t.Context(), second)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r.enterBase(ctx, first)
	if r.olderBase.Load() != nil || r.recordedBase() != second {
		t.Fatal("the cancelled ancestry query kept an ancestry result or changed the base")
	}
	before := r.gitStats["merge-base"].Calls
	r.enterBase(t.Context(), first)
	r.enterBase(t.Context(), first)
	if n := r.gitStats["merge-base"].Calls - before; n != 1 {
		t.Fatalf("two requests at the older base ran merge-base %d times, want 1", n)
	}
	if r.recordedBase() != second {
		t.Fatal("an older request moved the recorded base backwards")
	}
	r.enterBase(t.Context(), third)
	before = r.gitStats["merge-base"].Calls
	r.enterBase(t.Context(), first)
	r.enterBase(t.Context(), first)
	if n := r.gitStats["merge-base"].Calls - before; n != 1 || r.recordedBase() != third {
		t.Fatalf("requests at the older base after another move ran %d ancestry queries at base %s, want 1 at %s", n, r.recordedBase(), third)
	}
}

func TestPrefetchValidationDeduplicatesAndAcceptsItsExactBound(t *testing.T) {
	t.Parallel()
	req := Request{Repo: "o/r", Base: strings.Repeat("a", 40)}
	for i := 1; i <= MaxPrefetchCommits; i++ {
		req.Prefetch = append(req.Prefetch, fmt.Sprintf("%040x", i))
	}
	got, err := parseConflicts(req)
	if err != nil || !slices.Equal(got.Prefetch, req.Prefetch) {
		t.Fatalf("prefetch at its bound: got %d commits, %v; want %d", len(got.Prefetch), err, MaxPrefetchCommits)
	}
	req.Prefetch = []string{strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("a", 40)}
	got, err = parseConflicts(req)
	if err != nil || !slices.Equal(got.Prefetch, req.Prefetch[:2]) {
		t.Fatalf("deduplicated prefetch: %v, %v; want %v", got.Prefetch, err, req.Prefetch[:2])
	}
}

func TestLandingDiffBatchMatchesIndividualGitAndReusesSummaries(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	o := newArgvOrigin(t, real)
	root := o.commit(t, "root", map[string]string{"f": "root\n", "gone": "present\n"}, nil)
	base := o.commit(t, "base", map[string]string{"f": "base\n", "gone": "present\n"}, []string{root})
	protected := o.commit(t, "protected", map[string]string{"f": "root\n", "gone": "present\n", "p": "protected\n"}, []string{root})
	req := Request{Repo: "o/r", Base: base}
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{name: "add", files: map[string]string{"f": "root\n", "gone": "present\n", "a": "added\n"}},
		{name: "modify", files: map[string]string{"f": "root\n", "gone": "modified\n"}},
		{name: "delete", files: map[string]string{"f": "root\n"}},
		{name: "attributes", files: map[string]string{"f": "root\n", "gone": "present\n", ".gitattributes": "*.txt text\n"}},
		{name: "empty", files: map[string]string{"f": "root\n", "gone": "present\n"}},
	} {
		head := o.commit(t, tc.name, tc.files, []string{root})
		req.Questions = append(req.Questions, Question{Head: head, Protected: protected})
	}
	h := newHandler(t.TempDir(), o.url(), 2, false)
	t.Cleanup(func() { WaitMaintenance(h) })
	r, err := h.repository(req.Repo)
	if err != nil {
		t.Fatal(err)
	}
	shas := []string{base, protected}
	keys := make([]landingKey, len(req.Questions))
	for i, q := range req.Questions {
		shas = append(shas, q.Head)
		keys[i] = landingKey{base: base, head: q.Head}
	}
	if err := r.prepare(t.Context(), remote{}, shas); err != nil {
		t.Fatal(err)
	}
	r.enterBase(t.Context(), base)
	r.landBatch(t.Context(), "", keys)
	if calls := r.gitStats["diff-tree"].Calls; calls != 1 {
		t.Fatalf("five landing diffs ran diff-tree %d times, want one bounded batch", calls)
	}
	if calls := r.gitStats["rev-parse"].Calls; calls != 1 {
		t.Fatalf("landing preparation ran rev-parse %d times, want one base tree lookup", calls)
	}
	landed, missing := r.landings.lookupBatch(keys)
	if len(missing) != 0 {
		t.Fatalf("clean landing batch missed %d trees", len(missing))
	}
	var diffKeys []changeDiffKey
	for _, key := range keys {
		l := landed[key]
		diffKeys = append(diffKeys, changeDiffKey{parent: l.parent, change: l.tree})
	}
	summaries, missingDiffs := r.changeDiffs.lookupBatch(diffKeys)
	if len(missingDiffs) != 0 {
		t.Fatalf("landing batch missed %d diff summaries", len(missingDiffs))
	}
	for i, eligible := range []bool{true, true, false, false, true} {
		if got := summaries[diffKeys[i]].eligible; got != eligible {
			t.Fatalf("summary %d eligible = %t, want %t", i, got, eligible)
		}
	}
	before := r.gitStats["diff-tree"].Calls
	func() {
		r.objects.RLock()
		defer r.objects.RUnlock()
		dir, err := r.borrowComparison(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer r.returnComparison(dir)
		g := &gitRunner{repo: r, dir: dir, shared: true}
		for _, key := range diffKeys {
			if _, err := r.changeDiff(t.Context(), g, key.parent, key.change); err != nil {
				t.Fatal(err)
			}
		}
		r.prepareLandingDiffs(t.Context(), g, base, []string{diffKeys[0].change, diffKeys[1].change})
	}()
	if calls := r.gitStats["diff-tree"].Calls; calls != before {
		t.Fatalf("reading prepared summaries ran %d additional diff-tree commands", calls-before)
	}
	func() {
		r.objects.RLock()
		defer r.objects.RUnlock()
		dir, err := r.borrowComparison(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer r.returnComparison(dir)
		g := &gitRunner{repo: r, dir: dir, shared: true}
		for _, key := range diffKeys {
			entries, err := g.diffTreeRaw(t.Context(), key.parent, key.change)
			if err != nil || !slices.Equal(summaries[key].entries, entries) {
				t.Fatalf("batched diff for %+v = %+v, want individual Git diff %+v (%v)", key, summaries[key].entries, entries, err)
			}
		}
	}()
	var got, want Response
	answered(t, h, "/v1/conflicts", req, &got)
	answered(t, NewUnchangedHandler(t.TempDir(), o.url(), 2), "/v1/conflicts", req, &want)
	if !slices.EqualFunc(got.Answers, want.Answers, func(a, b Answer) bool {
		return a.Question == b.Question && a.Verdict == b.Verdict && slices.Equal(a.Files, b.Files) &&
			a.FileCount == b.FileCount && a.Error == b.Error && a.Method == b.Method
	}) {
		t.Fatalf("answers after batched landing diffs:\n  got:  %+v\n  want: %+v", got.Answers, want.Answers)
	}
	r.clearKept()
	r.changeDiffs.mu.Lock()
	diffsKept := len(r.changeDiffs.items)
	r.changeDiffs.mu.Unlock()
	r.commitTrees.mu.Lock()
	treesKept := len(r.commitTrees.items)
	r.commitTrees.mu.Unlock()
	if diffsKept != 0 || treesKept != 0 {
		t.Fatalf("clearing derived results kept %d diffs and %d base trees", diffsKept, treesKept)
	}
}

func TestLandingDiffBatchRejectsIncompleteOrMisalignedOutput(t *testing.T) {
	t.Parallel()
	old, first, last := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	pairs := []changeDiffKey{{parent: old, change: first}, {parent: old, change: last}}
	header := func(key changeDiffKey) string { return key.parent + " " + key.change + "\n" }
	entry := ":100644 100644 " + strings.Repeat("d", 40) + " " + strings.Repeat("e", 40) + " M\x00line\nwith\ttab\x00"
	valid := header(pairs[0]) + entry + header(pairs[1])
	for _, tc := range []struct {
		name, output string
		ok           bool
	}{
		{name: "complete with empty final diff", output: valid, ok: true},
		{name: "missing final header", output: header(pairs[0]) + entry},
		{name: "reversed pairs", output: header(pairs[1]) + header(pairs[0])},
		{name: "truncated path", output: header(pairs[0]) + strings.TrimSuffix(entry, "\x00") + header(pairs[1])},
		{name: "extra pair", output: valid + header(pairs[0])},
		{name: "malformed raw record", output: header(pairs[0]) + ":broken\x00path\x00" + header(pairs[1])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseDiffTreeBatch([]byte(tc.output), pairs)
			if ok != tc.ok {
				t.Fatalf("parsed batch = %+v, %t, want success %t", got, ok, tc.ok)
			}
			if !ok {
				if len(got) != 0 {
					t.Fatalf("invalid batch retained %d partial diffs", len(got))
				}
				return
			}
			if len(got) != 2 || len(got[0]) != 1 || got[0][0].path != "line\nwith\ttab" || len(got[1]) != 0 {
				t.Fatalf("parsed batch = %+v, want one literal path and an empty final diff", got)
			}
		})
	}
}

func TestLandingDiffBatchReadsSHA256TreePairs(t *testing.T) {
	t.Parallel()
	old, next := strings.Repeat("a", 64), strings.Repeat("b", 64)
	pairs := []changeDiffKey{{parent: old, change: next}}
	out := old + " " + next + "\n:000000 100644 " + strings.Repeat("0", 64) + " " + strings.Repeat("c", 64) + " A\x00sha256.txt\x00"
	diffs, ok := parseDiffTreeBatch([]byte(out), pairs)
	if !ok || len(diffs) != 1 || len(diffs[0]) != 1 || diffs[0][0].path != "sha256.txt" || diffs[0][0].status != 'A' {
		t.Fatalf("SHA-256 batch = %+v, %t, want one added path", diffs, ok)
	}
}

//nolint:paralleltest // t.Setenv selects the command-failure fixture on PATH.
func TestLandingDiffBatchFailureLeavesIndividualJudgingIntact(t *testing.T) {
	git := newStandInGit(t)
	o := newArgvOrigin(t, git.real)
	base := o.commit(t, "base", map[string]string{"f": "base\n"}, nil)
	first := o.commit(t, "first", map[string]string{"f": "base\n", "a": "added\n"}, []string{base})
	last := o.commit(t, "last", map[string]string{"f": "base\n", "b": "added\n"}, []string{base})
	protected := o.commit(t, "protected", map[string]string{"f": "protected\n"}, []string{base})
	keys := []landingKey{{base: base, head: first}, {base: base, head: last}}
	req := Request{Repo: "o/r", Base: base, Questions: []Question{{Head: first, Protected: protected}, {Head: last, Protected: protected}}}
	var want Response
	answered(t, NewUnchangedHandler(t.TempDir(), o.url(), 2), "/v1/conflicts", req, &want)
	tree := o.git(t, "", "rev-parse", base+"^{tree}")
	firstTree := o.git(t, "", "rev-parse", first+"^{tree}")
	prefix := tree + " " + firstTree + "\n"
	for _, tc := range []struct {
		name, stdout string
		pattern      string
		code         int
		cancelled    bool
	}{
		{name: "failed command", code: 128},
		{name: "failed command with complete prefix", stdout: prefix, code: 128},
		{name: "successful command with missing final diff", stdout: prefix},
		{name: "misaligned trees", stdout: firstTree + " " + tree + "\n"},
		{name: "failed base tree lookup", pattern: " rev-parse --verify ", code: 128},
		{name: "unread base tree", pattern: " rev-parse --verify ", stdout: "not-a-tree\n"},
		{name: "cancelled preparation", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git.plant(t)
			h := newHandler(t.TempDir(), o.url(), 2, false)
			t.Cleanup(func() { WaitMaintenance(h) })
			r, err := h.repository(req.Repo)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.prepare(t.Context(), remote{}, []string{base, first, last, protected}); err != nil {
				t.Fatal(err)
			}
			r.enterBase(t.Context(), base)
			output := filepath.Join(t.TempDir(), "diff-output")
			if err := os.WriteFile(output, []byte(tc.stdout), 0o600); err != nil {
				t.Fatal(err)
			}
			pattern := tc.pattern
			if pattern == "" {
				pattern = " diff-tree --stdin "
			}
			script := "#!/bin/sh\ncase \" $* \" in\n" +
				"*" + shellword.Word(pattern) + "*) cat " + shellword.Word(output) + "; exit " + strconv.Itoa(tc.code) + ";;\n" +
				"esac\nexec " + shellword.Word(git.real) + " \"$@\"\n"
			if err := testexec.WriteFile(git.script, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			if tc.cancelled {
				cancel()
			}
			r.landBatch(ctx, "", keys)
			cancel()
			r.changeDiffs.mu.Lock()
			kept := len(r.changeDiffs.items)
			r.changeDiffs.mu.Unlock()
			if kept != 0 {
				t.Fatalf("failed speculative batch retained %d diff summaries", kept)
			}
			git.plant(t)
			var got Response
			answered(t, h, "/v1/conflicts", req, &got)
			if !slices.EqualFunc(got.Answers, want.Answers, func(a, b Answer) bool {
				return a.Question == b.Question && a.Verdict == b.Verdict && slices.Equal(a.Files, b.Files) &&
					a.FileCount == b.FileCount && a.Error == b.Error && a.Method == b.Method
			}) {
				t.Fatalf("answers after failed diff preparation:\n  got:  %+v\n  want: %+v", got.Answers, want.Answers)
			}
		})
	}
}
