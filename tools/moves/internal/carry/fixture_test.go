package carry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/splittest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

var histories struct {
	sync.Mutex
	dir   string
	built map[string]*movedRepo
}

type movedRepo struct {
	once             sync.Once
	dir, base, moved string
}

func TestMain(m *testing.M) {
	code := testwait.Run(m)
	if histories.dir != "" {
		_ = os.RemoveAll(histories.dir)
	}
	os.Exit(code)
}

type historyTB struct{ testing.TB }

func (h historyTB) TempDir() string {
	h.Helper()
	histories.Lock()
	defer histories.Unlock()
	if histories.dir == "" {
		dir, err := os.MkdirTemp("", "carry-test-histories-")
		if err != nil {
			h.Fatal(err)
		}
		histories.dir = dir
	}
	dir, err := os.MkdirTemp(histories.dir, "")
	if err != nil {
		h.Fatal(err)
	}
	return dir
}

func movedHistory(t *testing.T, files map[string]string, splits, later []manifest.Manifest) (dir, base, moved string) {
	t.Helper()
	key, err := json.Marshal([]any{files, splits, later})
	if err != nil {
		t.Fatal(err)
	}
	histories.Lock()
	if histories.built == nil {
		histories.built = map[string]*movedRepo{}
	}
	h := histories.built[string(key)]
	if h == nil {
		h = &movedRepo{}
		histories.built[string(key)] = h
	}
	histories.Unlock()
	h.once.Do(func() {
		dir := testrepo.Init(historyTB{t}, files)
		r := openRepo(t, dir)
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		moved := base
		for _, m := range splits {
			moved = splittest.MoveCommit(t, r, moved, m)
		}
		for _, m := range later {
			moved = testrepo.MoveCommit(t, r, moved, m)
		}
		h.dir, h.base, h.moved = dir, base, moved
	})
	if h.dir == "" {
		t.Fatal("the history of these files and maps failed where another test built it")
	}
	dir = t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(h.dir)); err != nil {
		t.Fatal(err)
	}
	return dir, h.base, h.moved
}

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

type rename struct {
	dir, base, upstream, head string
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

func newRename(t *testing.T, branch map[string]string) rename {
	t.Helper()
	dir, base, upstream := movedHistory(t, baseFiles(), nil, []manifest.Manifest{asksMap()})
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	head := testrepo.Commit(t, dir, branch, nil, "branch work")
	return rename{dir: dir, base: base, upstream: upstream, head: head}
}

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
	result  carry.Result
	err     error
	stdout  string
	printed string
	code    int
}

func runCarry(t *testing.T, o carry.Options) outcome {
	t.Helper()
	return runCarryContext(t, testrepo.Context(t.Context()), o)
}

func runCarryContext(t *testing.T, ctx context.Context, o carry.Options) outcome {
	t.Helper()
	var stdout, printed bytes.Buffer
	result, err := carry.Run(ctx, o, &stdout)
	code := refuse.Print(&printed, err)
	if err == nil {
		code = result.Exit
	}
	return outcome{result: result, err: err, stdout: stdout.String(), printed: printed.String(), code: code}
}

func (o outcome) String() string {
	return "exit " + string(rune('0'+o.code)) + "\nstdout:\n" + o.stdout + "\nerror:\n" + o.printed
}

func openRepo(t *testing.T, dir string) *gitx.Repo {
	t.Helper()
	r, err := gitx.Open(testrepo.Context(t.Context()), dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func revParse(t *testing.T, dir string, revs ...string) []string {
	t.Helper()
	return strings.Split(testrepo.Git(t, dir, append([]string{"rev-parse"}, revs...)...), "\n")
}

func noLeftovers(t *testing.T, ws *gitx.Repo) {
	t.Helper()
	refs, err := ws.Line(context.Background(), "for-each-ref", "refs/heads/legion-carry/")
	if err != nil || refs != "" {
		t.Fatalf("refs under refs/heads/legion-carry/ are left: %q, %v", refs, err)
	}
	if bookmarks := testrepo.JJ(t, ws.Dir, "bookmark", "list", "--all", "-T", `name ++ "\n"`); strings.Contains(bookmarks, "legion-carry") {
		t.Fatalf("legion-carry bookmarks are left:\n%s", bookmarks)
	}
}
