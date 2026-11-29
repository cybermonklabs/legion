package docs

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrInvalidCheckBranches refuses a check's new or changed branches attribute.
type ErrInvalidCheckBranches struct {
	BlockID string
	Branch  string
}

func (e *ErrInvalidCheckBranches) Error() string {
	if e.Branch == "" {
		return fmt.Sprintf("check %s: branches must name at least one branch", e.BlockID)
	}
	return fmt.Sprintf("check %s: branches contains invalid Git branch name %q", e.BlockID, e.Branch)
}

func refuseCheckBranches(tree, prior *pmdoc.Node) error {
	var held map[string]string
	for _, node := range checkBlockNodes(tree) {
		value, ok := node.Attrs["branches"].(string)
		if !ok {
			continue
		}
		if held == nil {
			held = make(map[string]string)
			for _, before := range checkBlockNodes(prior) {
				if value, ok := before.Attrs["branches"].(string); ok {
					id, _ := before.Attrs[pmdoc.BlockIDAttr].(string)
					held[id] = value
				}
			}
		}
		id, _ := node.Attrs[pmdoc.BlockIDAttr].(string)
		if before, ok := held[id]; ok && before == value {
			continue
		}
		branches := strings.Fields(value)
		if len(branches) == 0 {
			return &ErrInvalidCheckBranches{BlockID: id}
		}
		for _, branch := range branches {
			if !validCheckBranch(branch) {
				return &ErrInvalidCheckBranches{BlockID: id, Branch: branch}
			}
		}
	}
	return nil
}

// validCheckBranch checks the literal-name rules of git check-ref-format --branch.
// Checkout shorthands like @{-1} are not branch names and require a local reflog to expand.
func validCheckBranch(branch string) bool {
	if branch == "" || branch == "HEAD" || branch[0] == '-' || strings.HasSuffix(branch, ".") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "@{") {
		return false
	}
	for i := range len(branch) {
		b := branch[i]
		if b <= ' ' || b == 0x7f || strings.IndexByte("~^:?*[\\", b) >= 0 {
			return false
		}
	}
	for part := range strings.SplitSeq(branch, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
