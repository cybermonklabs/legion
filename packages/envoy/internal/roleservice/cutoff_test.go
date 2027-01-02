package roleservice_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const served = 5

func (s *scene) numbered(side, from roleservice.Side, number uint64) {
	group := roleservice.Group{Side: side, From: from, Number: number}
	if side == roleservice.SideMoving {
		group.StartedAt = s.world.Now()
	}
	s.world.Serve(roleservice.Groups{Small: group, Rest: group})
}

func (s *scene) leaves() {
	s.numbered(roleservice.SideMoving, roleservice.SideService, served+1)
	s.world.CutOff(contracts.CutoffRest, served+1)
}

func (s *scene) lease() rolelease.Lease {
	s.Helper()
	stored := record(s.T, &s.world.Leases, "ACME.reviewer")
	if !stored.Found {
		return rolelease.Lease{Role: acme("reviewer")}
	}
	lease, err := rolelease.DecodeLease(acme("reviewer"), stored.Value)
	if err != nil {
		s.Fatal(err)
	}
	return lease
}

// A mover stops the group and writes the cutoffs just before one call of an act, for each call that the act makes. It
// carries what it finds then. So an act may be done only if the mover finds it, and an answer that writes nothing may
// be given only if the service read at the leader that it serves, after all that it rests on. The list of all holders
// names the side of each group, so one that says that its group moves is no answer of the service for it.
func TestNoActIsDoneThatTheMoverDoesNotFind(t *testing.T) {
	holds := func(s *scene) { s.holds(agent(sessionA)) }
	hasMail := func(s *scene) {
		s.send(sender, "m-0", nil)
		s.holds(agent(sessionA))
		s.read(agent(sessionA))
	}
	asks := func(record string) func(calls []storetest.Call) int {
		return func(calls []storetest.Call) int {
			at, steps := 0, []string{record, "Leases.Cutoff", "Groups.Read"}
			for i, step := range steps {
				for next, c := range calls {
					if c.Name == step && (i == 0 || next > at) {
						at = next
						if i > 0 {
							break
						}
					}
				}
				if calls[at].Name != step {
					return len(calls)
				}
			}
			return at
		}
	}
	heldBy := func(session string) func(lease rolelease.Lease) bool {
		return func(lease rolelease.Lease) bool { return lease.Holder != nil && lease.Holder.Session == session }
	}
	for _, row := range []struct {
		name   string
		before func(s *scene)
		act    func(s *scene) string
		done   string
		finds  func(lease rolelease.Lease) bool
		asks   func(calls []storetest.Call) int
		mail   bool
		always bool
	}{
		{name: "a claim", act: func(s *scene) string { return s.claim(agent(sessionA), native.RoleClaimModeSoft, "").Result }, done: "held", finds: heldBy(sessionA)},
		{name: "a claim by the holder", before: holds, act: func(s *scene) string { return s.claim(agent(sessionA), native.RoleClaimModeSoft, "").Result }, done: "held", asks: asks("Leases.Read")},
		{name: "a claim of a held role", before: holds, act: func(s *scene) string { return s.claim(agent(sessionB), native.RoleClaimModeSoft, "").Result }, done: "refused", asks: asks("Leases.Read")},
		{name: "a release", before: holds, act: func(s *scene) string { return s.release(agent(sessionA), native.RoleReleaseModeRelease).Result }, done: "done",
			finds: func(lease rolelease.Lease) bool { return lease.Holder == nil }},
		{name: "a hand-back", before: holds, act: func(s *scene) string { return s.release(agent(sessionA), native.RoleReleaseModeHandBack).Result }, done: "done",
			finds: func(lease rolelease.Lease) bool { return !lease.Holder.HandedBackAt.IsZero() }},
		{name: "a release that finds nothing", before: holds, act: func(s *scene) string { return s.release(agent(sessionB), native.RoleReleaseModeRelease).Result }, done: "superseded", asks: asks("Leases.Read")},
		{name: "a message", before: holds, act: func(s *scene) string { return s.send(sender, "m-1", nil).Result }, done: "delivered", mail: true},
		{name: "a message that is refused", act: func(s *scene) string { return s.send(daemon, "m-1", nil).Result }, done: "refused", asks: asks("Leases.Read")},
		{name: "a page", before: hasMail, act: func(s *scene) string { return s.page(agent(sessionA), 0).Result }, done: "page", asks: asks("Leases.Read")},
		{name: "who holds the role", before: holds, act: func(s *scene) string {
			got, _ := s.engine.ReadHolder(s.Context(), agent(sessionA), native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"})
			return string(got.Result)
		}, done: "lease", asks: asks("Leases.Read")},
		{name: "who holds all roles", before: holds, act: func(s *scene) string {
			got := s.engine.Holders(s.Context(), agent(sessionA), native.RoleHoldersRequest{})
			if got.Small.Side == native.RoleGroupSideMoving {
				return native.RoleHoldersResultUnavailable
			}
			return got.Result
		}, done: native.RoleHoldersResultPage, asks: asks("Held.All")},
		{name: "a receipt", before: hasMail, act: func(s *scene) string { return s.receipt(agent(sessionA)).Result }, done: "done", always: true},
		{name: "a refusal", before: hasMail, act: func(s *scene) string { return s.refuse(agent(sessionA)).Result }, done: "done", always: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			for moved, more := 0, true; more; moved++ {
				s := newScene(t, fmt.Sprintf("the group leaves before call %d", moved))
				s.numbered(roleservice.SideService, 0, served)
				if row.before != nil {
					row.before(s)
				}
				var calls []storetest.Call
				var found rolelease.Lease
				carried, left := 0, false
				leave := func() {
					s.leaves()
					found, carried, left = s.lease(), waiting(t, s), true
				}
				s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
					if len(calls) == moved {
						leave()
					}
					calls = append(calls, call)
					return do()
				}))
				got := row.act(s)
				if more = left; !left {
					leave()
				}
				may := row.always
				switch {
				case row.finds != nil:
					may = row.finds(found)
				case row.mail:
					may = carried == 1
				case row.asks != nil:
					may = moved > row.asks(calls)
				}
				done, tryAgain := got == row.done, got == "unavailable"
				if !done && !tryAgain || done && !may || tryAgain && (row.always || !more) {
					s.fails("the answer is %s, and it may be %s: %t; the mover finds %+v and %d messages, and the calls were %v", got, row.done, may, found.Holder, carried, calls)
				}
				if row.mail && carried == 0 && waiting(t, s) != 0 {
					s.fails("a message was stored after the cutoff")
				}
			}
		})
	}
}

