//go:build unix

package wirerecord_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

func TestNormalizeBindsBuildAbbreviationToItsFullCommit(t *testing.T) {
	t.Parallel()
	const a = "473b73fb91abd3069cfa7be8e4a2255702d5d6bc"
	const b = "8900f2795b5c39a0f3c8861ce75fc7e0cceeef2d"
	capture := func(full, short string, fixed []string) wirerecord.Capture {
		return wirerecord.Capture{FixedValues: fixed, Programs: map[string][]wirerecord.Operation{"program": {
			{Direction: "client", Verb: "CONNECT", Payload: `{"name":"envoy legion@` + full + `"}`},
			{Direction: "client", Verb: "PUB", Subject: "notifications.dispatch.server.started", Payload: `{"commit":"` + full + `","payload_summary":"dispatch serves ` + short + ` on every server process","unrelated_hex":"473b73f"}`},
		}}}
	}
	base := capture(a, a[:7], nil)
	normalized := wirerecord.Normalize(base).Programs["program"][1].Payload
	if !strings.Contains(normalized, `"commit":"<commit#1>"`) || !strings.Contains(normalized, "dispatch serves <commit#1> on every server process") || !strings.Contains(normalized, `"unrelated_hex":"473b73f"`) {
		t.Fatalf("commit alias or unrelated literal changed incorrectly: %s", normalized)
	}
	if differences := wirerecord.Compare(base, capture(b, b[:7], nil), wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("a consistently renamed build differs: %v", differences)
	}
	if differences := wirerecord.Compare(base, capture(b, a[:7], nil), wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("a summary no longer bound to its full commit compared equal")
	}
	pinned := wirerecord.Normalize(capture(a, a[:7], []string{a, a[:7]})).Programs["program"][1].Payload
	if !strings.Contains(pinned, a) || !strings.Contains(pinned, "dispatch serves "+a[:7]) {
		t.Fatalf("fixed commit spelling did not stay literal: %s", pinned)
	}
}

func TestNormalizeArtifactUUIDKeepsAliasesAndFixedValues(t *testing.T) {
	t.Parallel()
	const a = "f053f358-9612-43fd-9b60-95d23055e77b"
	const b = "b57d76cb-6812-4fa6-92ca-5ec953f558e5"
	const other = "01234567-89ab-cdef-0123-456789abcdef"
	capture := func(primary, related string, fixed []string) wirerecord.Capture {
		inner, err := json.Marshal(map[string]string{"primary_artifact_id": primary, "related_artifact_id": related, "unrelated_uuid": other})
		if err != nil {
			t.Fatal(err)
		}
		outer, err := json.Marshal(map[string]string{"payload": string(inner)})
		if err != nil {
			t.Fatal(err)
		}
		return wirerecord.Capture{FixedValues: fixed, Programs: map[string][]wirerecord.Operation{"program": {{Direction: "client", Verb: "PUB", Subject: "notifications.dispatch.issue.WIRE-1.issue.created", Payload: string(outer)}}}}
	}
	base := capture(a, a, nil)
	normalized := wirerecord.Normalize(base).Programs["program"][0].Payload
	if strings.Count(normalized, "<uuid#1>") != 2 || !strings.Contains(normalized, other) {
		t.Fatalf("generated aliases or an unrelated UUID changed: %s", normalized)
	}
	if differences := wirerecord.Compare(base, capture(b, b, nil), wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("a consistent artifact UUID rename differs: %v", differences)
	}
	if differences := wirerecord.Compare(base, capture(b, other, nil), wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("a split artifact UUID relationship compared equal")
	}
	pinned := wirerecord.Normalize(capture(a, a, []string{a})).Programs["program"][0].Payload
	if strings.Contains(pinned, "<uuid#") || strings.Count(pinned, a) != 2 {
		t.Fatalf("fixed UUID spelling did not stay literal: %s", pinned)
	}
}

func TestNormalizeRecognizesNestedClockFieldsWithoutChangingCounts(t *testing.T) {
	t.Parallel()
	const a = "1797136040312"
	const b = "1797136166498"
	const c = "1797136166499"
	const count = "1797136999999"
	capture := func(first, second string, fixed []string) wirerecord.Capture {
		leaf := `{"at":` + first + `,"updated_at":` + second + `,"count":` + count + `,"seq":` + count + `}`
		payload, err := json.Marshal(map[string]any{"last_seen": json.Number(first), "claimed_at": json.Number(first), "renewed_at": json.Number(first), "payload": leaf})
		if err != nil {
			t.Fatal(err)
		}
		stored, err := json.Marshal(map[string]any{"message": map[string]string{"data": base64.StdEncoding.EncodeToString(payload)}})
		if err != nil {
			t.Fatal(err)
		}
		return wirerecord.Capture{FixedValues: fixed, Programs: map[string][]wirerecord.Operation{"program": {
			{Direction: "client", Verb: "PUB", Subject: "$KV.envoy_roles.wire-reader", Payload: string(payload)},
			{Direction: "server", Verb: "MSG", Subject: "_INBOX.reply", Payload: string(stored)},
		}}}
	}
	base := capture(a, a, nil)
	normalized := wirerecord.Normalize(base)
	for _, operation := range normalized.Programs["program"] {
		if strings.Count(operation.Payload, "<time#1>") != 5 || strings.Count(operation.Payload, count) != 2 {
			t.Fatalf("nested clock normalization changed a count or missed a clock: %s", operation.Payload)
		}
	}
	if differences := wirerecord.Compare(base, capture(b, b, nil), wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("consistent nested clock rename differs: %v", differences)
	}
	if differences := wirerecord.Compare(base, capture(b, c, nil), wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("a split clock relationship compared equal")
	}
	for _, operation := range wirerecord.Normalize(capture(a, a, []string{a})).Programs["program"] {
		if strings.Contains(operation.Payload, "<time#") || strings.Count(operation.Payload, a) != 5 {
			t.Fatalf("a fixed time spelling changed: %s", operation.Payload)
		}
	}
}
