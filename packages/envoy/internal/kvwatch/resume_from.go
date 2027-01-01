package kvwatch

import "github.com/cybermonklabs/legion/packages/envoy/internal/bus"

// The conditions under which a watch reads its bucket in full again after it moved to a new
// connection, each the text ResumeFrom answers.
const (
	GapNoRead      = "the watch has not read the bucket in full"
	GapRecreated   = "the bucket's stream was made again"
	GapWentBack    = "the stream's last sequence is below the last revision the watch read"
	GapEmptied     = "the stream holds no message, so records the watch read may have been purged"
	GapRemoved     = "the stream no longer holds every revision after the last one the watch read"
	GapMaxAgeGrown = "the bucket's MaxAge grew, so it can hold records the watch forgot"
)

// ResumeFrom decides whether a watch that moved to a new connection resumes or reads its bucket in
// full. followed is the stream the watch last followed whole: its creation time and its MaxAge, or
// no creation time when the watch has read nothing in full. current is a read of the stream made
// before the new watch is created, and through is the last revision the watch read. It answers the
// revision to resume from, through+1, when the stream still holds every revision since then: the
// same stream, not gone back below through, not emptied, no revision after through removed, and no
// longer MaxAge that brings back records the watch forgot. Otherwise it answers 0 and the condition
// that failed, and the watch reads in full.
//
// A resume sees each write, delete and purge marker after through. It cannot see a stream purge
// that removed revisions up to through and was followed by later writes, nor a message removed
// from inside the stream: a caller drops what it holds below the stream's first sequence when it
// attaches (cistore.RecordRevisions does), and an interior removal stays in the watch until the
// record outlives the MaxAge. Nor can it see a stream that went back below through and was written
// past through again between two of its reads, since no read found the stream short. A loss that
// a read did find stays found once later writes have grown the stream past through again: a caller
// reads in full before it resumes again after any gap that Lasting reports
// (cistore.RecordRevisions does).
func ResumeFrom(followed, current bus.StreamState, through uint64) (from uint64, gap string) {
	switch {
	case followed.Created.IsZero():
		return 0, GapNoRead
	case !current.Created.Equal(followed.Created):
		return 0, GapRecreated
	case current.LastSeq < through:
		return 0, GapWentBack
	case through > 0 && current.Msgs == 0:
		return 0, GapEmptied
	case current.FirstSeq > through+1:
		return 0, GapRemoved
	case followed.MaxAge > 0 && (current.MaxAge == 0 || current.MaxAge > followed.MaxAge):
		return 0, GapMaxAgeGrown
	}
	return through + 1, ""
}

// Lasting reports whether gap, a condition ResumeFrom answered, holds until the watch has read its
// bucket in full, whatever a later read of the stream shows. Each gap but a grown MaxAge can leave
// the watch holding a record the stream lost, or missing one it was never handed, and writes after
// a loss can grow the stream past through again, where ResumeFrom finds no gap. ResumeFrom answers
// a grown MaxAge only where the stream lost no revision, so a watch that finds the MaxAge back may
// resume.
func Lasting(gap string) bool {
	return gap != "" && gap != GapMaxAgeGrown
}
