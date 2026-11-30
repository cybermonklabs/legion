package prepush

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// failingTools is a fetcher that can install nothing.
type failingTools struct{}

func (failingTools) Go(context.Context, string) (fetch.Tool, error) {
	return fetch.Tool{}, errors.New("no network")
}
func (failingTools) Bun(context.Context, string, []byte) (fetch.Tool, error) {
	return fetch.Tool{}, errors.New("no network")
}
func (failingTools) Node(context.Context, string, string) (fetch.Tool, error) {
	return fetch.Tool{}, errors.New("no network")
}

// A selected check whose program, tool or secret this machine lacks is incomplete, and so is
// the run: never passed, never a failure of the change.
func TestAbsentSelectedToolOrCredentialIsIncomplete(t *testing.T) {
	workflow := routerWorkflow + `  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: prepare
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e
        with:
          go-version: 1.27.3
      # prepush: check
      - name: Needs Go
        run: go version
  tool:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Runs a missing program
        run: quality-no-such-program --version
  secret:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Needs a secret
        env:
          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
        run: test -n "$PRIVATE_NAME_TERMS"
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, c *run.Contexts) {
		for name, act := range LocalActions(failingTools{}, root, nil) {
			if _, ok := o.Actions[name]; !ok {
				o.Actions[name] = act
			}
		}
		o.BasePath = []string{"/usr/bin", "/bin"}
	})
	for name, reason := range map[string]string{
		"Needs Go":               "the exact Go 1.27.3 could not be installed",
		"Runs a missing program": "not on this machine (exit 127)",
		"Needs a secret":         "PRIVATE_NAME_TERMS",
	} {
		r := result(t, res, name)
		if r.Status != run.StepIncomplete {
			t.Errorf("%s is %s, want incomplete", name, r.Status)
		}
		if name == "Needs Go" {
			// The check never ran: its own reason is the failed preparation, which names the tool.
			if !strings.Contains(r.Reason, "preparation before it failed") {
				t.Errorf("%s's reason %q names no failed preparation", name, r.Reason)
			}
			continue
		}
		if !strings.Contains(r.Reason, reason) {
			t.Errorf("%s's reason %q does not say %q", name, r.Reason, reason)
		}
	}
	if prep := result(t, res, "#0"); prep.Status != run.StepIncomplete || !strings.Contains(prep.Reason, "the exact Go 1.27.3 could not be installed") {
		t.Errorf("the setup-go step is %+v", prep)
	}
	if res.Verdict != run.StepIncomplete {
		t.Fatalf("verdict %s, want incomplete: %v", res.Verdict, res.Reasons)
	}
}

// The execution tree's fixed path is what lets Go's own caches serve the next run: a test result
// cached at one head is reused at the next head that leaves its package alone, and a copy of the
// same tree at another path reuses nothing, because the build records its directory.
func TestMovedTreeControlLosesStandardCacheReuse(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go on PATH")
	}
	co := newCheckout(t, map[string]string{
		"go.mod":      "module example.invalid/p\n\ngo 1.21\n",
		"p/p.go":      "package p\n\nfunc Two() int { return 2 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestTwo(t *testing.T) {\n\tif Two() != 2 {\n\t\tt.Fatal(Two())\n\t}\n}\n",
		"other.txt":   "1\n",
	})
	cache := t.TempDir()
	gotest := func(dir string) string {
		t.Helper()
		cmd := exec.Command(goBin, "test", "./p")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOCACHE="+cache, "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local", "GOWORK=off")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go test in %s: %v\n%s", dir, err, out)
		}
		return string(out)
	}
	check := func() (*gitx.Tree, gitx.Checked) {
		t.Helper()
		tree, err := gitx.OpenTree(context.Background(), co.caller)
		if err != nil {
			t.Fatal(err)
		}
		checked, err := tree.Check(context.Background(), "main")
		if err != nil {
			t.Fatal(err)
		}
		return tree, checked
	}
	tree, first := check()
	dir := tree.Dir
	if out := gotest(dir); strings.Contains(out, "(cached)") {
		t.Fatalf("the first run is cached:\n%s", out)
	}
	if err := tree.Close(); err != nil {
		t.Fatal(err)
	}
	testgit.Commit(t, co.caller, map[string]string{"other.txt": "2\n"}, nil, "a change the package does not read")
	tree, second := check()
	defer tree.Close()
	if second.Head == first.Head || tree.Dir != dir {
		t.Fatalf("the second head %s runs in %s, want a new head in %s", second.Head, tree.Dir, dir)
	}
	if out := gotest(tree.Dir); !strings.Contains(out, "(cached)") {
		t.Fatalf("the next head at the same path reuses no cached result:\n%s", out)
	}
	// Control: the same tree at another path.
	moved := filepath.Join(t.TempDir(), "moved")
	if out, err := exec.Command("cp", "-a", tree.Dir, moved).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	if out := gotest(moved); strings.Contains(out, "(cached)") {
		t.Fatalf("the moved tree reuses the cached result, so the control cannot tell the fixed path from any:\n%s", out)
	}
}
