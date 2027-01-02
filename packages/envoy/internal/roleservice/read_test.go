package roleservice_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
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
	s.world.Private("OPEN", rolelease.Yes)
	for id, issue := range []string{"ACME-1", "SECRET-1", "OPEN-1", "ACME-2"} {
		event := fmt.Sprintf("m-%d", id+1)
		s.send(dispatch, event, eventIn(t, event, issue, "comment.created", `{}`))
	}
	events := func(by rolelease.Caller) string {
		s.read(by)
		var events []string
		for _, c := range s.copies {
			events = append(events, strings.TrimPrefix(eventOf(t, c.Body), "event-of-"))
		}
		return strings.Join(events, " ")
	}
	if got := events(a); got != "m-1 m-3 m-4" {
		t.Errorf("a holder without the private project reads %q, want m-1 m-3 m-4", got)
	}
	s.world.Private("OPEN", rolelease.Unknown)
	for after, copies := range []int{1, 0} {
		if page := s.page(a, uint64(after)); page.Result != native.RoleCatchupResultPage || len(page.Copies) != copies || page.Next != 2 || !page.More {
			t.Errorf("while nobody can judge m-3 the holder reads on after %d and gets %+v, want %d copies and that there is more", after, page, copies)
		}
	}
	if page := s.page(a, 2); page.Result != native.RoleCatchupResultUnavailable || page.RetryAfterMs == 0 {
		t.Errorf("the holder reads on after m-2 and hears %+v, want unavailable", page)
	}
	s.world.Private("OPEN", rolelease.Yes)
	a.Projects = []string{"ACME", "SECRET"}
	if got := events(a); got != "m-1 m-2 m-3 m-4" {
		t.Errorf("a holder with the private project reads %q, want all four", got)
	}
}

func TestAHolderReadsAMessageWhoseTextNamesItsRole(t *testing.T) {
	for _, by := range []rolelease.Caller{daemon, dispatch} {
		t.Run(string(by.Kind), func(t *testing.T) {
			s, a := plainScene(t), agent(sessionA)
			s.holds(a)
			s.send(by, "m-1", func(ask *roleservice.SendRequest) {
				ask.Envelope = append([]byte(`{"role":"ACME.reviewer",`), ask.Envelope[1:]...)
			})
			if page := s.page(a, 0); len(page.Copies) != 1 || page.Next != 1 {
				t.Errorf("the page = %+v, want the message", page)
			}
		})
	}
}

func TestAHolderWithFewerRightsReadsAMessageThatNamesNoProject(t *testing.T) {
	for who, change := range map[string]func(*rolelease.Caller){
		"a limited session":           func(by *rolelease.Caller) { by.Limited = true },
		"a session behind a listener": func(by *rolelease.Caller) { by.Ceiling = rolelease.Visibility{Known: true, Projects: []string{"ACME"}} },
	} {
		t.Run(who, func(t *testing.T) {
			s, by := plainScene(t), agent(sessionA)
			by.Projects = []string{"ACME"}
			change(&by)
			s.holds(by)
			s.send(sender, "m-1", func(ask *roleservice.SendRequest) {
				ask.Envelope = []byte(strings.Replace(string(ask.Envelope), "notifications.role.ACME.reviewer", "notifications.role.reviewer", 1))
			})
			if page := s.page(by, 0); len(page.Copies) != 1 || page.Next != 1 {
				t.Errorf("the page = %+v, want the message", page)
			}
		})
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
		what    string
		secret  rolelease.Answer
		sees    []string
		limited bool
		copies  int
		hidden  bool
	}{
		{"a reader without the project", rolelease.No, []string{"ACME"}, false, 1, true},
		{"a reader with it", rolelease.No, []string{"ACME", "SECRET"}, false, 1, false},
		{"a project that is public", rolelease.Yes, []string{"ACME"}, false, 1, false},
		{"a project that nobody can judge", rolelease.Unknown, []string{"ACME"}, false, 0, true},
		{"a public project, and a limited reader without it", rolelease.Yes, []string{"ACME"}, true, 1, true},
		{"a project that nobody can judge, and a limited reader without it", rolelease.Unknown, []string{"ACME"}, true, 1, true},
		{"a limited reader with the project", rolelease.No, []string{"ACME", "SECRET"}, true, 1, false},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			by := agent(sessionA)
			by.Projects, by.Limited = row.sees, row.limited
			s.holds(by)
			s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "issue.updated", blockers))
			s.world.Private("SECRET", row.secret)
			if last := s.readsOn(by); len(s.copies) != row.copies || (last.Result == native.RoleCatchupResultUnavailable) != (row.copies == 0) {
				t.Fatalf("the holder reads %+v and last hears %+v, want %d", s.copies, last, row.copies)
			}
			for _, c := range s.copies {
				if hidden := !strings.Contains(c.Body, "SECRET-7"); hidden != row.hidden || !strings.Contains(c.Body, "ACME-1") {
					t.Errorf("the holder reads %s", c.Body)
				}
			}
		})
	}
}

