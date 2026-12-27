package roleservice_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const sessionA, sessionB, sessionS = "ses_a", "ses_b", "ses_suspended"

// start is the time of every scene, so that the epochs of two runs are the same.
var start = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

var (
	heldRole = native.HeldRole{Role: "reviewer", Project: "ACME"}
	sender   = agent("ses_sender")
	dispatch = rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch-1", SeesAll: true}
	daemon   = rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "acme", Projects: []string{"ACME"}}
	standing = rolelease.Mark{Stands: rolelease.Yes, ID: "mark-1"}
)

func agent(session string) rolelease.Caller {
	return rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-1", Session: session, Owner: "owner-1", Projects: []string{"ACME"}}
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

func newScene(t *testing.T, what string) *scene {
	s := &scene{T: t, what: what, world: storetest.NewWorld(start), sent: map[string]sent{}, receipts: map[string]bool{}}
	s.engine = s.world.Engine()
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

// suspend leaves a session as its owner does: with its mark and, after a pass, the key of its role.
func (s *scene) suspend(by rolelease.Caller) {
	suspend(s.T, s.world, by, "reviewer", s.epochOf(by).HolderEpoch)
	s.mark(by)
}

func (s *scene) mark(by rolelease.Caller) {
	s.world.Mark(by.Session, standing)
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

func eventOn(issue, kind, payload string) string {
	project, _, _ := strings.Cut(issue, "-")
	return `{"id":1,"type":"` + kind + `","issue_key":"` + issue + `","project":"` + project + `","actor":{"kind":"user","id":"alice"},"payload":` + payload + `}`
}

const suspendedKey = "suspended.ACME.reviewer"

// suspend sets the mark of a holder and writes the key of its role.
func suspend(t *testing.T, world *storetest.World, holder rolelease.Caller, role string, epoch uint64) {
	t.Helper()
	world.Mark(holder.Session, standing)
	key, err := rolelease.EncodeSuspendedRole(rolelease.SuspendedRole{
		Role: acme(role), Session: holder.Session, Process: "p", Principal: holder.Principal,
		Owner: holder.Owner, Sees: native.Visibility{Known: true, Projects: holder.Projects}, Epoch: epoch, Mark: standing.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	put(t, &world.Links, rolelease.SuspendedKey(acme(role)), string(key))
}

func keyStands(t *testing.T, world *storetest.World) bool {
	t.Helper()
	return record(t, &world.Links, suspendedKey).Found
}

// holderOf is the holder that the lease of the role names, zero for none.
func holderOf(t *testing.T, world *storetest.World) rolelease.Holder {
	t.Helper()
	got := record(t, &world.Leases, "ACME.reviewer")
	if !got.Found {
		return rolelease.Holder{}
	}
	lease, err := rolelease.DecodeLease(acme("reviewer"), got.Value)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Holder == nil {
		return rolelease.Holder{}
	}
	return *lease.Holder
}

type unreadable struct{ roleservice.Bucket }

func (unreadable) Read(context.Context, string) (roleservice.Record, error) {
	return roleservice.Record{}, errors.New("the record is there and cannot be read")
}
