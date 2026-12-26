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

type ApprovalCheck struct {
	Name  string
	AppID int64
}

type ApprovalCheckRun struct {
	Head        string
	AppID       int64
	ID          int64
	Conclusion  string
	CompletedAt time.Time
}

func (c ApprovalCheck) CheckMode(required []string) bool {
	return c.Name != "" && slices.Contains(required, c.Name)
}

func ParseApprovalCheck(name, appID string, repos []string) (ApprovalCheck, error) {
	check, err := parseApprovalCheck(name, appID)
	if err == nil && check.Name != "" && len(repos) == 0 {
		return ApprovalCheck{}, fmt.Errorf("set while the merge window serves no repository")
	}
	return check, err
}

func CheckApprovalCheck(name, appID string) error {
	_, err := parseApprovalCheck(name, appID)
	return err
}

func parseApprovalCheck(name, appID string) (ApprovalCheck, error) {
	name, appID = strings.TrimSpace(name), strings.TrimSpace(appID)
	if name == "" && appID == "" {
		return ApprovalCheck{}, nil
	}
	id, err := strconv.ParseInt(appID, 10, 64)
	switch {
	case appID == "":
		return ApprovalCheck{}, fmt.Errorf("the approval check %q has no App id: set both or neither", name)
	case name == "":
		return ApprovalCheck{}, fmt.Errorf("the App id %q has no approval check: set both or neither", appID)
	case err != nil || id < 1:
		return ApprovalCheck{}, fmt.Errorf("the App id %q is not a positive whole number", appID)
	case id > math.MaxInt32:
		return ApprovalCheck{}, fmt.Errorf("the App id %q is above %d, the most GitHub's GraphQL Int holds", appID, math.MaxInt32)
	case name == checknames.MergeWindowCheck:
		return ApprovalCheck{}, fmt.Errorf("the approval check %q is the merge window's own check run", name)
	}
	return ApprovalCheck{Name: name, AppID: id}, nil
}
