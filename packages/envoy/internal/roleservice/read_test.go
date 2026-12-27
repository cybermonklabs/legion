package roleservice_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func eventOn(issue, kind, payload string) string {
	project, _, _ := strings.Cut(issue, "-")
	return `{"id":1,"type":"` + kind + `","issue_key":"` + issue + `","project":"` + project + `","actor":{"kind":"user","id":"alice"},"payload":` + payload + `}`
}

// eventIn is a change of a send: a Dispatch event of an issue.
func eventIn(t *testing.T, id, issue, kind, payload string) func(*roleservice.SendRequest) {
	return func(ask *roleservice.SendRequest) {
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) {
			item.Source, item.DedupeKey, item.EventID = "dispatch", id, "event-of-"+id
			item.Payload = eventOn(issue, kind, payload)
		})
	}
}

func TestAPageHoldsWhatItsReaderMaySee(t *testing.T) {
	s := plainScene(t)
	a := agent(sessionA)
	s.holds(a)
	s.world.Private("SECRET", rolelease.No)
	s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-1", "comment.created", `{}`))
	s.send(dispatch, "m-2", eventIn(t, "m-2", "SECRET-1", "comment.created", `{}`))
	s.send(dispatch, "m-3", eventIn(t, "m-3", "ACME-2", "comment.created", `{}`))
	events := func(by rolelease.Caller) string {
		s.read(by)
		var events []string
		for _, c := range s.copies {
			events = append(events, strings.TrimPrefix(eventOf(t, c.Body), "event-of-"))
		}
		return strings.Join(events, " ")
	}
	if got := events(a); got != "m-1 m-3" {
		t.Errorf("a holder without the private project reads %q, want m-1 m-3", got)
	}
	s.world.Private("SECRET", rolelease.Unknown)
	if got, page := events(a), s.page(a, 0); got != "m-1" || page.More || page.Next != 1 {
		t.Errorf("while nobody can judge m-2 the holder reads %q in %+v, want m-1 alone and no more", got, page)
	}
	s.world.Private("SECRET", rolelease.No)
	a.Projects = []string{"ACME", "SECRET"}
	if got := events(a); got != "m-1 m-2 m-3" {
		t.Errorf("a holder with the private project reads %q, want all three", got)
	}
}

func TestAnEventIsCutForItsReader(t *testing.T) {
	const blockers = `{"blocked_by":["SECRET-7","ACME-1"]}`
	for _, row := range []struct {
		what   string
		secret rolelease.Answer
		sees   []string
		copies int
		hidden bool
	}{
		{"a reader without the project", rolelease.No, []string{"ACME"}, 1, true},
		{"a reader with it", rolelease.No, []string{"ACME", "SECRET"}, 1, false},
		{"a project that is public", rolelease.Yes, []string{"ACME"}, 1, false},
		{"a project that nobody can judge", rolelease.Unknown, []string{"ACME"}, 0, true},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			by := agent(sessionA)
			by.Projects = row.sees
			s.holds(by)
			s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "issue.updated", blockers))
			s.world.Private("SECRET", row.secret)
			s.read(by)
			if len(s.copies) != row.copies {
				t.Fatalf("the holder reads %+v, want %d", s.copies, row.copies)
			}
			for _, c := range s.copies {
				if hidden := !strings.Contains(c.Body, "SECRET-7"); hidden != row.hidden || !strings.Contains(c.Body, "ACME-1") {
					t.Errorf("the holder reads %s", c.Body)
				}
			}
		})
	}
}

