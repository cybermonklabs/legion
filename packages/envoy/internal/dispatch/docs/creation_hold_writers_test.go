package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// holdSeed is a document that holds no widened content: a requirement, whose base rule holds
// paragraphs alone, so a heading inside it is widened content, and a decision, whose base rule
// holds any block, so a list inside it is none.
const holdSeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n\n::::decision{#d1}\nWe chose Friday.\n::::\n"

// holdWidened is holdSeed with a heading inside the requirement: the document's first widened
// content. holdPlain is holdSeed with a top-level heading and a list inside the decision, neither
// of which is widened content.
const (
	holdWidened = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n\n## Latency\n:::\n\n::::decision{#d1}\nWe chose Friday.\n::::\n"
	holdPlain   = "## Latency\n\nEarlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n\n::::decision{#d1}\nWe chose Friday.\n\n- Listed in the decision.\n::::\n"
)

// holdWriter is one server writer that can give a document its first widened content, each
// through the read of the creation hold its own code path makes (applyLiveOperation, SeedText,
// RebuildDocument). open makes the service, writing its lines to logger, and the document the
// writer writes: holdSeed's, or, for a seed, an empty one. write writes into it, in a transaction
// of its own, the widened content (a heading inside the requirement) where widened is set, and
// otherwise a list inside the decision and a top-level heading. writer is what a landing line of
// the writer names where no route made the write.
type holdWriter struct {
	name, writer string
	open         func(t *testing.T, logger *slog.Logger) (*Service, string)
	write        func(s *Service, room string, widened bool) error
}

// holdWriters is every server writer the creation hold judges, from the table of
// TestEveryServerWriterReadsTheHoldInItsTransaction.
func holdWriters() []holdWriter {
	seededRoom := func(t *testing.T, logger *slog.Logger) (*Service, string) {
		s, room, _, _ := gateRoom(t, holdSeed, slog.LevelError, func(s *Service) { s.logger = logger })
		return s, room
	}
	edits := func(s *Service, room string, widened bool) error {
		ops := []model.EditOp{{Op: "insert", Into: "block:requirement", Markdown: "## Latency"}}
		if !widened {
			ops = holdPlainOps
		}
		_, err := joinedApplyOps(s, room, ops, classifiedAgent, nil)
		return err
	}
	replace := func(s *Service, room string, widened bool) error {
		_, err := joinedReplaceText(s, room, holdText(widened), classifiedAgent)
		return err
	}
	return []holdWriter{
		{name: "the edits route", writer: "server write", open: seededRoom, write: edits},
		{name: "a reading the edits route inserts into a decision", writer: "server write", open: seededRoom,
			write: func(s *Service, room string, widened bool) error {
				if !widened {
					return edits(s, room, false)
				}
				_, err := joinedApplyOps(s, room, []model.EditOp{{
					Op: "insert", Into: "block:d1", Markdown: ":::reading{#r1}\nThe agent reads it as Friday.\n\n## Latency\n:::",
				}}, classifiedAgent, nil)
				return err
			}},
		{name: "a suggestion's accept", writer: "server write",
			open: func(t *testing.T, logger *slog.Logger) (*Service, string) {
				s, room := seededRoom(t, logger)
				for id, quote := range map[string]string{"widened": "Required.", "decided": "We chose Friday.", "earlier": "Earlier."} {
					if _, err := joinedMarkQuote(s, room, MarkSpec{Kind: MarkSuggestion, ID: id, By: classifiedAgent}, quote, nil); err != nil {
						t.Fatalf("mark the suggestion %s: %v", id, err)
					}
				}
				return s, room
			},
			write: func(s *Service, room string, widened bool) error {
				if widened {
					return joinedAcceptSuggestion(s, room, "widened", "Required.\n\n## Latency", classifiedAlice)
				}
				if err := joinedAcceptSuggestion(s, room, "decided", "We chose Friday.\n\n- Listed in the decision.", classifiedAlice); err != nil {
					return err
				}
				return joinedAcceptSuggestion(s, room, "earlier", "## Latency\n\nEarlier.", classifiedAlice)
			}},
		{name: "a replacement of the whole text", writer: "server write", open: seededRoom, write: replace},
		{name: "a replacement whose live state passes the decode cap", writer: "server write", open: nearDecodeCapRoom, write: replace},
		{name: "a new document's seed", writer: "new document seed",
			open: func(t *testing.T, logger *slog.Logger) (*Service, string) {
				database := storetest.Open(t)
				room := createDocument(t, database, "Earlier.")
				return newTestServiceOnTo(t, database, logger), room
			},
			write: func(s *Service, room string, widened bool) error {
				return joinedWrite(s, func(ctx context.Context) error {
					_, err := s.SeedText(ctx, room, holdText(widened), model.Actor{Kind: "user", ID: "seed"})
					return err
				})
			}},
		{name: "a rebuild from supplied markdown", writer: "rebuild",
			open: func(t *testing.T, logger *slog.Logger) (*Service, string) {
				s, room := seededRoom(t, logger)
				// A rebuild takes only a document whose stored history cannot load: one update that
				// does not decode, stored past the head as a corrupt row is.
				if _, err := s.store.Pool.Exec(context.Background(), `
					insert into doc_updates (artifact_id, version, update, content_changed) values ($1, $2, '\xff'::bytea, true)`,
					room, storedHead(t, s.store, room)+1); err != nil {
					t.Fatalf("store an undecodable update: %v", err)
				}
				return s, room
			},
			write: func(s *Service, room string, widened bool) error {
				markdown := holdText(widened)
				return joinedWrite(s, func(ctx context.Context) error {
					_, _, err := s.RebuildDocument(ctx, room, &markdown, classifiedAgent)
					return err
				})
			}},
	}
}

// holdPlainOps writes a list inside holdSeed's decision and a heading beside it, at the document's
// own level.
var holdPlainOps = []model.EditOp{
	{Op: "insert", Into: "block:d1", Markdown: "- Listed in the decision."},
	{Op: "insert", After: "block:d1", Markdown: "## Latency"},
}

// holdText is holdWidened where widened is set, and holdPlain otherwise.
func holdText(widened bool) string {
	if widened {
		return holdWidened
	}
	return holdPlain
}

// nearDecodeCapRoom is holdSeed's document whose stored history stands one item under the decode
// cap, as the items many versions deleted leave it, so a replacement's own items take its live
// state past the cap and its history is rebuilt from the replacement's tree (rebuildUpload).
func nearDecodeCapRoom(t *testing.T, logger *slog.Logger) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	room := createDocument(t, database, holdSeed)
	const margin = 1
	writer := crdt.New(crdt.WithClientID(7))
	fragment := writer.GetXmlFragment(fragmentName)
	seeded, err := pmdoc.ParseForWrite(holdSeed, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.TransactE(func(tx *crdt.Transaction) error { return pmdoc.Update(tx, fragment, seeded) }); err != nil {
		t.Fatal(err)
	}
	text := firstPageText(t, elementOfType(t, fragment, "paragraph"))
	deleted := maxUpdateItems - margin - writer.StructCount()
	writer.Transact(func(tx *crdt.Transaction) {
		for range deleted {
			text.Insert(tx, 0, "x", nil)
		}
	})
	writer.Transact(func(tx *crdt.Transaction) { text.Delete(tx, 0, deleted) })
	appendUpdates(t, NewPgVersioned(database), room, crdt.EncodeStateAsUpdateV1(writer, nil))
	s := newTestServiceOnTo(t, database, logger)
	s.settle = time.Hour
	return s, room
}

// registerTheRoll registers in the registry of live server processes a process of the release
// before, at block schema 19, whose heartbeat stands an hour ahead, so it stays live through the
// row: a live process that reads below this release's version, which holds creation by the roll.
func registerTheRoll(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, schema_version, schema_creatable, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', 19, 19, $1, now() + interval '1 hour')`, store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a live process of the release before: %v", err)
	}
}

