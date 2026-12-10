package mergebot

import "time"

// StagingProgress is the phase evaluated by a stall decision. Build and
// within-push progress must remain unchanged as well as push/run identity.
type StagingProgress struct {
	SHA         string
	Push        int
	Run         int64
	SentAt      time.Time
	CompletedAt time.Time
}

func (s *Staging) Progress() StagingProgress {
	progress := StagingProgress{SHA: s.SHA}
	if len(s.Pushes) > 0 {
		push := s.Pushes[len(s.Pushes)-1]
		progress.Push, progress.Run = push.N, push.Run
		progress.SentAt, progress.CompletedAt = push.SentAt, push.CompletedAt
	}
	return progress
}

// A lost conditional write is evidence that this snapshot is no longer current.
// Ask the bounded loop to re-read, rather than authorize a stall from it.
func stagingCAS(changed bool, err error) (bool, error) {
	if err != nil {
		return changed, err
	}
	return true, nil
}
