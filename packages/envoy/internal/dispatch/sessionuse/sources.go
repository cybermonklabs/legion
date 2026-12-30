package sessionuse

import (
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/listenerwire"
)

type Sources = listenerwire.TranscriptSources

func unknownSources() Sources {
	return Sources{Kind: "incomplete", Sessions: []string{}}
}

func normalizeSources(raw json.RawMessage) Sources {
	return listenerwire.ParseTranscriptSources(raw)
}

// ContentSources reads either producer spelling and keeps conflicting declarations incomplete.
func ContentSources(content json.RawMessage) Sources {
	var fields struct {
		Camel json.RawMessage `json:"transcriptSources"`
		Snake json.RawMessage `json:"transcript_sources"`
	}
	if json.Unmarshal(content, &fields) != nil {
		return unknownSources()
	}
	if len(fields.Camel) == 0 {
		return normalizeSources(fields.Snake)
	}
	camel := normalizeSources(fields.Camel)
	if len(fields.Snake) == 0 {
		return camel
	}
	snake := normalizeSources(fields.Snake)
	if camel.Kind == snake.Kind && slices.Equal(camel.Sessions, snake.Sessions) {
		return camel
	}
	merged := camel.Merge(snake)
	merged.Kind = "incomplete"
	return merged
}
