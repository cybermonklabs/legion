package gitx_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

func TestMain(m *testing.M) {
	os.Exit(testrepo.Run(m))
}

func open(t *testing.T, dir string) *gitx.Repo {
	t.Helper()
	r, err := gitx.Open(testrepo.Context(context.Background()), dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEditTreeMovesAndDeletes(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"a/x.txt": "x\n", "a/y.txt": "y\n", "b.txt": "b\n"})
	r := open(t, dir)
	tree := testrepo.Git(t, dir, "rev-parse", "HEAD^{tree}")
	indexBefore := testrepo.Git(t, dir, "ls-files", "-s")

	entries, err := r.LsTree(ctx, tree)
	if err != nil {
		t.Fatal(err)
	}
	var x gitx.Entry
	for _, e := range entries {
		if e.Path == "a/x.txt" {
			x = e
		}
	}
	if x.OID == "" || x.Mode != "100644" || x.Type != "blob" {
		t.Fatalf("LsTree did not list a/x.txt as a 100644 blob: %+v", entries)
	}
	added, err := r.HashBlob(ctx, []byte("d\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.EditTree(ctx, tree, []gitx.Edit{
		{Path: "a/x.txt", Delete: true},
		{Path: "c/x.txt", Mode: x.Mode, OID: x.OID},
		{Path: "b.txt", Delete: true},
		{Path: "d.txt", Mode: "100644", OID: added},
	})
	if err != nil {
		t.Fatal(err)
	}
	if paths := testrepo.Paths(t, dir, got); !slices.Equal(paths, []string{"a/y.txt", "c/x.txt", "d.txt"}) {
		t.Fatalf("edited tree holds %v, want [a/y.txt c/x.txt d.txt]", paths)
	}
	if moved := testrepo.Git(t, dir, "rev-parse", got+":c/x.txt"); moved != x.OID {
		t.Fatalf("c/x.txt is %s, want the moved blob %s", moved, x.OID)
	}
	if content, err := r.Blob(ctx, added); err != nil || string(content) != "d\n" {
		t.Fatalf("Blob(%s) = %q, %v; want \"d\\n\"", added, content, err)
	}
	if paths := testrepo.Paths(t, dir, tree); !slices.Equal(paths, []string{"a/x.txt", "a/y.txt", "b.txt"}) {
		t.Fatalf("the original tree changed: %v", paths)
	}
	if after := testrepo.Git(t, dir, "ls-files", "-s"); after != indexBefore {
		t.Fatalf("the checkout's index changed:\nbefore %s\nafter  %s", indexBefore, after)
	}
	if status := testrepo.Git(t, dir, "status", "--porcelain"); status != "" {
		t.Fatalf("the work tree changed: %s", status)
	}
}

func TestEditTreeAnswersWhatAnIndexDoes(t *testing.T) {
	t.Parallel()
	files := map[string]string{"a/b/c/one": "1\n", "a/b/two": "2\n", "a/three": "3\n", "four": "4\n",
		":x/five": "5\n", "-y/z/six": "6\n", "g*b/seven": "7\n", "gab/eight": "8\n", "line\nname/nine": "9\n"}
	everyFile := make([]gitx.Edit, 0, len(files))
	for p := range files {
		everyFile = append(everyFile, gitx.Edit{Path: p, Delete: true})
	}
	put := func(p string) gitx.Edit { return gitx.Edit{Path: p, Mode: "100755"} }
	gone := func(p string) gitx.Edit { return gitx.Edit{Path: p, Delete: true} }
	for _, tc := range []struct {
		name  string
		edits []gitx.Edit
	}{
		{"new directories below an old one", []gitx.Edit{put("a/b/new/deep/file"), put("top/file")}},
		{"a file changed and one beside it deleted", []gitx.Edit{put("a/b/two"), gone("a/b/c/one")}},
		{"the last file of nested directories", []gitx.Edit{gone("-y/z/six")}},
		{"a file where a directory was", []gitx.Edit{put("a/b")}},
		{"a file where a directory was, then a file below it", []gitx.Edit{put("a/b"), put("a/b/again")}},
		{"a directory where a file was", []gitx.Edit{put("four/below/it")}},
		{"a deletion listed after the file of its directory", []gitx.Edit{put("a/b"), gone("a/b/two"), gone("a/b/c/one")}},
		{"deletions of what is no file", []gitx.Edit{gone("a/b"), gone("four/below"), gone("nowhere/at/all"), gone("none")}},
		{"names that git could read as a pattern or an option", []gitx.Edit{put(":x/new"), put("-y/z/new"), put("g*b/new"), put("line\nname/new")}},
		{"every file deleted", everyFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testrepo.Context(context.Background())
			dir := testrepo.Init(t, files)
			r := open(t, dir)
			oid, err := r.HashBlob(ctx, []byte("new\n"))
			if err != nil {
				t.Fatal(err)
			}
			for i := range tc.edits {
				if !tc.edits[i].Delete {
					tc.edits[i].OID = oid
				}
			}
			tree := testrepo.Git(t, dir, "rev-parse", "HEAD^{tree}")
			got, err := r.EditTree(ctx, tree, tc.edits)
			if err != nil {
				t.Fatal(err)
			}
			for _, deletes := range []bool{true, false} {
				for _, e := range tc.edits {
					if e.Delete && deletes {
						testrepo.Git(t, dir, "update-index", "--force-remove", "--", e.Path)
					}
					if !e.Delete && !deletes {
						testrepo.Git(t, dir, "update-index", "--add", "--replace", "--cacheinfo", e.Mode+","+e.OID+","+e.Path)
					}
				}
			}
			if want := testrepo.Git(t, dir, "write-tree"); got != want {
				t.Errorf("EditTree answers the files %q, an index %q", testrepo.Paths(t, dir, got), testrepo.Paths(t, dir, want))
			}
		})
	}
}