// A lease lands after the cutoff, so the other side never sees it, and gives the role to another session.
func TestAClaimThatLandsLateGivesNobodyTheRole(t *testing.T) {
	s := newScene(t, t.Name())
	s.numbered(roleservice.SideService, 0, served)
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Leases.Write" {
			s.leaves()
		}
		return do()
	}))
	if got := s.claim(agent(sessionA), native.RoleClaimModeSoft, ""); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("a claim whose lease lands after the cutoff = %+v, want unavailable", got)
	}
	if lease := s.lease(); lease.Holder == nil || lease.Holder.Session != sessionA {
		t.Fatalf("the late lease = %+v, want one of %s", lease, sessionA)
	}
	s.numbered(roleservice.SideListener, 0, served+2)
	s.world.Pass(time.Minute)
	if got := s.claim(agent(sessionA), native.RoleClaimModeSoft, ""); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("the same claim while a listener serves = %+v, want unavailable", got)
	}
}

// The group leaves and comes back between the write of a claim and the look after it.
func TestAClaimThatStillStandsAfterTwoMovesCounts(t *testing.T) {
	s := newScene(t, t.Name())
	s.numbered(roleservice.SideService, 0, served)
	moves := 0
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		err := do()
		if call.Name == "Leases.Write" {
			moves++
			s.leaves()
			s.numbered(roleservice.SideService, 0, served+2)
		}
		return err
	}))
	if got := s.claim(agent(sessionA), native.RoleClaimModeSoft, ""); got.Result != native.RoleClaimResultHeld || moves != 1 {
		t.Errorf("the claim = %+v after %d writes, want the role after one", got, moves)
	}
}

