package model

import (
	"encoding/json"
	"testing"
)

func TestDecodeAnchorReadsOnlyAStringArtifactID(t *testing.T) {
	const documentID = "11111111-1111-4111-8111-111111111111"
	for _, stored := range []struct {
		name  string
		value string
		want  string
	}{
		{name: "string", value: `"` + documentID + `"`, want: documentID},
		{name: "number", value: `5`},
		{name: "null", value: `null`},
		{name: "object", value: `{"id": "` + documentID + `"}`},
		{name: "bool", value: `true`},
	} {
		t.Run(stored.name, func(t *testing.T) {
			var anchor Anchor
			encoded := `{"artifact_id": ` + stored.value + `, "block_id": "b-7", "mark_id": "m-7", "version": 3, "quote": "the lazy dog", "orphaned": true}`
			if err := DecodeAnchor([]byte(encoded), &anchor); err != nil {
				t.Fatalf("decode the anchor: %v", err)
			}
			if anchor.ArtifactID != stored.want {
				t.Errorf("artifact_id = %q, want %q", anchor.ArtifactID, stored.want)
			}
			if anchor.BlockID == nil || *anchor.BlockID != "b-7" {
				t.Errorf("block_id = %#v, want %q", anchor.BlockID, "b-7")
			}
			if anchor.MarkID != "m-7" || anchor.Version != 3 || anchor.Quote != "the lazy dog" || !anchor.Orphaned {
				t.Errorf("the anchor's other fields = %#v, want the mark, version, quote and orphaned flag it was encoded with", anchor)
			}
		})
	}
}

func TestDecodeAnchorStillFailsOnAnotherMalformedField(t *testing.T) {
	const documentID = "11111111-1111-4111-8111-111111111111"
	for _, encoded := range []struct{ name, value string }{
		{name: "a string artifact_id", value: `{"artifact_id": "` + documentID + `", "version": "seven"}`},
		{name: "a number artifact_id first", value: `{"artifact_id": 5, "version": "seven"}`},
		{name: "a number artifact_id second", value: `{"version": "seven", "artifact_id": 5}`},
	} {
		t.Run(encoded.name, func(t *testing.T) {
			var anchor Anchor
			if err := DecodeAnchor([]byte(encoded.value), &anchor); err == nil {
				t.Fatalf("decoding a string version = %#v, want an error", anchor)
			}
		})
	}
}

func TestAnAnchorReadsItsTornPartsAndAnswersNothingOfThem(t *testing.T) {
	const torn = `[{"words": "sky", "block_id": "b-7"}]`
	for _, artifactID := range []string{`"11111111-1111-4111-8111-111111111111"`, `5`} {
		for _, stored := range []struct{ field, want string }{{`, "torn_parts": ` + torn, torn}, {`, "torn_parts": null`, ""}, {``, ""}} {
			var anchor Anchor
			if err := DecodeAnchor([]byte(`{"artifact_id": `+artifactID+`, "mark_id": "m-1", "version": 2, "quote": "q"`+stored.field+`}`), &anchor); err != nil {
				t.Fatalf("decode the anchor of %s%s: %v", artifactID, stored.field, err)
			}
			if anchor.TornParts != stored.want || anchor.Quote != "q" {
				t.Errorf("%s%s reads as %#v, want the torn parts %q and the quote", artifactID, stored.field, anchor, stored.want)
			}
			var again Anchor
			if encoded, err := EncodeAnchor(anchor, ""); err != nil || DecodeAnchor(encoded, &again) != nil || again.Quote != anchor.Quote || (again.TornParts == "") != (anchor.TornParts == "") {
				t.Errorf("the anchor %#v is stored and read again as %#v (%v)", anchor, again, err)
			}
			answered, err := json.Marshal(anchor)
			if err != nil {
				t.Fatalf("encode the anchor: %v", err)
			}
			if fields := map[string]any{}; json.Unmarshal(answered, &fields) != nil || len(fields) != 6 {
				t.Errorf("the answer is %s, want the six fields of an anchor", answered)
			}
		}
	}
}

func TestAnchorEncodesArtifactIDAsAString(t *testing.T) {
	encoded, err := json.Marshal(Anchor{ArtifactID: "11111111-1111-4111-8111-111111111111", MarkID: "m-1", Version: 2, Quote: "q"})
	if err != nil {
		t.Fatalf("encode the anchor: %v", err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode the encoded anchor: %v", err)
	}
	if fields["artifact_id"] != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("encoded anchor = %s, want artifact_id as the document id string", encoded)
	}
}
