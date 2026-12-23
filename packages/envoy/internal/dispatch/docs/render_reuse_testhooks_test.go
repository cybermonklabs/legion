//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// E12. A document outside the schema: a warm repair's rendering is taken and counted a change; a
// document pushed outside the schema after the fork read renders, and WARNs, as before; a cold
// repair is already in the room that loads after it committed, so nothing of it is classified.
func TestRenderReuseADocumentOutsideTheSchema(t *testing.T) {
	t.Parallel()
	const updatedOutside = "updated document outside Proof schema"
	// Every write below repairs a tree outside the Proof schema, which renders no markdown and
	// has no token for any caller to name (ReplaceText's one exception).
	replaceWhole := func(service *Service, artifactID string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := service.ReplaceText(ctx, artifactID, renderReuseDocument(), reuseAgent, nil)
			return err
		}
	}
	t.Run("warm repair", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger)
		mark := logs.Len()
		writeSchemaInvalidElement(t, service, artifactID)
		m := sh.measure()
		write := sh.write(t, replaceWhole(service, artifactID))
		sh.check(t)
		m.expect(t, renderPaths{noteReused: 1})
		if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
			t.Errorf("content_changed = %v, want [true]", stored)
		}
		if warned := strings.Count(logs.String()[mark:], updatedOutside); warned != 1 {
			t.Errorf("%d %q WARNs, want 1, the crafted element's:\n%s", warned, updatedOutside, logs.String()[mark:])
		}
	})
	t.Run("pushed outside after the fork read", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger)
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
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger)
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
