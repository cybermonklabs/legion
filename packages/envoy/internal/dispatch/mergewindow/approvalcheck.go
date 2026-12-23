package mergewindow

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

// ApprovalCheck is the deployment's approval check: the check run's name and the GitHub App
// whose run of it counts. Name "" means none is configured, and every repository is in review
// mode. A repository is in check mode while its required checks name Name (CheckMode).
type ApprovalCheck struct {
	Name  string
	AppID int64
}

// ApprovalCheckRun is GitHub's newest run of the approval check by the trusted App at a commit,
// as the reconcile read it from GitHub's check run and the loader holds it.
type ApprovalCheckRun struct {
	Head        string    // the commit GitHub's run is at
	AppID       int64     // the App GitHub's run names
	ID          int64     // GitHub's check run id
	Conclusion  string    // GitHub's conclusion word, "" while the run has not completed
	CompletedAt time.Time // zero while the run has not completed
}

// CheckMode is whether a repository whose rules require required takes its approval from c, the
// deployment's approval check: one is configured and the rules require it. Else it is in review
// mode, and approval is a standing approving review. Each caller reads the mode from its
// arguments, so a repository's cutover takes effect at the next evaluation.
func (c ApprovalCheck) CheckMode(required []string) bool {
	return c.Name != "" && slices.Contains(required, c.Name)
}

// MaxAppID is the greatest App id an approval check can name: math.MaxInt32, the most GitHub's
// GraphQL Int holds. The reconcile's read filters check suites by it (CheckSuiteFilter.appId), and
// GitHub refuses every read whose id is past that.
const MaxAppID = math.MaxInt32

// ParseApprovalCheck reads the approval check's setting: name, the check run's name, trimmed, and
// appID, the GitHub App whose run of it counts, as its caller read it: 0 where it is unset, else a
// whole number from 1 through MaxAppID. It takes repos, the window's repository list. Both unset
// is no approval check, review mode in every repository (ApprovalCheck{}). Otherwise both are set,
// name is not merge-window, the window's own check run, and repos names a repository; anything
// else is refused, saying which.
func ParseApprovalCheck(name string, appID int64, repos []string) (ApprovalCheck, error) {
	check, err := parseApprovalCheck(name, appID)
	if err == nil && check.Name != "" && len(repos) == 0 {
		return ApprovalCheck{}, fmt.Errorf("set while the merge window serves no repository")
	}
	return check, err
}

// CheckApprovalCheck refuses the approval check's setting, name and appID as ParseApprovalCheck
// takes them, where ParseApprovalCheck refuses it whatever the window's repository list: one of
// the two set without the other, or merge-window as the name. It reads no repository list, for a
// caller whose list was itself refused.
func CheckApprovalCheck(name string, appID int64) error {
	_, err := parseApprovalCheck(name, appID)
	return err
}

// parseApprovalCheck is ParseApprovalCheck without its rule on the repository list.
func parseApprovalCheck(name string, appID int64) (ApprovalCheck, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "" && appID == 0:
		return ApprovalCheck{}, nil
	case appID == 0:
		return ApprovalCheck{}, fmt.Errorf("the approval check %q has no App id: set both or neither", name)
	case name == "":
		return ApprovalCheck{}, fmt.Errorf("the App id %d has no approval check: set both or neither", appID)
	case name == checknames.MergeWindowCheck:
		return ApprovalCheck{}, fmt.Errorf("the approval check %q is the merge window's own check run", name)
	}
	return ApprovalCheck{Name: name, AppID: appID}, nil
}
