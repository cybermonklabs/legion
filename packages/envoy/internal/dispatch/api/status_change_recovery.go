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

// statusChangeRecovery records the steps that committed so a repeat can finish the call. The
// recovery handle writes the event and ask IDs to the key and adds each step's entry and move in
// that step's transaction. It writes the finished mark and the answer's issue in the transaction
// that ends the call. The handle reads the entries and moves in commit order and decodes the
// same members its statements write, leaving unstored members empty.
type statusChangeRecovery struct {
	Changed   []statusChangeEntry `json:"changed"`
	Events    []int64             `json:"events"`
	Withdrawn []string            `json:"withdrawn"`
	Moved     []statusChangeMove  `json:"moved"`
	Finished  bool                `json:"finished"`
	Issue     *model.Issue        `json:"issue,omitempty"`
}

// UnmarshalJSON reads a recovery point for resumedStatusChange, refuseStatusChangeKey and the
// route's replay (bindRecoveryRoute). Each stored issue's blocked_by supplies both response spellings.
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
	WriteJSON(w, http.StatusOK, statusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}
