package mergewindow

import (
	"fmt"
	"math"
	"slices"
	"strconv"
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

// ParseApprovalCheck reads the approval check's setting: name, the check run's name, and appID,
// the GitHub App whose run of it counts, each trimmed, with repos, the window's repository list.
// Both blank is no approval check, review mode in every repository (ApprovalCheck{}). Otherwise
// both are set, appID is a positive whole number no greater than math.MaxInt32, the most GitHub's
// GraphQL Int holds (the reconcile's read filters check suites by it, CheckSuiteFilter.appId, and
// GitHub refuses every read whose id is past that), name is not merge-window, and repos names a
// repository; anything else is refused, saying which.
func ParseApprovalCheck(name, appID string, repos []string) (ApprovalCheck, error) {
	check, err := parseApprovalCheck(name, appID)
	if err == nil && check.Name != "" && len(repos) == 0 {
		return ApprovalCheck{}, fmt.Errorf("set while the merge window serves no repository")
	}
	return check, err
}

// CheckApprovalCheck refuses the approval check's setting, name and appID, where
// ParseApprovalCheck refuses it whatever the window's repository list: one of the two set
// without the other, an App id that is not a positive whole number or is above math.MaxInt32, or
// CheckRunName as the name. It reads no repository list, for a caller whose list was itself
// refused.
func CheckApprovalCheck(name, appID string) error {
	_, err := parseApprovalCheck(name, appID)
	return err
}

// ApprovalCheckValueRefusals judges each of the approval check's two settings on its own value,
// whatever the other holds: nameErr refuses CheckRunName as the name, and appIDErr an App id
// that is not a positive whole number or is above math.MaxInt32. A blank value is refused by
// neither, so a caller can tell one of the two set alone that the pair would take from one it
// refuses.
func ApprovalCheckValueRefusals(name, appID string) (nameErr, appIDErr error) {
	name, appID = strings.TrimSpace(name), strings.TrimSpace(appID)
	if appID != "" {
		_, appIDErr = approvalAppID(appID)
	}
	return approvalCheckName(name), appIDErr
}

// parseApprovalCheck is ParseApprovalCheck without its rule on the repository list.
func parseApprovalCheck(name, appID string) (ApprovalCheck, error) {
	name, appID = strings.TrimSpace(name), strings.TrimSpace(appID)
	switch {
	case name == "" && appID == "":
		return ApprovalCheck{}, nil
	case appID == "":
		return ApprovalCheck{}, fmt.Errorf("the approval check %q has no App id: set both or neither", name)
	case name == "":
		return ApprovalCheck{}, fmt.Errorf("the App id %q has no approval check: set both or neither", appID)
	}
	id, err := approvalAppID(appID)
	if err != nil {
		return ApprovalCheck{}, err
	}
	if err := approvalCheckName(name); err != nil {
		return ApprovalCheck{}, err
	}
	return ApprovalCheck{Name: name, AppID: id}, nil
}

func approvalAppID(appID string) (int64, error) {
	id, err := strconv.ParseInt(appID, 10, 64)
	switch {
	case err != nil || id < 1:
		return 0, fmt.Errorf("the App id %q is not a positive whole number", appID)
	case id > math.MaxInt32:
		return 0, fmt.Errorf("the App id %q is above %d, the most GitHub's GraphQL Int holds", appID, math.MaxInt32)
	}
	return id, nil
}

func approvalCheckName(name string) error {
	if name == checknames.MergeWindowCheck {
		return fmt.Errorf("the approval check %q is the merge window's own check run", name)
	}
	return nil
}
