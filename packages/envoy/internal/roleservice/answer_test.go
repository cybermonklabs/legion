package roleservice_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var markOfA = markOf(agent("ses_a"))

const answerOfA = "roles.owner-1.ses_a"

func answerAt(t *testing.T, world *storetest.World, key string) native.Answer {
	t.Helper()
	got := record(t, &world.Links, key)
	if !got.Found {
		return native.Answer{}
	}
	answer, err := native.DecodeAnswer(got.Value)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func (s *passScene) hears(what, want string) {
	s.Helper()
	got := answerAt(s.T, s.world, answerOfA)
	if got.ID != standing.ID {
		got.State = ""
	}
	if got.State != want {
		s.Errorf("%s: the owner reads %+v, want %q for %s", what, got, want, standing.ID)
	}
}

func endOfA(s *passScene) rolelease.Mark {
	ended := s.world.Now().Add(-time.Hour)
	return rolelease.Mark{Stands: rolelease.No, ID: standing.ID, EndedAt: ended, StoredAt: ended}
}

func (s *passScene) quiet() {
	s.Helper()
	suspendedAgent(s)
	s.pass()
	s.hears("a session for which nothing waits", native.AnswerStateNone)
}

func (s *passScene) send(id string) {
	s.Helper()
	s.sendsThrough(s.engine, id, rolelease.SendStored)
}

func (s *passScene) sendsThrough(engine *roleservice.Engine, id, want string) {
	s.Helper()
	answer, err := engine.Send(s.Context(), sender, roleservice.SendRequest{
		Role: "reviewer", Project: "ACME", ID: id, Origin: "envoy.roles.v1.send.session.ses_sender.x", Mode: rolelease.ModeOrdinary,
		Envelope: envelopeOf(s.T, func(item *contracts.Envelope) { item.DedupeKey = id }),
	})
	if err != nil || answer.Result != want {
		s.Fatalf("the send of %s = %+v (%v), want %s", id, answer, err, want)
	}
}

func TestWhatAPassTellsTheOwnerOfAMark(t *testing.T) {
	serves := func(change func(g *roleservice.Groups)) func(s *passScene) {
		return func(s *passScene) {
			suspendedAgent(s)
			groups := roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}}
			change(&groups)
			s.world.Serve(groups)
			s.world.Pass(time.Minute)
		}
	}
	reclaims := func(owner string) func(s *passScene) {
		return func(s *passScene) {
			suspendedAgent(s)
			s.claimsUnder(owner, "reviewer")
		}
	}
	for _, row := range []struct {
		what    string
		prepare func(s *passScene)
		want    string
		broken  bool
	}{
		{"nothing waits", func(s *passScene) { suspendedAgent(s) }, "none", false},
		{"the session has no role", func(s *passScene) { s.marks("ses_a") }, "none", false},
		{"mail waits", func(s *passScene) { suspendedAgent(s); s.stores("reviewer", "m1") }, "waits", false},
		{"mail waits for the second role alone", func(s *passScene) {
			s.claims("tester", "ses_a", native.RoleClaimModeSoft)
			suspendedAgent(s)
			s.stores("tester", "m1")
		}, "waits", false},
		{"mail waits, and only the key names the role", func(s *passScene) { suspendedByKey(s); s.stores("reviewer", "m1") }, "waits", false},
		{"mail waits for a role that another session took", func(s *passScene) {
			suspendedAgent(s)
			s.claims("reviewer", "ses_b", native.RoleClaimModeHard)
			s.stores("reviewer", "m1")
		}, "none", false},
		{"a message of a private project that the session does not see", func(s *passScene) {
			suspendedAgent(s)
			s.world.Private("OTHER", rolelease.No)
			s.stores("reviewer", "m1", "OTHER")
		}, "none", false},
		{"a message of a project that nobody can judge", func(s *passScene) {
			suspendedAgent(s)
			s.world.Private("OTHER", rolelease.Unknown)
			s.stores("reviewer", "m1", "OTHER")
		}, "", false},
		{"a copy that cannot be read", func(s *passScene) {
			suspendedAgent(s)
			s.storesAs(acme("reviewer").Mailbox()+"."+rolelease.CopyID(storedSender, "m1", acme("reviewer")), `{"v":2}`)
		}, "", false},
		{"a lease that names no owner", reclaims(""), "", false},
		{"a lease that names another owner", reclaims("owner-2"), "", false},
		{"mail waits at a role that names another owner", func(s *passScene) { reclaims("owner-2")(s); s.stores("reviewer", "m1") }, "", false},
		{"nothing waited, and the session claims a role under another owner", func(s *passScene) { s.quiet(); s.claimsUnder("owner-2", "tester") }, "waits", false},
		{"nothing waited, and the session claims a role under no owner", func(s *passScene) { s.quiet(); s.claimsUnder("", "tester") }, "waits", false},
		{"a lease that cannot be decoded", func(s *passScene) { suspendedAgent(s); put(s.T, &s.world.Leases, "ACME.tester", "{}") }, "", true},
		{"a key that cannot be decoded", func(s *passScene) { suspendedAgent(s); put(s.T, &s.world.Links, "suspended.ACME.tester", "{}") }, "", true},
		{"the leases were lost 299 s ago", serves(func(g *roleservice.Groups) { g.Small.LeasesLostAt = start.Add(-2*time.Hour - 239*time.Second) }), "", false},
		{"the leases were lost 300 s ago", serves(func(g *roleservice.Groups) { g.Small.LeasesLostAt = start.Add(-2*time.Hour - 240*time.Second) }), "none", false},
		{"a listener serves a group", serves(func(g *roleservice.Groups) { g.Small.Side = roleservice.SideListener }), "waits", false},
		{"nobody serves a group", serves(func(g *roleservice.Groups) { g.Rest.Side = roleservice.SideMoving }), "waits", false},
		{"a group has no record", serves(func(g *roleservice.Groups) { g.Rest = roleservice.Group{} }), "waits", false},
		{"a way back can have begun", serves(func(g *roleservice.Groups) { g.Rest.StartedAt = start }), "waits", false},
		{"the mail was restored after the mark", serves(func(g *roleservice.Groups) { g.Small.RestoredAt = start.Add(time.Second) }), "waits", false},
		{"nobody can read the mark", func(s *passScene) {
			suspendedAgent(s)
			s.world.Mark(markOfA, rolelease.Mark{})
			s.stores("reviewer", "m1")
		}, "", true},
		{"nobody can read the mark after nothing waited", func(s *passScene) {
			s.quiet()
			s.world.Mark(markOfA, rolelease.Mark{})
			s.stores("reviewer", "m1")
		}, "waits", true},
		{"nobody can read the mark after nothing waited, and no mail comes", func(s *passScene) {
			s.quiet()
			s.world.Mark(markOfA, rolelease.Mark{})
		}, "none", true},
		{"the mark is spoiled", func(s *passScene) { suspendedAgent(s); s.world.Mark(markOfA, rolelease.Mark{Spoiled: true}) }, "", true},
		{"the mark is spoiled after nothing waited", func(s *passScene) { s.quiet(); s.world.Mark(markOfA, rolelease.Mark{Spoiled: true}) }, "waits", true},
		{"a missing mark is unknown after nothing waited", func(s *passScene) {
			s.quiet()
			s.world.LoseMarks("owner-1")
			s.stores("reviewer", "m1")
		}, "waits", false},
		{"the mark ended after nothing waited", func(s *passScene) { s.quiet(); s.world.Mark(markOfA, endOfA(s)) }, "", false},
		{"the mark is gone after nothing waited, and a group leaves", func(s *passScene) {
			s.quiet()
			s.world.LoseMarks()
			s.world.Serve(roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideMoving}})
		}, "waits", false},
		{"the message ended meanwhile", func(s *passScene) {
			suspendedAgent(s)
			s.stores("reviewer", "m1")
			s.pass()
			s.world.Pass(73 * time.Hour)
			s.pass()
			if left := s.waiting("reviewer"); left != 0 {
				s.Fatalf("%d copies wait after 73 hours", left)
			}
		}, "waits", false},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			row.prepare(s)
			if err := s.on(s.world.Stores()).Pass(t.Context()); (err != nil) != row.broken {
				t.Errorf("Pass = %v", err)
			}
			s.hears(row.what, row.want)
		})
	}
}

