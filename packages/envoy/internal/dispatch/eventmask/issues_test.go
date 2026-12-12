package eventmask

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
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

func TestNeedsUsesTheHiddenBlockerMask(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"issue.created", "issue.updated", "issue.closed"} {
		for _, original := range []string{
			`{"needs":["PRIV-1"],"unknown":"keep"}`,
			`{"needs":["PRIV-1","PUBA-1"],"blocked_by":["PRIV-1","PUBA-1"],"unknown":"keep"}`,
		} {
			read, err := ReadIssues(event, []byte(original))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(read.Issues, "PRIV-1") {
				t.Fatalf("%s reads no hidden needs target: %v", event, read.Issues)
			}
			for _, shared := range []bool{false, true} {
				payload, changed, drop, err := read.Mask(event, 42, Hidden{Issues: map[string]bool{"PRIV-1": true}}, shared)
				if err != nil || !changed || drop {
					t.Fatalf("%s needs mask: changed=%t drop=%t error=%v", event, changed, drop, err)
				}
				var got struct {
					Needs     []string `json:"needs"`
					BlockedBy []string `json:"blocked_by"`
					Withheld  []string `json:"withheld"`
					Unknown   string   `json:"unknown"`
				}
				if err := json.Unmarshal(payload, &got); err != nil {
					t.Fatal(err)
				}
				want := []string{}
				if read.blockedBy != nil {
					want = []string{"PUBA-1"}
				}
				if got.Needs == nil || !slices.Equal(got.Needs, want) || bytes.Contains(payload, []byte("PRIV-1")) {
					t.Errorf("%s needs names a hidden blocker or loses its array: %s, want %v", event, payload, want)
				}
				if !slices.Equal(got.BlockedBy, want) || got.Unknown != "keep" {
					t.Errorf("%s changed fields beyond its hidden dependencies: %s", event, payload)
				}
				if slices.Contains(got.Withheld, "needs") != shared {
					t.Errorf("%s withheld = %v, want needs marker=%t", event, got.Withheld, shared)
				}
			}
			kept, err := json.Marshal(read.members)
			if err != nil || !bytes.Contains(kept, []byte("PRIV-1")) {
				t.Errorf("%s mask changed the stored needs: %s, error=%v", event, kept, err)
			}
		}
	}
}

func TestAttributionReasonsKeepOnlyInputsWhoseIssuesAreVisible(t *testing.T) {
	t.Parallel()
	const event = "issue.pull_request_attribution_changed"
	for _, row := range []struct {
		name, from, to, reason string
		hidden                 map[string]bool
		omit                   bool
	}{
		{"visible old and hidden new", "PUBA-1", "PRIV-1", `"PRIV-1 mentioned in the title"`, map[string]bool{"PRIV-1": true}, true},
		{"visible endpoints and hidden third citation", "PUBA-1", "PUBA-2", `"the body's trailer \"Dispatch: PUBA-2 PRIV-1\""`, map[string]bool{"PRIV-1": true}, true},
		{"hidden key inside a branch in mixed case", "PUBA-1", "PUBA-2", `"the head branch topic/prIv-1"`, map[string]bool{"PRIV-1": true}, true},
		{"hidden third key inside a lower-case branch", "PUBA-1", "PUBA-2", `"the head branch fix/puba-2-priv-1"`, map[string]bool{"PRIV-1": true}, true},
		{"all named issues visible", "PUBA-1", "PUBA-2", `"the body's trailer \"Dispatch: PUBA-2 PUBA-3\""`, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			original := []byte(`{"from":"` + row.from + `","to":"` + row.to + `","reason":` + row.reason + `,"source":"title_body","unknown":"keep"}`)
			before := bytes.Clone(original)
			read, err := ReadIssues(event, original)
			if err != nil {
				t.Fatal(err)
			}
			if row.name == "visible endpoints and hidden third citation" && !slices.Contains(read.Issues, "PRIV-1") {
				t.Fatalf("the visibility batch has no key of the reason's hidden citation: %v", read.Issues)
			}
			for _, shared := range []bool{false, true} {
				payload, rewritten, drop, err := read.Mask(event, 42, Hidden{Issues: row.hidden}, shared)
				if err != nil || drop || rewritten != row.omit {
					t.Fatalf("reason mask: rewritten=%t drop=%t error=%v, want omitted=%t", rewritten, drop, err, row.omit)
				}
				if !rewritten {
					payload = original
				}
				var got map[string]json.RawMessage
				if err := json.Unmarshal(payload, &got); err != nil {
					t.Fatal(err)
				}
				reason, present := got["reason"]
				if present == row.omit || (!row.omit && !bytes.Equal(reason, []byte(row.reason))) {
					t.Errorf("reason presence=%t bytes=%s, want omitted=%t and kept bytes=%s", present, reason, row.omit, row.reason)
				}
				var withheld []string
				if err := json.Unmarshal(got["withheld"], &withheld); len(got["withheld"]) != 0 && err != nil {
					t.Fatal(err)
				}
				if slices.Contains(withheld, "reason") != (shared && row.omit) {
					t.Errorf("withheld=%v, want reason marker=%t", withheld, shared && row.omit)
				}
				if string(got["unknown"]) != `"keep"` || string(got["source"]) != `"title_body"` {
					t.Errorf("mask changed fields beyond the hidden attribution: %s", payload)
				}
			}
			if !bytes.Equal(original, before) || !bytes.Equal(read.members["reason"], []byte(row.reason)) {
				t.Error("reason mask changed the stored payload")
			}
		})
	}
}

func TestAttributionReasonsTreatHiddenAndMissingKeysAlike(t *testing.T) {
	t.Parallel()
	for _, shared := range []bool{false, true} {
		var first []byte
		for _, key := range []string{"priv-1", "nope-1", "utf-8", "sha-256", "iso-8601"} {
			original := []byte(`{"from":"PUBA-1","to":"PUBA-2","reason":"the head branch fix/puba-2-` + key + `","source":"branch"}`)
			read, err := ReadIssues("issue.pull_request_attribution_changed", original)
			if err != nil {
				t.Fatal(err)
			}
			canonical := strings.ToUpper(key)
			if !slices.Contains(read.Issues, "PUBA-2") || !slices.Contains(read.Issues, canonical) {
				t.Fatalf("reason's complete upper-case key list = %v, want PUBA-2 and %s", read.Issues, canonical)
			}
			payload, rewritten, drop, err := read.Mask("issue.pull_request_attribution_changed", 42, Hidden{Issues: map[string]bool{canonical: true}}, shared)
			if err != nil || !rewritten || drop {
				t.Fatalf("mask %s: rewritten=%t drop=%t error=%v", key, rewritten, drop, err)
			}
			if bytes.Contains(payload, []byte(`"reason"`)) && !shared {
				t.Errorf("unseen key %s leaves its reason in %s", key, payload)
			}
			if first == nil {
				first = payload
			} else if !bytes.Equal(first, payload) {
				t.Errorf("key %s answers %s, want the hidden issue's %s", key, payload, first)
			}
		}
	}
}

func TestAnUnreadableAttributionReasonFailsBeforeDelivery(t *testing.T) {
	t.Parallel()
	if _, err := ReadIssues("issue.pull_request_attribution_changed", []byte(`{"from":"PUBA-1","to":"PUBA-2","reason":42}`)); err == nil {
		t.Fatal("an unreadable attribution reason was accepted without judging the keys it names")
	}
}