func TestEditTreeRefusesAPathThatAnIndexLeavesOut(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"a/x.txt": "x\n"})
	r := open(t, dir)
	x := testrepo.Git(t, dir, "rev-parse", "HEAD:a/x.txt")
	const file, link = "100644", "120000"
	for _, tc := range []struct {
		mode, path string
		held       bool
	}{
		{file, "", false}, {file, "/a", false}, {file, "a/", false}, {file, "a//b", false}, {file, "./a", false}, {file, "a/../b", false},
		{file, "a\x00b", false}, {file, ".git/config", false}, {file, "a/.GIT/config", false}, {file, ".git . /config", false},
		{file, ".git::$INDEX", false}, {file, "git~1/config", false}, {file, "a/GIT~1", false}, {file, `a\.git`, false}, {link, ".gitmodules", false},
		{link, "a/gitmod~1", false}, {link, `a\.GITMODULES .`, false}, {link, ".gitmodules::$DATA", false}, {link, ".gitmodules/a", false}, {link, "a/.gitmodules/b", false},
		{link, ".gitmodules:a/b", false}, {link, `.gitmodules\a`, true}, {file, "gitmod~1", true},
		{file, ".gitmodules", true}, {link, ".gitignore", true}, {file, ".github/git~2", true}, {file, "...", true}, {file, `a\b:c`, true},
	} {
		got, err := r.EditTree(ctx, "HEAD^{tree}", []gitx.Edit{{Path: tc.path, Mode: tc.mode, OID: x}})
		if (err == nil) != tc.held {
			t.Errorf("EditTree with mode %s at %q answers %q, %v; want it held: %t", tc.mode, tc.path, got, err, tc.held)
		}
		_, err = testrepo.Try(dir, "git", "update-index", "--add", "--cacheinfo", tc.mode+","+x+","+tc.path)
		if (err == nil) != tc.held {
			t.Errorf("an index with mode %s at %q answers %v; want it held: %t", tc.mode, tc.path, err, tc.held)
		}
	}
}

