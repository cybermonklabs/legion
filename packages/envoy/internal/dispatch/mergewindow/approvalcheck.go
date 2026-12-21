package mergewindow

import "time"

// ApprovalCheckRun is the retained shape of old approval evidence. Admission does
// not read it.
type ApprovalCheckRun struct {
	Head        string    // the commit GitHub's run is at
	AppID       int64     // the App GitHub's run names
	ID          int64     // GitHub's check run id
	Conclusion  string    // GitHub's conclusion word, "" while the run has not completed
	CompletedAt time.Time // zero while the run has not completed
}
