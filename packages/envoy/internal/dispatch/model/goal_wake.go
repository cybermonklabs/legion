package model

import (
	"strconv"
	"strings"
)

// GoalWake names the exact waiting item revision and the identity kept through delivery retries.
type GoalWake struct {
	GoalID   string `json:"goal_id"`
	Issue    string `json:"issue"`
	ItemID   string `json:"item_id"`
	Revision int64  `json:"revision"`
	WakeID   string `json:"wake_id"`
	Reason   string `json:"reason,omitempty" enum:"ask_answered,ask_resolved,issue_done,pr_merged,pr_closed,check_due,check_repeat"`
}

// SplitGoalWakePullRequestRef reads a stored pull request reference without normalizing its repository.
func SplitGoalWakePullRequestRef(ref string) (string, int32, bool) {
	repo, raw, ok := strings.Cut(ref, "#")
	number, err := strconv.ParseInt(raw, 10, 32)
	if !ok || err != nil || number < 1 {
		return "", 0, false
	}
	return repo, int32(number), true
}