// nameDaemons has legion_settings name the Legion daemon of each project, making the project.
func nameDaemons(t *testing.T, database *store.Store, projects ...string) {
	t.Helper()
	for _, project := range projects {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict (key) do nothing`, project); err != nil {
			t.Fatalf("make the project %s: %v", project, err)
		}
		if _, err := database.Pool.Exec(context.Background(), `
			insert into legion_settings (project, state_url, created_by) values ($1, 'https://daemon.example', '{"kind":"user","id":"alice"}')`, project); err != nil {
			t.Fatalf("name the Legion daemon of %s: %v", project, err)
		}
	}
}

// requireNothingStored fails t unless room's stored history stands as before and the document
// has no read floor.
func requireNothingStored(t *testing.T, s *Service, room string, before historyCount, when string) {
	t.Helper()
	if after := historyCountOf(t, s, room); after != before {
		t.Fatalf("%s: the stored history moved from %+v to %+v, want nothing stored", when, before, after)
	}
	requireReadFloor(t, s.persistence, room, 0, when)
}

// requireHeld fails t unless err is the creation hold's refusal (creationhold.ErrHeld), the
// conflict the api answers 409 CREATION_HELD, of a hold by the roll where roll is set and of a
// hold by want's daemons.
func requireHeld(t *testing.T, err error, roll bool, want []creationhold.Holding, when string) {
	t.Helper()
	var held *creationhold.HeldError
	if !errors.Is(err, creationhold.ErrHeld) || !errors.As(err, &held) {
		t.Fatalf("%s: the write answered %v, want the creation hold's refusal", when, err)
	}
	if held.Hold.Roll != roll || !slices.Equal(held.Hold.Holding(), want) {
		t.Fatalf("%s: the write was held by the roll %t and the daemons %+v, want %t and %+v", when, held.Hold.Roll, held.Hold.Holding(), roll, want)
	}
}

// Every server writer that would give a document holding no widened content its first reads the
// creation hold in its own transaction before it raises the read floor. Held by the roll (a live
// process at 19), then by a Legion daemon legion_settings names that has no record, its heading
// inside the requirement is refused with the hold, nothing is stored and no floor is left; a list
// inside the decision and a top-level heading, which are no widened content, are stored under that
// same hold, with no floor.
func TestEveryServerWriterReadsTheHoldInItsTransaction(t *testing.T) {
	t.Parallel()
	for _, writer := range holdWriters() {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			s, room := writer.open(t, slog.New(slog.DiscardHandler))
			before := historyCountOf(t, s, room)

			registerTheRoll(t, s.store)
			requireHeld(t, writer.write(s, room, true), true, nil, "held by the roll")
			requireNothingStored(t, s, room, before, "refused by the roll")

			if _, err := s.store.Pool.Exec(context.Background(), `delete from server_processes`); err != nil {
				t.Fatal(err)
			}
			nameDaemons(t, s.store, "D1")
			requireHeld(t, writer.write(s, room, true), false, []creationhold.Holding{{Project: "D1", Cause: creationhold.CauseNone}}, "held by D1 with no record")
			requireNothingStored(t, s, room, before, "refused by D1")

			if err := writer.write(s, room, false); err != nil {
				t.Fatalf("a list inside the decision and a top-level heading, under the hold: %v", err)
			}
			if after := historyCountOf(t, s, room); after == before {
				t.Fatal("a list inside the decision and a top-level heading stored nothing")
			}
			text, err := s.Text(context.Background(), room)
			if err != nil || !strings.Contains(text, "- Listed in the decision.") || !strings.Contains(text, "## Latency") || strings.Contains(text, "Required.\n\n## Latency") {
				t.Fatalf("the document reads %q (%v), want the list inside the decision and the top-level heading", text, err)
			}
			requireReadFloor(t, s.persistence, room, 0, "after content that is no widened content")
		})
	}
}

// A read of the creation hold that fails refuses the write as a hold does: whichever of its three
// reads fails - the live fleet, the recorded declarations, the daemons legion_settings names -
// each writer's first widened content is refused with the failure (creationhold.ErrUnread), the
// conflict the api answers 409 CREATION_HELD with the hold unread, and nothing is stored and no
// floor is left. With no read failing, the same write is stored with its floor: the hold allows it.
func TestAFailedHoldReadRefusesEveryWriterWithTheConflict(t *testing.T) {
	t.Parallel()
	for _, writer := range holdWriters() {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			s, room := writer.open(t, slog.New(slog.DiscardHandler))
			before := historyCountOf(t, s, room)
			for read, name := range map[CreationHoldRead]string{
				CreationHoldFleetRead: "the fleet read", CreationHoldDeclarationsRead: "the declarations read", CreationHoldSettingsRead: "the legion_settings read",
			} {
				// FailCreationHoldRead's seam, which a service with no test hooks arms no other way.
				s.creationHoldFault.Store(int32(read))
				err := writer.write(s, room, true)
				if !errors.Is(err, creationhold.ErrUnread) || errors.Is(err, creationhold.ErrHeld) {
					t.Fatalf("%s failed: the write answered %v, want the hold's read failure", name, err)
				}
				requireNothingStored(t, s, room, before, name+" failed")
			}
			if err := writer.write(s, room, true); err != nil {
				t.Fatalf("the write with no read failing: %v", err)
			}
			requireReadFloor(t, s.persistence, room, pmdoc.SchemaVersion(), "after the write the hold allowed")
		})
	}
}

// landingLines is a JSON log a row's services write, whose dispatch-first-widened-content/v1
// lines it reads back.
type landingLines struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (l *landingLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.Write(p)
}

// read is each landing line written so far, decoded.
func (l *landingLines) read(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var landed []map[string]any
	for line := range strings.Lines(l.buffer.String()) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		if fields["schema"] == creationhold.LandingSchema {
			landed = append(landed, fields)
		}
	}
	return landed
}

// Each writer's commit of a document's first widened content writes one
// dispatch-first-widened-content/v1 line, naming the writer, with the rows and numbers the read of
// the creation hold that allowed it saw - each daemon legion_settings names, with its number and
// whether it lapsed, and every recorded declaration, named or not - and its at taken after that
// read. A later list in the same document, which holds widened content already, writes none.
func TestEveryWriterWritesOneLandingLineWithItsJudgingRead(t *testing.T) {
	t.Parallel()
	const n = creationhold.GateBlocksFromDispatch
	for _, writer := range holdWriters() {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			logs := &landingLines{}
			s, room := writer.open(t, slog.New(slog.NewJSONHandler(logs, nil)))
			nameDaemons(t, s.store, "D1")
			for project, contract := range map[string]*int{"D1": new(n), "UNNAMED": nil} {
				if err := creationhold.Record(context.Background(), s.store.Pool, slog.New(slog.DiscardHandler), "test", project, contract, time.Now()); err != nil {
					t.Fatalf("record %s's declaration: %v", project, err)
				}
			}
			read := time.Now()
			if err := writer.write(s, room, true); err != nil {
				t.Fatalf("the first widened content, allowed: %v", err)
			}
			committed := time.Now()
			landed := logs.read(t)
			if len(landed) != 1 {
				t.Fatalf("the commit wrote %d landing lines, want one: %v", len(landed), landed)
			}
			line := landed[0]
			rows, _ := json.Marshal(line["rows"])
			declared, _ := json.Marshal(line["declared"])
			if line["writer"] != writer.writer || line["revision"] != s.revision() ||
				string(rows) != fmt.Sprintf(`[{"contract":%d,"lapsed":false,"project":"D1"}]`, n) ||
				string(declared) != fmt.Sprintf(`[{"contract":%d,"project":"D1"},{"contract":"none","project":"UNNAMED"}]`, n) {
				t.Fatalf("the landing line is %v, want the writer %q, revision %q, D1 at %d not lapsed, and both declarations", line, writer.writer, s.revision(), n)
			}
			at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["at"]))
			if err != nil || at.Before(read) || at.After(committed) {
				t.Fatalf("the landing line's at is %v (%v), want a time after the write began reading the hold (%v) and before its commit returned (%v)", line["at"], err, read, committed)
			}
			if _, err := joinedApplyOps(s, room, []model.EditOp{{Op: "insert", Into: "block:requirement", Markdown: "- Listed later."}}, classifiedAgent, nil); err != nil {
				t.Fatalf("a later list: %v", err)
			}
			if landed := logs.read(t); len(landed) != 1 {
				t.Fatalf("a later list into a document that holds widened content wrote a landing line: %v", landed[1:])
			}
		})
	}
}
