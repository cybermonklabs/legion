package listenerwire

import (
	"encoding/json"
	"slices"
	"unicode/utf8"
)

const TranscriptSourceLimit = 100
const TranscriptSourceChars = 200

// TranscriptSources is a producer's statement about all sessions whose words its transcript holds.
// Missing and incomplete statements keep known sources without claiming that there are no others.
type TranscriptSources struct {
	Kind string `json:"kind"`
	Sessions []string `json:"sessions,omitempty"`
}

func (s TranscriptSources) Complete() bool { return s.Kind == "none" || s.Kind == "sessions" }

func transcriptSourceChars(name string) int {
	chars := 0
	for _, r := range name {
		chars++
		if r > 0xffff { chars++ }
	}
	return chars
}

func ParseTranscriptSources(raw json.RawMessage) TranscriptSources {
	var source TranscriptSources
	if json.Unmarshal(raw, &source) != nil { return TranscriptSources{Kind: "incomplete", Sessions: []string{}} }
	whole := source.Kind == "none" && len(source.Sessions) == 0 || source.Kind == "sessions" && len(source.Sessions) != 0
	result := TranscriptSources{Kind: "sessions", Sessions: make([]string, 0, min(len(source.Sessions), TranscriptSourceLimit))}
	for _, name := range source.Sessions {
		if slices.Contains(result.Sessions, name) { continue }
		if name == "" || !utf8.ValidString(name) || transcriptSourceChars(name) > TranscriptSourceChars || len(result.Sessions) == TranscriptSourceLimit {
			whole = false
			continue
		}
		result.Sessions = append(result.Sessions, name)
	}
	if !whole { result.Kind = "incomplete" } else if len(result.Sessions) == 0 { result.Kind, result.Sessions = "none", nil }
	return result
}

func CanonicalTranscriptSources(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 { return nil }
	source := ParseTranscriptSources(raw)
	body, _ := json.Marshal(source)
	return body
}

// Merge keeps producer order and all names that fit; exceeding the producer's bound never becomes a complete statement.
func (s TranscriptSources) Merge(other TranscriptSources) TranscriptSources {
	result := TranscriptSources{Kind: "sessions", Sessions: slices.Clone(s.Sessions)}
	whole := s.Complete() && other.Complete()
	for _, name := range other.Sessions {
		if slices.Contains(result.Sessions, name) { continue }
		if len(result.Sessions) == TranscriptSourceLimit { whole = false; continue }
		result.Sessions = append(result.Sessions, name)
	}
	if !whole { result.Kind = "incomplete" } else if len(result.Sessions) == 0 { result.Kind = "none" }
	return result
}
