package api

import (
	"cmp"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type graphTestOptions struct {
	referencesBound     time.Duration
	questionMapETagKeys [][]byte
	questionBlocksCache *refs.QuestionBlocksCache
	questionMapHooks    *questionMapReadHooks
	graphExcerptLogs    *slog.Logger
	referenceReadGate   func(http.Handler) http.Handler
}

func graphTestInput(options graphTestOptions) GraphDepsInput {
	questionMapKeys := options.questionMapETagKeys
	if questionMapKeys == nil {
		questionMapKeys = testSigningKey.Derive(QuestionMapETagKeyInfo)
	}
	return GraphDepsInput{QuestionMapETagKeys: questionMapKeys}
}

func graphTestServed(options graphTestOptions, served *server) {
	served.referencesBound = cmp.Or(options.referencesBound, testReferencesClosureBound)
}

func graphTestQuestionMaps(options graphTestOptions, served *server, logs *slog.Logger) {
	if options.questionBlocksCache != nil {
		served.questionBlocksCache = options.questionBlocksCache
	}
	served.questionMapHooks = options.questionMapHooks
	served.graphExcerptLogs = cmp.Or(options.graphExcerptLogs, logs)
}
