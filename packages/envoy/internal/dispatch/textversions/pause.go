package textversions

import "github.com/sjawhar/envoy/internal/dispatch/sessionanswers"

// The lines the keyword fill's pause (filler.pause, sessionanswers.Pause) logs: one as it begins,
// one as it ends. Each names the threshold it holds to by its attributes, slow_read
// (sessionanswers.SlowRead) and slow_within (sessionanswers.SlowWithin), so its text stays the same
// when they change.
const (
	pausedMessage    = "dispatch: the keyword fill paused: an answers read took longer than slow_read within the last slow_within, or has run longer than that"
	continuesMessage = "dispatch: the keyword fill continues: no answers read has taken or run longer than slow_read for slow_within"
)

// keywordPauseLines is the keyword fill's own words for the pause it shares with the BM25 counts
// fill (sessionanswers.Pause).
var keywordPauseLines = sessionanswers.PauseLines{Paused: pausedMessage, Continues: continuesMessage}
