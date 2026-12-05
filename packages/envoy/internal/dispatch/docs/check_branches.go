package docs

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	if strings.Contains(e.Branch, ":") {
		return fmt.Sprintf("check %s: branches contains invalid repository-qualified branch %q; want <owner>/<repo>:<branch>", e.BlockID, e.Branch)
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

// CheckBranchScope parses the entries for one check. Invalid entries in previously stored
// documents match no head.
func CheckBranchScope(entries []string) model.CheckBranchSet {
	if len(entries) == 0 {
		return nil
	}
	branches := make(model.CheckBranchSet, len(entries))
	for _, entry := range entries {
		if branch, ok := parseCheckBranch(entry); ok {
			branches[branch] = struct{}{}
		}
	}
	return branches
}

func validCheckBranch(entry string) bool {
	_, ok := parseCheckBranch(entry)
	return ok
}

// parseCheckBranch reads a branch name or <owner>/<repo>:<branch>.
func parseCheckBranch(entry string) (model.CheckBranch, bool) {
	repo, branch, qualified := strings.Cut(entry, ":")
	if !qualified {
		repo, branch = "", entry
	} else if _, _, err := refs.SplitGitHubRepo(repo); err != nil {
		return model.CheckBranch{}, false
	}
	repo = strings.ToLower(repo)
	if strings.HasSuffix(repo, ".git") || !validGitBranchName(branch) {
		return model.CheckBranch{}, false
	}
	return model.CheckBranch{Repo: repo, Ref: branch}, true
}

// validGitBranchName excludes checkout shorthands, including @ alone (HEAD).
func validGitBranchName(branch string) bool {
	if branch == "" || branch == "HEAD" || branch == "@" || branch[0] == '-' || strings.HasSuffix(branch, ".") ||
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
