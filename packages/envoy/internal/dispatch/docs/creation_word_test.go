package docs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// wordAfterAuthenticated is the payload of the message p read right after the room's
// Authenticated, failing t unless p read an Authenticated and then, next, a Stateless message.
func wordAfterAuthenticated(t *testing.T, p *statusFramePage) string {
	t.Helper()
	stateless := 0
	for index, kind := range p.reads {
		switch {
		case kind == hocuspocusAuthType && (index+1 == len(p.reads) || p.reads[index+1] != hocuspocusStatelessType):
			t.Fatalf("the page read messages of the types %v: the one after Authenticated is no Stateless message", p.reads)
		case kind == hocuspocusAuthType:
			return p.stateless[stateless]
		case kind == hocuspocusStatelessType:
			stateless++
		}
	}
	t.Fatalf("the page read no Authenticated: %v", p.reads)
	return ""
}

// A page learns at its admission whether creation is held and why: the frame right after the
// room's Authenticated, on a real socket, is the Stateless message "dispatch.creation:" and the
// hold in its tagged form, as the socket's person is shown it: allowed; unread, where the
// admission's read of the hold failed; the roll; a Legion daemon legion_settings names, with each
// cause - "none" for no record and for a request with no header, "below" with the number it
// declared, "lapsed" - to a person who sees its project; and, to a person who does not, a hidden
// daemon, with no key or number in the frame.
func TestTheAdmissionSaysWhetherCreationIsHeldAndWhy(t *testing.T) {
	t.Parallel()
	const n = creationhold.GateBlocksFromDispatch
	record := func(contract *int, at time.Time) func(*testing.T, *Service) {
		return func(t *testing.T, s *Service) {
			nameDaemons(t, s.store, "D1")
			if err := creationhold.Record(context.Background(), s.store.Pool, slog.New(slog.DiscardHandler), "test", "D1", contract, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, row := range []struct {
		name   string
		viewer *model.Viewer
		hold   func(*testing.T, *Service)
		word   string
	}{
		{"allowed", seesD1, func(*testing.T, *Service) {}, `{"state":"allowed"}`},
		{"unread", seesD1, func(t *testing.T, s *Service) {
			if err := s.FailCreationHoldRead(CreationHoldDeclarationsRead); err != nil {
				t.Fatal(err)
			}
		}, `{"state":"unread"}`},
		{"the roll", seesD1, func(t *testing.T, s *Service) { registerTheRoll(t, s.store) }, `{"state":"held","roll":true,"daemons":[],"hidden":false}`},
		{"D1 with no record", seesD1, func(t *testing.T, s *Service) { nameDaemons(t, s.store, "D1") }, `{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"none"}],"hidden":false}`},
		{"D1 whose request carried no header", seesD1, record(nil, time.Now()), `{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"none"}],"hidden":false}`},
		{"D1 below the contract", seesD1, record(new(n-1), time.Now()), fmt.Sprintf(`{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"below","declared":%d}],"hidden":false}`, n-1)},
		{"D1 lapsed", seesD1, record(new(n), time.Now().Add(-time.Hour)), `{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"lapsed"}],"hidden":false}`},
		{"D1 below the contract, to a person who does not see it", &model.Viewer{Person: "bob"}, record(new(n-1), time.Now()), `{"state":"held","roll":false,"daemons":[],"hidden":true}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, room, serverURL, _ := holdRoom(t, pageCheckSeed, row.viewer)
			row.hold(t, s)
			p := dialPageAt(t, serverURL, room, listVersion, true)
			word := wordAfterAuthenticated(t, p)
			if want := contracts.DocumentCreationMessagePrefix + row.word; word != want {
				t.Fatalf("the frame after Authenticated is %q, want %q", word, want)
			}
			if row.viewer.Person == "bob" && (strings.Contains(word, "D1") || strings.Contains(word, fmt.Sprint(n-1))) {
				t.Fatalf("the word to a person who does not see D1 is %q, which names D1 or its number", word)
			}
			requireAdmitted(t, p, true)
		})
	}
}
