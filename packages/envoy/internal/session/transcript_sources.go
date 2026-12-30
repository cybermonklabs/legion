package session

import "github.com/sjawhar/envoy/listenerwire"

func (entry *SessionEntry) stampTranscriptSources() {
	if len(entry.TranscriptSources) == 0 {
		entry.TranscriptSourcesAt = 0
		return
	}
	entry.TranscriptSources = listenerwire.CanonicalTranscriptSources(entry.TranscriptSources)
	entry.TranscriptSourcesAt = entry.UpdatedAt
}
