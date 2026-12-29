package roleservice_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func chainOf(session string) native.RoleChainRequest {
	return native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: session}
}

func (s *passScene) chain(ask native.RoleChainRequest) native.RoleChainAnswer {
	s.Helper()
	answer := s.engine.Chain(s.Context(), ask)
	if _, err := native.EncodeRoleChainAnswer(answer, ask); err != nil {
		s.Fatalf("the answer %+v: %v", answer, err)
	}
	return answer
}

func TestTheChainNamesEverySessionThatWasReplaced(t *testing.T) {
	s := newPassScene(t)
	for _, pair := range [][3]string{{"ses_d", "ses_c", "person-1"}, {"ses_c", "ses_b", "person-1"}, {"ses_c", "ses_a", "person-1"}, {"ses_a", "ses_other", "person-2"}} {
		link(t, s, pair[0], pair[1], pair[2])
	}
	s.world.Seen("ses_a", "p1")
	s.world.Pass(2 * time.Hour)
	s.world.Seen("ses_b", "p1")
	s.world.Pass(10 * time.Minute)
	s.world.Seen("ses_a", "p2")
	want := []native.RoleChainRow{
		{Successor: "ses_d", Predecessor: "ses_c", State: "gone"},
		{Successor: "ses_c", Predecessor: "ses_a", State: "live"},
		{Successor: "ses_c", Predecessor: "ses_b", State: "unresponsive"},
	}
	if got := s.chain(chainOf("ses_d")); got.Outcome != native.RoleChainOutcomePage || got.Continuation != "" || !reflect.DeepEqual(got.Rows, want) {
		t.Errorf("the chain of ses_d = %+v, want %+v", got, want)
	}
	if got := s.chain(chainOf("ses_other")); got.Outcome != native.RoleChainOutcomePage || len(got.Rows) != 0 {
		t.Errorf("the chain of a session that replaced nobody = %+v", got)
	}
}

func TestAChainThatNobodyKnowsWholeIsUnavailable(t *testing.T) {
	for _, row := range []struct {
		what    string
		prepare func(s *passScene)
	}{
		{"a link cannot be decoded", func(s *passScene) { put(s.T, &s.world.Links, "link.ses_b.ses_a", "{}") }},
		{"the links cannot be listed", func(s *passScene) { s.engine = s.on(storetest.Around(s.world.Stores(), refuses("Links.Keys"))) }},
		{"the presences cannot be read", func(s *passScene) { s.engine = s.on(storetest.Around(s.world.Stores(), refuses("Presence.Known"))) }},
		{"the presences were lost", func(s *passScene) { s.world.LosePresence() }},
		{"the read service is away", func(s *passScene) { s.world.ReadServiceAway(true) }},
		{"the listeners are away", func(s *passScene) { s.world.WriterAway(true) }},
		{"the suspend marks cannot be read", func(s *passScene) { s.engine = s.on(storetest.Around(s.world.Stores(), refuses("Marks.All"))) }},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			link(t, s, "ses_c", "ses_b", "person-1")
			link(t, s, "ses_b", "ses_a", "person-1")
			row.prepare(s)
			if got := s.chain(chainOf("ses_c")); got.Outcome != native.RoleChainOutcomeUnavailable {
				t.Errorf("the chain = %+v, want unavailable", got)
			}
		})
	}
}

func TestTheChainFollowsTheSuspendMarkOfAReplacedSession(t *testing.T) {
	ended := func(ago time.Duration) rolelease.Mark {
		return rolelease.Mark{Stands: rolelease.No, EndedAt: start.Add(-ago)}
	}
	for _, row := range []struct {
		what   string
		silent time.Duration
		mark   rolelease.Mark
		want   string
	}{
		{"a silent one whose mark stands", 2 * time.Hour, standing, native.RoleChainStateUnresponsive},
		{"a live one whose mark stands", time.Minute, standing, native.RoleChainStateLive},
		{"a silent one whose mark nobody can read", 2 * time.Hour, rolelease.Mark{Spoiled: true}, ""},
		{"a live one whose mark nobody can read", time.Minute, rolelease.Mark{Spoiled: true}, native.RoleChainStateLive},
		{"a silent one whose mark ended a minute ago", 2 * time.Hour, ended(time.Minute), ""},
		{"a silent one whose mark ended an hour ago", 2 * time.Hour, ended(time.Hour), native.RoleChainStateGone},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.world.Pass(start.Sub(s.world.Now()) - row.silent)
			link(t, s, "ses_b", "ses_a", "person-1")
			s.world.Seen("ses_a", "p")
			s.world.Pass(row.silent)
			s.world.Mark(rolelease.MarkName{Owner: "owner-2", Session: "ses_a"}, row.mark)
			s.world.Mark(rolelease.MarkName{Owner: "owner-2", Session: "ses_b"}, standing)
			want := native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage, Rows: []native.RoleChainRow{{Successor: "ses_b", Predecessor: "ses_a", State: row.want}}}
			got := s.chain(chainOf("ses_b"))
			if row.want == "" {
				want = native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: got.RetryAfterMs}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the chain = %+v, want %+v", got, want)
			}
		})
	}
}

