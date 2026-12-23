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

// JudgeApprovalCheck judges each of the approval check's two settings on its own value, whatever
// the other holds: name, the check run's name, and appID, the GitHub App whose run of it counts,
// each trimmed. nameErr refuses CheckRunName as the name, and appIDErr an App id that is not a
// positive whole number or is above math.MaxInt32, the most GitHub's GraphQL Int holds (the
// reconcile's read filters check suites by it, CheckSuiteFilter.appId, and GitHub refuses every
// read whose id is past that). A blank value is refused by neither. check holds each value its
// judgment takes; whether the two are set together, and whether the window serves a repository,
// are the caller's to judge.
func JudgeApprovalCheck(name, appID string) (check ApprovalCheck, nameErr, appIDErr error) {
	name, appID = strings.TrimSpace(name), strings.TrimSpace(appID)
	if nameErr = approvalCheckName(name); nameErr == nil {
		check.Name = name
	}
	if appID != "" {
		check.AppID, appIDErr = approvalAppID(appID)
	}
	return check, nameErr, appIDErr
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
