package route

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyform"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const markerIDTag = "envoy-marker-id-v1"

func gapID(session string, gap native.FanoutGap, logID string, change uint64) string {
	w := copyform.NewIDWriter(markerIDTag)
	w.Text(KindGap)
	w.Text(session)
	w.Text(gap.Reason)
	w.Number(gap.Since)
	w.Text(logID)
	w.Number(change)
	if gap.LastLostLogSeq != 0 {
		w.Number(gap.LastLostLogSeq)
	}
	if gap.LogSeq != 0 {
		w.Number(gap.LogSeq)
		w.Number(uint64(gap.LogTime))
	}
	return w.Sum()
}

func projectRemovedID(session, project, writeID string) string {
	w := copyform.NewIDWriter(markerIDTag)
	w.Text(KindProjectRemoved)
	w.Text(session)
	w.Text(project)
	w.Text(writeID)
	return w.Sum()
}
