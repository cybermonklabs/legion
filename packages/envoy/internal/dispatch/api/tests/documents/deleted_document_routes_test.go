//go:build testhooks

package documents_test

type deletedDocumentAnswer int

const (
	answer410 deletedDocumentAnswer = iota + 1
	answerLive
	answerListed
)

var deletedDocumentAnswers = map[string]deletedDocumentAnswer{
	"GET /api/v1/artifacts/{id}":                             answer410,
	"PATCH /api/v1/artifacts/{id}":                           answer410,
	"POST /api/v1/artifacts/{id}/approval-requests":          answer410,
	"GET /api/v1/artifacts/{id}/asks":                        answerLive,
	"POST /api/v1/artifacts/{id}/asks":                       answer410,
	"GET /api/v1/artifacts/{id}/blocks":                      answer410,
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           answer410,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     answer410,
	"GET /api/v1/artifacts/{id}/changes":                     answer410,
	"GET /api/v1/artifacts/{id}/comments":                    answerLive,
	"POST /api/v1/artifacts/{id}/comments":                   answer410,
	"POST /api/v1/artifacts/{id}/edits":                      answer410,
	"GET /api/v1/artifacts/{id}/events":                      answerLive,
	"POST /api/v1/artifacts/{id}/plan-reviews":               answer410,
	"POST /api/v1/artifacts/{id}/rebuild":                    answer410,
	"GET /api/v1/artifacts/{id}/references":                  answerLive,
	"GET /api/v1/artifacts/{id}/reviews":                     answerLive,
	"POST /api/v1/artifacts/{id}/reviews":                    answer410,
	"GET /api/v1/artifacts/{id}/spec-form":                   answer410,
	"GET /api/v1/artifacts/{id}/subscribers":                 answer410,
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": answer410,
	"GET /api/v1/artifacts/{id}/text":                        answer410,
	"POST /api/v1/artifacts/{id}/versions":                   answer410,
	"GET /api/v1/artifacts/{id}/versions/{number}":           answer410,
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":  answer410,

	"GET /api/v1/issues/{key}/artifacts/{slug}":                     answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":              answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":   answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":              answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":  answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":           answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": answer410,
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":            answer410,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":         answer410,

	"GET /api/v1/issues/{key}/artifacts":    answerListed,
	"GET /api/v1/projects/{key}/artifacts":  answerListed,
	"GET /api/v1/issues/{key}":              answerListed,
	"GET /api/v1/issues/{key}/summary":      answerListed,
	"POST /api/v1/issues/{key}/artifacts":   answer410,
	"POST /api/v1/projects/{key}/artifacts": answer410,

	"POST /api/v1/comments/{id}/accept":   answer410,
	"POST /api/v1/comments/{id}/reject":   answer410,
	"GET /api/v1/issues/{key}/decisions":  answerListed,
	"GET /api/v1/me/documents/{id}/read":  answer410,
	"PUT /api/v1/me/documents/{id}/read":  answer410,
	"GET /api/v1/references/questions":    answer410,
	"GET /api/v1/references":              answerLive,
	"GET /api/v1/issues/{key}/references": answerLive,
	"GET /api/v1/block-links":             answerLive,
	"GET /api/v1/reference-targets":       answerLive,
	"GET /api/v1/people/{login}/nodes":    answerLive,
	"GET /api/v1/issues/{key}/comments":   answerLive,
	"GET /api/v1/issues/{key}/asks":       answerLive,
	"GET /api/v1/issues/{key}/results":    answerLive,
	"GET /api/v1/search":                  answerListed,
	"GET /api/v1/search/results":          answerListed,
	"GET /api/v1/projects/{key}/related":  answerListed,
	"POST /api/v1/projects/{key}/related": answerListed,

	// (refuseDeletedDocumentParents); the state, the settle and a pointer out of the document's own
	// (refuseDeletedStandingDocument).
	"POST /api/v1/asks/{id}/answer":                 answer410,
	"POST /api/v1/asks/{id}/decline":                answer410,
	"POST /api/v1/asks/{id}/resolve":                answer410,
	"PATCH /api/v1/asks/{id}":                       answer410,
	"POST /api/v1/issues/{key}/comments":            answer410,
	"POST /api/v1/issues/{key}/asks":                answer410,
	"POST /api/v1/issues/{key}/lenses":              answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/findings": answer410,
	"POST /api/v1/issues/{key}/risks":               answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/state":    answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/settle":   answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/pointers": answer410,
}
