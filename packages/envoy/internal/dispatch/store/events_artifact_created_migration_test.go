package store

import "testing"

// artifactCreatedIndexVersion builds events_artifact_created, the partial index of
// (issue_key, payload->'artifact'->>'id') over the artifact.created events, which graphcensus's
// ownLiveStatement and ownCreateEvent read a document's own create event through.
const artifactCreatedIndexVersion = 20261209040244

// The census admits the index migration of events at any size of the table. It is one marked,
// non-unique CREATE INDEX CONCURRENTLY IF NOT EXISTS, and no migration pending before it takes the
// concurrent index exemption away, so over a database at the version before it, with the limit at
// one byte, it touches events alone, which is over the limit, has no refusal and carries the
// exemption. Only its entry is read, never the verdict of the whole set, for the reason
// TestCensusAdmitsTheSplitProjectKeyMigrationsAndRefusesTheOldIndexShape gives.
func TestCensusAdmitsTheArtifactCreatedIndexAtAnyTableSize(t *testing.T) {
	t.Parallel()
	_, entries := indexCensus(t, "events", migrationBefore(t, artifactCreatedIndexVersion), artifactCreatedIndexVersion, artifactCreatedIndexVersion)
	if entry := entries[artifactCreatedIndexVersion]; len(entry.Refusals) != 0 || !entry.ConcurrentIndex {
		t.Errorf("%s at a table limit of 1 byte: refusals %q, concurrent index %v; want no refusal and the concurrent build admitted",
			entry.Migration.Name, entry.Refusals, entry.ConcurrentIndex)
	}
}
