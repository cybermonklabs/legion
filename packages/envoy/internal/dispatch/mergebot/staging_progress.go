package mergebot

import "time"

// StagingProgress is the state of a staging that a stalled end was judged from: the end applies only
// while the staging still holds it, its stored lost work, its stored timeout and the last good read
// of its build included. The store also refuses the end while the push's build journal holds a
// start of a Job (an admission, a worker copy of the Job or a pod), whenever that start was written.
// BuildEnded, where set, is the database time of the push's stored build result that the end was
// judged from: the store then matches that result in place of the Job starts and the last good
// read, as the Jobs that gave the result have ended.
type StagingProgress struct {
	SHA         string
	Push        int
	Run         int64
	SentAt      time.Time
	CompletedAt time.Time
	BuildReadAt time.Time
	Lost        int
	TimedOut    bool
	BuildEnded  time.Time
}

func (s *Staging) Progress() StagingProgress {
	progress := StagingProgress{SHA: s.SHA}
	if len(s.Pushes) > 0 {
		push := s.Pushes[len(s.Pushes)-1]
		progress.Push, progress.Run = push.N, push.Run
		progress.SentAt, progress.CompletedAt, progress.BuildReadAt = push.SentAt, push.CompletedAt, push.BuildReadAt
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