// The mark is lost while its agent sleeps, and its owner is down with every mark complete. So nobody writes it again,
// and mail has to start the owner's clock all the same.
func TestALostMarkKeepsItsAnswer(t *testing.T) {
	older := rolelease.Mark{Stands: rolelease.No, ID: strings.Repeat("b", 32), EndedAt: start.Add(-3 * time.Hour), StoredAt: start.Add(-3 * time.Hour)}
	for what, lose := range map[string]func(s *passScene){
		"no mark is there":             func(s *passScene) { s.world.LoseMarks() },
		"the end of an earlier one is": func(s *passScene) { s.world.LoseMarks(); s.world.Mark(markOfA, older) },
		"another mark of its owner stands": func(s *passScene) {
			s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: older.ID, SetAt: s.world.Now()})
		},
		"an earlier one comes late, and then its end": func(s *passScene) {
			s.world.DropMark(markOfA)
			s.pass()
			s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: older.ID, SetAt: older.EndedAt.Add(-time.Hour)})
			s.pass()
			s.world.Mark(markOfA, older)
		},
		"an earlier one comes late into a store that was made again, and then its end": func(s *passScene) {
			s.world.LoseMarks()
			s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: older.ID, SetAt: older.EndedAt.Add(-time.Hour)})
			s.pass()
			s.world.Mark(markOfA, older)
		},
	} {
		t.Run(what, func(t *testing.T) {
			s := newPassScene(t)
			s.registry = metrics.New()
			s.signals = roleservice.NewSignals(s.registry, "owner-1")
			s.engine = s.on(s.world.Stores())
			s.quiet()
			s.wants(unmarkedSeries, 0)
			lose(s)
			s.pass()
			s.hears("the lost mark", native.AnswerStateNone)
			s.stores("reviewer", "m1")
			stored := s.world.Now()
			s.world.Pass(time.Minute)
			s.pass()
			if got := answerAt(t, s.world, answerOfA); got.ID != standing.ID || got.State != native.AnswerStateWaits || !got.Since.Equal(stored.Truncate(time.Millisecond)) {
				t.Errorf("the owner reads %+v, want waits since %s for %s", got, stored, standing.ID)
			}
			s.wants(suspendedSeries, 60)
			if what != "another mark of its owner stands" {
				s.wants(unmarkedSeries, 1)
				_ = s.on(storetest.Around(s.world.Stores(), refuses("Links.Keys roles.>"))).Pass(t.Context())
				s.wants(unmarkedSeries, 1)
			}
			s.world.Mark(markOfA, endOfA(s))
			s.pass()
			if record(t, &s.world.Links, answerOfA).Found {
				t.Error("the answer stands after the end of its mark")
			}
			s.wants(unmarkedSeries, 0)
			s.wants(suspendedSeries, 0)
		})
	}
}

// The owner writes a lost mark again under a new id. The answer that stands goes on to count, with its own time, until
// its owner ends it.
func TestANewMarkGetsNoAnswerBesideAnOldOne(t *testing.T) {
	again := rolelease.Mark{Stands: rolelease.Yes, ID: strings.Repeat("b", 32), SetAt: start.Add(time.Hour)}
	for what, row := range map[string]struct {
		waits func(s *passScene)
		state string
	}{
		"nothing waits": {func(*passScene) {}, native.AnswerStateNone},
		"mail waits":    {func(s *passScene) { s.stores("reviewer", "m1") }, native.AnswerStateWaits},
		"a group left the service": {func(s *passScene) {
			s.world.Serve(roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideMoving}})
		}, native.AnswerStateWaits},
	} {
		t.Run(what, func(t *testing.T) {
			s := newPassScene(t)
			s.quiet()
			row.waits(s)
			s.world.Pass(time.Minute)
			s.pass()
			before := answerAt(t, s.world, answerOfA)
			if before.State != row.state {
				t.Fatalf("the owner reads %+v, want %s", before, row.state)
			}
			s.world.Pass(55 * time.Minute)
			s.world.LoseMarks()
			s.pass()
			s.world.Mark(markOfA, again)
			s.pass()
			if got := answerAt(t, s.world, answerOfA); got != before {
				t.Errorf("beside the new mark the owner reads %+v, want %+v", got, before)
			}
			s.stores("reviewer", "later")
			s.pass()
			if got := answerAt(t, s.world, answerOfA); got.ID != standing.ID || got.State != native.AnswerStateWaits || row.state == native.AnswerStateWaits && got != before {
				t.Errorf("once more mail comes the owner reads %+v, and read %+v", got, before)
			}
		})
	}
}