func TestACopyThatCannotBeReadStopsNoOther(t *testing.T) {
	s := plainScene(t)
	a := agent(sessionA)
	s.holds(a)
	s.send(sender, "m-1", nil)
	s.read(a)
	good, err := s.world.Mail.Read(t.Context(), "notifications.envoy.mailbox.role.ACME.reviewer."+s.copies[0].Copy)
	if err != nil {
		t.Fatal(err)
	}
	for id, bad := range map[string]rolemailbox.New{
		strings.Repeat("1", 64): {Meta: map[string]string{"Envoy-Role-Copy": `{"v":2}`}, Body: good.Body},
		strings.Repeat("2", 64): {Meta: good.Meta, Body: []byte("{\"topic\":\"\xff\"}")},
		"short":                 {Meta: good.Meta, Body: good.Body},
	} {
		header, err := rolemailbox.Header(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.world.Mail.Put(t.Context(), "notifications.envoy.mailbox.role.ACME.reviewer."+id, header, bad.Body); err != nil {
			t.Fatal(err)
		}
	}
	last := s.send(sender, "m-2", nil)
	page := s.page(a, 0)
	if _, err := native.EncodeRoleCatchupAnswer(page); err != nil {
		t.Errorf("the page cannot be sent: %v", err)
	}
	if len(page.Copies) != 2 || eventOf(t, page.Copies[1].Body) != last.EventID || page.More || page.Next != 5 {
		t.Errorf("the page = %+v, want the first and the last copy", page)
	}
}

func TestWhoMayReadAPage(t *testing.T) {
	for _, row := range []struct {
		what   string
		change func(s *scene, by *rolelease.Caller, ask *native.RoleCatchupRequest)
		want   string
	}{
		{"the holder", func(*scene, *rolelease.Caller, *native.RoleCatchupRequest) {}, "page"},
		{"an older epoch", func(_ *scene, _ *rolelease.Caller, ask *native.RoleCatchupRequest) { ask.HolderEpoch-- }, "superseded"},
		{"another session with the holder's epoch", func(_ *scene, by *rolelease.Caller, _ *native.RoleCatchupRequest) { by.Session = sessionB }, "superseded"},
		{"the holder after a loss of the leases", func(s *scene, _ *rolelease.Caller, _ *native.RoleCatchupRequest) { s.world.Leases.Lose() }, "claim_again"},
		{"a holder that lost the role's project", func(s *scene, by *rolelease.Caller, _ *native.RoleCatchupRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.No)
		}, "not_allowed"},
		{"a role's project that nobody can judge", func(s *scene, by *rolelease.Caller, _ *native.RoleCatchupRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.Unknown)
		}, "unavailable"},
		{"a role of a listener", func(s *scene, _ *rolelease.Caller, _ *native.RoleCatchupRequest) {
			s.world.Serve(roleservice.Groups{Rest: roleservice.Group{Side: roleservice.SideListener}})
			s.engine = s.world.Engine()
		}, "unavailable"},
		{"a clock that is wrong", func(s *scene, _ *rolelease.Caller, _ *native.RoleCatchupRequest) {
			s.world.StoreBehind(time.Minute)
			s.engine = s.world.Engine()
		}, "page"},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			by := agent(sessionA)
			s.holds(by)
			ask := native.RoleCatchupRequest{HeldRole: s.epochOf(by)}
			row.change(s, &by, &ask)
			got := s.engine.Page(t.Context(), by, ask)
			if got.Result != row.want || (got.RetryAfterMs != 0) != (row.want == "unavailable") {
				t.Errorf("Page = %+v, want %s", got, row.want)
			}
			if _, err := native.EncodeRoleCatchupAnswer(got); err != nil {
				t.Errorf("the answer cannot be sent: %v", err)
			}
		})
	}
}

func TestWhatACopyInAPageSays(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.world.Pass(time.Minute)
	restored := s.world.Now().Add(-time.Second)
	service := roleservice.Group{Side: roleservice.SideService, RestoredAt: restored}
	s.world.Serve(roleservice.Groups{Small: service, Rest: service})
	s.engine = s.world.Engine()
	a := agent(sessionA)
	s.holds(a)
	s.send(sender, "m-2", nil)
	page := s.page(a, 0)
	if len(page.Copies) != 2 || page.GapAt != uint64(restored.UnixMilli()) || page.Next != 2 || page.More {
		t.Fatalf("the page = %+v, want two copies and the gap of the restore", page)
	}
	older, newer := page.Copies[0], page.Copies[1]
	if !older.Repeat || newer.Repeat || older.FirstAt != uint64(start.UnixMilli()) || older.OriginProject != "ACME" || older.OriginSubject != "envoy.roles.v1.send.session.x" {
		t.Errorf("the copies = %+v, want the older one alone as a repeat, with its first time, project and subject", page.Copies)
	}
	digest, err := native.ComputePublicationDigest(sender.Session, native.MsgIDPublicationID("m-1"), "envoy.roles.v1.send.session.x")
	if err != nil || older.PublicationDigest != digest.String() {
		t.Errorf("its digest is %s, want %s (%v)", older.PublicationDigest, digest, err)
	}
}

func TestARoleOutsideEveryProjectNamesNone(t *testing.T) {
	s := plainScene(t)
	a := agent(sessionA)
	s.world.Seen(a.Session, "p")
	held := s.engine.Claim(t.Context(), a, native.RoleClaimRequest{Role: "reviewer", Project: "_", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft})
	s.send(sender, "m-1", func(ask *roleservice.SendRequest) {
		ask.Project = "_"
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Topic = "notifications.role.reviewer" })
	})
	page := s.engine.Page(t.Context(), a, native.RoleCatchupRequest{HeldRole: native.HeldRole{Role: "reviewer", Project: "_", HolderEpoch: held.HolderEpoch}})
	if len(page.Copies) != 1 || page.Copies[0].OriginProject != "" {
		t.Errorf("the page = %+v, want one copy of no project", page)
	}
}

// TestTheRecordOfACopyStandsInBase64 sends from a session whose id a header could not hold as plain text.
func TestTheRecordOfACopyStandsInBase64(t *testing.T) {
	s := plainScene(t)
	a, dashed := agent(sessionA), agent("ses-with-dashes")
	s.holds(a)
	s.send(dashed, "m-1", nil)
	s.read(a)
	stored, err := s.world.Mail.Read(t.Context(), "notifications.envoy.mailbox.role.ACME.reviewer."+s.copies[0].Copy)
	if err != nil || len(stored.Meta) != 1 {
		t.Fatalf("the copy is stored with %v, %v", stored.Meta, err)
	}
	for name, value := range stored.Meta {
		if strings.Contains(value, "-") {
			t.Errorf("the header %s holds a text of the sender: %s", name, value)
		}
	}
	if got := s.refuse(a); got.Result != native.RoleEndResultDone {
		t.Fatalf("a refusal hears %+v", got)
	}
	if told := notices(s); len(told) != 1 || told[0].Subject != "notifications.envoy.notice.ACME.ses-with-dashes" {
		t.Errorf("the notice goes to %+v", told)
	}
}