// Another session takes the role between the write of a claim and the look after it.
func TestAClaimThatWasReplacedAtOnceIsNotHeld(t *testing.T) {
	s := newScene(t, t.Name())
	takes := true
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		err := do()
		if call.Name == "Leases.Write" && takes {
			takes = false
			s.world.Seen(sessionB, "p")
			taken := s.world.Engine().Claim(t.Context(), agent(sessionB), native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeHard})
			if taken.Result != native.RoleClaimResultHeld {
				t.Errorf("the hard claim = %+v, want the role", taken)
			}
		}
		return err
	}))
	if got := s.claim(agent(sessionA), native.RoleClaimModeSoft, ""); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("the claim that was replaced = %+v, want unavailable", got)
	}
}

const allHeard = "held lease delivered page done done"

func heard(t *testing.T, s *scene) string {
	t.Helper()
	said, err := s.everyAct()
	if err != nil {
		t.Errorf("the pass: %v", err)
	}
	acts, _, _ := strings.Cut(said, ";")
	return acts
}

func TestACutoffCountsByItsNumber(t *testing.T) {
	const nothing = "unavailable unavailable unavailable unavailable unavailable unavailable"
	for _, row := range []struct {
		name  string
		value string
		mail  uint64
		want  string
	}{
		{"none stands", "", 0, allHeard},
		{"it is empty", `{"v":1}`, 0, allHeard},
		{"it is none of ours", "spoiled", 0, allHeard},
		{"it is lower than the record", `{"v":1,"number":4}`, 4, allHeard},
		{"it is the record's", `{"v":1,"number":5}`, 5, nothing},
		{"it is higher than the record", `{"v":1,"number":6}`, 6, nothing},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := workScene(t)
			s.numbered(roleservice.SideService, 0, served)
			if row.value != "" {
				s.world.Mail.CutOff(contracts.CutoffRest, row.mail)
				s.world.Leases.Put(contracts.CutoffKey(contracts.CutoffRest), []byte(row.value))
			}
			if got := heard(t, s); got != row.want {
				t.Errorf("the acts = %s, want %s", got, row.want)
			}
		})
	}
}

// The cutoffs go while a send is on its way that rests on one of them. Then the record of the group decides alone.
func TestAStoreThatLostItsCutoffsStopsNothing(t *testing.T) {
	key := contracts.CutoffKey(contracts.CutoffRest)
	for what, goes := range map[string]func(s *scene){
		"they are lost": func(s *scene) {
			s.world.Mail.LoseCutoffs()
			s.world.Leases.Put(key, nil)
		},
		"a foreign value covers them": func(s *scene) {
			s.world.Mail.CutOff(contracts.CutoffRest, 0)
			s.world.Leases.Put(key, []byte("spoiled"))
		},
	} {
		t.Run(what, func(t *testing.T) {
			s := workScene(t)
			s.world.CutOff(contracts.CutoffRest, served-1)
			s.numbered(roleservice.SideService, 0, served)
			puts, gone := 0, false
			s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
				if call.Name == "Mail.Put" {
					if puts++; puts == 2 {
						goes(s)
						gone = true
					}
				}
				return do()
			}))
			if got := s.send(sender, "m-3", nil).Result; got != rolelease.SendDelivered || gone {
				t.Fatalf("a send over an older cutoff = %s, want delivered", got)
			}
			if got := s.send(sender, "m-4", nil).Result; got != rolelease.SendDelivered || puts != 3 {
				t.Errorf("a send that was on its way then = %s after %d puts, want delivered by its second one", got, puts-1)
			}
			if got := heard(t, s); got != allHeard {
				t.Errorf("the acts = %s, want %s", got, allHeard)
			}
			s.numbered(roleservice.SideMoving, roleservice.SideService, served+1)
			s.world.Pass(10 * time.Second)
			if got := s.send(sender, "m-5", nil).Result; got != rolelease.SendUnavailable {
				t.Errorf("a send after ten seconds in a stop = %s, want unavailable", got)
			}
		})
	}
}

