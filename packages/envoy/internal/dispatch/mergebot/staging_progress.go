package mergebot

import "time"

// StagingProgress is the state of a staging that a stalled end was judged from: the end applies only
// while the staging still holds it, its stored lost work, stored timeout and journaled reruns
// (rerunSteps) included.
type StagingProgress struct {
	SHA         string
	Push        int
	Run         int64
	SentAt      time.Time
	CompletedAt time.Time
	Lost        int
	TimedOut    bool
	RerunSteps  int
}

func (s *Staging) Progress() StagingProgress {
	progress := StagingProgress{SHA: s.SHA}
	if len(s.Pushes) > 0 {
		push := s.Pushes[len(s.Pushes)-1]
		progress.Push, progress.Run = push.N, push.Run
		progress.SentAt, progress.CompletedAt = push.SentAt, push.CompletedAt
		progress.Lost, progress.TimedOut = len(push.Cancelled), len(push.TimedOut) > 0
		progress.RerunSteps = rerunSteps(push.Reruns)
	}
	return progress
}

func stagingCAS(changed bool, err error) (bool, error) {
	if err != nil {
		return changed, err
	}
	return true, nil
}

// rerunSteps counts what the bot journaled of a push's reruns: each run, each ask of GitHub, each
// newer attempt found advanced and each end read. Each journal step raises it.
func rerunSteps(reruns []StagingRerun) int {
	steps := 0
	for _, rerun := range reruns {
		steps++
		if !rerun.RequestedAt.IsZero() {
			steps++
		}
		if rerun.Advanced {
			steps++
		}
		if !rerun.CompletedAt.IsZero() {
			steps++
		}
	}
	return steps
}
