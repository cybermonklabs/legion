package carry_test

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/carry"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/splittest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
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

func TestCarryAcrossASplitThatTheMergeBaseCannotTake(t *testing.T) {
	t.Parallel()
	const index, old = "docs/index.md", "old/guide.md"
	indexBase := "# Index\n\nThe guide is one file.\n"
	indexMain := edited(t, indexBase, "one file", "one file on main")
	toDocs := manifest.Manifest{
		ID: "20261201140000-old", Kind: manifest.FileRename,
		Sources: []string{old}, Destinations: []string{splitShared}, Writes: []string{old, splitShared},
	}
	patchedSplit := func(t *testing.T, dir, parent string) string {
		t.Helper()
		ctx := testrepo.Context(t.Context())
		r := openRepo(t, dir)
		m := joinedGuideMap()
		m.Writes = append(m.Writes, index)
		moved := splittest.MoveTree(t, r, parent+"^{tree}", m)
		patched := plant(t, r, moved, map[string]string{index: edited(t, indexMain, "one file on main", "one file for each entry")})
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
		return commit
	}
	const twice = splitGuide + "\nentry alpha\n  again\n"
	_, guideByBranch := splitBranchWork()

	for _, tc := range []struct {
		name               string
		guide, guideAtBase string
		indexAtBase        string
		branch             map[string]string
		refusal            string
		carried            func(files map[string]string)
	}{
		{name: "the splitter refuses the file, which the branch did not change",
			guide: splitShared, guideAtBase: twice, indexAtBase: indexMain, branch: map[string]string{"README.md": "the branch's readme\n"}},
		{name: "the map's patch conflicts in a file that the branch did not change",
			guide: splitShared, guideAtBase: splitGuide, indexAtBase: indexBase, branch: map[string]string{"README.md": "the branch's readme\n"}},
		{name: "the splitter refuses the file, which the branch changed",
			guide: splitShared, guideAtBase: twice, indexAtBase: indexMain, branch: map[string]string{splitShared: twice + "\nThe branch's last line.\n"}, refusal: "splitter-failed"},
		{name: "the branch changed a file that the map's patch writes",
			guide: splitShared, guideAtBase: twice, indexAtBase: indexMain, branch: map[string]string{index: "The branch's first line.\n\n" + indexMain}, refusal: "splitter-failed"},
		{name: "the branch holds a file where an entry goes",
			guide: splitShared, guideAtBase: splitGuide, indexAtBase: indexMain, branch: map[string]string{entryPath("alpha"): "the branch's own notes\n"}, refusal: "occupied-destination"},
		{name: "an earlier map moved the file, which the branch changed",
			guide: old, guideAtBase: splitGuide, indexAtBase: indexMain, branch: map[string]string{old: guideByBranch[splitShared]},
			carried: func(files map[string]string) {
				files[splitShared] = edited(t, files[splitShared], "Read each entry.", "Read each entry twice.", "@entry "+entryPath("gamma"), "@entry "+entryPath("delta")+"\n@entry "+entryPath("gamma"))
				files[entryPath("beta")] = "entry beta\n  value 2 by the branch\n\n"
				files[entryPath("delta")] = "entry delta\n  value 4\n\n"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := testrepo.Init(t, map[string]string{tc.guide: tc.guideAtBase, index: tc.indexAtBase, "README.md": "readme\n"})
			r := openRepo(t, dir)
			base := testrepo.Git(t, dir, "rev-parse", "HEAD")
			parent := testrepo.Commit(t, dir, map[string]string{tc.guide: splitGuide, index: indexMain, "CHANGES": "main moves on\n"}, nil, "main moves on")
			if tc.guide == old {
				parent = testrepo.MoveCommit(t, r, parent, toDocs)
			}
			testrepo.Git(t, dir, "checkout", "-q", "-B", "main", patchedSplit(t, dir, parent))
			testrepo.Commit(t, dir, map[string]string{entryPath("alpha"): edited(t, alphaEntry, "value 1", "value 1 on main")}, nil, "main edits an entry")
			testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
			head := testrepo.Commit(t, dir, tc.branch, nil, "branch work")

			o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
			if tc.refusal != "" {
				refused(t, o, tc.refusal, dir, head, "")
				return
			}
			if o.err != nil || o.code != 0 {
				t.Fatalf("the carry did not carry clean:\n%s", o)
			}
			if strings.Contains(o.stdout, "WHOLE") {
				t.Fatalf("the carry says how it merged a file that needed no whole merge:\n%s", o)
			}
			want := filesUnder(t, r, "main", "")
			if tc.carried != nil {
				tc.carried(want)
			} else {
				maps.Copy(want, tc.branch)
			}
			if got := filesUnder(t, r, "HEAD", ""); !maps.Equal(got, want) {
				t.Fatalf("the carried tree is\n%q\nwant main's with the branch's work\n%q", got, want)
			}
		})
	}
}
