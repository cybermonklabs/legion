package mergebot

import (
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// Recovery names cancelled work that needs a new push of the same staging commit.
type Recovery struct {
	Restart bool
	Works   []string // sorted job names
}

func recoveryOf(jobs []RunJob) Recovery {
	restart := false
	for _, job := range jobs {
		if job.Conclusion == "failure" && job.FailedInGroupsStep {
			return Recovery{}
		}
		if job.Conclusion == "cancelled" || lostStagingRunner(job) {
			restart = true
		}
	}
	if !restart {
		return Recovery{}
	}
	var works []string
	for _, job := range jobs {
		if job.Conclusion == "cancelled" || lostStagingRunner(job) ||
			(job.Conclusion == "failure" && job.Name != CIOKCheck) {
			works = append(works, job.Name)
		}
	}
	slices.Sort(works)
	return Recovery{Restart: true, Works: slices.Compact(works)}
}

func lostStagingRunner(job RunJob) bool {
	return job.Conclusion == "failure" && (job.Steps == 0 || job.FailedSteps == 0)
}

// stagingRefOf admits only this staging's canonical two-level ref and a positive
// push number that fits an int. The caller also checks that this push was sent.
func stagingRefOf(id uuid.UUID, branch string) (int, bool) {
	tail, ok := strings.CutPrefix(branch, "automation/merge-bot/")
	if !ok {
		return 0, false
	}
	staging, number, ok := strings.Cut(tail, "/")
	if !ok || staging != id.String() || number == "" || number[0] < '1' || number[0] > '9' {
		return 0, false
	}
	for _, digit := range number {
		if digit < '0' || digit > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(number)
	return n, err == nil
}
