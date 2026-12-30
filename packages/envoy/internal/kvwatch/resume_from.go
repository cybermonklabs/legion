package kvwatch

import "github.com/sjawhar/envoy/internal/bus"

// The conditions under which a watch reads its bucket in full again after it moved to a new
// connection, each the text ResumeFrom answers.
const (
	GapNoRead      = "the watch has not read the bucket in full"
	GapRecreated   = "the bucket's stream was made again"
	GapWentBack    = "the stream's last sequence is below the last revision the watch read"
	GapRemoved     = "the stream no longer holds every revision after the last one the watch read"
	GapMaxAgeGrown = "the bucket's MaxAge grew, so it can hold records the watch forgot"
)

// ResumeFrom decides whether a watch that moved to a new connection resumes or reads its bucket in
// full. followed is the stream the watch last followed whole: its creation time and its MaxAge, or
// no creation time when the watch has read nothing in full. current is a read of the stream made
// before the new watch is created, and through is the last revision the watch read. It answers the
// revision to resume from, through+1, when the stream still holds every revision since then: the
// same stream, not gone back below through, no revision after through removed, and no longer
// MaxAge that brings back records the watch forgot. Otherwise it answers 0 and the condition that
// failed, and the watch reads in full.
func ResumeFrom(followed, current bus.StreamState, through uint64) (from uint64, gap string) {
	switch {
	case followed.Created.IsZero():
		return 0, GapNoRead
	case !current.Created.Equal(followed.Created):
		return 0, GapRecreated
	case current.LastSeq < through:
		return 0, GapWentBack
	case current.FirstSeq > through+1:
		return 0, GapRemoved
	case followed.MaxAge > 0 && (current.MaxAge == 0 || current.MaxAge > followed.MaxAge):
		return 0, GapMaxAgeGrown
	}
	return through + 1, ""
}