// An answer of a later release names its mark, so only the end of that mark takes it away. What names no mark matches no
// end, and its owner would wait for it for good: it goes by what stands at the mark's key. The session keeps its role in
// each case, so the clean-up has no part in this.
func TestAnAnswerThatNobodyCanDecodeGoesByItsIdOrByTheMark(t *testing.T) {
	const gone, stays, wakes = "it is gone", "it stays", "mail waits under the mark's id"
	other := func(stands rolelease.Answer) rolelease.Mark {
		return rolelease.Mark{Stands: stands, ID: strings.Repeat("b", 32), SetAt: start, EndedAt: start, StoredAt: start}
	}
	later := `{"id":"` + standing.ID + `","state":{"kind":"later"}}`
	for _, row := range []struct {
		what          string
		mark          func(s *passScene)
		later, spoilt string
	}{
		{"its mark ended", func(s *passScene) { s.world.Mark(markOfA, endOfA(s)) }, gone, gone},
		{"another mark ended", func(s *passScene) { s.world.Mark(markOfA, other(rolelease.No)) }, stays, gone},
		{"no mark is there", func(s *passScene) { s.world.LoseMarks() }, stays, gone},
		{"its mark stands", func(*passScene) {}, stays, wakes},
		{"another mark stands", func(s *passScene) { s.world.Mark(markOfA, other(rolelease.Yes)) }, stays, wakes},
		{"nobody can read the mark", func(s *passScene) { s.world.Mark(markOfA, rolelease.Mark{}) }, stays, stays},
		{"its owner has not completed its marks", func(s *passScene) { s.world.LoseMarks("owner-1") }, stays, stays},
	} {
		for value, want := range map[string]string{later: row.later, "{}": row.spoilt, `{"id":"` + standing.ID[:8] + `","state":"none"}`: row.spoilt, `{"id":"` + rolelease.NoMark + `","state":1}`: row.spoilt} {
			t.Run(row.what+" beside "+value, func(t *testing.T) {
				s := newPassScene(t)
				s.quiet()
				row.mark(s)
				put(t, &s.world.Links, answerOfA, value)
				s.world.Pass(time.Minute)
				at := s.world.Now()
				err := s.engine.Pass(t.Context())
				left := record(t, &s.world.Links, answerOfA)
				switch want {
				case gone:
					if left.Found {
						t.Errorf("%s stands (%v)", left.Value, err)
					}
				case stays:
					if string(left.Value) != value || err == nil {
						t.Errorf("the key holds %q and the pass says %v, want what stood there and an alarm", left.Value, err)
					}
					for range 10 {
						counted := s.signal(unreadableRecordsSeries)
						s.world.Pass(time.Minute)
						if _ = s.engine.Pass(t.Context()); s.signal(unreadableRecordsSeries) <= counted {
							t.Errorf("a pass that meets it again counts nothing past %v, so the alarm ends", counted)
						}
					}
					if !strings.Contains(s.log.String(), answerOfA) {
						t.Errorf("the log names no key: %s", s.log.String())
					}
				case wakes:
					mark, _ := s.world.Stores().Marks.Read(t.Context(), markOfA)
					if got := answerAt(t, s.world, answerOfA); got.ID != mark.ID || got.State != native.AnswerStateWaits || got.Since.Before(at.Truncate(time.Millisecond)) {
						t.Errorf("the owner reads %+v, want waits since %s for %s", got, at, mark.ID)
					}
				}
				s.wants(foreignSeries, map[bool]float64{true: 1}[value != later && want != stays])
			})
		}
	}

	s := newPassScene(t)
	s.quiet()
	s.world.LoseMarks()
	put(t, &s.world.Links, answerOfA, later)
	s.stores("reviewer", "m1")
	stored := s.world.Now()
	s.world.Pass(time.Minute)
	if err := s.engine.Pass(t.Context()); err == nil {
		t.Error("a pass that meets an answer that nobody can decode is whole")
	}
	if got := answerAt(t, s.world, answerOfA); got.ID != standing.ID || got.State != native.AnswerStateWaits || !got.Since.Equal(stored) {
		t.Errorf("with mail beside a later form of its answer the owner reads %+v, want waits since %s for %s", got, stored, standing.ID)
	}

	s = newPassScene(t)
	s.quiet()
	put(t, &s.world.Links, answerOfA, later)
	unmarked := storetest.Around(s.world.Stores(), refuses("Marks.Read"))
	got := s.claimsOn(s.on(storetest.Around(unmarked, refuses("Links.Write "+answerOfA))), agent("ses_a"), "tester", native.RoleClaimModeSoft)
	if left := record(t, &s.world.Links, answerOfA); got.Result != native.RoleClaimResultUnavailable || string(left.Value) != later {
		t.Errorf("a claim that can write nothing over a later form of the answer hears %+v and leaves %s, want unavailable", got, left.Value)
	}
	got = s.claimsOn(s.on(unmarked), agent("ses_a"), "tester", native.RoleClaimModeSoft)
	if answer := answerAt(t, s.world, answerOfA); got.Result != native.RoleClaimResultHeld || answer.ID != standing.ID || answer.State != native.AnswerStateWaits {
		t.Errorf("a claim that gets no key beside a later form of the answer hears %+v and leaves %+v, want held and an agent that starts", got, answer)
	}

	s = newPassScene(t)
	s.quiet()
	s.world.LoseMarks()
	put(t, &s.world.Links, answerOfA, "{}")
	written := false
	_ = s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name+" "+call.Key == "Links.Delete "+answerOfA && !written {
			written = true
			put(t, &s.world.Links, answerOfA, later)
		}
		return do()
	})).Pass(t.Context())
	if got := record(t, &s.world.Links, answerOfA); !written || string(got.Value) != later {
		t.Errorf("after a delete beside another replica's write (%v) the key holds %q", written, got.Value)
	}
}

