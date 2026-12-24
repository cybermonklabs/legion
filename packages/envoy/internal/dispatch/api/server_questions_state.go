package api

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type serverQuestionsState struct {
	questionMapSeal     questionMapETagSeal
	questionBlocksCache *refs.QuestionBlocksCache
	owedVersionTexts    refs.VersionTexts
	questionMapHooks    *questionMapReadHooks
	referenceReadHooks  *referenceReadHooks
	graphExcerptLogs    *slog.Logger
}
