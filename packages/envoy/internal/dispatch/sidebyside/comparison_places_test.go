package sidebyside

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A time is written without its fraction's last zeros, so two texts that say the same can have two sizes.
func TestADocumentsSizeIsHeldToItsTextOnceTheTimesInItAreMatched(t *testing.T) {
	t.Parallel()
	shapes := map[string]ComparisonTable{
		"artifact_versions": {Name: "artifact_versions", Key: []string{"id"}},
		"events":            {Name: "events", Key: []string{"id"}},
	}
	wrote := func(id, answeredAt, said string, size string) []ComparisonChange {
		return []ComparisonChange{
			{Table: "artifact_versions", Op: "INSERT", New: row("id", id, "markdown", "An answer at "+answeredAt+": "+said+".")},
			{Table: "events", Op: "INSERT", New: map[string]any{"id": "e1", "issue_key": "A-1", "seq": 5, "type": "artifact.version", "payload": map[string]any{"version": map[string]any{"size": json.Number(size)}}}},
		}
	}
	const was, long, short = "2026-12-27T10:00:00.123456Z", "2026-12-27T10:00:02.123456Z", "2026-12-27T10:00:02.12345Z"
	const left, right = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	envelope := func(size string) Published {
		return Published{Outbox: []json.RawMessage{json.RawMessage(`{"payload":"{\"version\":{\"size\":` + size + `}}"}`)}}
	}
	run := onePlainRequest()
	namedOnly(t, run.rows(0, shapes, wrote(left, was, "Left", "47"), wrote(right, short, "Left", "46")))
	namedOnly(t, run.published(0, envelope("47"), envelope("46")))
	namedOnly(t, run.published(0, envelope("47"), envelope("45")), "published outbox /0/payload")
	namedOnly(t, onePlainRequest().rows(0, shapes, wrote(left, was, "Left", "47"), wrote(right, short, "Left", "45")), "event artifact.version #5 of issue A-1 column payload")
	namedOnly(t, onePlainRequest().rows(0, shapes, wrote(left, was, "Left", "47"), wrote(right, long, "Left", "46")), "event artifact.version #5 of issue A-1 column payload")
}

// A block's place counts the bytes before it in its document's text, so a time there that one side writes
// a zero shorter moves the place: by that much, and behind that time alone.
func TestABlocksPlaceIsHeldToItsTextOnceTheTimesInItAreMatched(t *testing.T) {
	t.Parallel()
	shapes := map[string]ComparisonTable{"artifact_versions": {Name: "artifact_versions", Key: []string{"id"}}}
	wrote := func(id, answeredAt string) []ComparisonChange {
		return []ComparisonChange{{Table: "artifact_versions", Op: "INSERT", New: row("id", id, "markdown", "One.\n\nAn answer at "+answeredAt+".\n\nTwo.\n")}}
	}
	const was, short = "2026-12-27T10:00:00.123456Z", "2026-12-27T10:00:02.12345Z"
	const left, right = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	blocks := func(places ...int) answer {
		var held []string
		for k := 0; k < len(places); k += 2 {
			held = append(held, fmt.Sprintf(`{"type":"paragraph","from":%d,"to":%d}`, places[k], places[k+1]))
		}
		return jsonAnswer(http.StatusOK, "["+strings.Join(held, ",")+"]")
	}
	onBase := blocks(0, 4, 6, 47, 49, 53)
	run := onePlainRequest()
	namedOnly(t, run.answers(0, onBase, blocks(0, 4, 6, 46, 48, 52)), "body /1/to", "body /2/from", "body /2/to")
	namedOnly(t, run.rows(0, shapes, wrote(left, was), wrote(right, short)))
	namedOnly(t, run.answers(0, onBase, blocks(0, 4, 6, 46, 48, 52)))
	namedOnly(t, run.answers(0, onBase, blocks(0, 4, 6, 46, 48, 53)), "body /1/to", "body /2/from")
	namedOnly(t, run.answers(0, onBase, blocks(0, 3, 5, 46, 48, 52)), "body /0/to", "body /1/from", "body /1/to", "body /2/from", "body /2/to")
}
