package provenance

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

func TestReadHeadRequiresSelectedMergeBase(t *testing.T) {
	t.Parallel()
	for _, bootstrap := range []bool{false, true} {
		for _, history := range []string{"same head", "ancestor", "second parent ancestor", "diverged", "unrelated", "multiple bases"} {
			t.Run(fmt.Sprintf("bootstrap %t/%s", bootstrap, history), func(t *testing.T) {
				files := map[string]string{"marker": "marker\n"}
				if !bootstrap {
					files["list.txt"] = "held\n"
				}
				root := testrepo.Init(t, files)
				ancestor := testrepo.Git(t, root, "rev-parse", "HEAD")
				tree := testrepo.Git(t, root, "rev-parse", "HEAD^{tree}")
				first := testrepo.Git(t, root, "commit-tree", tree, "-p", ancestor, "-m", "first")
				second := testrepo.Git(t, root, "commit-tree", tree, "-p", ancestor, "-m", "second")
				base, head := ancestor, ancestor
				switch history {
				case "ancestor":
					head = first
				case "second parent ancestor":
					base = second
					head = testrepo.Git(t, root, "commit-tree", tree, "-p", first, "-p", second, "-m", "merge")
				case "diverged":
					base, head = second, first
				case "unrelated":
					base = testrepo.Git(t, root, "commit-tree", tree, "-m", "unrelated")
					head = first
				case "multiple bases":
					base = testrepo.Git(t, root, "commit-tree", tree, "-p", first, "-p", second, "-m", "left")
					head = testrepo.Git(t, root, "commit-tree", tree, "-p", second, "-p", first, "-m", "right")
				}
				testrepo.Git(t, root, "checkout", "-q", "--detach", head)
				got, err := Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{Mode: "head"})
				switch history {
				case "diverged", "unrelated", "multiple bases":
					if err == nil || (!strings.Contains(err.Error(), "merge base") && !strings.Contains(err.Error(), "merge-base")) {
						t.Fatalf("head comparison with %s base = %+v, %v; want a merge-base refusal", history, got, err)
					}
				default:
					if err != nil || len(got.Maps) != 0 || (len(got.Lists) == 0) != bootstrap {
						t.Fatalf("head comparison with %s base = %+v, %v; want the selected ancestor accepted", history, got, err)
					}
				}
			})
		}
	}
}
