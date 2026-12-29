package roleservice_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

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

func TestNothingWaitsIsSaidOnceTheLinksNameTheOwnerOfTheMark(t *testing.T) {
	const key = "link.ses_b.ses_a"
	former := rolelease.Link{Session: "ses_b", Replaced: "ses_a", Principal: "person-1", Owner: "owner-2", At: start.Add(-24 * time.Hour)}
	ownerless, owned := former, former
	ownerless.Owner, owned.Owner = "", markOfA.Owner
	lost := func(s *passScene) {
		s.Helper()
		s.world.LoseMarks(markOfA.Owner)
		if got := s.chain(chainOf("ses_b")); got.Outcome != native.RoleChainOutcomeUnavailable {
			s.Errorf("after a loss of the marks the chain = %+v, want unavailable", got)
		}
	}
	for what, before := range map[string]rolelease.Link{"another owner": former, "no owner": ownerless, "the owner": owned} {
		t.Run("a link that names "+what, func(t *testing.T) {
			s := newPassScene(t)
			linkAt(t, s.world, before)
			revision := record(t, &s.world.Links, key).Revision
			s.quiet()
			got := record(t, &s.world.Links, key)
			if after, err := rolelease.DecodeLink(key, got.Value); err != nil || after != owned {
				t.Errorf("the link = %+v (%v), want %+v", after, err, owned)
			}
			if before == owned && got.Revision != revision {
				t.Error("a link that names the owner is written again")
			}
			lost(s)
		})
	}
	for _, refused := range []string{"Links.Keys link.*.ses_a", "Links.Read " + key, "Links.Write " + key} {
		t.Run("without "+refused, func(t *testing.T) {
			s := newPassScene(t)
			linkAt(t, s.world, former)
			suspendedAgent(s)
			if err := s.on(storetest.Around(s.world.Stores(), refuses(refused))).Pass(t.Context()); err == nil {
				t.Error("the pass is whole")
			}
			s.hears("a link that may name another owner", "")
			s.pass()
			s.hears("the next pass", native.AnswerStateNone)
			lost(s)
		})
	}
	t.Run("a link that changes in between", func(t *testing.T) {
		s := newPassScene(t)
		linkAt(t, s.world, former)
		suspendedAgent(s)
		newer := former
		newer.At = start
		err := s.on(storetest.Around(s.world.Stores(), during("Links.Read "+key, func() { linkAt(t, s.world, newer) }))).Pass(t.Context())
		if err == nil {
			t.Error("the pass is whole")
		}
		s.hears("a link that another call wrote", "")
		s.pass()
		s.hears("the next pass", native.AnswerStateNone)
		newer.Owner = markOfA.Owner
		if after, err := rolelease.DecodeLink(key, record(t, &s.world.Links, key).Value); err != nil || after != newer {
			t.Errorf("the link = %+v (%v), want %+v", after, err, newer)
		}
	})
}

func TestTheChainAfterALossOfTheSuspendMarks(t *testing.T) {
	const gone, unresponsive = native.RoleChainStateGone, native.RoleChainStateUnresponsive
	own, other := rolelease.MarkName{Owner: "owner-1", Session: "ses_a"}, rolelease.MarkName{Owner: "owner-2", Session: "ses_a"}
	for _, row := range []struct {
		what   string
		silent time.Duration
		marks  func(w *storetest.World)
		want   string
	}{
		{"its owner has not completed its marks", 2 * time.Hour, func(w *storetest.World) { w.LoseMarks("owner-1") }, ""},
		{"another owner has not completed its marks", 2 * time.Hour, func(w *storetest.World) { w.LoseMarks("owner-2") }, gone},
		{"its owner has not, and it is live", time.Minute, func(w *storetest.World) { w.LoseMarks("owner-1") }, native.RoleChainStateLive},
		{"its owner has not, and a mark of another owner has ended", 2 * time.Hour, func(w *storetest.World) {
			w.LoseMarks("owner-1")
			w.Mark(other, rolelease.Mark{Stands: rolelease.No, EndedAt: start.Add(-time.Hour)})
		}, ""},
		{"its owner has not, and a mark of another owner stands", 2 * time.Hour, func(w *storetest.World) {
			w.LoseMarks("owner-1")
			w.Mark(other, standing)
		}, unresponsive},
		{"its owner has written its mark again, and is not complete", 2 * time.Hour, func(w *storetest.World) {
			w.LoseMarks("owner-1")
			w.Mark(own, standing)
		}, unresponsive},
		{"its owner has ended its mark, and is not complete", 2 * time.Hour, func(w *storetest.World) {
			w.LoseMarks("owner-1")
			w.Mark(own, rolelease.Mark{Stands: rolelease.No, EndedAt: start.Add(-time.Hour)})
		}, gone},
		{"its owner has completed its marks, and this one is there", 2 * time.Hour, func(w *storetest.World) {
			w.LoseMarks("owner-1")
			w.Mark(own, standing)
			w.CompleteMarks("owner-1")
		}, unresponsive},
		{"its owner has completed its marks, and has none for it", 2 * time.Hour, func(w *storetest.World) {
			w.LoseMarks("owner-1")
			w.CompleteMarks("owner-1")
		}, gone},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.world.Pass(start.Sub(s.world.Now()) - row.silent)
			link(t, s, "ses_b", "ses_a", "person-1")
			s.world.Seen("ses_a", "p")
			s.world.Pass(row.silent)
			s.world.Mark(own, standing)
			row.marks(s.world)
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