// The links come back from a backup in which an earlier mark had its answer, while the agent sleeps under a later one.
// Nobody knows what came between, so the agent has to start, and the earlier answer is all that its owner reads.
func TestAnOlderAnswerThatIsRestoredWakesTheAgent(t *testing.T) {
	older := native.Answer{ID: strings.Repeat("b", 32), State: native.AnswerStateNone}
	value, err := native.EncodeAnswer(older)
	if err != nil {
		t.Fatal(err)
	}
	s := newPassScene(t)
	s.quiet()
	s.world.Pass(standing.SetAt.Add(time.Hour).Sub(s.world.Now()))
	put(t, &s.world.Links, answerOfA, string(value))
	s.pass()
	if got := answerAt(t, s.world, answerOfA); got != older {
		t.Errorf("before the restore is noted the owner reads %+v, want %+v", got, older)
	}
	at := standing.SetAt.Add(time.Hour)
	restored := roleservice.Group{Side: roleservice.SideService, RestoredAt: at}
	s.world.Serve(roleservice.Groups{Small: restored, Rest: restored})
	s.world.Pass(time.Minute)
	s.pass()
	if got := answerAt(t, s.world, answerOfA); got.ID != older.ID || got.State != native.AnswerStateWaits || !got.Since.Equal(at) {
		t.Errorf("after the restore the owner reads %+v, want waits since %s for %s", got, at, older.ID)
	}
}

func TestAnOwnerGoneEndsOnlyItsAnswers(t *testing.T) {
	s := newPassScene(t)
	names := map[string]rolelease.MarkName{
		"its lost mark":                  {Owner: "owner-1", Session: "ses_a"},
		"its mark that stands":           {Owner: "owner-1", Session: "ses_b"},
		"its mark that nobody can read":  {Owner: "owner-1", Session: "ses_c"},
		"the lost mark of another owner": {Owner: "owner-2", Session: "ses_a"},
	}
	key := func(name rolelease.MarkName) string { return "roles." + name.Owner + "." + name.Session }
	value, err := native.EncodeAnswer(native.Answer{ID: standing.ID, State: native.AnswerStateNone})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		put(t, &s.world.Links, key(name), string(value))
	}
	link(t, s, "ses_b", "ses_a", "person-1")
	s.world.Mark(names["its mark that stands"], standing)
	s.world.Mark(names["its mark that nobody can read"], rolelease.Mark{Spoiled: true})
	s.world.Leave("owner-1")
	if err := s.engine.Pass(t.Context()); err == nil {
		t.Error("a pass beside a mark that nobody can read is whole")
	}
	for what, name := range names {
		if stands := record(t, &s.world.Links, key(name)).Found; stands != (what != "its lost mark") {
			t.Errorf("the answer to %s stands: %v", what, stands)
		}
	}
}

// An operator can be wrong, and an owner can come back. Its agent stays awake until the owner has said that it is there.
func TestNothingWaitsIsNotSaidToAnOwnerThatIsGone(t *testing.T) {
	s := newPassScene(t)
	s.world.Leave("owner-1")
	suspendedAgent(s)
	s.pass()
	s.pass()
	if got := answerAt(t, s.world, answerOfA); got.State == native.AnswerStateNone {
		t.Errorf("the owner reads %+v while it is said to be gone", got)
	}
	s.world.CompleteMarks("owner-1")
	s.pass()
	s.hears("a session for which nothing waits, once its owner is back", native.AnswerStateNone)
	s.world.Leave("owner-1")
	s.pass()
	s.hears("a session whose owner is said to be gone after nothing waited", native.AnswerStateNone)
	s.stores("reviewer", "m1")
	s.pass()
	s.hears("a session of an owner that is said to be gone, and mail came", native.AnswerStateWaits)
}

