package api

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type serverQuestionsState struct {
	questionMapSeal        questionMapETagSeal
	questionBlocksCache    *refs.QuestionBlocksCache
	owedVersionTexts       refs.VersionTexts
	questionMapHooks       *questionMapReadHooks
	referenceReadHooks     *referenceReadHooks
	graphExcerptLogs       *slog.Logger
	referencesBound        time.Duration
	betweenPersonPageReads func()
}

func registerQuestionsState(s *server, deps Deps) {
	s.questionMapSeal = newQuestionMapETagSeal(deps.QuestionMapETagKeys)
	s.questionBlocksCache = refs.DefaultQuestionBlocksCache()
}
