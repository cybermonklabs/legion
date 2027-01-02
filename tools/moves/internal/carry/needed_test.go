package carry_test

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/splittest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

func TestCarryLeavesOutTheSplitsThatTheBranchDoesNotNeed(t *testing.T) {
	t.Parallel()
	const (
		first, second, apart = "20261201100000-first", "20261201110000-second", "20261201120000-apart"
		guide                = "entry one\n  1\n\nentry two\n  part x\n  part y\n"
		plain                = "entry one\n  1\n\nentry two\n  2\n"
		toolUsesAsks         = "package main\n\nimport \"" + oldPkg + "\"\n\nfunc main() { println(asks.Followers()) }\n"
	)
	files := map[string]string{"a.md": guide, "p.md": plain, "READ.md": "readme\n"}
	maps.Copy(files, baseFiles())
	splits := []manifest.Manifest{
		splittest.Map(first, "a.md", "a", "^entry "),
		splittest.Map(second, "a/entry-two", "two", "^  part "),
		splittest.Map(apart, "p.md", "p", "^entry "),
	}
	partMoves := manifest.Manifest{
		ID: "20261201130000-part", Kind: manifest.FileRename,
		Sources: []string{"two/part-x"}, Destinations: []string{"x"}, Writes: []string{"two/part-x", "x"},
	}
	for _, tc := range []struct {
		name         string
		later        []manifest.Manifest
		path, edit   string
		lands, holds string
		leftOut      []string
	}{
		{name: "the branch changed no file of a split", path: "READ.md", edit: "by the branch\n",
			lands: "READ.md", holds: "by the branch\n", leftOut: []string{first, second, apart}},
		{name: "the branch changed the file of one split", path: "p.md", edit: edited(t, plain, "  1\n", "  1 by the branch\n"),
			lands: "p/entry-one", holds: "entry one\n  1 by the branch\n\n", leftOut: []string{first, second}},
		{name: "a later split cuts a part of the file that the branch changed", path: "a.md", edit: edited(t, guide, "  part y\n", "  part y\n  by the branch\n"),
			lands: "two/part-y", holds: "  part y\n  by the branch\n", leftOut: []string{apart}},
		{name: "a later rename moves a part of a part", later: []manifest.Manifest{partMoves}, path: "READ.md", edit: "by the branch\n",
			lands: "READ.md", holds: "by the branch\n", leftOut: []string{apart}},
		{name: "the branch adds a file that imports a renamed package", later: []manifest.Manifest{asksMap()}, path: "cmd/tool/main.go", edit: toolUsesAsks,
			lands: "cmd/tool/main.go", holds: edited(t, toolUsesAsks, oldPkg, newPkg), leftOut: []string{first, second, apart}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, base, moved := movedHistory(t, files, splits, tc.later)
			testrepo.Git(t, dir, "update-ref", "refs/heads/main", moved)
			testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
			testrepo.Commit(t, dir, map[string]string{tc.path: tc.edit}, nil, "branch work")

			o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
			if o.err != nil || o.code != 0 {
				t.Fatalf("the carry did not carry clean:\n%s", o)
			}
			testrepo.Contains(t, "the carry's report", o.stdout,
				"legion-carry: left out, since your branch changed no file that they write and the merge takes main's: "+strings.Join(tc.leftOut, ", ")+"\n")
			r := openRepo(t, dir)
			want := filesUnder(t, r, "main", "")
			want[tc.lands] = tc.holds
			if got := filesUnder(t, r, "HEAD", ""); !maps.Equal(got, want) {
				t.Fatalf("the carried tree is\n%q\nwant main's with the branch's work at %s\n%q", got, tc.lands, want)
			}
		})
	}
}

