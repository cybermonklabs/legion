package api

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type graphTestOptions struct {
	// referencesBound is the bound an issue's references read runs under
	// (server.referencesBound); zero is testReferencesClosureBound. A test of the bound itself
	// passes referencesClosureBound.
	referencesBound time.Duration
	// questionMapETagKeys overrides the derived AES-256 keys for question-map ETags. Nil uses
	// testSigningKey.Derive(QuestionMapETagKeyInfo).
	questionMapETagKeys [][]byte
	// questionBlocksCache replaces the server's parsed-blocks cache for tests that isolate
	// per-server cache counters. Nil keeps the one register gives every server,
	// refs.DefaultQuestionBlocksCache().
	questionBlocksCache *refs.QuestionBlocksCache
	// questionMapHooks installs synchronization hooks inside readSourceQuestionMap for snapshot tests.
	questionMapHooks *questionMapReadHooks
	// graphExcerptLogs is where the reference graph's read logs its excerpts' task-form comments
	// (server.graphExcerptLogs); nil is the default logger. A test that counts a read's events
	// passes a logger of its own, so it runs beside the others.
	graphExcerptLogs *slog.Logger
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

func graphTestQuestionMaps(options graphTestOptions, served *server) {
	if options.questionBlocksCache != nil {
		served.questionBlocksCache = options.questionBlocksCache
	}
	served.questionMapHooks = options.questionMapHooks
	served.graphExcerptLogs = options.graphExcerptLogs
}
