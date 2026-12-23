package api

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type serverQuestionsState struct {
	questionMapSeal     questionMapETagSeal
	questionBlocksCache *refs.QuestionBlocksCache
	// owedVersionTexts caches parsed stored blocks for references with an owed index
	// (owedBlockText) and for pinned results (resolveCheckPin). Its zero value gives each
	// server, including each test server, its own empty cache.
	owedVersionTexts refs.VersionTexts
	questionMapHooks *questionMapReadHooks
	graphExcerptLogs *slog.Logger
}