// The first act asks the leader, and four others ask while that answer is on its way. What the leader says then can be
// older than what they have read, so they wait for the next answer, and share it.
func TestActsShareOneReadAtTheLeaderThatBeganAfterThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newScene(t, t.Name())
		s.numbered(roleservice.SideService, 0, served)
		s.holds(agent(sessionA))
		var reads atomic.Int64
		answers := make(chan struct{})
		holds := false
		engine := s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
			if call.Name != "Groups.Read" {
				return do()
			}
			reads.Add(1)
			err := do()
			if holds {
				<-answers
			}
			return err
		}))
		ask := func() string {
			got, _ := engine.ReadHolder(t.Context(), agent(sessionA), native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"})
			return string(got.Result)
		}
		if got := ask(); got != string(native.LeaseResultLease) {
			t.Fatalf("the first answer = %s, want the lease", got)
		}
		holds = true
		reads.Store(0)
		results := make(chan string, 5)
		go func() { results <- ask() }()
		synctest.Wait()
		s.leaves()
		for range 4 {
			go func() { results <- ask() }()
		}
		synctest.Wait()
		answers <- struct{}{}
		first := <-results
		synctest.Wait()
		close(answers)
		var later []string
		for range 4 {
			later = append(later, <-results)
		}
		if want := slices.Repeat([]string{"unavailable"}, 4); first != string(native.LeaseResultLease) || !slices.Equal(later, want) || reads.Load() != 2 {
			t.Errorf("the act before the stop heard %s, those after it %q, with %d reads; want the lease, %q and 2", first, later, reads.Load(), want)
		}
	})
}

func TestAListThatBeganWithAnOlderNoteBeginsAgain(t *testing.T) {
	for what, row := range map[string]struct {
		side    roleservice.Side
		holders int
	}{
		"the service serves again after two moves": {roleservice.SideService, 1},
		"a listener serves":                        {roleservice.SideListener, 0},
	} {
		s := newScene(t, what)
		s.numbered(roleservice.SideService, 0, served)
		s.holds(agent(sessionA))
		list := func() native.RoleHoldersAnswer {
			return s.engine.Holders(s.Context(), agent(sessionA), native.RoleHoldersRequest{})
		}
		if got := list(); got.Result != native.RoleHoldersResultPage || got.Rest.Number != served || len(got.Holders) != 1 {
			t.Fatalf("%s: the list before that = %+v, want the holder under number %d", what, got, served)
		}
		s.numbered(row.side, 0, served+2)
		if got := list(); got.Result != native.RoleHoldersResultPage || got.Rest.Number != served+2 || len(got.Holders) != row.holders {
			t.Errorf("%s: the list = %+v, want %d holders under number %d", what, got, row.holders, served+2)
		}
	}
}

// A copy of a mover can lie on the other side too, so only the side that serves ends it for its age.
func TestAPassEndsACopyForItsAgeOnlyWhereItCounts(t *testing.T) {
	for _, row := range []struct {
		name   string
		side   roleservice.Side
		cutoff uint64
		want   string
	}{
		{"the service serves", roleservice.SideService, 0, ""},
		{"the service serves after an earlier move", roleservice.SideService, served - 1, ""},
		{"a listener serves", roleservice.SideListener, 0, "moved"},
		{"a cutoff stands that the record does not know yet", roleservice.SideService, served + 1, "moved sent"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newPassScene(t)
			s.holder()
			s.stores("reviewer", "sent")
			moved := acme("reviewer").Mailbox() + "." + rolelease.CopyID(storedSender, "moved", acme("reviewer"))
			s.storesAs(moved, strings.TrimSuffix(s.recordOf("reviewer", "moved"), "}")+`,"move":3}`)
			group := roleservice.Group{Side: row.side, Number: served}
			s.world.Serve(roleservice.Groups{Small: group, Rest: group})
			if row.cutoff > 0 {
				s.world.CutOff(contracts.CutoffRest, row.cutoff)
			}
			s.world.Pass(rolelease.CopyAge)
			s.engine = s.on(s.world.Stores())
			if err := s.engine.Pass(t.Context()); err != nil {
				t.Errorf("the pass: %v", err)
			}
			var left []string
			for _, subject := range s.world.Mail.Stored() {
				left = append(left, map[bool]string{true: "moved", false: "sent"}[subject == moved])
			}
			slices.Sort(left)
			if got := strings.Join(left, " "); got != row.want {
				t.Errorf("%q are left, want %q", got, row.want)
			}
		})
	}
}

