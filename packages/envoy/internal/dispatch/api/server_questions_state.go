package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func registerQuestionsState(s *server, deps core.Deps) {
	s.QuestionMapSeal = graph.NewQuestionMapETagSeal(deps.QuestionMapETagKeys)
	s.QuestionBlocksCache = refs.DefaultQuestionBlocksCache()
}
