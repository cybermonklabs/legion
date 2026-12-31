package mergebot

import "time"

type StagingProgress struct {
	SHA         string
	Push        int
	Run         int64
	SentAt      time.Time
	CompletedAt time.Time
	WaitedAt    time.Time
}

func (s *Staging) Progress() StagingProgress {
	progress := StagingProgress{SHA: s.SHA}
	if len(s.Pushes) > 0 {
		push := s.Pushes[len(s.Pushes)-1]
		progress.Push, progress.Run = push.N, push.Run
		progress.SentAt, progress.CompletedAt, progress.WaitedAt = push.SentAt, push.CompletedAt, push.WaitedAt
	}
	return progress
}

func stagingCAS(changed bool, err error) (bool, error) {
	if err != nil {
		return changed, err
	}
	return true, nil
}
