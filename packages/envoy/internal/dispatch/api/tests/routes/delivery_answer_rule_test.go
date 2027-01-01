//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// The caller rule says by a member of its own what a route answers a delivery with, and the gate of
// a direct post, the sight of a side question and the pass for a token of one project read it. A
// route that refuses a person at a browser with the code of a take or of a reply, and that lacks the
// member, lets any session in.
func TestEachRouteThatRefusesAsAnAnswerToADeliverySaysWhatItAnswersWith(t *testing.T) {
	t.Parallel()
	answers := map[apicode.Code]routing.DeliveryAnswer{
		apicode.AcceptForbidden: routing.AnswersWithTake,
		apicode.ReplyForbidden:  routing.AnswersWithWords,
	}
	found := map[routing.DeliveryAnswer]int{}
	for _, route := range apptest.Table(true) {
		want := answers[route.Caller.Refusal]
		if route.Caller.Answers != want {
			t.Errorf("%s %s refuses with %s and answers a delivery with %d, want %d",
				route.Method, route.Pattern, route.Caller.Refusal.Name(), route.Caller.Answers, want)
		}
		found[want]++
	}
	if found[routing.AnswersWithTake] == 0 || found[routing.AnswersWithWords] == 0 {
		t.Errorf("the table holds %d takes and %d replies, want some of each", found[routing.AnswersWithTake], found[routing.AnswersWithWords])
	}
}
