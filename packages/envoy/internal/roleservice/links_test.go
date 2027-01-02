package roleservice_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func chainOf(session string) native.RoleChainRequest {
	return native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: session}
}

func replacedBy(session string) native.RoleChainRequest {
	return native.RoleChainRequest{Kind: native.RoleChainKindReplacedBy, Session: session}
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

func TestEverySessionThatCameAfterOneIsNamed(t *testing.T) {
	s := newPassScene(t)
	for _, pair := range [][3]string{{"ses_b", "ses_a", "person-1"}, {"ses_c", "ses_b", "person-1"}, {"ses_d", "ses_a", "person-1"}, {"ses_e", "ses_d", "person-2"}, {"ses_a", "ses_before", "person-1"}} {
		link(t, s, pair[0], pair[1], pair[2])
	}
	s.world.Seen("ses_d", "p1")
	s.world.Pass(2 * time.Hour)
	s.world.Seen("ses_b", "p1")
	s.world.Pass(10 * time.Minute)
	s.world.Seen("ses_c", "p1")
	want := []native.RoleChainRow{
		{Successor: "ses_b", Predecessor: "ses_a", State: "unresponsive"},
		{Successor: "ses_c", Predecessor: "ses_b", State: "live"},
		{Successor: "ses_d", Predecessor: "ses_a", State: "gone"},
	}
	if got := s.chain(replacedBy("ses_a")); got.Outcome != native.RoleChainOutcomePage || got.Continuation != "" || !reflect.DeepEqual(got.Rows, want) {
		t.Errorf("after ses_a came %+v, want %+v", got, want)
	}
	if got := s.chain(replacedBy("ses_c")); got.Outcome != native.RoleChainOutcomePage || len(got.Rows) != 0 {
		t.Errorf("after a session that nobody replaced came %+v", got)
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
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			link(t, s, "ses_c", "ses_b", "person-1")
			link(t, s, "ses_b", "ses_a", "person-1")
			row.prepare(s)
			for _, ask := range []native.RoleChainRequest{chainOf("ses_c"), replacedBy("ses_a")} {
				if got := s.chain(ask); got.Outcome != native.RoleChainOutcomeUnavailable {
					t.Errorf("%+v is answered %+v, want unavailable", ask, got)
				}
			}
		})
	}
}

func TestALongChainIsReadInPages(t *testing.T) {
	const length = 60
	session := func(i int) string { return fmt.Sprintf("ses_%s_%03d", strings.Repeat("x", 1000), i) }
	for _, row := range []struct {
		first native.RoleChainRequest
		named func(i int) string
	}{
		{chainOf(session(length)), func(i int) string { return session(length - 1 - i) }},
		{replacedBy(session(0)), func(i int) string { return session(i + 1) }},
	} {
		t.Run(row.first.Kind, func(t *testing.T) {
			s := newPassScene(t)
			for i := range length {
				link(t, s, session(i+1), session(i), "person-1")
			}
			var rows []native.RoleChainRow
			ask := row.first
			for more := true; more; more = ask.Continuation != "" {
				page := s.chain(ask)
				if page.Outcome != native.RoleChainOutcomePage {
					t.Fatalf("after %d rows the answer is %s", len(rows), page.Outcome)
				}
				rows, ask.Continuation = append(rows, page.Rows...), page.Continuation
			}
			if len(rows) != length {
				t.Fatalf("the pages hold %d rows, want %d", len(rows), length)
			}
			for i, got := range rows {
				if _, named := got.Ends(row.first.Kind); named != row.named(i) {
					t.Fatalf("row %d names %s, want %s", i, named, row.named(i))
				}
			}
			first := s.chain(row.first)
			if first.Continuation == "" {
				t.Fatal("the chain fits into one page, so nothing is read on")
			}
			lost := "link." + first.Rows[0].Successor + "." + first.Rows[0].Predecessor
			if _, err := s.world.Links.Delete(t.Context(), lost, record(t, &s.world.Links, lost).Revision); err != nil {
				t.Fatal(err)
			}
			ask.Continuation = first.Continuation
			if got := s.chain(ask); got.Outcome != native.RoleChainOutcomeRestart {
				t.Errorf("a chain without the row that the last page ended with goes on with %d rows, want a restart", len(got.Rows))
			}
		})
	}
}
