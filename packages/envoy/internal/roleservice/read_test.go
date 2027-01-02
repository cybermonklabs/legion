package roleservice_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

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

func TestALimitedHolderReadsOnlyWhatItsLoginNames(t *testing.T) {
	const (
		blockers = `{"blocked_by":["OPEN-7","ACME-1"]}`
		step     = `{"step":"spec","session":"` + sessionB + `"}`
		quote    = `{"reply_block":{"node":"comment/1","block_id":"b2","removed":false,"text":"a word","quote":"a word"}}`
		noQuote  = `{"reply_block":{"node":"comment/1","block_id":"b2","removed":false,"text":""}}`
	)
	for _, row := range []struct {
		what    string
		limited bool
		sees    []string
		want    []string
	}{
		{"a full member", false, []string{"ACME"}, []string{"m-1 " + blockers, "m-2 {}", "m-3 " + step, "m-4 " + quote}},
		{"a limited member without the public project", true, []string{"ACME"}, []string{`m-1 {"blocked_by":["ACME-1"]}`, `m-3 {"step":"spec","session":""}`, "m-4 " + noQuote}},
		{"a limited member with it", true, []string{"ACME", "OPEN"}, []string{"m-1 " + blockers, "m-2 {}", `m-3 {"step":"spec","session":""}`, "m-4 " + noQuote}},
	} {
		t.Run(row.what, func(t *testing.T) {
			s, by := plainScene(t), agent(sessionA)
			by.Limited, by.Projects = row.limited, row.sees
			s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "issue.updated", blockers))
			s.send(dispatch, "m-2", eventIn(t, "m-2", "OPEN-1", "comment.created", `{}`))
			s.send(dispatch, "m-3", eventIn(t, "m-3", "ACME-2", "step.recorded", step))
			s.send(dispatch, "m-4", eventIn(t, "m-4", "ACME-2", "comment.updated", quote))
			s.holds(by)
			s.read(by)
			var got []string
			for _, c := range s.copies {
				got = append(got, strings.TrimPrefix(eventOf(t, c.Body), "event-of-")+" "+string(frameprojects.Read([]byte(c.Body)).Event["payload"]))
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("the holder reads %q, want %q", got, row.want)
			}
		})
	}
}

func TestAHolderThatBecomesLimitedReadsNothingMoreOfARoleOutsideEveryProject(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.world.Seen(a.Session, "p")
	role := native.RoleClaimRequest{Role: "reviewer", Project: "_", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft}
	s.send(sender, "m-1", func(ask *roleservice.SendRequest) {
		ask.Project = "_"
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Topic = "notifications.role.reviewer" })
	})
	held := s.engine.Claim(t.Context(), a, role)
	a.Limited = true
	if got := s.engine.Claim(t.Context(), a, role); got.Result != native.RoleClaimResultRefused || got.Reason != native.RoleClaimRefusalNotAllowed {
		t.Errorf("the limited holder's next claim: %+v, want not_allowed", got)
	}
	page := s.engine.Page(t.Context(), a, native.RoleCatchupRequest{HeldRole: native.HeldRole{Role: "reviewer", Project: "_", HolderEpoch: held.HolderEpoch}})
	if page.Result != native.RoleCatchupResultNotAllowed || len(page.Copies) != 0 {
		t.Errorf("the limited holder's page = %+v, want not_allowed", page)
	}
}

func protectedEventIn(t *testing.T, id, list string) func(*roleservice.SendRequest) {
	return func(ask *roleservice.SendRequest) {
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) {
			item.Source, item.DedupeKey, item.EventID = "dispatch", id, "event-of-"+id
			item.Payload = strings.Replace(eventOn("ACME-1", "comment.created", `{"body":"one"}`), "{",
				`{"`+contracts.ProtectedProjectsField+`":`+list+`,`, 1)
		})
	}
}

func TestNobodyReadsACopyWhoseListOfProtectingProjectsCannotBeRead(t *testing.T) {
	everything := agent(sessionA)
	everything.SeesAll = true
	for _, row := range []struct {
		what    string
		private map[string]rolelease.Answer
		by      rolelease.Caller
	}{
		{"no project is private", nil, agent(sessionA)},
		{"a project is private", map[string]rolelease.Answer{"SECRET": rolelease.No}, agent(sessionA)},
		{"no project is private, for a reader of everything", nil, everything},
		{"a project is private, for a reader of everything", map[string]rolelease.Answer{"SECRET": rolelease.No}, everything},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			s.holds(row.by)
			for project, public := range row.private {
				s.world.Private(project, public)
			}
			s.send(dispatch, "m-1", protectedEventIn(t, "m-1", `{"projects":["ACME"]}`))
			s.send(dispatch, "m-2", protectedEventIn(t, "m-2", `["ACME"]`))
			if s.read(row.by); len(s.copies) != 1 || eventOf(t, s.copies[0].Body) != "event-of-m-2" {
				t.Errorf("the holder reads %+v, want the copy with a readable list alone", s.copies)
			}
		})
	}
}