// Nobody ends the answer to a lost mark if its owner is gone too. It stays as long as mail can come for its session or
// somebody can ask for its chain.
func TestAnAnswerIsKeptWhileItsSessionHasAReference(t *testing.T) {
	releases := func(s *passScene) {
		by := agent("ses_a")
		if got := s.engine.Claim(t.Context(), agent("ses_b"), native.RoleClaimRequest{
			Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeHard,
		}); got.Result != native.RoleClaimResultHeld {
			s.Fatalf("the hard claim takes the role from %s: %+v", by.Session, got)
		}
	}
	later := func(s *passScene) { put(s.T, &s.world.Links, answerOfA, `{"id":"`+standing.ID+`","state":"later"}`) }
	for _, row := range []struct {
		what  string
		rests func(s *passScene)
		stays bool
	}{
		{"nothing", func(s *passScene) { s.world.LoseMarks(); releases(s) }, false},
		{"its role", func(s *passScene) { s.world.LoseMarks() }, true},
		{"the key of its role", func(s *passScene) { s.world.LoseMarks(); s.world.Leases.Lose() }, true},
		{"a link to its session", func(s *passScene) { s.world.LoseMarks(); releases(s); link(t, s, "ses_b", "ses_a", "person-1") }, true},
		{"a link from its session", func(s *passScene) { s.world.LoseMarks(); releases(s); link(t, s, "ses_a", "ses_c", "person-1") }, true},
		{"its mark", releases, true},
		{"a mark that nobody can read", func(s *passScene) { releases(s); s.world.Mark(markOfA, rolelease.Mark{}) }, true},
		{"nothing, in the form of a later release", func(s *passScene) { s.world.LoseMarks(); releases(s); later(s) }, false},
		{"its role, in the form of a later release", func(s *passScene) { s.world.LoseMarks(); later(s) }, true},
		{"a mark that nobody can read, in the form of a later release", func(s *passScene) {
			releases(s)
			s.world.Mark(markOfA, rolelease.Mark{})
			later(s)
		}, true},
		{"a mark whose owner has not completed its marks", func(s *passScene) { releases(s); s.world.LoseMarks("owner-1") }, true},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.quiet()
			row.rests(s)
			s.world.Pass(time.Hour)
			_ = s.engine.Pass(t.Context())
			if stands := record(t, &s.world.Links, answerOfA).Found; stands != row.stays {
				t.Errorf("after the clean-up its answer stands: %v, want %v", stands, row.stays)
			}
		})
	}

	for _, row := range []struct {
		what, key string
		stays     bool
	}{
		{"a link of others that nobody can decode", "link.ses_x.ses_y", false},
		{"a link to its session that nobody can decode", "link.ses_x.ses_a", true},
	} {
		s := newPassScene(t)
		s.quiet()
		s.world.LoseMarks()
		releases(s)
		put(t, &s.world.Links, row.key, "{")
		s.world.Pass(time.Hour)
		_ = s.engine.Pass(t.Context())
		if stands := record(t, &s.world.Links, answerOfA).Found; stands != row.stays {
			t.Errorf("beside %s its answer stands after the clean-up: %v, want %v", row.what, stands, row.stays)
		}
	}

	for _, silent := range []string{"Held.All", "Links.Keys " + rolelease.SuspendedKeys, "Links.Keys " + rolelease.Links} {
		s := newPassScene(t)
		s.quiet()
		s.world.LoseMarks()
		releases(s)
		s.world.Pass(time.Hour)
		if err := s.on(storetest.Around(s.world.Stores(), refuses(silent))).Pass(t.Context()); err == nil || !record(t, &s.world.Links, answerOfA).Found {
			t.Errorf("a clean-up that gets no answer from %s (%v) deletes what it cannot judge", silent, err)
		}
	}

	s := newPassScene(t)
	s.quiet()
	s.world.LoseMarks()
	releases(s)
	s.world.Pass(time.Hour)
	reads := 0
	_ = s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		err := do()
		if call.Name == "Held.All" {
			if reads++; reads == 2 {
				put(t, &s.world.Links, answerOfA, string(record(t, &s.world.Links, answerOfA).Value))
			}
		}
		return err
	})).Pass(t.Context())
	if reads < 2 || !record(t, &s.world.Links, answerOfA).Found {
		t.Errorf("an answer that was written again after %d reads of the leases is deleted", reads)
	}
}

// From "nothing waits" on, a loss of the leases must leave each role with its session.
func TestNothingWaitsIsSaidOnlyOverTheKeysOfTheRoles(t *testing.T) {
	s := newPassScene(t)
	s.claims("tester", "ses_a", native.RoleClaimModeSoft)
	suspendedAgent(s)
	var mu sync.Mutex
	var written []string
	err := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Writes() {
			mu.Lock()
			defer mu.Unlock()
			written = append(written, call.Name+" "+call.Key)
		}
		return do()
	})).Pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n := len(written); n != 5 || written[0] != "Links.Write "+answerOfA || written[1] != "Links.Write "+rolelease.AnsweredKey || written[n-1] != "Links.Write "+answerOfA {
		t.Errorf("a pass writes %q, want an answer to no mark, the note of it, the two keys and then the answer", written)
	}
	s = newPassScene(t)
	suspendedAgent(s)
	if err := s.on(storetest.Around(s.world.Stores(), refuses("Links.Write suspended.ACME.reviewer"))).Pass(t.Context()); err == nil {
		t.Error("a pass that writes no key is whole")
	}
	s.hears("a role without its key", "")
}

// The first send is cut before its outcome. The pass ends the message after the second one has read that there is
// no outcome, and before it stores.
func TestAMessageThatIsStoredAgainAfterItsEndDoesNotWaitUntold(t *testing.T) {
	for what, row := range map[string]struct {
		refused, heard     string
		left               int
		result, afterwards string
	}{
		"the send takes it back":                {"", native.AnswerStateNone, 0, rolelease.SendEnded, native.AnswerStateNone},
		"the service stops before it does that": {"Mail.End", native.AnswerStateNone, 1, rolelease.SendUnavailable, native.AnswerStateWaits},
	} {
		t.Run(what, func(t *testing.T) {
			s := newPassScene(t)
			suspendedAgent(s)
			s.sendsThrough(s.on(storetest.Around(s.world.Stores(), refuses("Outcomes.Write"))), "m1", rolelease.SendUnavailable)
			s.world.Pass(72 * time.Hour)
			ended := false
			s.sendsThrough(s.on(storetest.Around(s.world.Stores(), func(ctx context.Context, call storetest.Call, do func() error) error {
				if call.Name == "Mail.Put" && !ended {
					ended = true
					s.pass()
					s.pass()
					s.hears("a message that ended", native.AnswerStateNone)
				}
				return refuses(row.refused)(ctx, call, do)
			})), "m1", row.result)
			if left := s.waiting("reviewer"); left != row.left {
				t.Errorf("%d copies wait, want %d", left, row.left)
			}
			s.hears("after the send", row.heard)
			s.pass()
			s.hears("after the next pass", row.afterwards)
		})
	}
}

func TestNothingWaitsIsNotSaidInABucketThatWasMadeAgain(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	lost := false
	s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		err := do()
		if call.Name+" "+call.Key == "Links.Write suspended.ACME.reviewer" && !lost {
			lost = true
			s.world.Links.Lose()
		}
		return err
	})).Pass(t.Context())
	if !lost {
		t.Fatal("the pass writes no key")
	}
	s.hears("a role whose key was lost in the pass", "")
	put(t, &s.world.Links, "wake-key", strings.Repeat("k", 32))
	s.pass()
	s.hears("the next pass", native.AnswerStateNone)
	if !record(t, &s.world.Links, "suspended.ACME.reviewer").Found {
		t.Error("the owner hears that nothing waits, and the role has no key")
	}
}