// An event of an older Dispatch does not say of which project a quoted reply is, nor where a result was recorded,
// and no event says of which projects the references are that its list left out. A field in a form that nobody
// writes can name any project.
func TestWhatNamesNoProjectIsReadAsFarAsNoPrivateProjectIsHidden(t *testing.T) {
	const (
		quote      = `{"reply_block":{"node":"comment/7","text":"said elsewhere"}}`
		listed     = `{"title":"one","references_changed":[{"kind":"issue","id":"ACME-2"}]`
		references = listed + `,"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`
		results    = `{"check":"b1","state":"passing","results":["r1","r2"],"roles":["tester","reviewer"]}`
		step       = `{"step":"spec","session":"` + sessionB + `"}`
		noQuote    = `{"reply_block":{"node":"comment/7","text":""}}`
		noResults  = `{"check":"b1","state":"passing","results":[],"roles":[]}`
		noSession  = `{"step":"spec","session":""}`
		badParent  = `{"parent":["SECRET-2"]}`
		noParent   = `{"parent":null}`
	)
	whole, cut := []string{quote, references, results, step, badParent}, []string{noQuote, listed + `}`, noResults, noSession, noParent}
	hidden := map[string]rolelease.Answer{"SECRET": rolelease.No}
	for _, row := range []struct {
		what     string
		private  map[string]rolelease.Answer
		names    []string
		unlisted bool
		limited  bool
		want     []string
	}{
		{what: "no project was ever private", names: []string{"ACME"}, want: whole},
		{what: "a private project that the holder does not name", private: hidden, names: []string{"ACME"}, want: cut},
		{what: "a private project that the holder names", private: hidden, names: []string{"ACME", "SECRET"}, want: []string{quote, references, noResults, noSession, noParent}},
		{what: "a project that is public again", private: map[string]rolelease.Answer{"SECRET": rolelease.Yes}, names: []string{"ACME"}, want: whole},
		{what: "each project is public again", private: map[string]rolelease.Answer{"SECRET": rolelease.Yes, "OTHER": rolelease.Yes}, names: []string{"ACME"}, want: whole},
		{what: "one of two projects is private", private: map[string]rolelease.Answer{"SECRET": rolelease.No, "OTHER": rolelease.Yes}, names: []string{"ACME"}, want: cut},
		{what: "nobody can judge a project", private: map[string]rolelease.Answer{"SECRET": rolelease.Unknown}, names: []string{"ACME"}},
		{what: "nobody can say which projects are private", private: hidden, names: []string{"ACME"}, unlisted: true},
		{what: "no project was ever private, and the holder is limited", names: []string{"ACME"}, limited: true, want: cut},
		{what: "nobody can say which projects are private, and the holder is limited", private: hidden, names: []string{"ACME"}, unlisted: true, limited: true, want: cut},
	} {
		t.Run(row.what, func(t *testing.T) {
			s, a := plainScene(t), agent(sessionA)
			a.Projects, a.Limited = row.names, row.limited
			s.holds(a)
			for project, public := range row.private {
				s.world.Private(project, public)
			}
			s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "comment.created", quote))
			s.send(dispatch, "m-2", eventIn(t, "m-2", "ACME-2", "issue.updated", references))
			s.send(dispatch, "m-3", eventIn(t, "m-3", "ACME-2", "check.state_changed", results))
			s.send(dispatch, "m-4", eventIn(t, "m-4", "ACME-2", "step.recorded", step))
			s.send(dispatch, "m-5", eventIn(t, "m-5", "ACME-2", "issue.updated", badParent))
			if row.unlisted {
				s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
					if call.Name == "Projects.Private" {
						return errors.New("no answer")
					}
					return do()
				}))
			}
			last := s.readsOn(a)
			var read []string
			for _, c := range s.copies {
				read = append(read, string(frameprojects.Read([]byte(c.Body)).Event["payload"]))
			}
			if !slices.Equal(read, row.want) || (last.Result == native.RoleCatchupResultUnavailable) != (row.want == nil) {
				t.Errorf("the holder reads %q and last hears %+v, want %q", read, last, row.want)
			}
		})
	}
}

