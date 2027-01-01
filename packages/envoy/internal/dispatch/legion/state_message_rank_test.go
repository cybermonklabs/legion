package legion

import (
	"encoding/json"
	"reflect"
	"testing"
)

const readAdmissionRank = `{"setting":"priority_first","order":["INFRA-2","INFRA-1"],"readAt":"2026-12-01T14:00:00Z","unread":null}`
const firstAdmissionRank = `{"order":[],"readAt":null,"unread":{"reason":"no decision yet","since":"2026-12-01T13:00:00Z"}}`

func assertAdmissionRankJSON(t *testing.T, got, want json.RawMessage) {
	t.Helper()
	decode := func(raw json.RawMessage) map[string]any {
		if len(raw) == 0 {
			return nil
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			t.Fatalf("rank is not an object: %s (%v)", raw, err)
		}
		return fields
	}
	if !reflect.DeepEqual(decode(got), decode(want)) {
		t.Fatalf("admission rank = %s, want %s", got, want)
	}
}