func TestAPassLooksAtARoleThatWasClaimedAfterTheMarksWereLost(t *testing.T) {
	s := newPassScene(t)
	s.quiet()
	s.world.LoseMarks("owner-1")
	s.stores("tester", "m1")
	s.world.Seen("ses_a", "p")
	cut := s.on(storetest.Around(s.world.Stores(), refuses("Links.Read "+answerOfA)))
	if got := s.claimsOn(cut, agent("ses_a"), "tester", native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable {
		t.Fatalf("a claim that cannot know what the owner heard = %+v", got)
	}
	s.hears("a claim that could not say so", native.AnswerStateNone)
	s.pass()
	s.hears("the pass after it", native.AnswerStateWaits)
}

func TestAPassThatTellsNoOwnerIsNotWhole(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	s.pass()
	s.marks("ses_a")
	s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: randomID("mark-2"), SetAt: s.world.Now()})
	unread := func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Marks.Read" {
			return context.DeadlineExceeded
		}
		return do()
	}
	if err := s.on(storetest.Around(s.world.Stores(), unread)).Pass(t.Context()); err == nil {
		t.Error("the pass counts as whole, and the owner of the second mark hears nothing")
	}
}

func TestAPassAnswersTheMarksThatItKnowsWithoutTheListOfTheAnswers(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	if err := s.on(storetest.Around(s.world.Stores(), refuses("Links.Keys "+rolelease.AnswerKeys))).Pass(t.Context()); err == nil {
		t.Error("a pass that cannot list the answers is whole")
	}
	s.hears("a mark that the pass knows", native.AnswerStateNone)
}

func TestAMessageChangesTheAnswerWithNoPass(t *testing.T) {
	s := newPassScene(t)
	s.quiet()
	s.world.Private("ACME", rolelease.No)
	s.world.Pass(time.Minute)
	s.send("m1")
	s.hears("a message", native.AnswerStateWaits)
	if got := answerAt(t, s.world, answerOfA); !got.Since.Equal(s.world.Now()) {
		t.Errorf("mail waits since %v, want %v", got.Since, s.world.Now())
	}
	if names := string(record(t, &s.world.Links, answerOfA).Value); strings.Contains(names, "reviewer") || strings.Contains(names, "ACME") {
		t.Errorf("the answer names a role or a project: %s", names)
	}
}

func TestAClaimUnderAMarkKeepsWhatItsOwnerWasTold(t *testing.T) {
	s := newPassScene(t)
	s.quiet()
	s.claims("tester", "ses_a", native.RoleClaimModeSoft)
	s.hears("a second role without mail", native.AnswerStateNone)
	if !record(t, &s.world.Links, "suspended.ACME.tester").Found {
		t.Error("the second role has no key, and its owner was told that nothing waits")
	}
	s.stores("author", "m1")
	s.claims("author", "ses_a", native.RoleClaimModeSoft)
	s.hears("a third role with mail", native.AnswerStateWaits)
}

// The time of the claim is over at one of its reads of the mark after it has written the lease.
func TestAClaimIsNotHeldWithoutTheKeyThatAMarkMayWant(t *testing.T) {
	for _, last := range []int{1, 2} {
		s := newPassScene(t)
		s.quiet()
		written, reads := false, 0
		late := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
			if written && call.Name == "Marks.Read" {
				reads++
			}
			if reads >= last {
				return context.DeadlineExceeded
			}
			written = written || call.Name == "Leases.Write"
			return do()
		}))
		ask := native.RoleClaimRequest{Role: "tester", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft}
		if got := late.Claim(t.Context(), agent("ses_a"), ask); got.Result != native.RoleClaimResultUnavailable {
			t.Errorf("over at read %d: the claim without a key hears %+v", last, got)
		}
		s.claims("tester", "ses_a", native.RoleClaimModeSoft)
		if !record(t, &s.world.Links, "suspended.ACME.tester").Found {
			t.Errorf("over at read %d: the repeat is held, and the role has no key", last)
		}
	}
}

// A pass has looked for mail and is about to write that nothing waits, when a call finds what the pass did not see. The
// call cannot read the mark any more, from its first, second or third read on.
func TestADoubtBesideAPassStopsItsAnswer(t *testing.T) {
	noMark, err := native.EncodeAnswer(native.Answer{ID: rolelease.NoMark, State: native.AnswerStateWaits, Since: start})
	if err != nil {
		t.Fatal(err)
	}
	claims := func(want string) func(s *passScene, e *roleservice.Engine) {
		return func(s *passScene, e *roleservice.Engine) {
			if got := s.claimsOn(e, agent("ses_a"), "tester", native.RoleClaimModeSoft); got.Result != want {
				s.Errorf("the claim hears %+v, want %s", got, want)
			}
		}
	}
	sends := func(s *passScene, e *roleservice.Engine) { s.sendsThrough(e, "m1", rolelease.SendStored) }
	for _, row := range []struct {
		what  string
		calls func(s *passScene, e *roleservice.Engine)
		last  int
		want  string
	}{
		{"a claim of one more role", claims(native.RoleClaimResultHeld), 1, ""},
		{"a claim of one more role", claims(native.RoleClaimResultUnavailable), 2, ""},
		{"a claim that has written the key", claims(native.RoleClaimResultHeld), 3, native.AnswerStateNone},
		{"a send", sends, 1, native.AnswerStateWaits},
		{"a send", sends, 2, native.AnswerStateWaits},
		{"a send", sends, 3, native.AnswerStateWaits},
	} {
		for _, stands := range []string{"", string(noMark)} {
			t.Run(fmt.Sprintf("%s without read %d, and %q stands", row.what, row.last, stands), func(t *testing.T) {
				s := newPassScene(t)
				suspendedAgent(s)
				if stands != "" {
					put(t, &s.world.Links, answerOfA, stands)
				}
				reads := 0
				call := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
					if call.Name == "Marks.Read" {
						if reads++; reads >= row.last {
							return rolemailbox.ErrTryAgain
						}
					}
					return do()
				}))
				pass := s.on(storetest.Around(s.world.Stores(), during("Mail.Subjects "+acme("reviewer").Mailbox(), func() { row.calls(s, call) })))
				if err := pass.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				if reads < row.last {
					t.Fatalf("the call reads the mark %d times", reads)
				}
				s.hears("after the pass", row.want)
			})
		}
	}
}

