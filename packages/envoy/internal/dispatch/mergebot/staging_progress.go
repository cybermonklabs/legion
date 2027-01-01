package mergebot

import "time"

// StagingProgress is the state of a staging that a stalled end was judged from: the end applies only
// while the staging still holds it, its stored lost work and stored timeout included.
type StagingProgress struct {
	SHA            string
	Push           int
	Run            int64
	SentAt         time.Time
	CompletedAt    time.Time
	Lost           int
	TimedOut       bool
	ResultRecorded bool
}

func (s *Staging) Progress() StagingProgress {
	progress := StagingProgress{SHA: s.SHA}
	if len(s.Pushes) > 0 {
		push := s.Pushes[len(s.Pushes)-1]
		progress.Push, progress.Run = push.N, push.Run
		progress.SentAt, progress.CompletedAt = push.SentAt, push.CompletedAt
		progress.Lost, progress.TimedOut = len(push.Cancelled), len(push.TimedOut) > 0
		progress.ResultRecorded = push.Result != nil
	}
	return progress
}

func stagingCAS(changed bool, err error) (bool, error) {
	if err != nil {
		return changed, err
	}
	return true, nil
}