func TestEachHolderReadsACopyOnlyIfItSeesTheProjectsThatProtectIt(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.holds(a)
	s.world.Private("HIDE", rolelease.No)
	s.world.Private("SECRET", rolelease.No)
	s.send(dispatch, "m-1", protectedEventIn(t, "m-1", `["HIDE","SECRET"]`))
	for _, holder := range []struct {
		sees   []string
		copies int
	}{
		{[]string{"ACME", "HIDE", "SECRET"}, 1},
		{[]string{"ACME", "HIDE"}, 0},
		{[]string{"ACME", "SECRET"}, 0},
	} {
		a.Projects = holder.sees
		s.read(a)
		if len(s.copies) != holder.copies {
			t.Errorf("a holder of %q reads %+v, want %d copies", holder.sees, s.copies, holder.copies)
		}
		for _, c := range s.copies {
			if !strings.Contains(c.Body, "one") || strings.Contains(c.Body, contracts.ProtectedProjectsField) {
				t.Errorf("a holder of %q reads %s, want the comment without the projects that protect it", holder.sees, c.Body)
			}
		}
	}
}

func TestEachHolderReadsACopyOnlyIfItsLoginNamesAProjectThatTheCopyAsksFor(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.holds(a)
	s.world.Private("HIDE", rolelease.No)
	for _, row := range []struct{ id, list string }{
		{"one", `["login:CORE"]`},
		{"two", `["login:CORE,OTHER"]`},
		{"nobody", `["login:"]`},
		{"broken", `["login:CORE,"]`},
		{"beside", `["HIDE","login:CORE"]`},
	} {
		s.send(dispatch, row.id, protectedEventIn(t, row.id, row.list))
	}
	everything := agent(sessionA)
	everything.SeesAll = true
	names := func(by rolelease.Caller, projects ...string) rolelease.Caller {
		by.Projects = projects
		return by
	}
	for _, holder := range []struct {
		by    rolelease.Caller
		reads []string
	}{
		{names(a, "ACME", "CORE"), []string{"one", "two"}},
		{names(a, "ACME", "OTHER"), []string{"two"}},
		{names(a, "ACME"), nil},
		{names(a, "ACME", "HIDE"), nil},
		{names(a, "ACME", "CORE", "HIDE"), []string{"one", "two", "beside"}},
		{names(everything, "ACME"), nil},
	} {
		s.read(holder.by)
		var got []string
		for _, c := range s.copies {
			got = append(got, strings.TrimPrefix(eventOf(t, c.Body), "event-of-"))
			if strings.Contains(c.Body, contracts.ProtectedProjectsField) {
				t.Errorf("a holder whose login names %q reads %s, want it without the list of protecting projects", holder.by.Projects, c.Body)
			}
		}
		if !slices.Equal(got, holder.reads) {
			t.Errorf("a holder whose login names %q, and that sees every project: %t, reads %q, want %q", holder.by.Projects, holder.by.SeesAll, got, holder.reads)
		}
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

// An event of an older Dispatch does not say of which project a quoted reply is, and no event says of which
// projects the references are that its list left out.
func TestWhatNamesNoProjectIsReadByAHolderThatSeesEachPrivateProject(t *testing.T) {
	const (
		quote  = `{"reply_block":{"node":"comment/7","text":"said elsewhere"}}`
		listed = `{"title":"one","references_changed":[{"kind":"issue","id":"ACME-2"}]`
		cut    = listed + `,"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`
	)
	hidden := map[string]rolelease.Answer{"SECRET": rolelease.No}
	for _, row := range []struct {
		what     string
		private  map[string]rolelease.Answer
		names    []string
		unjudged bool
		whole    bool
		copies   int
	}{
		{what: "no project is private", names: []string{"ACME"}, whole: true, copies: 2},
		{what: "a private project that the holder does not name", private: hidden, names: []string{"ACME"}, copies: 2},
		{what: "a private project that the holder names", private: hidden, names: []string{"ACME", "SECRET"}, whole: true, copies: 2},
		{what: "a project that is public again", private: map[string]rolelease.Answer{"SECRET": rolelease.Yes}, names: []string{"ACME"}, whole: true, copies: 2},
		{what: "nobody can say which projects are private", private: map[string]rolelease.Answer{"SECRET": rolelease.Unknown}, names: []string{"ACME"}},
		{what: "nobody can judge a project of the list", private: hidden, names: []string{"ACME"}, unjudged: true},
	} {
		t.Run(row.what, func(t *testing.T) {
			s, a := plainScene(t), agent(sessionA)
			a.Projects = row.names
			s.holds(a)
			for project, public := range row.private {
				s.world.Private(project, public)
			}
			s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "comment.created", quote))
			s.send(dispatch, "m-2", eventIn(t, "m-2", "ACME-2", "issue.updated", cut))
			if row.unjudged {
				s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
					if call == (storetest.Call{Name: "Projects.Public", Key: "SECRET"}) {
						return errors.New("no answer")
					}
					return do()
				}))
			}
			if s.read(a); len(s.copies) != row.copies {
				t.Fatalf("the holder reads %+v, want %d copies", s.copies, row.copies)
			}
			for i, want := range []string{"said elsewhere", "references_changed_truncated"}[:row.copies] {
				if whole := strings.Contains(s.copies[i].Body, want); whole != row.whole {
					t.Errorf("copy %d holds %q: %t, want %t: %s", i, want, whole, row.whole, s.copies[i].Body)
				}
			}
		})
	}
}