func outcomeOf(t *testing.T, s *scene, id string) rolelease.Outcome {
	t.Helper()
	got, err := rolelease.DecodeOutcome(record(t, &s.world.Outcomes, id).Value)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func onlyCopy(t *testing.T, s *scene) (rolemailbox.Copy, rolelease.CopyRecord) {
	t.Helper()
	stored := s.world.Mail.Stored()
	if len(stored) != 1 {
		t.Fatalf("%q are stored, want one copy", stored)
	}
	c, err := s.world.Mail.Read(t.Context(), stored[0])
	if err != nil {
		t.Fatal(err)
	}
	text, err := base64.StdEncoding.DecodeString(c.Meta["Envoy-Role-Record"])
	if err != nil {
		t.Fatal(err)
	}
	kept, err := rolelease.DecodeCopy(text)
	if err != nil {
		t.Fatal(err)
	}
	return c, kept
}

// Each try of a send makes new ids for the notice of its end. Were those of a repeat recorded, its sender would be
// told of one end under two ids.
func TestAnOutcomeKeepsTheNoticeIDsOfTheCopyThatStands(t *testing.T) {
	for _, by := range []rolelease.Caller{sender, dispatch} {
		t.Run(string(by.Kind), func(t *testing.T) {
			s := plainScene(t)
			s.holds(agent(sessionA))
			made := map[string]int{}
			s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
				err := do()
				if made[call.Name]++; made[call.Name] == 1 && (call.Name == "Mail.Put" || call.Name == "Mail.Read") {
					return rolemailbox.ErrTryAgain
				}
				return err
			}))
			if got := s.send(by, "m-1", nil); got.Reason != native.RoleUnavailableMaybeStored {
				t.Fatalf("a send whose answer is lost = %+v, want that it can be stored", got)
			}
			if got := s.send(by, "m-1", nil).Result; got != rolelease.SendStored && got != rolelease.SendDelivered {
				t.Fatalf("the repeat = %s, want it stored", got)
			}
			c, kept := onlyCopy(t, s)
			source := ""
			if by.Kind == rolelease.CallerDispatch {
				source = "source-1"
			}
			want := kept.Sent("m-1", source)
			if got := outcomeOf(t, s, string(c.ID)).Sent; got == nil || *got != want {
				t.Errorf("the outcome keeps %+v, want %+v of the copy that stands", got, want)
			}

			if _, err := s.world.Outcomes.Delete(t.Context(), string(c.ID), 1<<62); err != nil {
				t.Fatal(err)
			}
			s.read(agent(sessionA))
			if got := s.refuse(agent(sessionA)).Result; got != native.RoleEndResultDone {
				t.Fatalf("the refusal = %s, want done", got)
			}
			if got := outcomeOf(t, s, string(c.ID)); got.Ended != rolelease.EndRefused || got.Sent == nil || *got.Sent != want {
				t.Errorf("an end without an outcome before it keeps %+v of a message %q, want %+v", got.Sent, got.Ended, want)
			}
		})
	}
}

func TestARefusedSendKeepsNobodyToTell(t *testing.T) {
	s := plainScene(t)
	if got := s.send(daemon, "m-1", nil).Result; got != rolelease.SendRefused {
		t.Fatalf("the send = %s, want refused", got)
	}
	keys, err := s.world.Outcomes.Keys(t.Context(), ">")
	if err != nil || len(keys) != 1 {
		t.Fatalf("the outcomes are %q (%v), want one", keys, err)
	}
	if got := outcomeOf(t, s, keys[0]).Sent; got != nil {
		t.Errorf("the outcome of a refusal keeps %+v, want nothing", got)
	}
}
