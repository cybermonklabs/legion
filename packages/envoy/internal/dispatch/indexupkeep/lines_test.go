package indexupkeep

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// TestEachPinnedLineKeepsItsMessage: each line the upkeep writes keeps its message word for word,
// since an operator's search, the proof drivers and the deployment's two alerts match on it. Each
// renders through the server's text handler as msg="<message>", and the two warnings R11 alerts on
// render exactly level=WARN msg="dispatch: index upkeep overdue" and level=WARN msg="dispatch:
// database gauge failing", which the deployment's log filters match.
func TestEachPinnedLineKeepsItsMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ constant, want string }{
		{LineStarted, "dispatch: index upkeep started"},
		{LineRefused, "dispatch: index upkeep refused"},
		{LineRebuild, "dispatch: index upkeep rebuild"},
		{LineCleanup, "dispatch: index upkeep cleanup"},
		{LineSerialFallback, "dispatch: index upkeep serial fallback"},
		{LineSpill, "dispatch: index upkeep build will spill"},
		{LineOption, "dispatch: index upkeep option"},
		{LineGaveWay, "dispatch: index upkeep gave way"},
		{LineLeftoverDropped, "dispatch: index upkeep leftover dropped"},
		{LineCycleRestarted, "dispatch: index upkeep cycle restarted"},
		{LineNoGauge, "dispatch: index upkeep has no gauge; it starts no rebuild or cleanup vacuum"},
		{LineOverdue, "dispatch: index upkeep overdue"},
		{LineGaugeFailing, "dispatch: database gauge failing"},
	} {
		if row.constant != row.want {
			t.Errorf("a pinned line's message is %q, want %q", row.constant, row.want)
		}
	}
	render := func(level slog.Level, message string) string {
		var output logtest.Buffer
		logger := slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if len(groups) == 0 && attr.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return attr
		}}))
		logger.Log(t.Context(), level, message)
		return strings.TrimSuffix(output.String(), "\n")
	}
	for _, row := range []struct {
		message, want string
	}{
		{LineOverdue, `level=WARN msg="dispatch: index upkeep overdue"`},
		{LineGaugeFailing, `level=WARN msg="dispatch: database gauge failing"`},
	} {
		if got := render(slog.LevelWarn, row.message); got != row.want {
			t.Errorf("the warning renders %q, want %q", got, row.want)
		}
	}
	for _, message := range []string{LineStarted, LineRefused, LineRebuild, LineCleanup, LineSerialFallback, LineSpill,
		LineOption, LineGaveWay, LineLeftoverDropped, LineCycleRestarted, LineNoGauge} {
		if got := render(slog.LevelInfo, message); got != `level=INFO msg="`+message+`"` {
			t.Errorf("the line renders %q, want level=INFO msg=%q", got, message)
		}
	}
}
