package comparison

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

// A time is written without its fraction's last zeros, so two texts that say the same can have two sizes.
func TestADocumentsSizeIsHeldToItsTextOnceTheTimesInItAreMatched(t *testing.T) {
	t.Parallel()
	shapes := map[string]Table{
		"artifact_versions": {Name: "artifact_versions", Key: []string{"id"}},
		"events":            {Name: "events", Key: []string{"id"}},
	}
	wrote := func(id, answeredAt, said string, size string) []Change {
		return []Change{
			{Table: "artifact_versions", Op: "INSERT", New: row("id", id, "markdown", "An answer at "+answeredAt+": "+said+".")},
			{Table: "events", Op: "INSERT", New: map[string]any{"id": "e1", "issue_key": "A-1", "seq": 5, "type": "artifact.version", "payload": map[string]any{"version": map[string]any{"size": json.Number(size)}}}},
		}
	}
	const was, long, short = "2026-12-27T10:00:00.123456Z", "2026-12-27T10:00:02.123456Z", "2026-12-27T10:00:02.12345Z"
	const left, right = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	envelope := func(size string) sidebyside.Published {
		return sidebyside.Published{Outbox: []json.RawMessage{json.RawMessage(`{"payload":"{\"version\":{\"size\":` + size + `}}"}`)}}
	}
	run := onePlainRequest()
	namedOnly(t, stored(run, 0, shapes, wrote(left, was, "Left", "47"), wrote(right, short, "Left", "46")))
	namedOnly(t, published(run, 0, envelope("47"), envelope("46")))
	namedOnly(t, published(run, 0, envelope("47"), envelope("45")), "published outbox /0/payload")
	namedOnly(t, stored(onePlainRequest(), 0, shapes, wrote(left, was, "Left", "47"), wrote(right, short, "Left", "45")), "event artifact.version #5 of issue A-1 column payload")
	namedOnly(t, stored(onePlainRequest(), 0, shapes, wrote(left, was, "Left", "47"), wrote(right, long, "Left", "46")), "event artifact.version #5 of issue A-1 column payload")
}

// A block's place counts the bytes before it in its document's text, so a time there that one side writes
// a zero shorter moves the place: by that much, and behind that time alone.
func TestABlocksPlaceIsHeldToItsTextOnceTheTimesInItAreMatched(t *testing.T) {
	t.Parallel()
	shapes := map[string]Table{"artifact_versions": {Name: "artifact_versions", Key: []string{"id"}}}
	wrote := func(id, answeredAt string) []Change {
		return []Change{{Table: "artifact_versions", Op: "INSERT", New: row("id", id, "markdown", "One.\n\nAn answer at "+answeredAt+".\n\nTwo.\n")}}
	}
	const was, short = "2026-12-27T10:00:00.123456Z", "2026-12-27T10:00:02.12345Z"
	const left, right = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	blocks := func(places ...int) Answer {
		var held []string
		for k := 0; k < len(places); k += 2 {
			held = append(held, fmt.Sprintf(`{"type":"paragraph","from":%d,"to":%d}`, places[k], places[k+1]))
		}
		return jsonAnswer(http.StatusOK, "["+strings.Join(held, ",")+"]")
	}
	onBase := blocks(0, 4, 6, 47, 49, 53)
	run := onePlainRequest()
	namedOnly(t, answered(t, run, 0, onBase, blocks(0, 4, 6, 46, 48, 52)), "body /1/to", "body /2/from", "body /2/to")
	namedOnly(t, stored(run, 0, shapes, wrote(left, was), wrote(right, short)))
	namedOnly(t, answered(t, run, 0, onBase, blocks(0, 4, 6, 46, 48, 52)))
	namedOnly(t, answered(t, run, 0, onBase, blocks(0, 4, 6, 46, 48, 53)), "body /1/to", "body /2/from")
	namedOnly(t, answered(t, run, 0, onBase, blocks(0, 3, 5, 46, 48, 52)), "body /0/to", "body /1/from", "body /1/to", "body /2/from", "body /2/to")
}
