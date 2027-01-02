package roleservice_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type actRow struct {
	name           string
	before         func(s *scene)
	act            func(s *scene) any
	want           string
	repeat, unsure []string
	after          func(s *scene)
	ofSuspended    bool
	givesUp        bool
}

func (row actRow) scene(t *testing.T, what string) *scene {
	s := newScene(t, what)
	if row.before != nil {
		row.before(s)
	}
	return s
}

func theActs() []actRow {
	holds := func(session string) func(*scene) { return func(s *scene) { s.holds(agent(session)) } }
	suspended := func(lost bool) func(*scene) {
		return func(s *scene) {
			s.holds(agent(sessionS))
			s.suspend(agent(sessionS))
			if lost {
				s.world.Leases.Lose()
			}
		}
	}
	claims := func(session, mode, previous string) func(*scene) any {
		return func(s *scene) any { return s.claim(agent(session), mode, previous) }
	}
	releases := func(session, mode string) func(*scene) any {
		return func(s *scene) any { return s.release(agent(session), mode) }
	}
	sends := func(by rolelease.Caller, change func(*roleservice.SendRequest)) func(*scene) any {
		return func(s *scene) any { return s.send(by, "m-1", change) }
	}
	mailFor := func(session string) func(*scene) {
		return func(s *scene) {
			s.send(sender, "m-1", nil)
			s.holds(agent(session))
			s.read(agent(session))
		}
	}
	stored := func(subject, id string) func(*scene) {
		return func(s *scene) {
			if !slices.ContainsFunc(s.world.Notices(), func(n storetest.Notice) bool { return n.Subject == subject && strings.HasPrefix(n.ID, id) }) {
				s.fails("no message %s… on %s after the pass", id, subject)
			}
		}
	}
	storesNothing := func(s *scene) {
		if stored := s.world.Notices(); len(stored) != 0 {
			s.fails("%+v is stored while the holder is suspended", stored)
		}
	}
	ends := func(s *scene) any {
		if err := s.engine.Pass(s.Context()); err != nil {
			return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable}
		}
		return native.RoleEndAnswer{Result: native.RoleEndResultDone}
	}
	const soft, hard = native.RoleClaimModeSoft, native.RoleClaimModeHard
	free := func(s *scene) {
		if got, err := s.engine.ReadHolder(s.Context(), agent(sessionB), native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"}); err != nil || got.Holder != nil {
			s.fails("the released role is held: %+v (%v)", got.Holder, err)
		}
	}
	return []actRow{
		{name: "a claim of a free role", act: claims(sessionA, soft, ""), want: "held"},
		{name: "a claim from a holder that has gone", before: func(s *scene) {
			s.holds(agent(sessionA))
			s.world.Pass(2 * time.Hour)
		}, act: claims(sessionB, soft, ""), want: "held"},
		{name: "a claim that replaces a session of the same person", before: holds(sessionA), act: claims(sessionB, soft, sessionA), want: "held",
			after: func(s *scene) {
				link := rolelease.Link{Session: sessionB, Replaced: sessionA}
				if record, err := s.world.Links.Read(s.Context(), link.Key()); err != nil || !record.Found {
					s.fails("the replaced session is not linked: %+v (%v)", record, err)
				}
			}},
		{name: "a hard claim of a suspended role", before: suspended(false), act: claims(sessionB, hard, ""), want: "held"},
		{name: "a hard claim of a suspended role without a lease", before: suspended(true), act: claims(sessionB, hard, ""), want: "held", ofSuspended: true},
		{name: "a suspended session's own claim without a lease", before: suspended(true), act: claims(sessionS, soft, ""), want: "held", ofSuspended: true},
		{name: "a release", before: holds(sessionA), act: releases(sessionA, native.RoleReleaseModeRelease), want: "done", repeat: []string{"superseded"}, after: free},
		{name: "a hand-back", before: holds(sessionA), act: releases(sessionA, native.RoleReleaseModeHandBack), want: "done"},
		{name: "a release of a suspended role", before: suspended(false), act: releases(sessionS, native.RoleReleaseModeRelease), want: "done", repeat: []string{"superseded"}, after: free, givesUp: true},
		{name: "a send to a holder that runs", before: holds(sessionA), act: sends(sender, nil), want: "delivered", unsure: []string{"stored"},
			after: func(s *scene) {
				if len(s.world.Pushes()) == 0 {
					s.fails("the holder got no push after the pass")
				}
			}},
		{name: "a send to a role that nobody holds", act: sends(sender, nil), want: "stored", after: stored("notifications.legion.wake", "legion.wake.role.")},
		{name: "a send to a suspended holder", before: suspended(false), act: sends(sender, nil), want: "stored", after: storesNothing},
		{name: "a send of Dispatch", before: holds(sessionA), act: sends(dispatch, nil), want: "delivered", unsure: []string{"stored"}},
		{name: "a daemon's send to a role that nobody holds", act: sends(daemon, nil), want: "refused"},
		{name: "a daemon's send to a suspended holder", before: suspended(false),
			act: sends(daemon, func(ask *roleservice.SendRequest) { ask.KnowsStored = true }), want: "stored", after: storesNothing},
		{name: "a page", before: mailFor(sessionA), act: func(s *scene) any { return s.page(agent(sessionA), 0) }, want: "page", unsure: []string{"page"}},
		{name: "a receipt", before: mailFor(sessionA), act: func(s *scene) any { return s.receipt(agent(sessionA)) }, want: "done"},
		{name: "a refusal", before: mailFor(sessionA), act: func(s *scene) any { return s.refuse(agent(sessionA)) }, want: "done",
			after: func(s *scene) {
				if got := s.send(sender, "m-1", nil).Result; got != rolelease.SendEnded {
					s.fails("the sender's repeat after the refusal = %s, want ended", got)
				}
			}},
		{name: "the end after 72 hours", before: func(s *scene) {
			s.holds(agent(sessionA))
			s.send(sender, "m-1", nil)
			s.send(dispatch, "m-2", nil)
			s.world.Pass(72 * time.Hour)
		}, act: ends, want: "done",
			after: func(s *scene) {
				s.world.Seen(sessionA, "p")
				if got := s.page(agent(sessionA), 0); got.GapAt == 0 || len(got.Copies) != 0 {
					s.fails("the holder's page after the end = %+v, want a gap and no copy", got)
				}
			}},
		{name: "the pass that writes the key of a suspended role", before: func(s *scene) {
			s.holds(agent(sessionS))
			s.mark(agent(sessionS))
		}, act: ends, want: "done", ofSuspended: true,
			after: func(s *scene) {
				if !keyStands(s.T, s.world) {
					s.fails("the suspended role has no key after the pass")
				}
			}},
		{name: "who holds the role", before: holds(sessionA), act: func(s *scene) any {
			answer, err := s.engine.ReadHolder(s.Context(), agent(sessionA), native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"})
			if err != nil {
				s.fails("ReadHolder: %v", err)
			}
			return answer
		}, want: "lease"},
	}
}