func TestAScratchIndexIsWholeWhereTheRepositorySplitsItsIndex(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"docs/a.txt": "a\n", "b.txt": "b\n"})
	testrepo.Write(t, dir, map[string]string{"b.txt": "patched\n"})
	patch := testrepo.Git(t, dir, "diff", "--full-index", "--binary") + "\n"
	testrepo.Git(t, dir, "config", "core.splitIndex", "true")
	r := open(t, dir)

	got, err := r.ApplyPatch(ctx, "HEAD^{tree}", []byte(patch))
	if err != nil {
		t.Fatal(err)
	}
	if paths := testrepo.Paths(t, dir, got.Tree); !got.Clean || !slices.Equal(paths, []string{"b.txt", "docs/a.txt"}) {
		t.Errorf("ApplyPatch = %+v with the files %q, want a clean tree of b.txt and docs/a.txt", got, paths)
	} else if patched := testrepo.Git(t, dir, "cat-file", "blob", got.Tree+":b.txt"); patched != "patched" {
		t.Errorf("the patched b.txt holds %q", patched)
	}
	selected, err := r.SelectPaths(ctx, []string{"docs"}, []string{"docs/a.txt", "b.txt"})
	if err != nil || len(selected) != 1 || !selected["docs/a.txt"] {
		t.Errorf("SelectPaths = %v, %v; want docs/a.txt alone", selected, err)
	}
	out := t.TempDir()
	if err := r.CheckoutTree(ctx, "HEAD^{tree}", out); err != nil {
		t.Fatal(err)
	}
	if a, err := os.ReadFile(filepath.Join(out, "docs/a.txt")); err != nil || string(a) != "a\n" {
		t.Errorf("CheckoutTree wrote docs/a.txt as %q, %v", a, err)
	}
}

func TestApplyPatchRefusesATreeWithNoFile(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			ctx := testrepo.Context(context.Background())
			dir := t.TempDir()
			testrepo.Git(t, dir, "init", "-q", "-b", "main", "--object-format="+format)
			testrepo.Commit(t, dir, map[string]string{"only.txt": "only\n"}, nil, "base")
			if err := os.Remove(filepath.Join(dir, "only.txt")); err != nil {
				t.Fatal(err)
			}
			patch := testrepo.Git(t, dir, "diff", "--full-index", "--binary") + "\n"
			if got, err := open(t, dir).ApplyPatch(ctx, "HEAD^{tree}", []byte(patch)); err == nil || !strings.Contains(err.Error(), "no file") {
				t.Fatalf("ApplyPatch = %+v, %v; want a refusal of a tree with no file", got, err)
			}
		})
	}
}

func TestEditTreeInABareStore(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"a/x.txt": "x\n", "b.txt": "b\n"})
	bare := t.TempDir()
	testrepo.Git(t, bare, "clone", "-q", "--bare", dir, ".")
	r := &gitx.Repo{Dir: bare, GitDir: bare}
	tree := testrepo.Git(t, bare, "rev-parse", "HEAD^{tree}")
	x := testrepo.Git(t, bare, "rev-parse", "HEAD:a/x.txt")
	got, err := r.EditTree(ctx, tree, []gitx.Edit{{Path: "a/x.txt", Delete: true}, {Path: "c/x.txt", Mode: "100644", OID: x}})
	if err != nil {
		t.Fatal(err)
	}
	if paths := testrepo.Paths(t, bare, got); !slices.Equal(paths, []string{"b.txt", "c/x.txt"}) {
		t.Fatalf("edited tree holds %v, want [b.txt c/x.txt]", paths)
	}
}

