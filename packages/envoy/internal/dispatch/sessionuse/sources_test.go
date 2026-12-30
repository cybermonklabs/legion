package sessionuse

import (
	"encoding/json"
	"testing"
)

func TestContentSourcesNeverTreatMissingOrPartialAsClean(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body     string
		complete bool
		count    int
	}{
		{`{}`, false, 0},
		{`{"transcriptSources":{"kind":"none"}}`, true, 0},
		{`{"transcript_sources":{"kind":"sessions","sessions":["parent","parent","root"]}}`, true, 2},
		{`{"transcriptSources":{"kind":"incomplete","sessions":["parent"]}}`, false, 1},
		{`{"transcriptSources":{"kind":"none","sessions":["hidden"]}}`, false, 1},
		{`{"transcriptSources":{"kind":"sessions","sessions":[]}}`, false, 0},
		{`{"transcriptSources":{"kind":"none"},"transcript_sources":{"kind":"sessions","sessions":["hidden"]}}`, false, 1},
	} {
		t.Run(row.body, func(t *testing.T) {
			source := ContentSources(json.RawMessage(row.body))
			if source.Complete() != row.complete || len(source.Sessions) != row.count {
				t.Fatalf("sources = %#v, want complete=%t and %d named", source, row.complete, row.count)
			}
		})
	}
}