func TestTheChainAfterALossOfTheSuspendMarks(t *testing.T) {
	const gone, unresponsive = native.RoleChainStateGone, native.RoleChainStateUnresponsive
	const noMarkAnswer = `{"id":"` + rolelease.NoMark + `","state":"waits","since":"2026-12-27T12:00:00Z"}`
	other := rolelease.MarkName{Owner: "owner-2", Session: "ses_a"}
	ended := func(s *passScene) rolelease.Mark {
		return rolelease.Mark{Stands: rolelease.No, ID: strings.Repeat("b", 32), EndedAt: s.world.Now().Add(-time.Hour)}
	}
	for _, row := range []struct {
		what  string
		marks func(s *passScene)
		want  string
	}{
		{"its owner has not completed its marks", func(s *passScene) { s.world.LoseMarks("owner-1") }, ""},
		{"its owner has not, and passes ran since", func(s *passScene) { s.world.LoseMarks("owner-1"); s.pass(); s.pass() }, ""},
		{"its owner has not, and the leases are lost too", func(s *passScene) { s.world.LoseMarks("owner-1"); s.world.Leases.Lose(); s.pass() }, ""},
		{"only another owner has not", func(s *passScene) { s.world.LoseMarks("owner-2") }, gone},
		{"its owner has not, and it runs", func(s *passScene) { s.world.LoseMarks("owner-1"); s.world.Seen("ses_a", "p") }, native.RoleChainStateLive},
		{"its owner has not, and a mark of another one has ended", func(s *passScene) { s.world.LoseMarks("owner-1"); s.world.Mark(other, ended(s)) }, ""},
		{"its owner has not, and a mark of another one stands", func(s *passScene) { s.world.LoseMarks("owner-1"); s.world.Mark(other, standing) }, unresponsive},
		{"its owner has not, but has written this mark", func(s *passScene) { s.world.LoseMarks("owner-1"); s.world.Mark(markOfA, standing) }, unresponsive},
		{"its owner has not, but has ended this mark", func(s *passScene) { s.world.LoseMarks("owner-1"); s.world.Mark(markOfA, endOfA(s)) }, gone},
		{"its owner has not, but has ended this mark, whose answer is of a later release", func(s *passScene) {
			s.world.LoseMarks("owner-1")
			s.world.Mark(markOfA, endOfA(s))
			put(s.T, &s.world.Links, answerOfA, `{"id":"`+standing.ID+`","state":"later"}`)
		}, gone},
		{"its owner has not, but has ended another mark", func(s *passScene) { s.world.LoseMarks("owner-1"); s.world.Mark(markOfA, ended(s)) }, ""},
		{"its owner has not, and only the answer to no mark is there", func(s *passScene) {
			s.world.LoseMarks("owner-1")
			put(s.T, &s.world.Links, answerOfA, noMarkAnswer)
		}, ""},
		{"its owner has not, but has ended a mark, and only the answer to no mark is there", func(s *passScene) {
			s.world.LoseMarks("owner-1")
			put(s.T, &s.world.Links, answerOfA, noMarkAnswer)
			s.world.Mark(markOfA, ended(s))
		}, gone},
		{"its owner has, with this mark", func(s *passScene) {
			s.world.LoseMarks("owner-1")
			s.world.Mark(markOfA, standing)
			s.world.CompleteMarks("owner-1")
		}, unresponsive},
		{"its owner has, without this mark", func(s *passScene) { s.world.LoseMarks("owner-1"); s.world.CompleteMarks("owner-1") }, gone},
		{"its owner has, without this mark, and another one has not", func(s *passScene) {
			s.world.LoseMarks("owner-1", "owner-2")
			s.world.CompleteMarks("owner-1")
			s.pass()
			if !record(s.T, &s.world.Links, answerOfA).Found {
				s.Error("the answer to a lost mark is gone after a pass")
			}
		}, gone},
		{"its owner has not, and nobody can list the answers", func(s *passScene) {
			s.world.LoseMarks("owner-1")
			s.engine = s.on(storetest.Around(s.world.Stores(), refuses("Links.Keys roles.>")))
		}, ""},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.quiet()
			link(t, s, "ses_b", "ses_a", "person-1")
			row.marks(s)
			got := s.chain(chainOf("ses_b"))
			want := native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage, Rows: []native.RoleChainRow{{Successor: "ses_b", Predecessor: "ses_a", State: row.want}}}
			if row.want == "" {
				want = native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: got.RetryAfterMs}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the chain = %+v, want %+v", got, want)
			}
		})
	}
}