// A pass has looked for mail, when the session claims one more role in which a message waits. Its mailbox does not answer
// that claim, which hears "held" all the same: the claim needs no mail. So it has to stop the pass.
func TestAClaimThatCannotLookForMailStopsThePassBesideIt(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	box := rolemailbox.Name(acme("tester").Mailbox())
	s.stores("tester", "m1")
	pass := s.on(storetest.Around(s.world.Stores(), during("Mail.Subjects "+acme("reviewer").Mailbox(), func() {
		s.world.Mail.StopLeader(true, box)
		s.claims("tester", "ses_a", native.RoleClaimModeSoft)
		s.world.Mail.StopLeader(false, box)
	})))
	if err := pass.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := answerAt(t, s.world, answerOfA); got.State == native.AnswerStateNone {
		t.Errorf("the owner reads %+v beside a message at the claimed role", got)
	}
	s.pass()
	s.hears("the next pass", native.AnswerStateWaits)
}

// The store of marks is away from the claim on, so no pass learns the session's marks.
func TestARoleOfAnotherOwnerEndsTheAnswerWithoutTheMarks(t *testing.T) {
	for what, unread := range map[string]string{"alone": "", "beside a key that cannot be read": rolelease.SuspendedKey(acme("tester"))} {
		t.Run(what, func(t *testing.T) {
			s := newPassScene(t)
			s.quiet()
			s.claimsUnder("owner-2", "tester")
			if unread != "" {
				put(t, &s.world.Links, unread, "the key of an earlier mark")
			}
			var asked atomic.Int32
			away := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
				if call.Name == "Marks.Read" {
					asked.Add(1)
				}
				if strings.HasPrefix(call.Name, "Marks.") || call.Name == "Links.Read" && call.Key == unread {
					return rolemailbox.ErrTryAgain
				}
				return do()
			}))
			if err := away.Pass(t.Context()); err == nil {
				t.Error("a pass without the marks is whole")
			}
			s.hears("a pass without the marks", native.AnswerStateWaits)
			if n := asked.Load(); n != 1 {
				t.Errorf("a pass that has no list of the marks reads one %d times, want once, for the key of ACME.reviewer", n)
			}
		})
	}
}

func during(name string, once func()) storetest.Hook {
	once = sync.OnceFunc(once)
	return func(_ context.Context, call storetest.Call, do func() error) error {
		err := do()
		if call.Name == name || call.Name+" "+call.Key == name {
			once()
		}
		return err
	}
}

func TestWhatComesWhileAPassAnswersIsNotCovered(t *testing.T) {
	mailbox := acme("reviewer").Mailbox()
	for what, row := range map[string]struct {
		stops  string
		meets  func(s *passScene)
		id     string
		answer string
	}{
		"a message that is stored after the pass looked for mail": {"Mail.Subjects " + mailbox, func(s *passScene) { s.send("m1") }, standing.ID, "waits"},
		"a role with mail that is claimed after the pass read the marks": {"Marks.All", func(s *passScene) {
			s.stores("tester", "m1")
			s.claims("tester", "ses_a", native.RoleClaimModeSoft)
		}, standing.ID, "waits"},
		"a role with mail that is claimed after the pass read the leases": {"Held.All", func(s *passScene) {
			s.stores("tester", "m1")
			s.claims("tester", "ses_a", native.RoleClaimModeSoft)
		}, standing.ID, "waits"},
		"the answer to a later mark": {"Held.All", func(s *passScene) {
			s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: randomID("mark-2"), SetAt: s.world.Now()})
			s.stores("reviewer", "m1")
			s.pass()
			if err := s.world.Mail.End(s.Context(), mailbox+"."+rolelease.CopyID(storedSender, "m1", acme("reviewer")), 1); err != nil {
				s.Fatal(err)
			}
		}, randomID("mark-2"), "waits"},
		"a role that is claimed before a later mark": {"Held.All", func(s *passScene) {
			s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.No, EndedAt: s.world.Now()})
			s.claims("tester", "ses_a", native.RoleClaimModeSoft)
			s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: randomID("mark-2"), SetAt: s.world.Now()})
		}, strings.Repeat("0", 32), "waits"},
	} {
		t.Run(what, func(t *testing.T) {
			s := newPassScene(t)
			suspendedAgent(s)
			stopped := s.on(storetest.Around(s.world.Stores(), during(row.stops, func() { row.meets(s) })))
			if err := stopped.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := answerAt(t, s.world, answerOfA); got.ID != row.id || got.State != row.answer {
				t.Errorf("the answer is %+v, want %q for %s", got, row.answer, row.id)
			}
		})
	}
}

// One mailbox of the session gives no answer. That is a doubt, so nobody hears that nothing waits, and it hides no
// reason to wake the agent.
func TestASilentMailboxHidesNoReasonToWake(t *testing.T) {
	service, silent := roleservice.Group{Side: roleservice.SideService}, rolemailbox.Name(acme("stopped").Mailbox())
	for what, row := range map[string]struct {
		happens func(s *passScene)
		want    string
	}{
		"nothing happens":            {func(*passScene) {}, native.AnswerStateNone},
		"mail comes to another role": {func(s *passScene) { s.stores("reviewer", "m1") }, native.AnswerStateWaits},
		"a group leaves the service": {func(s *passScene) {
			s.world.Serve(roleservice.Groups{Small: service, Rest: roleservice.Group{Side: roleservice.SideMoving}})
		}, native.AnswerStateWaits},
		"the mail was restored": {func(s *passScene) {
			restored := roleservice.Group{Side: roleservice.SideService, RestoredAt: standing.SetAt.Add(time.Second)}
			s.world.Serve(roleservice.Groups{Small: restored, Rest: restored})
		}, native.AnswerStateWaits},
	} {
		t.Run(what, func(t *testing.T) {
			s := newPassScene(t)
			s.claims("stopped", "ses_a", native.RoleClaimModeSoft)
			s.quiet()
			s.world.Mail.StopLeader(true, silent)
			row.happens(s)
			s.world.Pass(time.Minute)
			if err := s.engine.Pass(t.Context()); err == nil {
				t.Error("a pass that cannot look into a mailbox is whole")
			}
			s.hears(what, row.want)
		})
	}
	s := newPassScene(t)
	s.claims("stopped", "ses_a", native.RoleClaimModeSoft)
	suspendedAgent(s)
	s.world.Mail.StopLeader(true, silent)
	if err := s.engine.Pass(t.Context()); err == nil {
		t.Error("a pass that cannot look into a mailbox is whole")
	}
	s.hears("a mark without an answer", "")
}

