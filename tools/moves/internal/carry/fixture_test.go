package carry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

const (
	asksID  = "20261201120000-asks"
	oldDir  = "internal/dispatch/asks"
	newDir  = "internal/dispatch/modules/asks"
	oldPkg  = "example.com/m/internal/dispatch/asks"
	newPkg  = "example.com/m/internal/dispatch/modules/asks"
	apiBase = `package api

import (
	"example.com/m/internal/dispatch/asks"
)

var Count = asks.Followers()
`
	settleBase = `package asks

// Settle settles an ask.
func Settle() string {
	return "settled"
}
`
)

func asksMap() manifest.Manifest {
	return manifest.Manifest{
		ID: asksID, Kind: manifest.FileRename,
		Sources: []string{oldDir}, Destinations: []string{newDir},
		NonGoTargets: []string{"docs/**"},
		Writes:       []string{"internal/dispatch", "api", "docs"},
	}
}

// rename is a history with a file_rename on main: B holds package asks and a caller of it; U is
// the move, made as a move pull request makes it, the map applied to B with the map's registry
// directory added; H is a branch from B.
type rename struct {
	dir, base, upstream, head string
	repo                      *gitx.Repo
}

func baseFiles() map[string]string {
	return map[string]string{
		"go.mod":                "module example.com/m\n\ngo 1.27\n",
		oldDir + "/asks.go":     "package asks\n\n// Followers counts an ask's followers.\nfunc Followers() int { return 1 }\n",
		oldDir + "/settle.go":   settleBase,
		"api/api.go":            apiBase,
		"docs/notes.md":         "Asks live in internal/dispatch/asks.\n",
		"internal/other/o.go":   "package other\n",
		"README.md":             "readme\n",
		"internal/dispatch/x.y": "unrelated\n",
	}
}

// moveCommit commits on parent the move m as a move pull request makes it: m applied to parent's
// tree, with m's registry directory added. It returns the commit.
func moveCommit(t *testing.T, r *gitx.Repo, parent string, m manifest.Manifest) string {
	t.Helper()
	ctx := context.Background()
	moved, err := transform.Apply(ctx, r, parent+"^{tree}", m)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := r.HashBlob(ctx, append(data, '\n'))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := r.EditTree(ctx, moved, []gitx.Edit{{Path: manifest.RegistryDir + "/" + m.ID + "/manifest.json", Mode: "100644", OID: blob}})
	if err != nil {
		t.Fatal(err)
	}
	commit, err := r.CommitTree(ctx, nil, tree, []string{parent}, "move "+m.ID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

// newRename builds the history in a git repository, with main at U and the branch checked out at
// H. branch holds H's changes over B.
func newRename(t *testing.T, branch map[string]string) rename {
	t.Helper()
	ctx := context.Background()
	dir := testrepo.Init(t, baseFiles())
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	upstream := moveCommit(t, r, base, asksMap())
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	head := testrepo.Commit(t, dir, branch, nil, "branch work")
	return rename{dir: dir, base: base, upstream: upstream, head: head, repo: r}
}

// branchWork is a branch that edits a file under the moved directory, adds a new file there, adds
// a new caller of the old import path, and adds an import beside the old one in an existing
// caller: an ordinary merge conflicts on the new file's location, and a merge over the
// untransformed base conflicts on the existing caller's imports.
func branchWork() map[string]string {
	return map[string]string{
		oldDir + "/settle.go": strings.Replace(settleBase, `"settled"`, `"settled by the branch"`, 1),
		oldDir + "/new.go":    "package asks\n\n// New is the branch's new file.\nfunc New() int { return 2 }\n",
		"api/caller.go":       "package api\n\nimport \"" + oldPkg + "\"\n\nvar N = asks.New()\n",
		"api/api.go": `package api

import (
	"example.com/m/internal/dispatch/asks"
	"example.com/m/internal/other"
)

var Count = asks.Followers()

var _ = other.X
`,
	}
}

type outcome struct {
	result         carry.Result
	err            error
	stdout, stderr string
	printed        string
	code           int
}

func runCarry(t *testing.T, o carry.Options) outcome {
	t.Helper()
	var stdout, stderr, printed bytes.Buffer
	result, err := carry.Run(context.Background(), o, &stdout, &stderr)
	code := refuse.Print(&printed, err)
	if err == nil {
		code = result.Exit
	}
	return outcome{result: result, err: err, stdout: stdout.String(), stderr: stderr.String(), printed: printed.String(), code: code}
}

func (o outcome) String() string {
	return "exit " + string(rune('0'+o.code)) + "\nstdout:\n" + o.stdout + "\nstderr:\n" + o.stderr + "\nerror:\n" + o.printed
}

func openRepo(t *testing.T, dir string) *gitx.Repo {
	t.Helper()
	r, err := gitx.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// noLeftovers fails the test where a ref or bookmark the carry names is left in the workspace.
func noLeftovers(t *testing.T, ws string) {
	t.Helper()
	refs, err := openRepo(t, ws).Line(context.Background(), "for-each-ref", "refs/heads/legion-carry/")
	if err != nil || refs != "" {
		t.Fatalf("refs under refs/heads/legion-carry/ are left: %q, %v", refs, err)
	}
	if bookmarks := testrepo.JJ(t, ws, "bookmark", "list", "--all", "-T", `name ++ "\n"`); strings.Contains(bookmarks, "legion-carry") {
		t.Fatalf("legion-carry bookmarks are left:\n%s", bookmarks)
	}
}
