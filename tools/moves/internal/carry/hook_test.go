package carry

import (
	"bytes"
	"context"
	"io"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

// A registered afterMerge step runs once, on the one merge-tree result and the maps applied,
// before anything is written, and what it returns is what the carry writes.
func TestAfterMergeRunsBetweenMergeAndWrite(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, map[string]string{"f.txt": "l1\nl2\nl3\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	upstream := testrepo.Commit(t, dir, map[string]string{"f.txt": "l1\nU\nl3\n"}, nil, "upstream")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	head := testrepo.Commit(t, dir, map[string]string{"f.txt": "l1\nH\nl3\n"}, nil, "branch")

	settled := testrepo.Git(t, dir, "rev-parse", upstream+"^{tree}")
	var calls int
	saved := afterMerge
	t.Cleanup(func() { afterMerge = saved })
	afterMerge = append(slices.Clone(saved), func(ctx context.Context, r *gitx.Repo, moves []manifest.Loaded, _ splitSides, merged gitx.MergeResult, _ io.Writer) (gitx.MergeResult, error) {
		calls++
		if now, err := r.Commit(ctx, "HEAD"); err != nil || now != head {
			t.Errorf("HEAD is %s (%v) when the step runs, want the unwritten branch head %s", now, err, head)
		}
		if merged.Clean || !slices.Equal(merged.Conflicted, []string{"f.txt"}) || len(moves) != 0 {
			t.Errorf("the step got clean %v, conflicted %v, %d moves; want the conflict on f.txt and no move", merged.Clean, merged.Conflicted, len(moves))
		}
		return gitx.MergeResult{Tree: settled, Clean: true}, nil
	})

	var stdout bytes.Buffer
	result, err := Run(ctx, Options{Dir: dir, Target: "main"}, &stdout)
	if err != nil || result.Exit != 0 {
		t.Fatalf("Run = %+v, %v; want the step's settled result written clean\n%s", result, err, stdout.String())
	}
	if calls != 1 {
		t.Fatalf("the step ran %d times, want once", calls)
	}
	if got := testrepo.Git(t, dir, "rev-parse", "HEAD^{tree}"); got != settled {
		t.Fatalf("the carry wrote tree %s, want the step's %s", got, settled)
	}
}
