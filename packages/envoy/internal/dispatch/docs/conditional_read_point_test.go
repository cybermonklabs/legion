package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestABrowserCommitAtAConditionalEditsReadPointWaitsForItsOperation: a browser's commit of
// another paragraph, sent while a conditional edit of one operation takes its read point, waits
// for that operation's speculation, as the base's fork leaves it out of the write: the version
// is the room's state before that commit with the write's own update - the test's own replay -
// the edit decodes no stored state of the document, and the room then holds both edits. The
// table row's edit reads the room first in its anchor check (prevalidateLiveOperations), which
// takes no read point.
func TestABrowserCommitAtAConditionalEditsReadPointWaitsForItsOperation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		fixture string
		op      func(t *testing.T, service *Service, artifactID string) model.EditOp
		holds   string
		lacks   string
	}{
		{
			name:    "a replace in a paragraph",
			fixture: readPointProse,
			op: func(*testing.T, *Service, string) model.EditOp {
				return model.EditOp{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}
			},
			holds: "Alpha paragraph now holds",
			lacks: "Alpha paragraph holds",
		},
		{
			name:    "a table row's delete",
			fixture: readPointTableDoc,
			op: func(t *testing.T, service *Service, artifactID string) model.EditOp {
				return model.EditOp{Op: "delete_row", Block: readPointBlockOfType(t, service, artifactID, "table"), Index: []byte("1")}
			},
			lacks: "| first |",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, row.fixture)
			room := service.srv.GetDoc(artifactID)
			op := row.op(t, service, artifactID)
			precondition := &model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)}
			state := readPointRoomState(t, service, artifactID)
			_, browser := peerEdit(t, room, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
			landed := commitAtTheForkRead(t, service, artifactID, room, browser)

			var work blockWork
			var held bool
			var version int
			var updates [][]byte
			if err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{op}, readPointAgent, precondition); err != nil {
					return fmt.Errorf("the conditional edit: %w", err)
				}
				work, held = readBlockWork(t, service)
				if err := testwait.Receive(t, "the browser's commit", landed); err != nil {
					return fmt.Errorf("the browser's commit: %w", err)
				}
				updates = readPointWriteUpdates(t, ctx, artifactID)
				result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
				if err != nil {
					return fmt.Errorf("the version: %w", err)
				}
				version = result.Version.Number
				return nil
			}); err != nil {
				t.Fatalf("%s beside the browser's commit: %v", row.name, err)
			}
			service.afterForkRead = nil

			markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
			readPointHoldsVersion(t, service, artifactID, version, markdown, token)
			if !held {
				t.Fatal("this tree's *Service holds no BlockWorkForTest, which the edit's loads are read through")
			}
			for _, load := range work.Loaded {
				if load.Tag == "write's stored state" {
					t.Errorf("the edit decoded its stored state (loads %+v), want none: the browser's commit waits for the edit's operation", work.Loaded)
				}
			}
			live := documentText(t, service, artifactID)
			if !strings.Contains(live, "Charlie paragraph as the browser holds") ||
				(row.holds != "" && !strings.Contains(live, row.holds)) || strings.Contains(live, row.lacks) {
				t.Errorf("the room renders\n%s\nwant the browser's words and the agent's edit in it", live)
			}
		})
	}
}

// TestACommitAfterTheReadPointsDrainIsInTheEditsReadPoint: a browser's commit of another paragraph
// lands after the write's read of the room has drained the room's log and before the edit's first
// speculation (the checkRendering seam). That speculation takes the read point again, with the
// room's rendering and layout at it, for a conditional edit as for an unconditional one: the
// conditional edit's precondition, the document token of the state holding the commit, holds; the
// version is that state with the write's update - the test's own replay - the edit decodes no
// stored state, the conditional edit's block work is the unconditional edit's, and the room
// holds both the browser's edit and the agent's edit after commit.
func TestACommitAfterTheReadPointsDrainIsInTheEditsReadPoint(t *testing.T) {
	t.Parallel()
	works := map[bool]string{}
	for _, conditional := range []bool{false, true} {
		name := "an unconditional edit"
		if conditional {
			name = "an edit guarded on the token of the state holding the commit"
		}
		t.Run(name, func(t *testing.T) {
			service, artifactID := readPointWarmService(t, readPointProse)
			room := service.srv.GetDoc(artifactID)
			state := readPointRoomState(t, service, artifactID)
			_, browser := peerEdit(t, room, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
			var precondition *model.EditPrecondition
			if conditional {
				_, committed := readPointRendering(t, readPointReplayOf(t, state, [][]byte{browser}))
				precondition = &model.EditPrecondition{Document: committed}
			}
			commit, landed := commitWhenCalled(t, room, browser)
			var once sync.Once
			service.checkRendering = func(at string, _ *liveWrite) {
				if at == "fork" {
					once.Do(commit)
				}
			}

			var work blockWork
			var held bool
			var version int
			var updates [][]byte
			if err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds"),
					readPointAgent, precondition); err != nil {
					return fmt.Errorf("the edit: %w", err)
				}
				work, held = readBlockWork(t, service)
				updates = readPointWriteUpdates(t, ctx, artifactID)
				result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
				if err != nil {
					return fmt.Errorf("the version: %w", err)
				}
				version = result.Version.Number
				return nil
			}); err != nil {
				t.Fatalf("%s after the browser's commit: %v", name, err)
			}
			service.checkRendering = nil
			if err := testwait.Receive(t, "the browser's commit", landed); err != nil {
				t.Fatalf("the browser's commit: %v", err)
			}

			markdown, token := readPointRendering(t, readPointReplayOf(t, state, append([][]byte{browser}, updates...)))
			readPointHoldsVersion(t, service, artifactID, version, markdown, token)
			if !strings.Contains(markdown, "Charlie paragraph as the browser holds") || !strings.Contains(markdown, "Alpha paragraph now holds") {
				t.Errorf("the replay renders\n%s\nwant the browser's commit and the edit in it", markdown)
			}
			live := documentText(t, service, artifactID)
			for _, want := range []string{"Charlie paragraph as the browser holds", "Alpha paragraph now holds"} {
				if !strings.Contains(live, want) {
					t.Errorf("the room renders\n%s\nwant %q in it: both writers' edits land after the drain", live, want)
				}
			}
			if !held {
				t.Fatal("this tree's *Service holds no BlockWorkForTest, which the edit's work is read through")
			}
			for _, load := range work.Loaded {
				if load.Tag == "write's stored state" {
					t.Errorf("the edit decoded its stored state (loads %+v), want none: its first speculation takes the read point again", work.Loaded)
				}
			}
			works[conditional] = blockWorkCounts(work)
			t.Logf("%s: block work %s", name, works[conditional])
		})
	}
	if works[true] != works[false] {
		t.Errorf("the conditional edit's block work is\n  %s\nwant the unconditional edit's\n  %s", works[true], works[false])
	}
}

// blockWorkCounts is what the recorder counted of an edit, by kind and without block ids, which
// two documents seeded alike mint apart: the reads, copies, splice renders by site, read-back
// renders, whole reads and renders, and decodes.
func blockWorkCounts(work blockWork) string {
	sum := func(counts map[string]int) int {
		total := 0
		for _, count := range counts {
			total += count
		}
		return total
	}
	renders := map[string]int{}
	for _, render := range work.Rendered {
		renders[render.Tag]++
	}
	return fmt.Sprintf("read %d, copied %d, rendered %v, read back %d, whole %+v, loaded %+v",
		sum(work.Read), sum(work.Copied), renders, sum(work.ReadBackRendered), work.Whole, work.Loaded)
}
