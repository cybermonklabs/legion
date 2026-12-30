package listenerwire

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestTranscriptSourcesPreserveProducerBoundsAndIncompleteNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		body string
		want TranscriptSources
	}{
		{"missing", ``, TranscriptSources{Kind: "incomplete", Sessions: []string{}}},
		{"none", `{"kind":"none"}`, TranscriptSources{Kind: "none"}},
		{"duplicate", `{"kind":"sessions","sessions":["parent","parent","root"]}`, TranscriptSources{Kind: "sessions", Sessions: []string{"parent", "root"}}},
		{"partial", `{"kind":"incomplete","sessions":["parent"]}`, TranscriptSources{Kind: "incomplete", Sessions: []string{"parent"}}},
		{"contradictory none", `{"kind":"none","sessions":["parent"]}`, TranscriptSources{Kind: "incomplete", Sessions: []string{"parent"}}},
		{"bmp at limit", `{"kind":"sessions","sessions":["`+strings.Repeat("界", 200)+`"]}`, TranscriptSources{Kind: "sessions", Sessions: []string{strings.Repeat("界", 200)}}},
		{"utf16 at limit", `{"kind":"sessions","sessions":["`+strings.Repeat("😀", 100)+`"]}`, TranscriptSources{Kind: "sessions", Sessions: []string{strings.Repeat("😀", 100)}}},
		{"utf16 past limit", `{"kind":"sessions","sessions":["parent","`+strings.Repeat("😀", 101)+`"]}`, TranscriptSources{Kind: "incomplete", Sessions: []string{"parent"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := ParseTranscriptSources(json.RawMessage(row.body))
			if got.Kind != row.want.Kind || !slices.Equal(got.Sessions, row.want.Sessions) {
				t.Fatalf("sources=%+v, want %+v", got, row.want)
			}
		})
	}
	first := TranscriptSources{Kind: "sessions"}
	for i := range 100 { first.Sessions = append(first.Sessions, strings.Repeat("a", i+1)) }
	merged := first.Merge(TranscriptSources{Kind: "sessions", Sessions: []string{"new"}})
	if merged.Kind != "incomplete" || len(merged.Sessions) != 100 { t.Fatalf("bounded merge=%+v", merged) }
}
