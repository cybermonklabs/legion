//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/asks/{id}/rewrites/stream":         "it says something only while a model rewords a question; TestARunningRewriteStreamIsRefusedToACallerWhoCannotReadTheAsk shows that a hidden question's stream answers as a missing one then",
	"GET /api/v2/me/asks/waiting-count":             "the number of entries of the caller's Inbox, which this walk reads; TestTheCountReadsAgreeWithTheInbox holds the two together",
	"GET /api/v2/projects/{key}/asks/waiting-count": "a number of the one project that the call names; TestTheCountReadsAgreeWithTheInbox holds it to the Inbox, which this walk reads",
})
