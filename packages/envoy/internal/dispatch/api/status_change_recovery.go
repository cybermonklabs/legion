package api

// status_change_recovery.go is the recovery point of a keyed status change (status_change.go).

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The members of a status change's recovery point (statusChangeRecovery), each named here once:
// every statement that writes the point or reads it names them by these constants, and each field
// of statusChangeRecovery has its member's constant as its json tag, which
// TestEachFieldOfAStatusChangesRecoveryPointIsTaggedWithItsMember holds.
const (
	// pointChanged is the entry of each step that wrote, which recoveryPointRead gathers from
	// request_key_steps.
	pointChanged = "changed"
	// pointEvents is the ids of the events the steps appended on the issue the call names.
	pointEvents = "events"
	// pointWithdrawn is the ids of the asks the named issue's own close withdrew.
	pointWithdrawn = "withdrawn"
	// pointMoved is what each step of an option changed, which the comment on the named issue
	// lists, and which recoveryPointRead gathers from request_key_steps.
	pointMoved = "moved"
	// pointFinished is the mark that every step of the call ran.
	pointFinished = "finished"
	// pointIssue is the answer's issue, written with the mark.
	pointIssue = "issue"
)

// statusChangeRecovery records the steps that committed so a repeat can finish the call. The
// recovery handle writes the event and ask IDs to the key and adds each step's entry and move in
// that step's transaction. It writes the finished mark and the answer's issue in the transaction
// that ends the call. The handle reads the entries and moves in commit order and decodes the
// same members its statements write, leaving unstored members empty.
type statusChangeRecovery struct {
	// Changed is the entry of each step that wrote, in the order the steps committed, each with
	// its issue as its step's write answered it, which every answer from the point carries.
	Changed []statusChangeEntry `json:"changed"`
	// Events is the ids of every event the steps appended on the issue the call names, which the
	// fence of a resumed attempt counts as the call's own.
	Events []int64 `json:"events"`
	// Withdrawn is the ids of the asks that the close of the issue the call names withdrew, which
	// that close's ask sweep takes.
	Withdrawn []string `json:"withdrawn"`
	// Moved is what each step of an option changed, in the order the steps committed, which the
	// comment on the issue the call names lists (statusChangeRun.namedComment).
	Moved []statusChangeMove `json:"moved"`
	// Finished is the mark that every step of the call ran.
	Finished bool `json:"finished"`
	// Issue is the answer's issue (statusChangeRun.namedIssue), written with the mark, which a
	// replay answers.
	Issue *model.Issue `json:"issue,omitempty"`
}

// UnmarshalJSON reads a recovery point for resumedStatusChange, refuseStatusChangeKey and the
// route's replay (bindRecoveryRoute). Each stored issue's blocked_by supplies both response
// spellings.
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

// holds reports whether the point holds the entry of key's step, which counts that step as made.
// A nil point holds none.
func (point *statusChangeRecovery) holds(key string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry statusChangeEntry) bool { return entry.Key == key })
}

// closes reports whether the point holds the close of named, the issue the call names, by its own
// step: an entry of named at done, which a step writes only when it closes the issue, since the
// PATCH's gate refuses done on an issue already closed.
func (point *statusChangeRecovery) closes(named string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry statusChangeEntry) bool {
		return entry.Key == named && entry.Status == "done"
	})
}

// fence is the fence of a call that sent expected_sequence sequence, with every event the point
// holds counted as the call's own. A nil point holds none.
func (point *statusChangeRecovery) fence(sequence int64) *issueWriteFence {
	own := map[int64]bool{}
	if point != nil {
		for _, id := range point.Events {
			own[id] = true
		}
	}
	return &issueWriteFence{sequence: sequence, own: own}
}

// replayStatusChange answers a repeat of a keyed status change from its recovery point: a call
// whose point carries the mark, or one that answered a success beside its point. It answers the
// 200 of the call with what the point stores, the entries as their steps answered them and the
// answer's issue the mark was written with, and reads nothing. No step and no fence runs again, so
// a later write of an issue the call changed, its close's ask sweep among them, changes no answer
// of a call that finished. A point with no answer's issue is a fault of the server's own, since
// every finished point this build writes holds one, and is answered 500.
func (s *server) replayStatusChange(w http.ResponseWriter, r *http.Request, point statusChangeRecovery, _ []byte) {
	if point.Issue == nil {
		s.writeStatusChangeRefusal(w, r, errors.New("the recovery point of a finished status change holds no answer's issue"), point.Changed)
		return
	}
	WriteJSON(w, http.StatusOK, statusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}
