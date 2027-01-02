package mergebot

import "time"

// StagingProgress is the state of a staging that a stalled end was judged from: the end applies only
// while the staging still holds it, its stored lost work, its stored timeout, the last good read of
// its build and its last recorded wait for the merge window included. The store also refuses the end
// while the push's build journal holds a start of a Job (an admission, a worker copy of the Job or a
// pod), whenever that start was written.
type StagingProgress struct {
	SHA         string
	Push        int
	Run         int64
	SentAt      time.Time
	CompletedAt time.Time
	BuildReadAt time.Time
	WaitedAt    time.Time
	Lost        int
	TimedOut    bool
}

func (s *Staging) Progress() StagingProgress {
	progress := StagingProgress{SHA: s.SHA}
	if len(s.Pushes) > 0 {
		push := s.Pushes[len(s.Pushes)-1]
		progress.Push, progress.Run = push.N, push.Run
		progress.SentAt, progress.CompletedAt = push.SentAt, push.CompletedAt
		progress.BuildReadAt, progress.WaitedAt = push.BuildReadAt, push.WaitedAt
		progress.Lost, progress.TimedOut = len(push.Cancelled), len(push.TimedOut) > 0
	}
	return progress
}

func stagingCAS(changed bool, err error) (bool, error) {
	if err != nil {
		return changed, err
	}
	return true, nil
}
