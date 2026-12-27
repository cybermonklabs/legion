package roleservice_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const noneWaitsLane = native.OwnerWakePrefix + "legion"

func noneWaitsMark(actor string, binding, number uint64) rolelease.Mark {
	return rolelease.Mark{Stands: rolelease.Yes, Actor: actor, Binding: binding, Number: number, Lane: noneWaitsLane}
}

func TestAnOwnerHearsOnceForEachMarkThatNoMailWaits(t *testing.T) {
	world := storetest.NewWorld(time.Now())
	want := []native.NoneWaits{
		{Session: "ses_a", Actor: "actor-1", BindingGeneration: 1, N: 5},
		{Session: "ses_a", Actor: "actor-2", BindingGeneration: 1, N: 5},
		{Session: "ses_a", Actor: "actor-1", BindingGeneration: 2, N: 5},
		{Session: "ses_a", Actor: "actor-1", BindingGeneration: 1, N: 6},
	}
	for _, m := range slices.Concat(want, want) {
		if err := roleservice.TellNoneWaits(world.Engine(), t.Context(), m.Session, noneWaitsMark(m.Actor, m.BindingGeneration, m.N)); err != nil {
			t.Fatalf("%+v: %v", m, err)
		}
	}
	var told []native.NoneWaits
	for _, notice := range world.Notices() {
		kind, _, err := native.ParseRoleLaneMsgID(notice.ID)
		if err != nil || kind != native.LaneKindNonewaits || notice.Subject != noneWaitsLane {
			t.Errorf("stored on %s under %s (%v)", notice.Subject, notice.ID, err)
		}
		message, err := native.DecodeLaneMessage(notice.Body)
		if err != nil || message.NoneWaits == nil {
			t.Fatalf("stored %s (%v)", notice.Body, err)
		}
		told = append(told, *message.NoneWaits)
	}
	if !slices.Equal(told, want) {
		t.Errorf("the owner hears %+v, want %+v", told, want)
	}
}

type noticesThatTakeNothing struct{ roleservice.Notices }

func (noticesThatTakeNothing) Store(context.Context, string, string, []byte) error {
	return errors.New("the store takes no message now")
}

func TestAnOwnerThatCannotBeToldIsAnError(t *testing.T) {
	for name, row := range map[string]struct {
		mark rolelease.Mark
		hide func(*roleservice.Stores)
	}{
		"the service's key cannot be read": {noneWaitsMark("actor-1", 1, 5), func(s *roleservice.Stores) { s.Links = unreadable{s.Links} }},
		"the store takes no message":       {noneWaitsMark("actor-1", 1, 5), func(s *roleservice.Stores) { s.Notices = noticesThatTakeNothing{s.Notices} }},
		"the mark names no actor":          {noneWaitsMark("", 1, 5), func(*roleservice.Stores) {}},
	} {
		t.Run(name, func(t *testing.T) {
			world := storetest.NewWorld(time.Now())
			stores := world.Stores()
			row.hide(&stores)
			if err := roleservice.TellNoneWaits(world.EngineOn(stores), t.Context(), "ses_a", row.mark); err == nil || len(world.Notices()) != 0 {
				t.Errorf("error %v, and %d messages stored; want an error and none", err, len(world.Notices()))
			}
		})
	}
}

func TestTheWakeOfAnOwnerHasAnIDOfThisService(t *testing.T) {
	now := time.Now()
	mark := noneWaitsMark("actor-1", 1, 5)
	mark.Sees = native.Visibility{Known: true}
	facts := rolelease.Facts{
		Lease: rolelease.Lease{Role: rolelease.Role{Project: "ACME", Name: "reviewer"}, Holder: &rolelease.Holder{Session: "ses_a"}, Epoch: 1},
		Mark:  mark, Now: now,
	}
	mail := []rolelease.Unread{{ID: "c1", First: now, Mentions: rolelease.Mentions{Placed: true}}}
	wakes := rolelease.Nudges(facts, mail, func(string) rolelease.Answer { return rolelease.Yes }, []byte("the service's own key"))
	if len(wakes) == 0 || wakes[0].Kind != rolelease.NudgeOwner {
		t.Fatalf("the wakes are %+v", wakes)
	}
	if kind, _, err := native.ParseRoleLaneMsgID(wakes[0].ID); err != nil || kind != native.LaneKindWake {
		t.Errorf("the id %s is read as %q (%v)", wakes[0].ID, kind, err)
	}
}
