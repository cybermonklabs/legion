package api

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

type serverQuestionsState struct {
	questionMapSeal     questionMapETagSeal
	questionBlocksCache *refs.QuestionBlocksCache
	owedVersionTexts    refs.VersionTexts
	questionMapHooks    *questionMapReadHooks
	graphExcerptLogs    *slog.Logger
}
