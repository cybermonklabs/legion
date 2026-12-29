package roleservice_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	wholePassSeries  = "envoy_role_service_pass_completed_timestamp_seconds"
	marksReadSeries  = "envoy_role_service_marks_read"
	unreadableSeries = "envoy_role_service_unreadable_copies"
	unmarkedSeries   = "envoy_role_service_answers_without_mark"
	foreignSeries    = "envoy_role_service_foreign_messages_total"

	unreadableRecordsSeries = "envoy_role_service_unreadable_records_total"
	oldestSeries            = "envoy_role_service_oldest_unread_seconds"
	suspendedSeries         = "envoy_role_service_suspended_oldest_unread_seconds"
	liveSeries              = "envoy_role_service_live_oldest_unread_seconds"
	clockSeries             = "envoy_role_service_clock_difference_seconds"
	sideSeries              = "envoy_role_service_group_side"
	heldBackSeries          = "envoy_role_service_roles_held_back"
	endedSeries             = "envoy_role_service_messages_ended_total"
)

func seconds(at time.Time) float64 { return float64(at.UnixMilli()) / 1000 }

func (s *passScene) wants(series string, want float64) {
	s.Helper()
	if got := s.signal(series); got != want {
		s.Errorf("%s = %v, want %v", series, got, want)
	}
}

func TestTheSignalOfAPassMovesOnlyWhenItWasWhole(t *testing.T) {
	s := newPassScene(t)
	s.wants(wholePassSeries, 0)
	s.pass()
	whole := s.world.Now()
	s.wants(wholePassSeries, seconds(whole))
	s.wants(marksReadSeries, 1)
	s.world.Pass(time.Minute)
	if err := s.on(storetest.Around(s.world.Stores(), refuses("Marks.All"))).Pass(t.Context()); err == nil {
		t.Error("a pass that cannot read the marks is whole")
	}
	s.wants(wholePassSeries, seconds(whole))
	s.wants(marksReadSeries, 0)
}

func TestTheSignalsOfWaitingMail(t *testing.T) {
	s := newPassScene(t)
	s.stores("author", "m1")
	s.world.Pass(time.Hour)
	suspendedAgent(s)
	s.stores("reviewer", "m2")
	s.world.Pass(time.Hour)
	s.stores("reviewer", "m3")
	s.pass()
	s.wants(oldestSeries, 7200)
	s.wants(suspendedSeries, 3600)
	s.world.Pass(72 * time.Hour)
	s.pass()
	s.wants(oldestSeries, 0)
	s.wants(suspendedSeries, 0)
	s.wants(endedSeries+`{how="age"}`, 3)
}

func TestTheSignalOfMailThatALiveHolderLeaves(t *testing.T) {
	s := newPassScene(t)
	s.world.Private("OTHER", rolelease.No)
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.stores("author", "of nobody's role")
	s.stores("reviewer", "hidden", "OTHER")
	hours := func(want float64) {
		t.Helper()
		s.pass()
		s.wants(liveSeries, want*3600)
		s.world.Pass(time.Hour)
		s.world.Seen("ses_a", "p")
	}
	hours(0)
	s.stores("reviewer", "m1")
	hours(0)
	s.stores("reviewer", "m2")
	hours(1)
	s.world.Gone("ses_a", "p")
	hours(0)
	hours(3)
}

func TestTheSignalOfMailThatASuspendedAgentMayRead(t *testing.T) {
	s := newPassScene(t)
	s.world.Private("OTHER", rolelease.No)
	suspendedAgent(s)
	unplaced, err := rolelease.DecodeCopy([]byte(s.recordOf("reviewer", "unplaced")))
	if err != nil {
		t.Fatal(err)
	}
	unplaced.Placed = false
	record, err := rolelease.EncodeCopy(unplaced)
	if err != nil {
		t.Fatal(err)
	}
	s.storesAs(acme("reviewer").Mailbox()+"."+rolelease.CopyID(storedSender, "unplaced", acme("reviewer")), string(record))
	s.stores("reviewer", "hidden", "OTHER")
	hours := func(want float64) {
		t.Helper()
		s.pass()
		s.wants(suspendedSeries, want*3600)
		s.world.Pass(time.Hour)
	}
	hours(0)
	s.stores("reviewer", "of a public project", "OPEN")
	hours(0)
	hours(1)
	s.world.Private("OPEN", rolelease.Unknown)
	hours(2)
	s.world.Private("OPEN", rolelease.No)
	hours(0)
}

