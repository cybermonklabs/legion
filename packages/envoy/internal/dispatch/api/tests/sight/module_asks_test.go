//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/asks/{id}/rewrite":                 "it is null until a model rewords a question, and no planted question was reworded; TestAFinalRouteStreamsAndHidesAsTheReplacedOne shows that a hidden question's rewrite answers as a missing one's",
	"GET /api/v2/asks/{id}/rewrites/stream":         "it says something only while a model rewords a question; TestARunningRewriteStreamIsRefusedToACallerWhoCannotReadTheAsk shows that a hidden question's stream answers as a missing one then",
	"GET /api/v2/me/asks/waiting-count":             "the number of entries of the caller's Inbox, which this walk reads; TestTheCountReadsAgreeWithTheInbox holds the two together",
	"GET /api/v2/projects/{key}/asks/waiting-count": "a number of the one project that the call names; TestTheCountReadsAgreeWithTheInbox holds it to the Inbox, which this walk reads",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/asks: a source's question map":                              true,
	"GET /api/v2/asks: waiting on me, with the thread and the mark":          true,
	"GET /api/v2/related-check-stats":                                        true,
	"GET /api/v2/asks":                                                       false,
	"GET /api/v2/asks: read by a person who does not see a private project":  false,
	"GET /api/v2/asks: read by a token that does not name a private project": false,
	"GET /api/v2/me/answers":                                                 false,
	"GET /api/v2/me/asks/by-session":                                         false,
	"GET /api/v2/me/asks/waiting-count":                                      false,
})
