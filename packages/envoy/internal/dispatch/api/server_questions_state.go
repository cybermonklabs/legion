package api

import "github.com/sjawhar/envoy/internal/dispatch/refs"

// serverQuestionsState holds question-map ETag sealing, parsed blocks and test hooks.
type serverQuestionsState struct {
	// questionMapSeal seals and opens GET /api/v1/references/questions ETags from
	// Deps.QuestionMapETagKeys (question_map_etag.go).
	questionMapSeal questionMapETagSeal
	// questionBlocksCache is the parsed-blocks cache the question-map reads keep version blocks in:
	// refs.DefaultQuestionBlocksCache(), the process's own, or a test's own that isolates one
	// server's cache counters.
	questionBlocksCache *refs.QuestionBlocksCache
	// owedVersionTexts holds the parses the references reads of a block of a document whose block
	// index is owed make (owedBlockText, refs.KeepUnchangedVersion), for the life of the process. Its
	// zero value holds none, so every server, each test's own among them, starts with an empty
	// one of its own.
	owedVersionTexts refs.VersionTexts
	// questionMapHooks holds test-only synchronization hooks inside readSourceQuestionMap; nil in
	// production.
	questionMapHooks *questionMapReadHooks
}