func TestCarryAppliesASplitThatReadsMoreThanItsWrites(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(m *manifest.Manifest){
		"settle":       func(m *manifest.Manifest) { m.Settle = []string{"removed"} },
		"bazel_format": func(m *manifest.Manifest) { m.BazelFormat = true },
		"biome_format": func(m *manifest.Manifest) { m.BiomeFormat = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := joinedGuideMap()
			set(&m)
			s := newSplit(t, m, nil, nil, map[string]string{"README.md": "the branch's readme\n"})
			want := filesUnder(t, s.repo, "main", "")
			want["README.md"] = "the branch's readme\n"

			o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
			if got := carriedFiles(t, s.repo, o); !maps.Equal(got, want) {
				t.Fatalf("the carried tree is\n%q\nwant main's with the branch's work\n%q", got, want)
			}
			if strings.Contains(o.stdout, "left out") {
				t.Fatalf("the carry left out a split that sets %s:\n%s", name, o)
			}
		})
	}
}

func TestCarryRefusesABranchFileInTheFolderOfASplitThatWritesNamedFiles(t *testing.T) {
	t.Parallel()
	const draft, inGuide, archived = "drafts/x.md", splitDir + "/x.md", "archive/x.md"
	renames := []manifest.Manifest{
		{
			ID: "20261201130000-drafts", Kind: manifest.FileRename,
			Sources: []string{"drafts"}, Destinations: []string{splitDir}, Writes: []string{draft, inGuide},
		},
		{
			ID: "20261201140000-archive", Kind: manifest.FileRename,
			Sources: []string{inGuide}, Destinations: []string{archived}, Writes: []string{inGuide, archived},
		},
	}
	m := splitGuideMap()
	m.Writes = []string{splitShared, entryPath("alpha"), entryPath("beta"), entryPath("gamma")}
	for _, tc := range []struct{ name, path string }{
		{"the branch adds the file there", splitDir + "/notes.md"},
		{"an earlier map moves the branch's file there", "drafts/notes.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := testrepo.Init(t, map[string]string{splitShared: splitGuide, draft: "a draft\n"})
			r := openRepo(t, dir)
			base := testrepo.Git(t, dir, "rev-parse", "HEAD")
			moved := base
			for _, rename := range renames {
				moved = testrepo.MoveCommit(t, r, moved, rename)
			}
			testrepo.Git(t, dir, "update-ref", "refs/heads/main", splittest.MoveCommit(t, r, moved, m))
			testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
			head := testrepo.Commit(t, dir, map[string]string{tc.path: "the branch's notes\n"}, nil, "branch work")

			o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
			refused(t, o, "occupied-destination", dir, head, "")
			testrepo.Contains(t, "the refusal", o.printed, splitDir+"/notes.md: ")
		})
	}
}

const (
	splitIndex     = "docs/index.md"
	splitIndexText = "# Index\n\nThe guide is one file.\n"
)

func patchedSplitHistory(t *testing.T, dir, base, parent string, branch map[string]string) (head string) {
	t.Helper()
	ctx := testrepo.Context(t.Context())
	r := openRepo(t, dir)
	m := joinedGuideMap()
	m.Writes = append(m.Writes, splitIndex)
	moved := splittest.MoveTree(t, r, parent+"^{tree}", m)
	patched := plant(t, r, moved, map[string]string{splitIndex: edited(t, splitIndexText, "one file", "one file for each entry")})
	diff, err := r.Run(ctx, nil, "diff", "--full-index", "--no-ext-diff", moved, patched)
	if err != nil {
		t.Fatal(err)
	}
	m.Patches, m.PatchesBase = []string{"change.diff"}, parent
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	registry := manifest.RegistryDir + "/" + m.ID + "/"
	tree := plant(t, r, patched, map[string]string{registry + "manifest.json": string(data), registry + "change.diff": string(diff)})
	commit, err := r.CommitTree(ctx, nil, tree, []string{parent}, "move "+m.ID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Git(t, dir, "checkout", "-q", "-B", "main", commit)
	testrepo.Commit(t, dir, map[string]string{entryPath("alpha"): edited(t, alphaEntry, "value 1", "value 1 on main")}, nil, "main edits an entry")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	return testrepo.Commit(t, dir, branch, nil, "branch work")
}

func carriedFiles(t *testing.T, r *gitx.Repo, o outcome) map[string]string {
	t.Helper()
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry did not carry clean:\n%s", o)
	}
	if strings.Contains(o.stdout, "WHOLE") {
		t.Fatalf("the carry says how it merged a file that needed no whole merge:\n%s", o)
	}
	return filesUnder(t, r, "HEAD", "")
}

