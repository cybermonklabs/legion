package api

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// serverQuestionsState holds question-map ETag sealing, parsed blocks, the reference graph read's
// log of its excerpts and test hooks.
type serverQuestionsState struct {
	// questionMapSeal seals and opens GET /api/v1/references/questions ETags from
	// Deps.QuestionMapETagKeys (question_map_etag.go).
	questionMapSeal questionMapETagSeal
	// questionBlocksCache is the parsed-blocks cache the question-map reads keep version blocks in:
	// refs.DefaultQuestionBlocksCache(), the process's own, or a test's own that isolates one
	// server's cache counters.
	questionBlocksCache *refs.QuestionBlocksCache
	// owedVersionTexts holds the block texts of the versions the references reads of a block of a
	// document whose block index is owed parsed (owedBlockText), for the life of the process. Its
	// zero value holds none, so every server, each test's own among them, starts with an empty
	// one of its own.
	owedVersionTexts refs.VersionTexts
	// questionMapHooks holds test-only synchronization hooks inside readSourceQuestionMap; nil in
	// production.
	questionMapHooks *questionMapReadHooks
	// graphExcerptLogs is where the reference graph's read logs its excerpts' task-form comments
	// and their misses, through graphExcerptLog: nil, which every server the deployment builds
	// leaves it, logs where slog.Default() points at that line. Only a test sets it
	// (testServerOptions' graphExcerptLogs), to count a read's events on its own server while it
	// runs beside the others.
	graphExcerptLogs *slog.Logger
}

func registerQuestionsState(s *server, deps Deps) {
	s.questionMapSeal = newQuestionMapETagSeal(deps.QuestionMapETagKeys)
	s.questionBlocksCache = refs.DefaultQuestionBlocksCache()
}
