package roleservice_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// actRow is one act in the loop of store faults.
type actRow struct {
	name string
	// before makes the state in which the act starts, on stores without a fault.
	before func(s *scene)
	// act does the act once on s.engine and gives its answer. The loop calls it again as the repeat, and
	// also goes on without a repeat if the caller has heard its answer.
	act func(s *scene) any
	// want is the result of the act without a fault.
	want string
	// repeat are the other results that the Design names for a repeat, and unsure those of an act that
	// goes on without the answer of a read.
	repeat, unsure []string
	// after looks at what else has to hold after the repeat and one minute pass.
	after func(s *scene)
	// ofSuspended is an act on a role that a suspended session keeps. It also runs without a repeat, and a
	// third session's soft claim then does not get the role, also if the leases are lost once the owner
	// has heard that no mail waits.
	ofSuspended bool
}

const (
	sessionA, sessionB, sessionS = "ses_a", "ses_b", "ses_suspended"
	ownerLane                    = "notifications.envoy.ownerwake.owner1"
)

// start is the time of every scene, so that the epochs of two runs are the same.
var start = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

var (
	heldRole = native.HeldRole{Role: "reviewer", Project: "ACME"}
	sender   = agent("ses_sender")
	dispatch = rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch-1", SeesAll: true}
	daemon   = rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "acme", Projects: []string{"ACME"}}
)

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
	const ownerWake = "envoy-roles:wake:"
	ends := func(s *scene) any {
		if err := s.engine.Pass(s.Context()); err != nil {
			return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable}
		}
		return native.RoleEndAnswer{Result: native.RoleEndResultDone}
	}
	const soft, hard = native.RoleClaimModeSoft, native.RoleClaimModeHard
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
		{name: "a release", before: holds(sessionA), act: releases(sessionA, native.RoleReleaseModeRelease), want: "done", repeat: []string{"superseded"}},
		{name: "a hand-back", before: holds(sessionA), act: releases(sessionA, native.RoleReleaseModeHandBack), want: "done"},
		{name: "a release of a suspended role", before: suspended(false), act: releases(sessionS, native.RoleReleaseModeRelease), want: "done", repeat: []string{"superseded"}},
		{name: "a send to a holder that runs", before: holds(sessionA), act: sends(sender, nil), want: "delivered", unsure: []string{"stored"},
			after: func(s *scene) {
				if len(s.world.Pushes()) == 0 {
					s.fails("the holder got no push after the pass")
				}
			}},
		{name: "a send to a role that nobody holds", act: sends(sender, nil), want: "stored", after: stored("notifications.legion.wake", "legion.wake.role.")},
		{name: "a send to a suspended holder", before: suspended(false), act: sends(sender, nil), want: "stored", after: stored(ownerLane, ownerWake)},
		{name: "a send of Dispatch", before: holds(sessionA), act: sends(dispatch, nil), want: "delivered", unsure: []string{"stored"}},
		{name: "a daemon's send to a role that nobody holds", act: sends(daemon, nil), want: "refused"},
		{name: "a daemon's send to a suspended holder", before: suspended(false),
			act: sends(daemon, func(ask *roleservice.SendRequest) { ask.KnowsStored = true }), want: "stored", after: stored(ownerLane, ownerWake)},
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
		{name: "the answer that no mail waits", before: func(s *scene) {
			s.holds(agent(sessionS))
			s.mark(agent(sessionS))
		}, act: ends, want: "done", after: stored(ownerLane, "envoy-roles:nonewaits:"), ofSuspended: true},
		{name: "a minute pass with every kind of work", before: func(s *scene) {
			s.holds(agent(sessionS))
			s.send(sender, "m-1", nil)
			s.world.Pass(72 * time.Hour)
			s.mark(agent(sessionS))
			s.send(sender, "m-2", nil)
			link, err := rolelease.EncodeLink(rolelease.Link{Session: sessionB, Replaced: sessionA, Principal: "person-1", At: s.world.Now().Add(-30 * 24 * time.Hour)})
			if err != nil {
				s.Fatal(err)
			}
			if landed, err := s.world.Links.Write(s.Context(), "link.ses_b.ses_a", link, 0); err != nil || !landed {
				s.Fatalf("write a link: %t (%v)", landed, err)
			}
		}, act: ends, want: "done",
			after: func(s *scene) {
				stored(ownerLane, ownerWake)(s)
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
			whole := newScene(t, row, "without a fault")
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
					if breakCall(newScene(t, row, what), row, want, nth, call, fault, true) {
						breakCall(newScene(t, row, what+", and no repeat"), row, want, nth, call, fault, false)
					}
					if row.ofSuspended {
						s := newScene(t, row, what+", and no repeat")
						s.breaks(nth, fault)
						row.act(s)
						s.revive()
						if slices.ContainsFunc(s.world.Notices(), func(n storetest.Notice) bool { return n.Subject == ownerLane }) {
							s.world.Leases.Lose()
						}
						if got := s.claim(agent("ses_third"), native.RoleClaimModeSoft, ""); got.Result == native.RoleClaimResultHeld {
							s.fails("a third session's soft claim got the suspended role: %+v", got)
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
	return heard
}

type sent struct {
	by     rolelease.Caller
	change func(*roleservice.SendRequest)
	answer roleservice.SendAnswer
	at     time.Time
}

type holder struct {
	by    rolelease.Caller
	epoch uint64
}

// scene notes what the callers of the service hear.
type scene struct {
	*testing.T
	what   string
	world  *storetest.World
	engine *roleservice.Engine
	faults *storetest.Faults

	sent     map[string]sent
	holders  []holder
	copies   []native.RoleMailCopy
	receipts map[string]bool
	// marked is a suspended session that has not given its role up.
	marked string
}

func newScene(t *testing.T, row actRow, what string) *scene {
	s := &scene{T: t, what: what, world: storetest.NewWorld(start), sent: map[string]sent{}, receipts: map[string]bool{}}
	s.engine = s.world.Engine()
	if row.before != nil {
		row.before(s)
	}
	return s
}

func (s *scene) fails(format string, args ...any) {
	s.Helper()
	s.Errorf("%s: %s", s.what, fmt.Sprintf(format, args...))
}

func (s *scene) breaks(nth int, fault storetest.Fault) {
	s.faults = s.world.Break(nth, fault)
	s.engine = s.world.EngineOn(s.faults.Stores())
}

func (s *scene) dead() bool { return s.faults != nil && s.faults.Dead() }

func (s *scene) revive() {
	if s.dead() {
		s.engine, s.faults = s.world.Engine(), nil
	}
}

func resultOf(answer any) string {
	return fmt.Sprint(reflect.Indirect(reflect.ValueOf(answer)).FieldByName("Result"))
}

func (s *scene) holds(by rolelease.Caller) {
	s.Helper()
	if got := s.claim(by, native.RoleClaimModeSoft, ""); got.Result != native.RoleClaimResultHeld {
		s.Fatalf("%s: %s does not get the role: %+v", s.what, by.Session, got)
	}
}

func (s *scene) claim(by rolelease.Caller, mode, previous string) native.RoleClaimAnswer {
	if by.Session != s.marked {
		s.world.Seen(by.Session, "p")
	}
	by.Context = strings.Repeat("c", 64)
	answer := s.engine.Claim(s.Context(), by, native.RoleClaimRequest{
		Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: mode, PreviousSessionID: previous,
	})
	if answer.Result == native.RoleClaimResultHeld && !s.dead() {
		if n := len(s.holders); n > 0 && s.holders[n-1].by.Session != by.Session && answer.HolderEpoch <= s.holders[n-1].epoch {
			s.fails("%s holds the role with epoch %d, not above %+v", by.Session, answer.HolderEpoch, s.holders[n-1])
		}
		s.holders = append(s.holders, holder{by, answer.HolderEpoch})
	}
	return answer
}

// epochOf is the last epoch under which a session heard that it holds the role.
func (s *scene) epochOf(by rolelease.Caller) native.HeldRole {
	held := heldRole
	held.HolderEpoch = 1
	for _, h := range s.holders {
		if h.by.Session == by.Session {
			held.HolderEpoch = h.epoch
		}
	}
	return held
}

func (s *scene) release(by rolelease.Caller, mode string) native.RoleEndAnswer {
	answer := s.engine.Release(s.Context(), by, native.RoleReleaseRequest{HeldRole: s.epochOf(by), Mode: mode})
	if by.Session == s.marked && answer.Result != native.RoleEndResultUnavailable && !s.dead() {
		s.marked = ""
	}
	return answer
}

// suspend leaves a session as its owner's answer does: with its mark and the key of its role.
func (s *scene) suspend(by rolelease.Caller) {
	suspend(s.T, s.world, by, "p", s.epochOf(by).HolderEpoch)
	s.mark(by)
}

func (s *scene) mark(by rolelease.Caller) {
	s.world.Mark(by.Session, rolelease.Mark{Stands: rolelease.Yes, Number: 7, Actor: "actor-1", Binding: 3, Lane: ownerLane,
		Sees: native.Visibility{Known: true, Projects: by.Projects}})
	s.world.Gone(by.Session, "p")
	s.marked = by.Session
}

func (s *scene) send(by rolelease.Caller, id string, change func(*roleservice.SendRequest)) roleservice.SendAnswer {
	source := map[rolelease.CallerKind]string{rolelease.CallerDispatch: "dispatch", rolelease.CallerDaemon: "legion-daemon"}[by.Kind]
	ask := roleservice.SendRequest{
		Role: "reviewer", Project: "ACME", ID: id, Origin: "envoy.roles.v1.send." + string(by.Kind) + ".x", Mode: rolelease.ModeOrdinary,
		Envelope: envelopeOf(s.T, func(item *contracts.Envelope) {
			item.DedupeKey, item.EventID, item.PayloadSummary = id, "event-of-"+id, "the text of "+id
			if source != "" {
				item.Source = source
			}
			if source == "dispatch" {
				item.Payload = eventOn("ACME-4", "comment.created", `{}`)
			}
		}),
	}
	if change != nil {
		change(&ask)
	}
	answer, err := s.engine.Send(s.Context(), by, ask)
	if err != nil {
		s.fails("Send: %v", err)
	}
	if first, repeated := s.sent[id]; repeated {
		if answer.Result != rolelease.SendUnavailable && answer.Result != rolelease.SendEnded && !reflect.DeepEqual(answer, first.answer) {
			s.fails("the sender of %s heard %+v first and then %+v", id, first.answer, answer)
		}
	} else if answer.Result != rolelease.SendUnavailable && !s.dead() {
		s.sent[id] = sent{by, change, answer, s.world.Now()}
	}
	return answer
}

func envelopeOf(t *testing.T, change func(*contracts.Envelope)) []byte {
	t.Helper()
	item := contracts.Envelope{
		EventID: "event-1", Source: "agent", SourceEventID: "source-1", Topic: "notifications.role.ACME.reviewer", DedupeKey: "m-1",
		IssuedAt: 1, PayloadSummary: "please look", TraceID: "trace-1",
	}
	change(&item)
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (s *scene) page(by rolelease.Caller, after uint64) native.RoleCatchupAnswer {
	return s.engine.Page(s.Context(), by, native.RoleCatchupRequest{HeldRole: s.epochOf(by), After: after})
}

// read notes the mail of the role from its start to its end.
func (s *scene) read(by rolelease.Caller) {
	s.Helper()
	s.copies = nil
	for after, more := uint64(0), true; more; {
		page := s.page(by, after)
		if page.Result != native.RoleCatchupResultPage {
			s.fails("%s reads %+v, want a page", by.Session, page)
			return
		}
		s.copies = append(s.copies, page.Copies...)
		after, more = page.Next, page.More
	}
}

func (s *scene) ref(by rolelease.Caller) native.RoleReceiptRequest {
	ref := native.RoleReceiptRequest{HeldRole: s.epochOf(by), Copy: strings.Repeat("0", 64), Seq: 1}
	if len(s.copies) > 0 {
		ref.Copy, ref.Seq = s.copies[0].Copy, s.copies[0].Seq
	}
	return ref
}

func (s *scene) receipt(by rolelease.Caller) native.RoleEndAnswer {
	answer := s.engine.Receipt(s.Context(), by, s.ref(by))
	if answer.Result == native.RoleEndResultDone && len(s.copies) > 0 && !s.dead() {
		s.receipts[eventOf(s.T, s.copies[0].Body)] = true
	}
	return answer
}

func (s *scene) refuse(by rolelease.Caller) native.RoleEndAnswer {
	return s.engine.Refuse(s.Context(), by, native.RoleRefuseRequest{RoleReceiptRequest: s.ref(by), Reason: native.DeadLetterReason{Kind: "unreadable"}})
}

func eventOf(t *testing.T, body string) string {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal([]byte(body), &item); err != nil {
		t.Fatalf("the body of a copy: %v", err)
	}
	return item.EventID
}

func (s *scene) told(event string) (told, early bool) {
	for _, n := range s.world.Notices() {
		if text := string(n.Body); strings.Contains(text, event) && !strings.Contains(n.ID, "wake") {
			return true, strings.Contains(text, "expired") || strings.Contains(text, "no read was recorded")
		}
	}
	return false, false
}

// goOn does the act again if the caller repeats it, runs one minute pass, and looks at the four
// statements. first is what the caller heard before, if it heard anything.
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
