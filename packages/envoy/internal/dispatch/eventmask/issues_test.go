package eventmask

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

func TestClaimAndReleaseAncestorsUseTheExistingVisiblePrefixMask(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"issue.claimed", "issue.released"} {
		t.Run(event, func(t *testing.T) {
			original := []byte(`{"key":"PUBA-2","ancestors":["PUBA-1","PRIV-1","PUBB-1"],"reason":"released","unknown":"keep"}`)
			before := bytes.Clone(original)
			read, err := ReadIssues(event, original)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(read.Issues, []string{"PUBA-1", "PRIV-1", "PUBB-1"}) {
				t.Fatalf("%s references = %v, want the complete stored chain", event, read.Issues)
			}
			if payload, changed, drop, err := read.Mask(event, 42, Hidden{}, true); err != nil || changed || drop || payload != nil {
				t.Fatalf("%s full reader changed: %s, changed=%t drop=%t error=%v", event, payload, changed, drop, err)
			}
			for _, shared := range []bool{false, true} {
				payload, changed, drop, err := read.Mask(event, 42, Hidden{Issues: map[string]bool{"PRIV-1": true}}, shared)
				if err != nil || !changed || drop {
					t.Fatalf("%s mask: changed=%t drop=%t error=%v", event, changed, drop, err)
				}
				var got struct {
					Ancestors []string `json:"ancestors"`
					Withheld  []string `json:"withheld"`
					Unknown   string   `json:"unknown"`
				}
				if err := json.Unmarshal(payload, &got); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got.Ancestors, []string{"PUBA-1"}) || got.Unknown != "keep" || bytes.Contains(payload, []byte("PRIV-1")) {
					t.Errorf("%s mask did not keep only the visible ancestor prefix and other fields: %s", event, payload)
				}
				if slices.Contains(got.Withheld, "ancestors") != shared {
					t.Errorf("%s withheld = %v, want ancestors marker=%t", event, got.Withheld, shared)
				}
				// A kept copy already shortened for a shared reader must never grow back when a
				// later holder sees the whole chain, nor lose the earlier withheld marker.
				kept, err := ReadIssues(event, payload)
				if err != nil {
					t.Fatal(err)
				}
				if remasked, rewritten, drop, err := kept.Mask(event, 42, Hidden{}, false); err != nil || rewritten || drop || remasked != nil {
					t.Errorf("%s widened a retained copy: %s, changed=%t drop=%t error=%v", event, remasked, rewritten, drop, err)
				}
			}
			if !bytes.Equal(original, before) || !slices.Equal(read.ancestors, []string{"PUBA-1", "PRIV-1", "PUBB-1"}) {
				t.Errorf("%s masking changed the original stored payload or decoded chain", event)
			}
		})
	}
}

func TestAnUnrelatedEventDoesNotAcquireAClaimAncestorMask(t *testing.T) {
	t.Parallel()
	read, err := ReadIssues("project.created", []byte(`{"ancestors":["PRIV-1"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if payload, changed, drop, err := read.Mask("project.created", 42, Hidden{Issues: map[string]bool{"PRIV-1": true}}, true); err != nil || changed || drop || payload != nil {
		t.Fatalf("unrelated event masked: %s, changed=%t drop=%t error=%v", payload, changed, drop, err)
	}
}
