package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	pointChanged   = "changed"
	pointEvents    = "events"
	pointWithdrawn = "withdrawn"
	pointMoved     = "moved"
	pointFinished  = "finished"
	pointIssue     = "issue"
)

type statusChangeRecovery struct {
	Changed   []statusChangeEntry `json:"changed"`
	Events    []int64             `json:"events"`
	Withdrawn []string            `json:"withdrawn"`
	Moved     []statusChangeMove  `json:"moved"`
	Finished  bool                `json:"finished"`
	Issue     *model.Issue        `json:"issue,omitempty"`
}

// UnmarshalJSON reads a point whose issues an earlier build may have stored with blocked_by alone.
func (point *statusChangeRecovery) UnmarshalJSON(data []byte) error {
	type stored statusChangeRecovery
	if err := json.Unmarshal(data, (*stored)(point)); err != nil {
		return err
	}
	if point.Issue != nil {
		model.NormalizeIssueDependencies(&point.Issue.BlockedBy, &point.Issue.Needs)
	}
	for _, entry := range point.Changed {
		if entry.Issue != nil {
			model.NormalizeIssueDependencies(&entry.Issue.BlockedBy, &entry.Issue.Needs)
		}
	}
	return nil
}

func (point *statusChangeRecovery) holds(key string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry statusChangeEntry) bool { return entry.Key == key })
}

func (point *statusChangeRecovery) closes(named string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry statusChangeEntry) bool {
		return entry.Key == named && entry.Status == "done"
	})
}

func (point *statusChangeRecovery) fence(sequence int64) *issueWriteFence {
	own := map[int64]bool{}
	if point != nil {
		for _, id := range point.Events {
			own[id] = true
		}
	}
	return &issueWriteFence{sequence: sequence, own: own}
}

func (s *server) replayStatusChange(w http.ResponseWriter, r *http.Request, point statusChangeRecovery, _ []byte) {
	if point.Issue == nil {
		s.writeStatusChangeRefusal(w, r, errors.New("the recovery point of a finished status change holds no answer's issue"), point.Changed)
		return
	}
	s.writeStatusChangeAnswer(w, r, statusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}
