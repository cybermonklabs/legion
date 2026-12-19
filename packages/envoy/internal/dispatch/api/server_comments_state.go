package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serverCommentsState holds comment-write, comment-delivery and comment-list state.
type serverCommentsState struct {
	// beforeCommentCommit runs on a comment write's own request, once the comment, its node and
	// every event it appended are written and before its transaction commits, with those events;
	// its error stands in for the commit failing, so the route answers it and rolls the write
	// back. Only a test sets it: it is how a case holds a write open after its events are
	// appended, to read whether any of them reaches a subscriber before the commit, and how it
	// ends one in a rollback.
	beforeCommentCommit func(ctx context.Context, events []model.Event) error
	// mentionLookupBound replaces mentionLookupTimeout, the bound on each try of each listener
	// lookup a comment's creation makes, for the target that lookup is of (commentLookupBound);
	// nil, which every server the deployment builds leaves it, keeps mentionLookupTimeout for every
	// target. Only a test sets it, so which of a comment's lookups that bound ends and which the
	// listener's answer ends is the test's choice rather than a race between a loaded machine and
	// 250 ms of wall clock. It is called as each lookup try starts, on that try's own goroutine,
	// just before the try's bound begins, so a test may block in it to hold the start of a lookup
	// (TestAListenerThatAnswersNoLookupDelaysARoutedCommentByOneTimeoutAtMost does).
	mentionLookupBound func(target string) time.Duration
	// mentions sends comment mentions after their comment's response (comment_mention_sender.go),
	// on every server register mounts.
	mentions *mentionSender
	// commentLists keeps each comment list a read built, so the next build reads only the comments
	// written since (comment_list_rows.go).
	commentLists *commentListCache
	// deliveryAcceptLatency measures how long a delivery attempt took to be accepted.
	deliveryAcceptLatency *metrics.Histogram
}

const deliveryAcceptSeconds = "envoy_dispatch_delivery_accept_seconds"

func registerDeliveryAcceptLatency(registry *metrics.Registry) *metrics.Histogram {
	if registry == nil {
		return nil
	}
	return registry.NewHistogram(
		deliveryAcceptSeconds, "Seconds from a Dispatch delivery attempt's creation to acceptance.",
		[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60})
}

func registerCommentListsState(s *server, memory int64) {
	s.commentLists = newCommentListCache(memorybudget.Share(memory, commentListCacheBytes, memorybudget.Ceiling))
}

func registerMentionsState(s *server, deps Deps) {
	s.mentions = s.startMentionSender()
	s.registerHeldGauges(deps.Metrics)
}

func registerDeliveryAcceptState(s *server, deps Deps) {
	s.deliveryAcceptLatency = registerDeliveryAcceptLatency(deps.Metrics)
}
