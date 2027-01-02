package comparison

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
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

// A refusal can repeat the path value it was asked for. Each side was asked for its own id, and in a form
// that reads as an id no more the two texts are held to the two values that the sides were sent.
func TestAnAnswerMayRepeatThePathValueItsOwnSideWasSent(t *testing.T) {
	t.Parallel()
	const left, right = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	said := func(text string) Answer {
		body, err := json.Marshal(map[string]string{"error": "no comment is " + text})
		if err != nil {
			t.Fatal(err)
		}
		return jsonAnswer(http.StatusNotFound, string(body))
	}
	shapes := map[string]Table{"lookups": {Name: "lookups", Key: []string{"number"}}}
	looked := func(text string) []Change {
		return []Change{{Table: "lookups", Op: "INSERT", New: row("number", "1", "asked", text)}}
	}
	for name, sent := range map[string][2]string{
		"one character short": {"5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c0", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4"},
		"with a slash":        {"5b0e1c2a-8f00-4d8e/-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b/-8c7d-9e0f1a2b3c4d"},
		"with a NUL":          {"5b0e1c2a-8f00-4d8e\x00-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b\x00-8c7d-9e0f1a2b3c4d"},
		"with no UTF-8":       {"5b0e1c2a-8f00-4d8e\xff-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b\xff-8c7d-9e0f1a2b3c4d"},
		"in upper case":       {"5B0E1C2A-8F00-4D8E-9A64-0F6A3E7D1C01", "0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D"},
		"one longer":          {left + "0", right + "0"},
	} {
		for how, written := range map[string]func(string) string{
			"as it is": func(value string) string { return value },
			"quoted":   func(value string) string { return fmt.Sprintf("%q", value) },
			"escaped":  url.PathEscape,
			"beside the id itself": func(value string) string {
				if strings.HasPrefix(value, "5") {
					return value + ", near " + left
				}
				return value + ", near " + right
			},
		} {
			run := onePlainRequest()
			run.SetRequest("GET /comments/{id}", 0)
			run.SetPathValues(sent[0], sent[1])
			t.Log(name, how)
			found, err := run.Answers(said(written(sent[0])), said(written(sent[1])))
			if err != nil {
				t.Fatal(err)
			}
			namedOnly(t, found)
			namedOnly(t, run.Rows(shapes, looked(strings.ToValidUTF8(written(sent[0]), "?")), looked(strings.ToValidUTF8(written(sent[1]), "?"))))
		}
	}
	short := [2]string{"5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c0", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4"}
	run := onePlainRequest()
	run.SetPathValues(short[0], short[1])
	for of, head := range map[string]string{"the whole id": right, "another text": short[1] + ", ever", "another id": "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f90"} {
		t.Log("the head says", of)
		found, err := run.Answers(said(short[0]), said(head))
		if err != nil {
			t.Fatal(err)
		}
		namedOnly(t, found, "body /error")
	}
	split := func(id string) string {
		value := id + "." + strings.Repeat("x", 33)
		return value[:len(value)/2] + "/" + value[len(value)/2:]
	}
	run.SetRequest("GET /comments/{id}", 0)
	run.SetPathValues(split(left), split(right))
	t.Log("a word that ends as the id does")
	found, err := run.Answers(said("v1"), said("vd"))
	if err != nil {
		t.Fatal(err)
	}
	namedOnly(t, found, "body /error")
	t.Log("at the next request")
	namedOnly(t, answered(t, run, 0, said(short[0]), said(short[1])), "body /error")
}

// A build that writes an id in another form than it was sent, or another id in that form, answers otherwise, also
// where no answer before named the id. The id itself is compared as before after it.
func TestAnIDInAnotherFormIsADifference(t *testing.T) {
	t.Parallel()
	const left, right, other = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"
	said := func(id string) Answer { return jsonAnswer(http.StatusNotFound, `{"error":"no comment is `+id+`"}`) }
	noDashes := func(id string) string { return strings.ReplaceAll(id, "-", "") }
	plain := func(id string) string { return id }
	for form, write := range map[string]func(string) string{
		"in upper case":                     strings.ToUpper,
		"with its first part in upper case": func(id string) string { return strings.ToUpper(id[:8]) + id[8:] },
		"with no dashes":                    noDashes,
		"in upper case with no dashes":      func(id string) string { return strings.ToUpper(noDashes(id)) },
		"in braces":                         func(id string) string { return "{" + id + "}" },
		"after urn:uuid:":                   func(id string) string { return "urn:uuid:" + id },
	} {
		for ids, of := range map[string][2]string{"the same id": {left, left}, "each side its own id": {left, right}} {
			for how, sides := range map[string][2]func(string) string{"the base alone": {write, plain}, "the head alone": {plain, write}} {
				t.Run(form+"/"+ids+"/"+how+"/sent in no path", func(t *testing.T) {
					run := onePlainRequest()
					namedOnly(t, answered(t, run, 0, said(sides[0](of[0])), said(sides[1](of[1]))), "body /error")
				})
			}
			for _, before := range []bool{false, true} {
				for how, sides := range map[string]struct {
					base, head func(string) string
					want       []string
				}{
					"the base alone":      {write, plain, []string{"body /error"}},
					"the head alone":      {plain, write, []string{"body /error"}},
					"both":                {write, write, nil},
					"the base another id": {func(string) string { return write(other) }, write, []string{"body /error"}},
					"the head another id": {write, func(string) string { return write(other) }, []string{"body /error"}},
				} {
					t.Run(form+"/"+ids+"/"+how+"/compared before "+strconv.FormatBool(before), func(t *testing.T) {
						run := onePlainRequest()
						if before {
							namedOnly(t, answered(t, run, 0, said(of[0]), said(of[1])))
						}
						run.SetRequest("GET /comments/{id}", 0)
						run.SetPathValues(write(of[0]), write(of[1]))
						found, err := run.Answers(said(sides.base(of[0])), said(sides.head(of[1])))
						if err != nil {
							t.Fatal(err)
						}
						namedOnly(t, found, sides.want...)
						namedOnly(t, answered(t, run, 0, said(of[0]), said(of[1])))
					})
				}
			}
		}
	}
}