func TestAnEventThatCannotBeCutWaitsWhileNobodyKnowsWhatToCut(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.holds(a)
	s.world.Private("SECRET", rolelease.Unknown)
	s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "comment.created", `{"reply_block":7}`))
	s.send(dispatch, "m-2", nil)
	if page := s.page(a, 0); page.Result != native.RoleCatchupResultPage || len(page.Copies) != 0 || page.Next != 0 || page.More {
		t.Fatalf("while nobody can say which projects are private the page = %+v, want an empty one that goes past nothing", page)
	}
	s.world.Private("SECRET", rolelease.Yes)
	s.engine = s.world.Engine()
	page := s.page(a, 0)
	if len(page.Copies) != 2 || eventOf(t, page.Copies[0].Body) != "event-of-m-1" || eventOf(t, page.Copies[1].Body) != "event-of-m-2" || page.Next != 2 {
		t.Errorf("once no project is private the page = %+v, want both in their order", page)
	}
}

// What a listener takes out of an event for a session while a project is private, the role service takes out too.
func TestAnEventTellsItsReaderNoMoreThanTheListenerWould(t *testing.T) {
	const (
		results  = `{"check":"b1","state":"passing","results":["r1","r2","r3"],"roles":["tester","reviewer"]`
		sourced  = results + `,"result_sources":[{"project":"ACME","role":"tester"},{"project":"SECRET","role":"reviewer"},{"project":"OPEN","role":"reviewer"}]}`
		noResult = `{"check":"b1","state":"passing","results":[],"roles":[]}`
		listed   = `{"title":"one","references_changed":[{"kind":"issue","id":"ACME-2"}]`
		cutList  = listed + `,"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`
	)
	naming := func(projects ...string) rolelease.Caller {
		by := agent(sessionA)
		by.Projects = projects
		return by
	}
	everything := agent(sessionA)
	everything.SeesAll = true
	for _, row := range []struct {
		what, kind, payload string
		by                  rolelease.Caller
		want                string
	}{
		{"results of a hidden project and of a public one that the token does not name", "check.state_changed", sourced, naming("ACME"),
			`{"check":"b1","state":"passing","results":["r1"],"roles":["tester"]}`},
		{"results of projects that the token names", "check.state_changed", sourced, naming("ACME", "SECRET", "OPEN"), results + `}`},
		{"results that do not say where they were recorded", "check.state_changed", results + `}`, naming("ACME"), noResult},
		{"the same, for a reader of everything", "check.state_changed", results + `}`, everything, results + `}`},
		{"a list of references that was cut", "issue.updated", cutList, naming("ACME"), listed + `}`},
		{"the same list, for a reader of everything", "issue.updated", cutList, everything, cutList},
		{"another session's id", "step.recorded", `{"step":"spec","session":"` + sessionB + `"}`, naming("ACME"), `{"step":"spec","session":""}`},
		{"the attempt of a run", "step.recorded", `{"step":"spec","attempt":2}`, naming("ACME"), `{"step":"spec"}`},
		{"an attempt, for a reader of everything", "step.recorded", `{"step":"spec","attempt":2}`, everything, `{"step":"spec","attempt":2}`},
		{"the reader's own id", "step.recorded", `{"step":"spec","session":"` + sessionA + `"}`, naming("ACME"), `{"step":"spec","session":"` + sessionA + `"}`},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			s.holds(row.by)
			s.world.Private("SECRET", rolelease.No)
			s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", row.kind, row.payload))
			s.read(row.by)
			if len(s.copies) != 1 {
				t.Fatalf("the holder reads %+v, want one copy", s.copies)
			}
			if read := string(frameprojects.Read([]byte(s.copies[0].Body)).Event["payload"]); read != row.want {
				t.Errorf("the holder reads %s, want %s", read, row.want)
			}
		})
	}
}