func TestMergeTreeReportsConflicts(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())

	t.Run("two-sided content conflict gives stages 1, 2 and 3 with diff3 markers", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{"f.txt": "l1\nl2\nl3\n"})
		r := open(t, dir)
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		ours := testrepo.Commit(t, dir, map[string]string{"f.txt": "l1\nU\nl3\n"}, nil, "ours")
		testrepo.Git(t, dir, "checkout", "-q", base)
		theirs := testrepo.Commit(t, dir, map[string]string{"f.txt": "l1\nH\nl3\n"}, nil, "theirs")
		got, err := r.MergeTree(ctx, base+"^{tree}", ours, theirs+"^{tree}")
		if err != nil {
			t.Fatal(err)
		}
		if got.Clean || !slices.Equal(got.Conflicted, []string{"f.txt"}) {
			t.Fatalf("MergeTree = clean %v, conflicted %v; want a conflict on f.txt", got.Clean, got.Conflicted)
		}
		want := []gitx.Stage{
			{Mode: "100644", OID: testrepo.Git(t, dir, "rev-parse", base+":f.txt"), Number: 1, Path: "f.txt"},
			{Mode: "100644", OID: testrepo.Git(t, dir, "rev-parse", ours+":f.txt"), Number: 2, Path: "f.txt"},
			{Mode: "100644", OID: testrepo.Git(t, dir, "rev-parse", theirs+":f.txt"), Number: 3, Path: "f.txt"},
		}
		if !slices.Equal(got.Stages, want) {
			t.Fatalf("stages = %+v\nwant     %+v", got.Stages, want)
		}
		merged := testrepo.Show(t, dir, got.Tree, "f.txt")
		for _, marker := range []string{"<<<<<<< ", "||||||| ", "=======", ">>>>>>> "} {
			if !strings.Contains(merged, marker) {
				t.Fatalf("the merged f.txt has no %q marker:\n%s", marker, merged)
			}
		}
	})

	t.Run("directory-rename conflict gives one stage, at the path git suggests", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{"old/a.txt": "a\n", "old/b.txt": "b\n", "keep.txt": "k\n"})
		r := open(t, dir)
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		testrepo.Git(t, dir, "mv", "old", "new")
		ours := testrepo.Commit(t, dir, nil, nil, "rename old to new")
		testrepo.Git(t, dir, "checkout", "-q", base)
		theirs := testrepo.Commit(t, dir, map[string]string{"old/c.txt": "c\n"}, nil, "add under old")
		got, err := r.MergeTree(ctx, base, ours, theirs)
		if err != nil {
			t.Fatal(err)
		}
		if got.Clean || len(got.Stages) != 1 || got.Stages[0].Path != "new/c.txt" || got.Stages[0].Number != 3 {
			t.Fatalf("MergeTree = clean %v, stages %+v; want one stage-3 entry for new/c.txt", got.Clean, got.Stages)
		}
		if !slices.Equal(got.Conflicted, []string{"new/c.txt"}) {
			t.Fatalf("conflicted = %v, want [new/c.txt]", got.Conflicted)
		}
	})

	t.Run("clean merge gives no stage", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{"f.txt": "l1\nl2\nl3\n", "g.txt": "g\n"})
		r := open(t, dir)
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		ours := testrepo.Commit(t, dir, map[string]string{"f.txt": "l1\nU\nl3\n"}, nil, "ours")
		testrepo.Git(t, dir, "checkout", "-q", base)
		theirs := testrepo.Commit(t, dir, map[string]string{"g.txt": "G\n"}, nil, "theirs")
		got, err := r.MergeTree(ctx, base, ours, theirs)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Clean || len(got.Stages) != 0 || len(got.Conflicted) != 0 {
			t.Fatalf("MergeTree = %+v, want clean", got)
		}
		if f, g := testrepo.Show(t, dir, got.Tree, "f.txt"), testrepo.Show(t, dir, got.Tree, "g.txt"); f != "l1\nU\nl3" || g != "G" {
			t.Fatalf("merged tree holds f.txt %q and g.txt %q", f, g)
		}
	})
}

func TestPatchRenamesReadsGitHeaders(t *testing.T) {
	t.Parallel()
	const source = "from space\tquote\"back\\slash é.txt"
	const destination = "to space\tquote\"back\\slash é.txt"
	dir := testrepo.Init(t, map[string]string{"plain.txt": "plain\n", source: "quoted\n", "kept.txt": "kept\n", "edited.txt": "before\n"})
	testrepo.Git(t, dir, "mv", "plain.txt", "moved plain.txt")
	testrepo.Git(t, dir, "mv", source, destination)
	testrepo.Write(t, dir, map[string]string{"copy.txt": "kept\n", "edited.txt": "after\n"})
	testrepo.Git(t, dir, "add", "-A")
	want := [][2]string{{"plain.txt", "moved plain.txt"}, {source, destination}}
	for _, quotePath := range []string{"true", "false"} {
		patch := testrepo.Git(t, dir, "-c", "core.quotePath="+quotePath, "diff", "--cached", "--full-index", "--find-renames", "--find-copies-harder") + "\n"
		if !strings.Contains(patch, "\nrename to \"to space\\t") || !strings.Contains(patch, "\ncopy to copy.txt\n") || !strings.Contains(patch, "\n+after\n") {
			t.Fatalf("core.quotePath=%s: fixture needs a quoted rename, a copy and an edit:\n%s", quotePath, patch)
		}
		got, err := gitx.PatchRenames([]byte(patch))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("core.quotePath=%s: PatchRenames = %+q, want %+q\n%s", quotePath, got, want, patch)
		}
	}
}

