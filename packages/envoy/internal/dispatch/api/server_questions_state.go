//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func registerQuestionsState(s *server, deps core.Deps) {
	s.QuestionMapSeal = newQuestionMapETagSeal(deps.QuestionMapETagKeys)
	s.QuestionBlocksCache = refs.DefaultQuestionBlocksCache()
}
