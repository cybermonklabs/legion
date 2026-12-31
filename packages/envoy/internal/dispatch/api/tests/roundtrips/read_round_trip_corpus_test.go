//go:build testhooks

package roundtrips_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
)

// openRoundTripPart opens the 1,000-item corpus through one part of its fill, behind a server.
//
// The cases below open api_round_trips_test and api_round_trips_threads_test, three in each. Each
// makes the template of the next part (roundTripCorpusParts), so no case of a target pays for the
// whole fill. Go runs a package's cases in the order of its files' names, and this file's name
// sorts before the files of the cases that count reads.
func openRoundTripPart(t *testing.T, part int) (http.Handler, threadCorpus) {
	t.Helper()
	database := openRoundTripCorpusPart(t, 1000, part)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Settle: time.Hour})
	return handler, roundTripSeedOf(t, 1000).c
}

//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheFirstPartOfTheRoundTripCorpusHoldsTheLongAsksRepliesAndWordings(t *testing.T) {
	handler, corpus := openRoundTripPart(t, 1)
	read := apitest.RoundTripSeedRead[askroutes.AskRead](t, handler, "/api/v1/asks/"+corpus.ask)
	apitest.RequireSeedCount(t, "long-ask replies", len(read.Replies), 1000)
	apitest.RequireSeedCount(t, "long-ask edits", len(read.Edits), 1000)
}

//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheSecondPartOfTheRoundTripCorpusHoldsTheListedAsks(t *testing.T) {
	handler, corpus := openRoundTripPart(t, 2)
	requireRoundTripListedAsksHold(t, handler, corpus, 1000, func(path string) string { return path })
}

//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheThirdPartOfTheRoundTripCorpusHoldsTheLongAsksAnswers(t *testing.T) {
	handler, corpus := openRoundTripPart(t, 3)
	read := apitest.RoundTripSeedRead[askroutes.AskRead](t, handler, "/api/v1/asks/"+corpus.ask)
	apitest.RequireSeedCount(t, "long-ask answers", len(read.Answers), 1000)
}

//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheFirstPartOfTheRoundTripCorpusHoldsTheCommentThread(t *testing.T) {
	handler, corpus := openRoundTripPart(t, 1)
	comments := apitest.RoundTripSeedRead[core.CommentReadForTest](t, handler, "/api/v1/comments/"+corpus.comment)
	apitest.RequireSeedCount(t, "comment thread replies", len(comments.Replies), 1000)
}

//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheSecondPartOfTheRoundTripCorpusHoldsTheInbox(t *testing.T) {
	handler, _ := openRoundTripPart(t, 2)
	requireRoundTripInboxHolds(t, handler, 1000, func(path string) string { return path })
}

//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheThirdPartOfTheRoundTripCorpusHoldsThePersonalThreads(t *testing.T) {
	handler, _ := openRoundTripPart(t, 3)
	threads := apitest.GetMyReplies(t, handler, "alice", "?kind=reply,agent")
	apitest.RequireSeedCount(t, "personal reply and agent threads", len(threads.Rows), 2000)
}