func TestPatchProbeKeepsCleanHunks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		binary, linked bool
	}{
		{name: "text"},
		{name: "binary", binary: true},
		{name: "text in a linked worktree", linked: true},
		{name: "binary in a linked worktree", binary: true, linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testrepo.Context(context.Background())
			source := "choice=base\n" + strings.Repeat("spacer\n", 6) + "clean=base\n"
			if tc.binary {
				source = "\x00" + source
			}
			patched := strings.ReplaceAll(strings.ReplaceAll(source, "choice=base", "choice=patch"), "clean=base", "clean=patch")
			branch := strings.ReplaceAll(source, "choice=base", "choice=branch")
			dir := testrepo.Init(t, map[string]string{"f.txt": source})
			baseOID := testrepo.Git(t, dir, "rev-parse", "HEAD:f.txt")
			testrepo.Write(t, dir, map[string]string{"f.txt": patched})
			patch := testrepo.Git(t, dir, "diff", "--full-index", "--binary") + "\n\n"
			input := testrepo.Commit(t, dir, map[string]string{"f.txt": branch}, nil, "branch edit")
			checkout := dir
			if tc.linked {
				checkout = filepath.Join(t.TempDir(), "linked")
				testrepo.Git(t, dir, "worktree", "add", "-q", "--detach", checkout)
			}
			r := open(t, checkout)
			postOID, err := r.HashBlob(ctx, []byte(patched))
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.ApplyPatch(ctx, input, []byte(patch))
			if err != nil {
				t.Fatal(err)
			}
			if got.Clean || !slices.Equal(got.Conflicted, []string{"f.txt"}) {
				t.Fatalf("ApplyPatch = %+v, want a native conflict at f.txt", got)
			}
			want := []gitx.Stage{
				{Mode: "100644", OID: baseOID, Number: 1, Path: "f.txt"},
				{Mode: "100644", OID: testrepo.Git(t, dir, "rev-parse", input+":f.txt"), Number: 2, Path: "f.txt"},
				{Mode: "100644", OID: postOID, Number: 3, Path: "f.txt"},
			}
			if !slices.Equal(got.Stages, want) {
				t.Fatalf("native stages changed: %+v, want %+v", got.Stages, want)
			}
			probe, err := r.Blob(ctx, got.Tree+":f.txt")
			if err != nil {
				t.Fatal(err)
			}
			expected := branch
			if !tc.binary {
				expected = strings.ReplaceAll(expected, "clean=base", "clean=patch")
			}
			if string(probe) != expected {
				t.Fatalf("probe lost input or clean hunks: %q, want %q", probe, expected)
			}
			if status := testrepo.Git(t, checkout, "status", "--porcelain"); status != "" {
				t.Fatalf("probe wrote checkout: %s", status)
			}
		})
	}
}

func TestMergeFileKeepsBytes(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{".gitattributes": "* text eol=crlf\n"})
	testrepo.Git(t, dir, "config", "core.autocrlf", "true")
	r := open(t, dir)
	for _, tc := range []struct {
		name, ours, base, theirs, favor, want string
		unmerged                              bool
	}{
		{name: "no final newline", ours: "A\n2\n3\n4\n5", base: "1\n2\n3\n4\n5", theirs: "1\n2\n3\n4\nB", want: "A\n2\n3\n4\nB"},
		{name: "blank lines at the end", ours: "A\n2\n3\n4\n\n\n", base: "1\n2\n3\n4\n\n\n", theirs: "1\n2\n3\nB\n\n\n", want: "A\n2\n3\nB\n\n\n"},
		{name: "CRLF beside LF", ours: "A\r\n2\n3\n4\n5\r\n", base: "1\r\n2\n3\n4\n5\r\n", theirs: "1\r\n2\n3\n4\nB\r\n", want: "A\r\n2\n3\n4\nB\r\n"},
		{name: "empty result", ours: "", base: "1\n", theirs: "1\n", want: ""},
		{name: "conflict", ours: "A\n", base: "1\n", theirs: "B\n", unmerged: true},
		{name: "conflict for ours", ours: "A\n", base: "1\n", theirs: "B\n", favor: "--ours", want: "A\n"},
		{name: "conflict for theirs", ours: "A\n", base: "1\n", theirs: "B\n", favor: "--theirs", want: "B\n"},
		{name: "binary ours", ours: "\x00A\n", base: "1\n", theirs: "1\n", favor: "--ours", unmerged: true},
		{name: "binary theirs", ours: "1\n", base: "1\n", theirs: "\x00B\n", unmerged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ids, err := r.HashBlobs(ctx, [][]byte{[]byte(tc.ours), []byte(tc.base), []byte(tc.theirs)})
			if err != nil {
				t.Fatal(err)
			}
			merged, err := r.MergeFile(ctx, ids[0], ids[1], ids[2], tc.favor)
			if err != nil {
				t.Fatal(err)
			}
			if tc.unmerged {
				if merged != "" {
					t.Fatalf("MergeFile = %s, want no blob", merged)
				}
				return
			}
			if got, err := r.Blob(ctx, merged); err != nil || string(got) != tc.want {
				t.Fatalf("MergeFile = %q holding %q, %v; want a blob holding %q", merged, got, err, tc.want)
			}
		})
	}

	t.Run("missing blob", func(t *testing.T) {
		t.Parallel()
		held, err := r.HashBlob(ctx, []byte("1\n"))
		if err != nil {
			t.Fatal(err)
		}
		if merged, err := r.MergeFile(ctx, held, held, strings.Repeat("1", len(held)), ""); err == nil {
			t.Fatalf("MergeFile = %q for a blob the repository does not hold, want an error", merged)
		}
	})
}

