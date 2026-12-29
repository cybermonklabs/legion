//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Each repair writes the seeded spec whole over a room that holds an element outside the Proof
// schema. The plain build (docs_norace_full_size_test) seeds renderReuseDocument's real-size spec.
// Under the race detector, which slows every parse and render of the spec several times, the
// seeded spec is 208 KiB. It still holds the sections the edits name, a callout and an ask, and
// more than the 64 KiB past which the store marks a query's argument large. The warm repair still
// publishes an update of at least the room's append batch bytes, as the real-size spec's does, so
// queueing its class wakes the room's append linger (queueUpdateClass).
// If this test fails because it is brittle, delete it.
func TestRenderReuseADocumentOutsideTheSchema(t *testing.T) {
	t.Parallel()
	document := renderReuseDocument()
	if raceEnabled {
		document = renderReuseDocumentOf(208 << 10)
	}
	const updatedOutside = "updated document outside Proof schema"
	replaceWhole := func(service *Service, artifactID string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := service.ReplaceText(ctx, artifactID, document, reuseAgent, nil)
			return err
		}
	}
	t.Run("warm repair", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger, document)
		mark := logs.Len()
		writeSchemaInvalidElement(t, service, artifactID)
		m := sh.measure()
		write := sh.write(t, replaceWhole(service, artifactID))
		sh.check(t)
		m.expect(t, renderPaths{noteReused: 1})
		if published := m.largestUpdate(); published < roomAppendBatchBytes {
			t.Errorf("the repair published %d bytes, want at least the room's append batch of %d", published, roomAppendBatchBytes)
		}
		if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
			t.Errorf("content_changed = %v, want [true]", stored)
		}
		if warned := strings.Count(logs.String()[mark:], updatedOutside); warned != 1 {
			t.Errorf("%d %q WARNs, want 1, the crafted element's:\n%s", warned, updatedOutside, logs.String()[mark:])
		}
	})
	t.Run("pushed outside after the fork read", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger, document)
		mark := logs.Len()
		pushed := false
		sh.onForkRead = func() {
			if !pushed {
				pushed = true
				writeSchemaInvalidElement(t, service, artifactID)
			}
		}
		m := sh.measure()
		write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 23 opens", With: "Paragraph 23 now opens"}))
		sh.onForkRead = nil
		if !pushed {
			t.Fatal("the write never read its fork")
		}
		sh.check(t)
		m.expect(t, renderPaths{beforeFromRoom: 1, noteRendered: 2})
		sh.versions(t, write)
		if warned := strings.Count(logs.String()[mark:], updatedOutside); warned != 2 {
			t.Errorf("%d %q WARNs, want 2:\n%s", warned, updatedOutside, logs.String()[mark:])
		}
	})
	t.Run("cold repair", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger, document)
		writeSchemaInvalidElement(t, service, artifactID)
		closeDocumentRoom(t, service, artifactID)
		mark := logs.Len()
		m := sh.measure()
		write := sh.writeThenLoad(t, replaceWhole(service, artifactID))
		sh.check(t)
		m.expect(t, renderPaths{})
		if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
			t.Errorf("content_changed = %v, want [true]", stored)
		}
		if warned := strings.Count(logs.String()[mark:], "outside Proof schema"); warned != 0 {
			t.Errorf("%d schema WARNs during the cold repair, want none:\n%s", warned, logs.String()[mark:])
		}
	})
}