func TestCarryAcrossASplitThatTheMergeBaseCannotTake(t *testing.T) {
	t.Parallel()
	const twice = splitGuide + "\nentry alpha\n  again\n"
	for _, tc := range []struct {
		name        string
		guideAtBase string
		branch      map[string]string
		refusal     string
	}{
		{name: "the splitter refuses the file, which the branch did not change",
			guideAtBase: twice, branch: map[string]string{"README.md": "the branch's readme\n"}},
		{name: "the splitter refuses the file, which the branch changed",
			guideAtBase: twice, branch: map[string]string{splitShared: twice + "\nThe branch's last line.\n"}, refusal: "splitter-failed"},
		{name: "the branch changed a file that the map's patch writes",
			guideAtBase: twice, branch: map[string]string{splitIndex: "The branch's first line.\n\n" + splitIndexText}, refusal: "splitter-failed"},
		{name: "the branch holds a file where an entry goes",
			guideAtBase: splitGuide, branch: map[string]string{entryPath("alpha"): "the branch's own notes\n"}, refusal: "occupied-destination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := testrepo.Init(t, map[string]string{splitShared: tc.guideAtBase, splitIndex: splitIndexText, "README.md": "readme\n"})
			base := testrepo.Git(t, dir, "rev-parse", "HEAD")
			parent := testrepo.Commit(t, dir, map[string]string{splitShared: splitGuide, "CHANGES": "main moves on\n"}, nil, "main moves on")
			head := patchedSplitHistory(t, dir, base, parent, tc.branch)

			o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
			if tc.refusal != "" {
				refused(t, o, tc.refusal, dir, head, "")
				return
			}
			r := openRepo(t, dir)
			want := filesUnder(t, r, "main", "")
			maps.Copy(want, tc.branch)
			if got := carriedFiles(t, r, o); !maps.Equal(got, want) {
				t.Fatalf("the carried tree is\n%q\nwant main's with the branch's work\n%q", got, want)
			}
		})
	}
}

func TestCarryAcrossASplitOfAFileThatAnEarlierMapMoved(t *testing.T) {
	t.Parallel()
	const old = "old/guide.md"
	_, guideByBranch := splitBranchWork()
	dir := testrepo.Init(t, map[string]string{old: splitGuide, splitIndex: splitIndexText, "README.md": "readme\n"})
	r := openRepo(t, dir)
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	parent := testrepo.MoveCommit(t, r, base, manifest.Manifest{
		ID: "20261201140000-old", Kind: manifest.FileRename,
		Sources: []string{old}, Destinations: []string{splitShared}, Writes: []string{old, splitShared},
	})
	patchedSplitHistory(t, dir, base, parent, map[string]string{old: guideByBranch[splitShared]})

	o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
	want := filesUnder(t, r, "main", "")
	want[splitShared] = edited(t, want[splitShared], "Read each entry.", "Read each entry twice.", "@entry "+entryPath("gamma"), "@entry "+entryPath("delta")+"\n@entry "+entryPath("gamma"))
	want[entryPath("beta")] = "entry beta\n  value 2 by the branch\n\n"
	want[entryPath("delta")] = "entry delta\n  value 4\n\n"
	if got := carriedFiles(t, r, o); !maps.Equal(got, want) {
		t.Fatalf("the carried tree is\n%q\nwant main's with the branch's work\n%q", got, want)
	}
}