func TestAnEventThatCannotBeCutWaitsWhileNobodyKnowsWhatToCut(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.holds(a)
	s.world.Private("SECRET", rolelease.Unknown)
	first := s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "comment.created", `{"reply_block":7}`))
	second := s.send(dispatch, "m-2", nil)
	if page := s.page(a, 0); page.Result != native.RoleCatchupResultUnavailable {
		t.Fatalf("while nobody can say which projects are private the page = %+v, want unavailable", page)
	}
	s.world.Private("SECRET", rolelease.Yes)
	s.engine = s.world.Engine()
	page := s.page(a, 0)
	if len(page.Copies) != 2 || eventOf(t, page.Copies[0].Body) != first.EventID || eventOf(t, page.Copies[1].Body) != second.EventID || page.Next != 2 {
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
	for _, row := range []struct {
		what, kind, payload string
		by                  rolelease.Caller
		want                string
	}{
		{"results of a hidden project and of a public one that the token does not name", "check.state_changed", sourced, naming("ACME"),
			`{"check":"b1","state":"passing","results":["r1"],"roles":["tester"]}`},
		{"results of projects that the token names", "check.state_changed", sourced, naming("ACME", "SECRET", "OPEN"), results + `}`},
		{"results that do not say where they were recorded", "check.state_changed", results + `}`, naming("ACME"), noResult},
		{"a list of references that was cut", "issue.updated", cutList, naming("ACME"), listed + `}`},
		{"another session's id", "step.recorded", `{"step":"spec","session":"` + sessionB + `"}`, naming("ACME"), `{"step":"spec","session":""}`},
		{"the attempt of a run", "step.recorded", `{"step":"spec","attempt":2}`, naming("ACME"), `{"step":"spec"}`},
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

func TestAReaderBehindAListenerOfSomeProjectsReadsNothingOfAnother(t *testing.T) {
	for _, row := range []struct{ what, kind, payload, elsewhere string }{
		{"an issue of another project", "issue.updated", `{"blocked_by":["CORE-7","ACME-1"]}`, "CORE-7"},
		{"a quote that names no project", "comment.created", `{"reply_block":{"node":"comment/7","text":"said elsewhere"}}`, "said elsewhere"},
		{"references that the list left out", "issue.updated",
			`{"title":"one","references_changed":[{"kind":"issue","id":"ACME-2"}],"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`, "truncated"},
		{"results that do not say where they were recorded", "check.state_changed", `{"check":"b1","state":"passing","results":["r1"],"roles":["tester"]}`, "r1"},
		{"results of another project", "check.state_changed",
			`{"check":"b1","state":"passing","results":["r1"],"roles":["tester"],"result_sources":[{"project":"CORE","role":"tester"}]}`, "r1"},
		{"another session's id", "step.recorded", `{"step":"spec","session":"` + sessionB + `"}`, sessionB},
	} {
		for who, sees := range map[string]func(*rolelease.Caller){
			"names its project":            func(by *rolelease.Caller) { by.Projects = []string{"ACME"} },
			"names the other project too":  func(by *rolelease.Caller) { by.Projects = []string{"ACME", "CORE"} },
			"sees every project by itself": func(by *rolelease.Caller) { by.SeesAll = true },
		} {
			t.Run(row.what+", for a caller who "+who, func(t *testing.T) {
				s, itself := plainScene(t), agent(sessionA)
				sees(&itself)
				s.holds(itself)
				s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", row.kind, row.payload))
				s.send(sender, "m-2", nil)
				behind := itself
				behind.Ceiling = rolelease.Visibility{Known: true, Projects: []string{"ACME"}}
				for by, reads := range map[*rolelease.Caller]bool{&itself: true, &behind: false} {
					if s.read(*by); len(s.copies) != 2 {
						t.Fatalf("the holder reads %+v, want both copies", s.copies)
					}
					if got := strings.Contains(s.copies[0].Body, row.elsewhere); got != reads {
						t.Errorf("behind a listener of some projects: %t, reads %q: %t: %s", by.Ceiling.Known, row.elsewhere, got, s.copies[0].Body)
					}
				}
			})
		}
	}
}

func TestAPageHoldsNoProjectThatAnEventStatesForTheServersAlone(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	a.Projects = []string{"ACME", "CORE"}
	s.holds(a)
	s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "comment.created", `{"body":"See it.","references_changed":[{"kind":"ask","id":"a-1","project":"CORE"}]}`))
	if s.read(a); len(s.copies) != 1 || !strings.Contains(s.copies[0].Body, "See it.") || !strings.Contains(s.copies[0].Body, "a-1") || strings.Contains(s.copies[0].Body, "CORE") {
		t.Errorf("the holder reads %+v, want the comment and the item that it names, without the item's project", s.copies)
	}
}