// The session claims a role that has mail and is suspended, all just before a pass reads the marks. So the pass has to
// read the leases after them: an older copy of the leases lacks the role, and its owner would hear that nothing waits.
func TestAPassReadsTheMarksBeforeTheLeases(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.No, EndedAt: s.world.Now()})
	comes := sync.OnceFunc(func() {
		s.stores("tester", "m1")
		s.claims("tester", "ses_a", native.RoleClaimModeSoft)
		s.world.Mark(markOfA, standing)
	})
	before := func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Marks.All" {
			comes()
		}
		return do()
	}
	if err := s.on(storetest.Around(s.world.Stores(), before)).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.hears("a role with mail that was claimed just before the marks were read", native.AnswerStateWaits)
}

// The owner suspends the session after the send has read who holds the role, and hears of the message all
// the same.
func TestASendJudgesTheMarkAfterItsStore(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.engine = s.on(storetest.Around(s.world.Stores(), during("Presence.Read", func() {
		s.marks("ses_a")
		if err := s.on(s.world.Stores()).Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		s.hears("the mark before the message", native.AnswerStateNone)
	})))
	if answer, err := s.engine.Send(t.Context(), sender, roleservice.SendRequest{
		Role: "reviewer", Project: "ACME", ID: "m1", Origin: "envoy.roles.v1.send.session.ses_sender.x", Mode: rolelease.ModeOrdinary,
		Envelope: envelopeOf(t, func(item *contracts.Envelope) { item.DedupeKey = "m1" }),
	}); err != nil || answer.EventID == "" {
		t.Fatalf("Send = %+v (%v)", answer, err)
	}
	s.hears("the message after the mark", native.AnswerStateWaits)
}

func TestTheSignalOfTheRolesThatAreHeldBack(t *testing.T) {
	s := newPassScene(t)
	s.registry = metrics.New()
	s.signals = roleservice.NewSignals(s.registry, "owner-1", "owner-2")
	s.engine = s.on(s.world.Stores())
	suspendedAgent(s)
	s.claims("tester", "ses_b", native.RoleClaimModeSoft)
	s.world.LoseMarks("owner-1")
	s.pass()
	s.wants(heldBackSeries+`{owner="owner-1"}`, 2)
	s.wants(heldBackSeries+`{owner="owner-2"}`, 0)
	s.world.Mark(markOfA, standing)
	s.pass()
	s.wants(heldBackSeries+`{owner="owner-1"}`, 1)
	s.world.LoseMarks("owner-1")
	s.pass()
	s.wants(heldBackSeries+`{owner="owner-1"}`, 2)
	s.world.Leases.Lose()
	s.pass()
	s.wants(heldBackSeries+`{owner="owner-1"}`, 1)
	s.wants(heldBackSeries+`{owner="owner-2"}`, 0)
	s.world.LoseMarks()
	s.pass()
	s.wants(heldBackSeries+`{owner="owner-1"}`, 0)
}

// The last message of a role ends while its holder runs, and the first push is lost.
func TestAHolderIsToldOfAGapWithNoMailBehindIt(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.stores("reviewer", "m1")
	s.world.Pass(72 * time.Hour)
	var pushes []int
	for range 7 {
		s.world.Seen("ses_a", "p")
		before := len(s.world.Pushes())
		s.pass()
		pushes = append(pushes, len(s.world.Pushes())-before)
		s.world.Pass(time.Minute)
	}
	if want := []int{1, 1, 1, 1, 1, 0, 0}; !slices.Equal(pushes, want) {
		t.Errorf("the passes push %v times, want %v", pushes, want)
	}
}

// The mark of an owner that is gone is lost with its store. An operator writes that the owner's marks are
// complete, so nobody ends the mark.
func TestARoleIsFreeOneLiveWindowAfterItsMarkIsGone(t *testing.T) {
	for what, c := range map[string]struct {
		prepare func(s *passScene)
		inside  string
	}{
		"a role with a lease": {func(s *passScene) { suspendedAgent(s); s.pass() }, "unavailable"},
		"a role with its key": {suspendedByKey, "refused"},
	} {
		t.Run(what, func(t *testing.T) {
			s := newPassScene(t)
			c.prepare(s)
			claim := func() string {
				s.world.Seen("ses_b", "p")
				return s.engine.Claim(t.Context(), agent("ses_b"), native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft}).Result
			}
			s.world.LoseMarks("owner-1")
			s.world.Pass(time.Hour)
			if got := claim(); got != "unavailable" {
				t.Errorf("before the owner is complete, a soft claim = %s", got)
			}
			s.world.LoseMarks()
			if got := claim(); got != c.inside {
				t.Errorf("before a pass has seen it, a soft claim = %s", got)
			}
			s.pass()
			s.world.Pass(299 * time.Second)
			s.pass()
			if got := claim(); got != c.inside {
				t.Errorf("299 s after the pass, a soft claim = %s", got)
			}
			s.world.Pass(time.Second)
			s.pass()
			if keyStands(t, s.world) {
				t.Error("the key stands one live window after the pass")
			}
			if got := claim(); got != "held" {
				t.Errorf("300 s after the pass, a soft claim = %s", got)
			}
		})
	}
}