// The four statements of the Design are read from the answers that scene notes: what a sender was told,
// who holds the role, and what a holder has read.
func TestEveryStoreFaultOfEveryAct(t *testing.T) {
	for _, row := range theActs() {
		t.Run(row.name, func(t *testing.T) {
			whole := row.scene(t, "without a fault")
			calls := whole.world.Break(-1, "")
			whole.engine = whole.world.EngineOn(calls.Stores())
			want := row.act(whole)
			if got := resultOf(want); got != row.want {
				t.Fatalf("without a fault the act = %+v, want %s", want, row.want)
			}
			made := calls.Calls()
			whole.goOn(row, want, want, true)
			for nth, call := range made {
				for _, fault := range storetest.FaultsOf(call) {
					what := fmt.Sprintf("call %d of %d, %s %s, %s", nth+1, len(made), call.Name, call.Key, fault)
					if breakCall(row.scene(t, what), row, want, nth, call, fault, true) {
						breakCall(row.scene(t, what+", and no repeat"), row, want, nth, call, fault, false)
					}
					if row.ofSuspended {
						s := row.scene(t, what+", and no repeat")
						s.breaks(nth, fault)
						row.act(s)
						s.revive()
						if holderOf(t, s.world).Session == sessionS && keyStands(t, s.world) {
							s.world.Leases.Lose()
						}
						if got := s.claim(agent("ses_third"), native.RoleClaimModeSoft, ""); got.Result == native.RoleClaimResultHeld {
							s.fails("a third session's soft claim got the suspended role: %+v", got)
						}
					}
					if row.givesUp {
						s := row.scene(t, what+", and the leases are lost")
						s.breaks(nth, fault)
						row.act(s)
						s.revive()
						landed := holderOf(t, s.world).Session != sessionS
						s.world.Leases.Lose()
						// Without a record the next epoch is the clock's, and the clock of a scene stands still.
						s.world.Pass(time.Second)
						if got := s.claim(agent("ses_third"), native.RoleClaimModeSoft, ""); landed && got.Result != native.RoleClaimResultHeld {
							s.fails("the release landed, and a third session's soft claim = %+v, want held", got)
						}
					}
				}
			}
		})
	}
}

func breakCall(s *scene, row actRow, want any, nth int, call storetest.Call, fault storetest.Fault, again bool) (heard bool) {
	s.breaks(nth, fault)
	first := row.act(s)
	if !s.dead() {
		result := resultOf(first)
		heard = result != "unavailable"
		unsure := !call.Writes() && slices.Contains(row.unsure, result)
		if !reflect.DeepEqual(first, want) && result != "unavailable" && !unsure {
			s.fails("the act = %+v, want %+v or unavailable", first, want)
		}
	}
	s.revive()
	s.goOn(row, want, first, again)
	if fault == storetest.LandsLate && s.faults.Lost() {
		s.fails("the late write never landed")
	}
	return heard
}