// The store of the links holds no answer for the replaced session. That says that no mark stood for it only if a pass
// has noted in this very store, and since its last restore, that each mark had its answer.
func TestTheChainWithoutAnAnswerAfterALossOfTheSuspendMarks(t *testing.T) {
	const gone = native.RoleChainStateGone
	restored := func(s *passScene) {
		group := roleservice.Group{Side: roleservice.SideService}
		s.world.Serve(roleservice.Groups{Small: group, Rest: roleservice.Group{Side: roleservice.SideListener, RestoredAt: s.world.Now()}})
	}
	refused := func(what string) func(s *passScene) {
		return func(s *passScene) { s.pass(); s.engine = s.on(storetest.Around(s.world.Stores(), refuses(what))) }
	}
	noted := func(text string) func(s *passScene) {
		return func(s *passScene) { s.pass(); put(s.T, &s.world.Links, rolelease.AnsweredKey, text) }
	}
	for _, row := range []struct {
		what       string
		before     func(s *passScene)
		incomplete []string
		want       string
	}{
		{"after a whole pass", func(s *passScene) { s.pass() }, []string{"owner-1"}, gone},
		{"before the first pass", func(*passScene) {}, []string{"owner-1"}, ""},
		{"before the first pass, and each owner has completed its marks", func(*passScene) {}, nil, gone},
		{"in a store that was made after the pass", func(s *passScene) { s.pass(); s.world.Links.Lose() }, []string{"owner-1"}, ""},
		{"after a restore that no pass has seen", func(s *passScene) { s.pass(); restored(s) }, []string{"owner-1"}, ""},
		{"after a pass that saw the restore", func(s *passScene) { s.pass(); restored(s); s.pass() }, []string{"owner-1"}, gone},
		{"while a record of a group is missing", func(s *passScene) {
			s.pass()
			s.world.Serve(roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}})
		}, []string{"owner-1"}, ""},
		{"while nobody can read the records of the groups", refused("Groups.Read"), []string{"owner-1"}, ""},
		{"while nobody can read the note", refused("Links.Read answered"), []string{"owner-1"}, ""},
		{"while nobody knows which store it is", refused("Links.Identity"), []string{"owner-1"}, ""},
		{"with a note of a later release", noted(`{"v":2,"store":"store-0","restored_at":null}`), []string{"owner-1"}, ""},
		{"with a note of another store", noted(`{"v":1,"store":"store-1","restored_at":null}`), []string{"owner-1"}, ""},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			row.before(s)
			link(t, s, "ses_b", "ses_a", "person-1")
			s.world.LoseMarks(row.incomplete...)
			got := s.chain(chainOf("ses_b"))
			if row.want == "" && got.Outcome != native.RoleChainOutcomeUnavailable || row.want != "" && (got.Outcome != native.RoleChainOutcomePage || got.Rows[0].State != row.want) {
				t.Errorf("the chain = %+v, want %q", got, row.want)
			}
		})
	}
}

// The links are lost, a session takes the role of the one that sleeps, and the marks are lost, all before a pass.
func TestTheChainAfterALossOfTheLinksAndOfTheSuspendMarks(t *testing.T) {
	s := newPassScene(t)
	s.quiet()
	s.world.Links.Lose()
	s.world.Seen("ses_b", "p")
	by := agent("ses_b")
	by.Context = strings.Repeat("c", 64)
	answer := s.engine.Claim(t.Context(), by, native.RoleClaimRequest{
		Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeHard, PreviousSessionID: "ses_a",
	})
	if answer.Result != native.RoleClaimResultHeld {
		t.Fatalf("the hard claim = %+v", answer)
	}
	s.world.LoseMarks(markOfA.Owner)
	for _, when := range []string{"at once", "after a pass"} {
		if got := s.chain(chainOf("ses_b")); got.Outcome != native.RoleChainOutcomeUnavailable {
			t.Errorf("%s the chain = %+v, want unavailable", when, got)
		}
		s.pass()
	}
	s.world.Mark(markOfA, standing)
	s.world.CompleteMarks(markOfA.Owner)
	if got := s.chain(chainOf("ses_b")); got.Outcome != native.RoleChainOutcomePage || got.Rows[0].State != native.RoleChainStateUnresponsive {
		t.Errorf("once its owner has written the mark again, the chain = %+v, want unresponsive", got)
	}
}