func TestAReaderBehindAListenerSeesWhatItSeesOfTheListenersProjects(t *testing.T) {
	const decided, elsewhere = `{"blocked_by":["CORE-7","ACME-1"]}`, `{"blocked_by":["OTHER-7","ACME-1"]}`
	for _, row := range []struct {
		what          string
		core          rolelease.Answer
		change        func(*rolelease.Caller)
		core7, copies int
	}{
		{"a public project", rolelease.Yes, func(*rolelease.Caller) {}, 1, 3},
		{"a private project", rolelease.No, func(*rolelease.Caller) {}, 0, 3},
		{"a private project that its token names", rolelease.No, func(by *rolelease.Caller) { by.Projects = []string{"ACME", "CORE"} }, 1, 3},
		{"a public project, and it is limited", rolelease.Yes, func(by *rolelease.Caller) { by.Limited = true }, 0, 3},
		{"a project that nobody can judge", rolelease.Unknown, func(*rolelease.Caller) {}, 0, 1},
		{"a project that nobody can judge, and it is limited", rolelease.Unknown, func(by *rolelease.Caller) { by.Limited = true }, 0, 3},
	} {
		t.Run(row.what, func(t *testing.T) {
			s, by := plainScene(t), agent(sessionA)
			by.Projects = []string{"ACME"}
			row.change(&by)
			s.holds(by)
			s.world.Private("CORE", row.core)
			s.send(sender, "m-1", nil)
			s.send(dispatch, "m-2", eventIn(t, "m-2", "ACME-2", "issue.updated", decided))
			s.send(dispatch, "m-3", eventIn(t, "m-3", "ACME-2", "issue.updated", elsewhere))
			by.Ceiling = rolelease.Visibility{Known: true, Projects: []string{"ACME", "CORE"}}
			if last := s.readsOn(by); len(s.copies) != row.copies || (last.Result == native.RoleCatchupResultUnavailable) != (row.copies == 1) {
				t.Fatalf("the holder reads %+v and last hears %+v, want %d", s.copies, last, row.copies)
			}
			var read strings.Builder
			for _, c := range s.copies {
				read.WriteString(c.Body)
			}
			if got := strings.Count(read.String(), "CORE-7"); got != row.core7 || strings.Contains(read.String(), "OTHER-7") {
				t.Errorf("the holder reads %s, want CORE-7 %d times and OTHER-7 never", read.String(), row.core7)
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
		strings.Repeat("1", 64): {Meta: map[string]string{"Envoy-Role-Record": `{"v":2}`}, Body: good.Body},
		strings.Repeat("2", 64): {Meta: good.Meta, Body: []byte("{\"topic\":\"\xff\"}")},
		"short":                 {Meta: good.Meta, Body: good.Body},
	} {
		if err := s.world.Mail.Put(t.Context(), "notifications.envoy.mailbox.role.ACME.reviewer."+id, bad.Meta, bad.Body, rolemailbox.Cutoff{}); err != nil {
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

func TestNoCallerSignsItsMessageAsACopyOfAMover(t *testing.T) {
	t.Parallel()
	s := plainScene(t)
	stated := `{"` + native.RoleMoveHeader + `":"7","headers":{"` + native.RoleMoveHeader + `":["7"]},"move":7,"meta":{"Envoy-Role-Record":"{\"move\":7}"},`
	s.holds(agent(sessionA))
	for id, by := range map[string]rolelease.Caller{"m-1": sender, "m-2": dispatch, "m-3": daemon} {
		s.send(by, id, func(ask *roleservice.SendRequest) { ask.Envelope = append([]byte(stated), ask.Envelope[1:]...) })
	}
	subjects := s.world.Mail.Stored()
	if len(subjects) != 3 {
		t.Fatalf("%d copies are stored, want 3", len(subjects))
	}
	for _, subject := range subjects {
		stored, err := s.world.Mail.Read(t.Context(), subject)
		if err != nil || len(stored.Meta) != 1 {
			t.Fatalf("the copy is stored with %v, %v", stored.Meta, err)
		}
		text, err := base64.StdEncoding.DecodeString(stored.Meta["Envoy-Role-Record"])
		if err != nil {
			t.Fatal(err)
		}
		if record, err := rolelease.DecodeCopy(text); err != nil || record.Move != 0 {
			t.Errorf("the message of a %s is stored as a copy of move %d (%v)", record.From.Kind, record.Move, err)
		}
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