func TestWhileNoProjectIsPrivateAnEventIsReadWhole(t *testing.T) {
	const (
		results = `{"check":"b1","state":"passing","results":["r1","r2"],"roles":["tester","reviewer"]}`
		step    = `{"step":"spec","session":"` + sessionB + `"}`
	)
	for _, row := range []struct {
		what    string
		private map[string]rolelease.Answer
		want    []string
	}{
		{"no project was ever private", nil, []string{results, step}},
		{"each project is public again", map[string]rolelease.Answer{"SECRET": rolelease.Yes, "OTHER": rolelease.Yes}, []string{results, step}},
		{"one project is private", map[string]rolelease.Answer{"SECRET": rolelease.No, "OTHER": rolelease.Yes},
			[]string{`{"check":"b1","state":"passing","results":[],"roles":[]}`, `{"step":"spec","session":""}`}},
		{"nobody can say which projects are private", map[string]rolelease.Answer{"SECRET": rolelease.Unknown}, nil},
	} {
		t.Run(row.what, func(t *testing.T) {
			s, a := plainScene(t), agent(sessionA)
			a.Projects = []string{"ACME"}
			s.holds(a)
			for project, public := range row.private {
				s.world.Private(project, public)
			}
			s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "check.state_changed", results))
			s.send(dispatch, "m-2", eventIn(t, "m-2", "ACME-2", "step.recorded", step))
			s.read(a)
			var read []string
			for _, c := range s.copies {
				read = append(read, string(frameprojects.Read([]byte(c.Body)).Event["payload"]))
			}
			if !slices.Equal(read, row.want) {
				t.Errorf("the holder reads %q, want %q", read, row.want)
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
	for id, bad := range map[string]rolemailbox.Copy{
		strings.Repeat("1", 64): {Meta: map[string]string{"Envoy-Role-Copy": `{"v":2}`}, Body: good.Body},
		strings.Repeat("2", 64): {Meta: good.Meta, Body: []byte("{\"topic\":\"\xff\"}")},
		"short":                 {Meta: good.Meta, Body: good.Body},
	} {
		if err := s.world.Mail.Put(t.Context(), "notifications.envoy.mailbox.role.ACME.reviewer."+id, bad.Meta, bad.Body); err != nil {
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
		{"an older epoch", func(_ *scene, _ *rolelease.Caller, ask *native.RoleCatchupRequest) { ask.HolderEpoch-- }, "superseded"},
		{"another session with the holder's epoch", func(_ *scene, by *rolelease.Caller, _ *native.RoleCatchupRequest) { by.Session = sessionB }, "superseded"},
		{"the holder after a loss of the leases", func(s *scene, _ *rolelease.Caller, _ *native.RoleCatchupRequest) { s.world.Leases.Lose() }, "claim_again"},
		{"the holder after a loss, and nobody can read the mark of a session that a key names", func(s *scene, _ *rolelease.Caller, _ *native.RoleCatchupRequest) {
			s.world.Leases.Lose()
			suspend(s.T, s.world, agent(sessionB), "reviewer", 1)
			s.world.Mark(sessionB, rolelease.Mark{})
		}, "unavailable"},
		{"a holder that lost the role's project", func(s *scene, by *rolelease.Caller, _ *native.RoleCatchupRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.No)
		}, "not_allowed"},
		{"a role's project that nobody can judge", func(s *scene, by *rolelease.Caller, _ *native.RoleCatchupRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.Unknown)
		}, "unavailable"},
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
	if told := notices(s); len(told) != 1 || told[0].Subject != "notifications.envoy.notice._.ses-with-dashes" {
		t.Errorf("the notice goes to %+v", told)
	}
}
