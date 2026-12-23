package textversions

import "github.com/sjawhar/envoy/internal/dispatch/sessionanswers"

const (
	pausedMessage    = "dispatch: the keyword fill paused: an answers read took longer than slow_read within the last slow_within, or has run longer than that"
	continuesMessage = "dispatch: the keyword fill continues: no answers read has taken or run longer than slow_read for slow_within"
)

var keywordPauseLines = sessionanswers.PauseLines{Paused: pausedMessage, Continues: continuesMessage}
