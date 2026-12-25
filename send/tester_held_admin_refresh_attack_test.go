package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testerHeldRegistration starts a registration of target whose known-session record write is held
// (the package's registration write fault blocks until release is closed), and answers once the write
// has reached its hold, when the registration's row and entry are already written. The registration's
// status arrives on the returned channel after release.
func testerHeldRegistration(t *testing.T, rig *privateRig, token, target, body string) (chan struct{}, chan int) {
	t.Helper()
	held, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
		if sessionID == target && once.CompareAndSwap(false, true) {
			close(held)
			<-release
		}
		return nil
	})
	t.Cleanup(func() { rig.deps.known.SetRegistrationWriteFault(nil) })
	code := make(chan int, 1)
	go func() { code <- rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", body).Code }()
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		close(release)
		t.Fatalf("setup: the registration's record write never reached its hold")
	}
	return release, code
}

// testerDuringHold makes one call while a registration's write is held and answers its status, or 0
// where the call has not answered 3 s into the hold; its answer then arrives on late.
func testerDuringHold(call func() int) (int, chan int) {
	late := make(chan int, 1)
	go func() { late <- call() }()
	select {
	case code := <-late:
		return code, nil
	case <-time.After(3 * time.Second):
		return 0, late
	}
}

// The reviewer's item 1 at #12513's 5018ff4c (aae758d1): a session's first registration, held after
// its row and entry are written, then the session's own delete of its interests (the admin route,
// DELETE /v1/interests/<session>). The held registration must answer 503, and the record must not hold
// the deleted topics. Control: no delete, where the held registration lands with its topics.
func TestTesterAttackAnInterestDeleteDuringAHeldFirstRegistrationLandsNoDeletedTopic(t *testing.T) {
	t.Parallel()
	const keep, drop = "notifications.team.tester-admin-keep", "notifications.team.tester-admin-drop"
	for _, deleted := range []bool{true, false} {
		name := "delete_during_the_hold"
		if !deleted {
			name = "control_no_delete"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_admin_" + strings.ReplaceAll(name, "_", "")
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			token := testerPersonToken(rig, target, "priv", "PRIV")
			release, registered := testerHeldRegistration(t, rig, token, target, testerRegistration(target, "tester first registration", "tester-first-cap", keep, drop))
			row := rig.call(t, http.MethodGet, token, "/v1/interests/"+target, "")
			t.Logf("%s: during the hold the row reads %d %s", name, row.Code, row.Body.String())
			var deleteCode int
			var late chan int
			if deleted {
				deleteCode, late = testerDuringHold(func() int {
					return rig.call(t, http.MethodDelete, token, "/v1/interests/"+target, "").Code
				})
				t.Logf("%s: the delete answered %d during the hold (0: not yet)", name, deleteCode)
			}
			close(release)
			code := <-registered
			if late != nil {
				t.Logf("%s: the delete answered %d after the release", name, <-late)
			}
			record, found := testerStoredRecord(t, rig, target)
			t.Logf("%s: the held registration answered %d; the record reads found %t title %q topics %v", name, code, found, record.Title, record.Topics)
			switch {
			case deleted && deleteCode >= 200 && deleteCode < 300 && code == http.StatusOK:
				t.Errorf("the first registration whose write was held behind a delete answered %d answered 200; want its refusal", deleteCode)
			case deleted && found && (slices.Contains(record.Topics, keep) || slices.Contains(record.Topics, drop)):
				t.Errorf("after the release the record holds a topic the session's delete removed: %v", record.Topics)
			case !deleted && (code != http.StatusOK || !found || !slices.Contains(record.Topics, drop)):
				t.Errorf("control: with no delete the held registration answered %d and the record reads found %t topics %v; want 200 and its topics", code, found, record.Topics)
			}
		})
	}
}

// The reviewer's item 2 at #12513's 5018ff4c (aae758d1, the refresh skip): a registration under the
// scope of the session's record, inside the refresh age, with a changed title and a new topic T, held
// after its entry is visible, then an unsubscribe of T. The record must not end with T. A second case
// keeps the record's own title, which the refresh skip takes as the same registration. Control: the
// changed title with no unsubscribe, where the held registration lands with T.
func TestTesterAttackAnUnsubscribeDuringAHeldChangedRegistrationFencesItsWrite(t *testing.T) {
	t.Parallel()
	const keep, topic = "notifications.team.tester-refresh-keep", "notifications.team.tester-refresh-t"
	for _, tc := range []struct {
		name        string
		title       string
		unsubscribe bool
	}{
		{"changed_title_unsubscribe_T", "tester changed title", true},
		{"same_title_unsubscribe_T", "tester first title", true},
		{"control_changed_title_no_unsubscribe", "tester changed title", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_refresh_" + strings.ReplaceAll(tc.name, "_", "")
			rig, _ := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			token := testerPersonToken(rig, target, "priv", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", testerRegistration(target, "tester first title", "tester-refresh-cap", keep)), http.StatusOK, "the first registration of "+target)
			first, _ := testerStoredRecord(t, rig, target)
			release, registered := testerHeldRegistration(t, rig, token, target, testerRegistration(target, tc.title, "tester-refresh-cap", keep, topic))
			var unsubscribeCode int
			var late chan int
			if tc.unsubscribe {
				unsubscribeCode, late = testerDuringHold(func() int {
					return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)).Code
				})
				t.Logf("%s: the unsubscribe of T answered %d during the hold (0: not yet)", tc.name, unsubscribeCode)
			}
			close(release)
			code := <-registered
			if late != nil {
				t.Logf("%s: the unsubscribe answered %d after the release", tc.name, <-late)
			}
			record, found := testerStoredRecord(t, rig, target)
			t.Logf("%s: first record title %q topics %v; the held registration answered %d; the record reads found %t title %q topics %v", tc.name, first.Title, first.Topics, code, found, record.Title, record.Topics)
			switch {
			case tc.unsubscribe && found && slices.Contains(record.Topics, topic):
				t.Errorf("after the release the record ends with %s, which the session unsubscribed (answered %d) while the registration's write was held: %v", topic, unsubscribeCode, record.Topics)
			case !tc.unsubscribe && (code != http.StatusOK || !found || !slices.Contains(record.Topics, topic)):
				t.Errorf("control: with no unsubscribe the held registration answered %d and the record reads found %t topics %v; want 200 and T", code, found, record.Topics)
			}
		})
	}
}