func TestTheSignalsOfAHolder(t *testing.T) {
	s := newPassScene(t)
	a := agent("ses_a")
	held := native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: s.claims("reviewer", a.Session, native.RoleClaimModeSoft)}
	s.storesAs(acme("reviewer").Mailbox()+".no-id", s.recordOf("reviewer", "m0"))
	s.stores("reviewer", "m1")
	s.stores("reviewer", "m2")
	page := s.engine.Page(t.Context(), a, native.RoleCatchupRequest{HeldRole: held})
	if len(page.Copies) != 2 {
		t.Fatalf("the page = %+v, want two copies", page)
	}
	s.wants("envoy_role_service_copies_passed_over_total", 1)
	ref := func(i int) native.RoleReceiptRequest {
		return native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[i].Copy, Seq: page.Copies[i].Seq}
	}
	s.engine.Receipt(t.Context(), a, ref(0))
	s.wants(endedSeries+`{how="receipt"}`, 1)
	s.wants(endedSeries+`{how="refusal"}`, 0)
	s.engine.Refuse(t.Context(), a, native.RoleRefuseRequest{RoleReceiptRequest: ref(1), Reason: native.DeadLetterReason{Kind: "unreadable"}})
	s.wants(endedSeries+`{how="refusal"}`, 1)
}

func TestTheSignalsOfTheClockAndOfTheGroups(t *testing.T) {
	s := newPassScene(t)
	s.world.StoreBehind(9 * time.Second)
	s.pass()
	s.wants(clockSeries, 9)
	s.world.StoreBehind(-12 * time.Second)
	s.world.Pass(time.Minute)
	if err := s.engine.Pass(t.Context()); err == nil {
		t.Error("a pass is whole although the clocks are 12 seconds apart")
	}
	s.wants(clockSeries, 12)
	s.wants(sideSeries+`{group="small",side="service"}`, 1)

	s.world.StoreBehind(0)
	s.world.Serve(roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideMoving}})
	s.world.Pass(time.Minute)
	s.pass()
	s.wants(sideSeries+`{group="small",side="service"}`, 0)
	s.wants(sideSeries+`{group="small",side="moving"}`, 1)
	s.wants(sideSeries+`{group="rest",side="missing"}`, 1)
}

// A label that is not from a fixed list could hold the name of a role, a session or a project.
func TestEveryLabelOfASignalIsFromAFixedList(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.stores("reviewer", "m1")
	s.pass()
	for _, series := range s.registry.Series() {
		if !series.Fixed {
			t.Errorf("%s takes its labels from its callers", series.Name)
		}
	}
}

// The list of the marks says whose are missing. So a single read that fails afterwards changes no count, and an owner
// that has not completed its marks lacks them too. A list with a mark that cannot be read says nothing of the others.
func TestTheSignalOfAnswersWithoutTheirMark(t *testing.T) {
	s := newPassScene(t)
	s.quiet()
	s.wants(unmarkedSeries, 0)
	s.world.Mark(markOfA, endOfA(s))
	if err := s.on(storetest.Around(s.world.Stores(), refuses("Marks.Read owner-1.ses_a"))).Pass(t.Context()); err == nil {
		t.Error("a pass that cannot read the end of a mark again is whole")
	}
	s.wants(unmarkedSeries, 0)
	s.world.LoseMarks("owner-1")
	s.pass()
	s.wants(unmarkedSeries, 1)
	for _, silent := range []string{"Marks.Read owner-1.ses_a", "Marks.All", "Links.Keys roles.>"} {
		_ = s.on(storetest.Around(s.world.Stores(), refuses(silent))).Pass(t.Context())
		s.wants(unmarkedSeries, 1)
	}
	spoilt := rolelease.MarkName{Owner: "owner-1", Session: "ses_c"}
	s.world.Mark(spoilt, rolelease.Mark{Spoiled: true})
	s.world.Mark(markOfA, endOfA(s))
	if err := s.engine.Pass(t.Context()); err == nil {
		t.Error("a pass with a spoiled mark is whole")
	}
	s.wants(unmarkedSeries, 1)
	s.world.DropMark(spoilt)
	s.pass()
	s.wants(unmarkedSeries, 0)
	s.world.DropMark(markOfA)
	put(t, &s.world.Links, answerOfA, `{"id":"`+rolelease.NoMark+`","state":"waits","since":"2026-12-27T12:00:00Z"}`)
	s.pass()
	if !record(t, &s.world.Links, answerOfA).Found {
		t.Error("the answer to no mark is gone while nobody knows whether one stands")
	}
	s.wants(unmarkedSeries, 0)
}