func TestAPassNotesThatEachSuspendMarkHasItsAnswer(t *testing.T) {
	stands := func(s *passScene) string {
		got := record(s.T, &s.world.Links, rolelease.AnsweredKey)
		return string(got.Value)
	}
	const first = `{"v":1,"store":"store-0","restored_at":null}`
	for _, row := range []struct {
		what   string
		marks  func(s *passScene)
		hook   storetest.Hook
		want   string
		broken bool
	}{
		{"the marks are whole", func(*passScene) {}, nil, first, false},
		{"no mail can be read", func(*passScene) {}, refuses("Mail.Subjects"), first, true},
		{"no lease can be read", func(*passScene) {}, refuses("Held.All"), first, true},
		{"the key of a role cannot be written", func(*passScene) {}, refuses("Links.Write suspended.ACME.reviewer"), first, true},
		{"an answer cannot be written", func(*passScene) {}, refuses("Links.Write " + answerOfA), "", true},
		{"the marks cannot be read", func(*passScene) {}, refuses("Marks.All"), "", true},
		{"the store does not say which one it is", func(*passScene) {}, refuses("Links.Identity"), "", true},
		{"an owner has not completed its marks", func(s *passScene) { s.world.LoseMarks("owner-2") }, nil, "", false},
		{"one mark cannot be read", func(s *passScene) {
			s.world.Mark(rolelease.MarkName{Owner: "owner-2", Session: "ses_c"}, rolelease.Mark{Spoiled: true})
		}, nil, "", true},
		{"nobody can decode the answer to one mark", func(s *passScene) { put(s.T, &s.world.Links, answerOfA, "{}") }, nil, "", true},
		{"a later release wrote the answer to one mark", func(s *passScene) {
			put(s.T, &s.world.Links, answerOfA, `{"id":"`+standing.ID+`","state":"later"}`)
		}, nil, "", true},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.send("m1")
			suspendedAgent(s)
			row.marks(s)
			stores := s.world.Stores()
			if row.hook != nil {
				stores = storetest.Around(stores, row.hook)
			}
			if err := s.on(stores).Pass(t.Context()); (err != nil) != row.broken {
				t.Errorf("the pass = %v", err)
			}
			if got := stands(s); got != row.want {
				t.Errorf("the note is %q, want %q", got, row.want)
			}
		})
	}

	s := newPassScene(t)
	suspendedAgent(s)
	link(t, s, "ses_b", "ses_a", "person-1")
	refused := false
	err := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if refused || call.Name+" "+call.Key != "Links.Write "+answerOfA {
			return do()
		}
		refused = true
		put(t, &s.world.Links, answerOfA, "{}")
		err := do()
		_, _ = s.world.Links.Delete(t.Context(), answerOfA, record(t, &s.world.Links, answerOfA).Revision)
		return err
	})).Pass(t.Context())
	if got := stands(s); !refused || got != "" || err == nil {
		t.Errorf("after a refused write (%v) that leaves a mark without its answer the note is %q and the pass %v", refused, got, err)
	}
	if _, err := s.world.Links.Delete(t.Context(), answerOfA, record(t, &s.world.Links, answerOfA).Revision); err != nil {
		t.Fatal(err)
	}
	s.world.LoseMarks("owner-1")
	s.world.Pass(2 * time.Hour)
	if got := s.chain(chainOf("ses_b")); got.Outcome != native.RoleChainOutcomeUnavailable {
		t.Errorf("after a loss of the marks the chain of a session whose mark had no answer = %+v", got)
	}

	// The pass meets a value that it cannot decode, and stops before it replaces one that names no mark. Once the end of
	// a mark lets the key go, only a note could make the chain say that no mark ever stood.
	for value, ended := range map[string]string{
		"{}": strings.Repeat("b", 32),
		`{"id":"` + standing.ID + `","state":"later"}`: standing.ID,
	} {
		s = newPassScene(t)
		suspendedAgent(s)
		link(t, s, "ses_b", "ses_a", "person-1")
		put(t, &s.world.Links, answerOfA, value)
		if err := s.on(storetest.Around(s.world.Stores(), refuses("Links.Write "+answerOfA))).Pass(t.Context()); err == nil || stands(s) != "" {
			t.Errorf("a pass that meets the answer %s notes %q (%v)", value, stands(s), err)
		}
		s.world.LoseMarks("owner-1")
		s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.No, ID: ended, EndedAt: s.world.Now()})
		_ = s.engine.Pass(t.Context())
		s.world.Pass(2 * time.Hour)
		if got := s.chain(chainOf("ses_b")); record(t, &s.world.Links, answerOfA).Found || got.Outcome != native.RoleChainOutcomeUnavailable {
			t.Errorf("without the key, which held %s, and without a note the chain = %+v", value, got)
		}
	}

	s = newPassScene(t)
	suspendedAgent(s)
	writes := 0
	counted := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name+" "+call.Key == "Links.Write "+rolelease.AnsweredKey {
			writes++
		}
		return do()
	}))
	for range 3 {
		if err := counted.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 1 {
		t.Errorf("three passes write the note %d times, want once", writes)
	}

	for _, behind := range []string{"Marks.All", "Links.Write " + answerOfA, "Links.Read " + answerOfA} {
		s = newPassScene(t)
		suspendedAgent(s)
		written, lost := false, false
		_ = s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
			err := do()
			at := strings.TrimSpace(call.Name + " " + call.Key)
			written = written || at == "Marks.All" || at == "Links.Write "+answerOfA
			if written && !lost && at == behind {
				lost = true
				s.world.Links.Lose()
			}
			return err
		})).Pass(t.Context())
		if got := stands(s); !lost || got != "" && got != first {
			t.Errorf("a pass whose store was lost behind %s notes %q in the new one", behind, got)
		}
	}
}

