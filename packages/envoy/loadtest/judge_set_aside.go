package main

import (
	"fmt"
	"strings"
)

const (
	measureSetAside measureState = setAsideWord
	setAsideVerdict              = "SET ASIDE, neither a pass nor a failure"
	setAsideLine                 = "the run is set aside, so the value passes no limit"
)

func withSetAside(measures []measure, aside *setAsideSummary) []measure {
	if aside == nil {
		return measures
	}
	for i := range measures {
		if m := &measures[i]; m.Gated && (m.State == measurePass || m.State == measureLighter) {
			m.State, m.Reason = measureSetAside, joinReasons(setAsideLine, m.Reason)
		}
	}
	return measures
}

func renderSetAsideFirst(b *strings.Builder, aside *setAsideSummary) {
	if aside == nil {
		return
	}
	fmt.Fprintf(b, "**The run is set aside: it is neither a pass nor a failure.** The load program's reason (summary.json `set_aside`): %s. No limit counts as met here; a line that failed keeps its state.\n\n",
		strings.TrimSuffix(mdEscape(aside.Why), "."))
}