func TestOpenNonColocatedJJ(t *testing.T) {
	testrepo.RequireJJ(t)
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := t.TempDir()
	testrepo.JJ(t, dir, "git", "init", "--no-colocate", ".")
	testrepo.Write(t, dir, map[string]string{"f.txt": "f\n"})
	testrepo.JJ(t, dir, "describe", "-m", "one")
	testrepo.JJ(t, dir, "new")
	commit := testrepo.JJ(t, dir, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
	if _, err := testrepo.Try(dir, "git", "rev-parse", "--git-dir"); err == nil {
		t.Fatal("git finds a repository from the root of a --no-colocate jj checkout, so this test proves nothing")
	}

	r := open(t, dir)
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r.Dir != root {
		t.Fatalf("Dir = %s, want the workspace root %s", r.Dir, root)
	}
	if store := testrepo.JJ(t, dir, "git", "root"); r.GitDir != store {
		t.Fatalf("GitDir = %s, want jj's store %s", r.GitDir, store)
	}
	out, err := r.Run(ctx, nil, "cat-file", "-t", commit)
	if err != nil || strings.TrimSpace(string(out)) != "commit" {
		t.Fatalf("Run(cat-file -t %s) = %q, %v; want commit", commit, out, err)
	}
}
func TestOpenQuotesUnicodeDiagnostics(t *testing.T) {
	ctx := context.Background()

	t.Run("missing checkout", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "checkout-水")

		_, err := gitx.Open(ctx, dir)
		var pathErr *os.PathError
		if !errors.As(err, &pathErr) || !errors.Is(err, os.ErrNotExist) || pathErr.Path != dir {
			t.Fatalf("Open error = %v, want the missing checkout path error for %q", err, dir)
		}
		if got := err.Error(); strings.Contains(got, "checkout-水") || !strings.Contains(got, `checkout-\u6c34`) {
			t.Fatalf("Open error = %q, want the checkout path escaped throughout", got)
		}
	})

	t.Run("checkout and Git stderr", func(t *testing.T) {
		checkout := filepath.Join(t.TempDir(), "checkout-水")
		if err := os.Mkdir(checkout, 0o755); err != nil {
			t.Fatal(err)
		}
		bin := fakeProgram(t, "git", "#!/bin/sh\nprintf 'git stderr: café\\n' >&2\nexit 1\n")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

		_, err := gitx.Open(ctx, checkout)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("Open error = %v, want the Git exit status 1", err)
		}
		if got := err.Error(); strings.Contains(got, "checkout-水") || strings.Contains(got, "café") || !strings.Contains(got, `checkout-\u6c34`) || !strings.Contains(got, `"git stderr: caf\u00e9"`) {
			t.Fatalf("Open error = %q, want quoted checkout and git stderr", got)
		}
	})

	t.Run("Jujutsu arguments and stderr", func(t *testing.T) {
		checkout := filepath.Join(t.TempDir(), "checkout-水")
		if err := os.Mkdir(checkout, 0o755); err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(t.TempDir(), "jj-root-水")
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatal(err)
		}
		bin := fakeProgram(t, "jj", "#!/bin/sh\nif [ \"$1\" = root ]; then\n\tprintf '%s\\n' \"$FAKE_JJ_ROOT\"\n\texit 0\nfi\nprintf 'jj stderr: café\\n' >&2\nexit 1\n")
		t.Setenv("FAKE_JJ_ROOT", root)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

		_, err := gitx.Open(ctx, checkout)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("Open error = %v, want the Jujutsu exit status 1", err)
		}
		if got := err.Error(); strings.Contains(got, "jj-root-水") || strings.Contains(got, "café") || !strings.Contains(got, `jj-root-\u6c34`) || !strings.Contains(got, `jj "git", "root"`) || !strings.Contains(got, `"jj stderr: caf\u00e9"`) {
			t.Fatalf("Open error = %q, want quoted Jujutsu directory, arguments, and stderr", got)
		}
	})

	t.Run("Git argument", func(t *testing.T) {
		t.Parallel()
		r := open(t, testrepo.Init(t, map[string]string{"f.txt": "f\n"}))

		_, err := r.Run(ctx, nil, "show", "missing-水")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() == 0 {
			t.Fatalf("Run error = %v, want the failed Git command's exit status", err)
		}
		if got := err.Error(); strings.Contains(got, "missing-水") || !strings.Contains(got, `missing-\u6c34`) {
			t.Fatalf("Run error = %q, want quoted Git argument", got)
		}
	})
}