func (s *scene) goOn(row actRow, want, first any, again bool) {
	s.Helper()
	if again {
		answer := row.act(s)
		if !reflect.DeepEqual(answer, want) && !reflect.DeepEqual(answer, first) && !slices.Contains(row.repeat, resultOf(answer)) || resultOf(answer) == "unavailable" {
			s.fails("the repeat = %+v, want %+v", answer, want)
		}
	}
	if err := s.engine.Pass(s.Context()); err != nil {
		s.fails("the minute pass: %v", err)
	}
	if row.after != nil {
		row.after(s)
	}
	s.formerHoldersAreRefused()
	if n := len(s.holders); n > 0 && s.marked != "" && s.holders[n-1].by.Session == s.marked {
		if got := s.claim(agent("ses_third"), native.RoleClaimModeSoft, ""); got.Result != native.RoleClaimResultRefused {
			s.fails("a soft claim of the suspended role = %+v, want refused", got)
		}
	}
	last := agent("ses_last")
	last.Projects = []string{"ACME", "SECRET"}
	if got := s.claim(last, native.RoleClaimModeHard, ""); got.Result != native.RoleClaimResultHeld {
		s.fails("the last claim = %+v, want held", got)
		return
	}
	s.read(last)
	waiting := s.copies
	for id, m := range s.sent {
		told, expired := s.told(m.answer.EventID)
		here := slices.ContainsFunc(waiting, func(c native.RoleMailCopy) bool { return eventOf(s.T, c.Body) == m.answer.EventID })
		accepted := m.answer.Result == rolelease.SendDelivered || m.answer.Result == rolelease.SendStored
		if accepted && !told && !here && !s.receipts[m.answer.EventID] {
			s.fails("%s was accepted and is gone without a receipt, and its sender was not told", id)
		}
		if age := s.world.Now().Sub(m.at); accepted && expired && age < 72*time.Hour-10*time.Second {
			s.fails("%s ended at the age of %v", id, age)
		}
	}
	s.formerHoldersAreRefused()
	for i := range waiting {
		s.copies = waiting[i:]
		if got := s.receipt(last); got.Result != native.RoleEndResultDone {
			s.fails("the last holder's receipt = %+v, want done", got)
		}
	}
	// A message whose copy a former holder confirmed is decided anew for the last holder: it gets one new copy.
	// One whose copy the last holder confirmed hears its first answer.
	byLast := map[string]bool{}
	for _, c := range waiting {
		byLast[eventOf(s.T, c.Body)] = true
	}
	renewed := 0
	for id, m := range maps.Clone(s.sent) {
		delete(s.sent, id)
		again := s.send(m.by, id, m.change)
		anew := again.EventID != "" && again.EventID != m.answer.EventID && !byLast[m.answer.EventID]
		switch {
		case reflect.DeepEqual(again, m.answer), again.Result == rolelease.SendEnded, again.Result == rolelease.SendUnavailable:
			s.sent[id] = m
		case anew && again.Result == rolelease.SendDelivered && again.Holder != nil && again.Holder.Session == last.Session,
			anew && again.Result == rolelease.SendStored:
			renewed++
		default:
			s.fails("the sender of %s heard %+v first and then %+v", id, m.answer, again)
		}
	}
	s.read(last)
	if len(s.copies) != renewed {
		s.fails("%d copies are given out after their receipt, want the %d new ones: %+v", len(s.copies), renewed, s.copies)
	}
	for copies := s.copies; len(s.copies) > 0; s.copies = s.copies[1:] {
		if got := s.receipt(last); got.Result != native.RoleEndResultDone {
			s.fails("the last holder's receipt of a new copy = %+v, want done (%d of %d)", got, len(copies)-len(s.copies)+1, len(copies))
		}
	}
	for id, m := range s.sent {
		s.send(m.by, id, m.change)
	}
	if s.read(last); len(s.copies) > 0 {
		s.fails("%d copies are given out after their receipt: %+v", len(s.copies), s.copies)
	}
}

func (s *scene) formerHoldersAreRefused() {
	s.Helper()
	if len(s.holders) == 0 {
		return
	}
	present := s.holders[len(s.holders)-1].by.Session
	for _, former := range s.holders {
		if former.by.Session == present {
			continue
		}
		for call, answer := range map[string]any{
			"page": s.page(former.by, 0), "receipt": s.receipt(former.by), "refusal": s.refuse(former.by),
			"release": s.release(former.by, native.RoleReleaseModeRelease),
		} {
			if result := resultOf(answer); !slices.Contains([]string{"superseded", "claim_again", "not_allowed", "unavailable"}, result) {
				s.fails("the %s of the former holder %s = %+v", call, former.by.Session, answer)
			}
		}
	}
}
