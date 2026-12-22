package docs

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// flooredRoom is holdSeed's document given its first widened content by an agent's replacement,
// which the creation hold allows, so it holds holdWidened with a read floor at this release's
// version.
func flooredRoom(t *testing.T) (*Service, string) {
	t.Helper()
	s, room, _, _ := gateRoom(t, holdSeed, slog.LevelError, nil)
	if _, err := joinedReplaceText(s, room, holdWidened, classifiedAgent); err != nil {
		t.Fatalf("give the document its first widened content: %v", err)
	}
	requireReadFloor(t, s.persistence, room, pmdoc.SchemaVersion(), "after the first widened content")
	return s, room
}

// replaceFrom replaces room's document with markdown as actor, in a transaction of its own, naming
// the token the document stands at now where conditioned and none otherwise, as a page sent it
// where fromPage. It answers what the document then reads, or the write's refusal.
func replaceFrom(s *Service, room, markdown string, actor model.Actor, conditioned, fromPage bool) (string, error) {
	var precondition *model.EditPrecondition
	if conditioned {
		var err error
		if precondition, err = replacementPrecondition(context.Background(), s, room); err != nil {
			return "", err
		}
	}
	var stored Stored
	err := joinedWrite(s, func(ctx context.Context) (err error) {
		stored, err = s.ReplaceTextFrom(ctx, room, markdown, actor, precondition, fromPage)
		return err
	})
	return stored.Markdown, err
}

// requireRollRefused fails t unless err is the roll's conflict, which the api answers 409
// CREATION_HELD through the writer's transaction, and room's document reads text and holds the
// stored history before.
func requireRollRefused(t *testing.T, s *Service, room string, err error, text string, before historyCount, when string) {
	t.Helper()
	var refused *CreationHeldError
	if !errors.As(err, &refused) || refused.Through == nil {
		t.Fatalf("%s: the replacement answered %v, want a CreationHeldError carrying its transaction", when, err)
	}
	requireHeld(t, err, true, nil, when)
	if after := historyCountOf(t, s, room); after != before {
		t.Fatalf("%s: the stored history moved from %+v to %+v, want nothing stored", when, before, after)
	}
	requireText(t, s, room, text)
}

// requireStored fails t unless the replacement stored, err nil, and room's document reads stored.
func requireStored(t *testing.T, s *Service, room, stored string, err error, when string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", when, err)
	}
	requireText(t, s, room, stored)
}

// A page's replacement that names no precondition, of a document that holds widened content or
// has a read floor, is refused with the roll's conflict while no process reads below this release:
// only a page that cannot read the document sends one, as its repair. Nothing is stored and the
// document reads as it did. The same body from an agent, which comes from no page, is stored; so
// is a page's replacement of the floored document that names its precondition, and a page's
// unconditioned replacement of a document that never had a floor.
//
// Negative controls: refusing a page's unconditioned replacement only while the fleet is mixed
// stores the page's repair; refusing every unconditioned replacement refuses the agent's.
func TestAPagesUnconditionedReplacementOfAFlooredDocumentIsRefused(t *testing.T) {
	t.Parallel()
	s, room := flooredRoom(t)
	for _, held := range []struct{ name, repair string }{
		{name: "the document holding widened content", repair: holdPlain},
		{name: "the document holding none, its floor kept", repair: holdSeed},
	} {
		text, before := textOf(t, s, room), historyCountOf(t, s, room)
		_, err := replaceFrom(s, room, held.repair, classifiedAlice, false, true)
		requireRollRefused(t, s, room, err, text, before, held.name+": a page's replacement naming no precondition")

		stored, err := replaceFrom(s, room, held.repair, classifiedAgent, false, false)
		requireStored(t, s, room, stored, err, held.name+": an agent's replacement naming no precondition")
	}
	requireReadFloor(t, s.persistence, room, pmdoc.SchemaVersion(), "after the widened content left")

	stored, err := replaceFrom(s, room, holdPlain, classifiedAlice, true, true)
	requireStored(t, s, room, stored, err, "a page's replacement naming its precondition")

	never := createDocument(t, s.store, holdSeed)
	stored, err = replaceFrom(s, never, holdPlain, classifiedAlice, false, true)
	requireStored(t, s, never, stored, err, "a page's unconditioned replacement of a document with no floor")
}

// While a live process reads below this release (the roll), every replacement of a document that
// holds widened content is refused with the roll's conflict, an agent's or a page's, naming its
// precondition or not, and nothing is stored; a replacement of a document that never had a floor
// is stored under the same roll. A read of the hold that fails refuses the replacement with that
// failure (creationhold.ErrUnread); once the roll ends and the read succeeds, the same
// replacement is stored.
//
// Negative control: a replacement that reads no hold stores the agent's conditioned replacement
// under the roll.
func TestAnyReplacementOfAFlooredDocumentIsRefusedWhileTheFleetIsMixed(t *testing.T) {
	t.Parallel()
	s, room := flooredRoom(t)
	never := createDocument(t, s.store, holdSeed)
	registerTheRoll(t, s.store)

	text, before := textOf(t, s, room), historyCountOf(t, s, room)
	for _, replacement := range []struct {
		name                  string
		actor                 model.Actor
		conditioned, fromPage bool
	}{
		{name: "an agent's replacement naming its precondition", actor: classifiedAgent, conditioned: true},
		{name: "an agent's replacement naming none", actor: classifiedAgent},
		{name: "a page's replacement naming its precondition", actor: classifiedAlice, conditioned: true, fromPage: true},
	} {
		_, err := replaceFrom(s, room, holdPlain, replacement.actor, replacement.conditioned, replacement.fromPage)
		requireRollRefused(t, s, room, err, text, before, "under the roll, "+replacement.name)
	}

	stored, err := replaceFrom(s, never, holdPlain, classifiedAgent, true, false)
	requireStored(t, s, never, stored, err, "under the roll, a replacement of a document with no floor")

	if _, err := s.store.Pool.Exec(context.Background(), `delete from server_processes`); err != nil {
		t.Fatal(err)
	}
	s.creationHoldFault.Store(int32(CreationHoldFleetRead))
	_, err = replaceFrom(s, room, holdPlain, classifiedAgent, true, false)
	if !errors.Is(err, creationhold.ErrUnread) || errors.Is(err, creationhold.ErrHeld) {
		t.Fatalf("with the fleet unread, the replacement answered %v, want the hold's read failure", err)
	}
	if after := historyCountOf(t, s, room); after != before {
		t.Fatalf("with the fleet unread, the stored history moved from %+v to %+v, want nothing stored", before, after)
	}

	stored, err = replaceFrom(s, room, holdPlain, classifiedAgent, true, false)
	requireStored(t, s, room, stored, err, "after the roll, the agent's replacement naming its precondition")
}

// textOf is what room's document reads now.
func textOf(t *testing.T, s *Service, room string) string {
	t.Helper()
	text, err := s.Text(context.Background(), room)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	return text
}