func TestRunReportsTerminatingSignal(t *testing.T) {
	r := open(t, testrepo.Init(t, nil))
	bin := fakeProgram(t, "git", "#!/bin/sh\nkill -TERM \"$$\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, err := r.Run(context.Background(), nil, "status")
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("Run error = %v, want a terminated process error", err)
	}
	status := exit.Sys().(syscall.WaitStatus)
	if !status.Signaled() || status.Signal() != syscall.SIGTERM || !strings.Contains(err.Error(), exit.ProcessState.String()) {
		t.Fatalf("Run error = %v, want the reported termination signal", err)
	}
}

func TestLsTreeEscapesMalformedOutput(t *testing.T) {
	r := open(t, testrepo.Init(t, nil))
	bin := fakeProgram(t, "git", "#!/bin/sh\nprintf 'not an entry: café\\000'\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, err := r.LsTree(context.Background(), "HEAD")
	if err == nil || strings.Contains(err.Error(), "café") || !strings.Contains(err.Error(), `caf\u00e9`) {
		t.Fatalf("LsTree error = %v, want malformed output with an escaped path", err)
	}
}

func fakeProgram(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHistoryRecoveryInNonColocatedJJ(t *testing.T) {
	testrepo.RequireJJ(t)
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := t.TempDir()
	testrepo.JJ(t, dir, "git", "init", "--no-colocate", ".")
	r := open(t, dir)
	if next := r.HistoryRecovery(ctx); strings.Contains(next, "`") {
		t.Fatalf("the checkout without a remote cannot recover by running %q", next)
	}

	remote := testrepo.Init(t, map[string]string{"remote.txt": "remote history\n"})
	remoteHead := testrepo.Git(t, remote, "rev-parse", "HEAD")
	if _, err := r.Commit(ctx, remoteHead); err == nil {
		t.Fatalf("workspace already holds remote commit %s", remoteHead)
	}
	testrepo.JJ(t, dir, "git", "remote", "add", "recovery", remote)
	_, command, hasStart := strings.Cut(r.HistoryRecovery(ctx), "`")
	command, _, hasEnd := strings.Cut(command, "`")
	args := strings.Fields(command)
	if !hasStart || !hasEnd || len(args) == 0 || args[0] != "jj" {
		t.Fatalf("recovery did not provide a Jujutsu command: %q", command)
	}
	testrepo.JJ(t, dir, args[1:]...)
	if got, err := r.Commit(ctx, remoteHead); err != nil || got != remoteHead {
		t.Fatalf("workspace resolves remote commit to %q, %v; want %s after recovery", got, err, remoteHead)
	}

	t.Run("a shallow non-colocated store needs a complete checkout", func(t *testing.T) {
		t.Parallel()
		src := testrepo.Init(t, map[string]string{"f.txt": "first\n"})
		old := testrepo.Git(t, src, "rev-parse", "HEAD")
		testrepo.Git(t, src, "commit", "--allow-empty", "-m", "second")
		clone := filepath.Join(t.TempDir(), "shallow")
		u := url.URL{Scheme: "file", Path: src}
		testrepo.JJ(t, filepath.Dir(clone), "git", "clone", "--no-colocate", "--depth", "1", u.String(), clone)
		shallow := open(t, clone)
		if next := shallow.HistoryRecovery(ctx); strings.Contains(next, "`") {
			t.Fatalf("the shallow store cannot recover by running %q", next)
		}
		testrepo.JJ(t, clone, "git", "fetch", "--all-remotes")
		if got, err := shallow.Line(ctx, "rev-parse", "--is-shallow-repository"); err != nil || got != "true" {
			t.Fatalf("shallow state after fetch = %q, %v; want true", got, err)
		}
		if _, err := shallow.Commit(ctx, old); err == nil {
			t.Fatalf("fetch unexpectedly recovered shallow history at %s", old)
		}
	})
}

func TestSingleMergeBaseClassifiesHistory(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())

	t.Run("unrelated complete histories", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{"f.txt": "base\n"})
		r := open(t, dir)
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		unrelated, err := r.CommitTree(ctx, nil, base+"^{tree}", nil, "unrelated root\n")
		if err != nil {
			t.Fatal(err)
		}

		if got, err := r.SingleMergeBase(ctx, base, unrelated); got != "" {
			t.Fatalf("SingleMergeBase = %s, %v; want no base", got, err)
		} else if refusal := mergeBaseRefusal(t, err, "no-merge-base"); !strings.Contains(refusal.Next, "rerun this command with a target") {
			t.Fatalf("the no-merge-base recovery is not an edit to this command: %q", refusal.Next)
		}
	})

	t.Run("unreadable history", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{"f.txt": "base\n"})
		r := open(t, dir)
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")

		if got, err := r.SingleMergeBase(ctx, strings.Repeat("0", 40), base); got != "" {
			t.Fatalf("SingleMergeBase = %s, %v; want no base", got, err)
		} else {
			_ = mergeBaseRefusal(t, err, "cannot-read-merge-base")
		}
	})

	t.Run("multiple bases", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{"f.txt": "base\n"})
		r := open(t, dir)
		root := testrepo.Git(t, dir, "rev-parse", "HEAD")
		first, err := r.CommitTree(ctx, nil, root+"^{tree}", []string{root}, "first\n")
		if err != nil {
			t.Fatal(err)
		}
		second, err := r.CommitTree(ctx, nil, root+"^{tree}", []string{root}, "second\n")
		if err != nil {
			t.Fatal(err)
		}
		left, err := r.CommitTree(ctx, nil, root+"^{tree}", []string{first, second}, "left\n")
		if err != nil {
			t.Fatal(err)
		}
		right, err := r.CommitTree(ctx, nil, root+"^{tree}", []string{second, first}, "right\n")
		if err != nil {
			t.Fatal(err)
		}

		if got, err := r.SingleMergeBase(ctx, left, right); got != "" {
			t.Fatalf("SingleMergeBase = %s, %v; want no base", got, err)
		} else {
			_ = mergeBaseRefusal(t, err, "multiple-merge-bases")
		}
	})

	t.Run("shallow hidden base without a remote", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{"f.txt": "base\n"})
		r := open(t, dir)
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		target := testrepo.Commit(t, dir, map[string]string{"f.txt": "target\n"}, nil, "target")
		testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
		head := testrepo.Commit(t, dir, map[string]string{"f.txt": "branch\n"}, nil, "branch")
		shallow := testrepo.Git(t, dir, "rev-parse", "--git-path", "shallow")
		if !filepath.IsAbs(shallow) {
			shallow = filepath.Join(dir, shallow)
		}
		if err := os.WriteFile(shallow, []byte(head+"\n"+target+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := testrepo.Git(t, dir, "rev-parse", "--is-shallow-repository"); got != "true" {
			t.Fatalf("shallow state = %q, want true", got)
		}

		if got, err := r.SingleMergeBase(ctx, head, target); got != "" {
			t.Fatalf("SingleMergeBase = %s, %v; want no base", got, err)
		} else if refusal := mergeBaseRefusal(t, err, "incomplete-history"); !strings.Contains(refusal.Next, "checkout with complete history") || strings.Contains(refusal.Next, "origin") {
			t.Fatalf("the no-remote recovery invents a remote or lacks a concrete checkout recovery: %q", refusal.Next)
		}
	})
}

func mergeBaseRefusal(t *testing.T, err error, kind string) *refuse.Refusal {
	t.Helper()
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != kind {
		t.Fatalf("SingleMergeBase = %T %v, want %s refusal", err, err, kind)
	}
	if refusal.Next == "" {
		t.Fatalf("%s refusal has no recovery: %+v", kind, refusal)
	}
	return refusal
}
