package store

import (
	"errors"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

func never() (bool, error) { return false, nil }

func had() (bool, error) { return true, nil }

func TestARowTakesTheTopicsOfAReturnOverOnce(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)
	_, kv := rawInterestBucket(t, conn)
	const before, back, since = "notifications.dispatch.issue.KEY-1.>", "notifications.dispatch.issue.KEY-2.>", "notifications.dispatch.issue.KEY-3.>"
	for sessionID, held := range map[string]func(sessionID string){
		"ses_live": func(sessionID string) {
			if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1", Dir: "/work"}, []string{contracts.LegacyAgentSubject(sessionID), before}); err != nil {
				t.Fatal(err)
			}
		},
		"ses_none": func(string) {},
		"ses_damaged": func(sessionID string) {
			if _, err := kv.Put(sessionID, []byte("{")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		held(sessionID)
		live, own := sessionID == "ses_live", contracts.LegacyAgentSubject(sessionID)
		want := []string{back}
		if live {
			want = []string{own, back}
		}
		requireRow := func(stay uint64, stopped bool, want []string) {
			t.Helper()
			row, _, err := reg.RefreshAtLeader(t.Context(), sessionID)
			if err != nil || row.Stay != stay || row.Stopped != stopped || !slices.Equal(row.Topics, want) || (row.MachineID == "") != stopped {
				t.Fatalf("%s: the row is %+v, %v; want stay %d, stopped %t, topics %v", sessionID, row, err, stay, stopped, want)
			}
		}
		if err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, never); err != nil {
			t.Fatal(err)
		}
		requireRow(8, !live, want)

		if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1"}, []string{own, since}); err != nil {
			t.Fatal(err)
		}
		if err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, never); err != nil {
			t.Fatal(err)
		}
		requireRow(8, false, []string{own, back, since})

		if err := reg.TakeReturn(t.Context(), sessionID, 12, []string{before}, never); err != nil {
			t.Fatal(err)
		}
		requireRow(12, false, []string{own, before})

		if err := kv.Delete(sessionID); err != nil {
			t.Fatal(err)
		}
		unread := errors.New("no answer")
		if err := reg.TakeReturn(t.Context(), sessionID, 12, []string{before}, func() (bool, error) { return false, unread }); !errors.Is(err, unread) {
			t.Fatalf("%s: with no answer about the row that is gone: %v, want %v", sessionID, err, unread)
		}
		if row, _, err := reg.RefreshAtLeader(t.Context(), sessionID); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("%s: with no answer about the row that is gone it is %+v, %v; want none", sessionID, row, err)
		}
		if err := reg.TakeReturn(t.Context(), sessionID, 12, []string{before}, had); err != nil {
			t.Fatal(err)
		}
		if row, _, err := reg.RefreshAtLeader(t.Context(), sessionID); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("%s: the row that is gone since it had the topics is %+v, %v; want none", sessionID, row, err)
		}
	}
}

func TestARowThatLostItsStaysNumberGetsItBackAndKeepsItsTopics(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)
	_, kv := rawInterestBucket(t, conn)
	const sessionID, back, since, lane = "ses_lost_its_number", "notifications.dispatch.issue.KEY-2.>", "notifications.dispatch.issue.KEY-3.>", "notifications.legion.acme.controller"
	for _, stored := range []Interest{
		{SessionID: sessionID, MachineID: "m1", Dir: "/work", Topics: []string{lane, since}, UpdatedAt: 1},
		{SessionID: sessionID, Topics: []string{lane, since}, UpdatedAt: 1, Stopped: true},
	} {
		raw, err := encodeInterest(stored)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(sessionID, raw); err != nil {
			t.Fatal(err)
		}
		requireRow := func(when string) {
			t.Helper()
			if row, _, err := reg.RefreshAtLeader(t.Context(), sessionID); err != nil || !reflect.DeepEqual(row, stored) {
				t.Fatalf("%s the row is %+v, %v; want %+v", when, row, err, stored)
			}
		}
		unread := errors.New("no answer")
		if err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, func() (bool, error) { return false, unread }); !errors.Is(err, unread) {
			t.Fatalf("with no answer about the row that has no number: %v, want %v", err, unread)
		}
		requireRow("with no answer")
		if err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, had); err != nil {
			t.Fatal(err)
		}
		stored.Stay = 8
		requireRow("after the return is taken over again")
		if err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, func() (bool, error) { return false, unread }); err != nil {
			t.Fatalf("with the number in the row: %v, want no question about it", err)
		}
	}
	const damaged = "{"
	if _, err := kv.Put(sessionID, []byte(damaged)); err != nil {
		t.Fatal(err)
	}
	if err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, had); err != nil {
		t.Fatal(err)
	}
	if entry, err := kv.Get(sessionID); err != nil || string(entry.Value()) != damaged {
		t.Fatalf("the row that does not decode was replaced: %v, %v", entry, err)
	}
}

func TestARowKeepsTheNoticeLaneOfTheRoleThatItsSessionHoldsThroughAReturn(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)
	const holder, former, role, lane = "ses_holds_the_role", "ses_held_it_before", "legion-acme-controller", "notifications.legion.acme.controller"
	const back = "notifications.dispatch.issue.KEY-2.>"
	for _, sessionID := range []string{former, holder} {
		if _, _, err := reg.SetRole(sessionID, "m1", role, false); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1"}, []string{contracts.LegacyAgentSubject(sessionID), lane}); err != nil {
			t.Fatal(err)
		}
	}
	for sessionID, keeps := range map[string]bool{holder: true, former: false} {
		if err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, never); err != nil {
			t.Fatal(err)
		}
		row, _, err := reg.RefreshAtLeader(t.Context(), sessionID)
		if err != nil || slices.Contains(row.Topics, lane) != keeps || !slices.Contains(row.Topics, back) {
			t.Errorf("the row of %s has the topics %v, %v; want the lane there: %t", sessionID, row.Topics, err, keeps)
		}
	}
}

func TestARowThatIsMadeWhileAReturnIsTakenOverGetsItsTopics(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	const sessionID, back = "ses_made_meanwhile", "notifications.dispatch.issue.KEY-2.>"
	own := contracts.LegacyAgentSubject(sessionID)
	var makeRow atomic.Pointer[func()]
	reg := openRegistry(t, conn, WithClock(func() time.Time {
		if act := makeRow.Swap(nil); act != nil {
			(*act)()
		}
		return registryClockStart
	}))
	_, kv := rawInterestBucket(t, conn)
	act := func() {
		if _, err := kv.Put(sessionID, []byte(`{"session_id":"`+sessionID+`","machine_id":"m1","updated_at":1,"topics":["`+own+`"]}`)); err != nil {
			t.Error(err)
		}
	}
	waitFor(t, reg.roleWatcher.Ready)
	makeRow.Store(&act)
	if err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, never); err != nil {
		t.Fatal(err)
	}
	row, _, err := reg.RefreshAtLeader(t.Context(), sessionID)
	if want := []string{own, back}; err != nil || row.Stay != 8 || row.Stopped || !slices.Equal(row.Topics, want) {
		t.Fatalf("the row is %+v, %v; want the topics %v of the stay 8", row, err, want)
	}
}