func TestALinkOfAClaimThatFailedHidesNoSuspendMark(t *testing.T) {
	s := newPassScene(t)
	s.world.Seen("ses_a", "p")
	s.claimsUnder("owner-2", "reviewer")
	late := agent("ses_b")
	late.Principal, late.Context = agent("ses_a").Principal, strings.Repeat("c", 64)
	s.world.Seen("ses_b", "p")
	answer := s.on(storetest.Around(s.world.Stores(), during("Links.Read link.ses_b.ses_a", func() {
		s.claimsUnder(markOfA.Owner, "reviewer")
		s.marks("ses_a")
		s.pass()
		s.hears("between the read of the lease and the link", native.AnswerStateNone)
	}))).Claim(t.Context(), late, native.RoleClaimRequest{
		Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft, PreviousSessionID: "ses_a",
	})
	if answer.Result == native.RoleClaimResultHeld || !record(t, &s.world.Links, "link.ses_b.ses_a").Found {
		t.Fatalf("the late claim = %+v, want a refusal that leaves its link", answer)
	}
	s.world.LoseMarks(markOfA.Owner)
	if got := s.chain(chainOf("ses_b")); got.Outcome != native.RoleChainOutcomeUnavailable {
		t.Errorf("the chain = %+v, want unavailable", got)
	}
}

func TestALongChainIsReadInPages(t *testing.T) {
	s := newPassScene(t)
	const length = 60
	session := func(i int) string { return fmt.Sprintf("ses_%s_%03d", strings.Repeat("x", 1000), i) }
	for i := range length {
		link(t, s, session(i+1), session(i), "person-1")
	}
	ask := chainOf(session(length))
	read := func() (rows []native.RoleChainRow, err error) {
		for ask.Continuation = ""; ; {
			page := s.chain(ask)
			if page.Outcome != native.RoleChainOutcomePage {
				return rows, errors.New(page.Outcome)
			}
			rows = append(rows, page.Rows...)
			if ask.Continuation = page.Continuation; ask.Continuation == "" {
				return rows, nil
			}
		}
	}
	rows, err := read()
	if err != nil || len(rows) != length || rows[0].Predecessor != session(length-1) || rows[length-1].Predecessor != session(0) {
		t.Fatalf("the pages hold %d rows (%v), want %d in the order of the chain", len(rows), err, length)
	}
	first := s.chain(chainOf(session(length)))
	if first.Continuation == "" {
		t.Fatal("the chain fits into one page, so nothing is read on")
	}
	lost := "link." + session(length) + "." + session(length-1)
	if _, err := s.world.Links.Delete(t.Context(), lost, record(t, &s.world.Links, lost).Revision); err != nil {
		t.Fatal(err)
	}
	ask.Continuation = first.Continuation
	if got := s.chain(ask); got.Outcome != native.RoleChainOutcomeRestart {
		t.Errorf("a chain without the row that the last page ended with goes on with %d rows, want a restart", len(got.Rows))
	}
}
