package wirecapture

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

// catchupQueueGroup is the queue group envoy-catchup serves each of its endpoints in
// (internal/catchup's queueGroup).
const catchupQueueGroup = "envoy-catchup"

// servedCatchupEndpoints are the indexes in endpoints, the wildcard subjects the capture knows how
// to ask, of those the catch-up program whose record is operations subscribed in its service's
// queue group, in endpoints' order. So the catch-up step asks only what the program under test
// serves, as its own subscriptions show, and an endpoint keeps its index, and so its request id,
// whichever others the program serves.
func servedCatchupEndpoints(endpoints []string, operations []wirerecord.Operation) []int {
	subscribed := map[string]bool{}
	for _, operation := range operations {
		if operation.Direction == "client" && operation.Verb == "SUB" && operation.Queue == catchupQueueGroup {
			subscribed[operation.Subject] = true
		}
	}
	var served []int
	for i, endpoint := range endpoints {
		if subscribed[endpoint] {
			served = append(served, i)
		}
	}
	return served
}

// A program built before an endpoint existed, as the move-only split's catch-up programs serve no
// inherited endpoint, is asked none of it, and the endpoints it does serve keep their indexes.
func TestTheCatchupStepAsksOnlyTheEndpointsTheProgramServes(t *testing.T) {
	t.Parallel()
	endpoints := []string{
		"envoy.catchup.v1.tail.session.*.*",
		"envoy.catchup.v1.inherited.session.*.*",
		"envoy.catchup.v1.read.session.*.*",
		"envoy.catchup.v1.read.daemon.*",
		"envoy.catchup.v1.replay.operator.*",
	}
	subscriptions := func(queue string, subjects ...string) []wirerecord.Operation {
		operations := []wirerecord.Operation{{Step: "startup", Connection: 1, Direction: "client", Verb: "SUB", Subject: "$SRV.INFO", SID: "1"}}
		for i, subject := range subjects {
			operations = append(operations, wirerecord.Operation{Step: "startup", Connection: 1, Direction: "client", Verb: "SUB", Subject: subject, Queue: queue, SID: strconv.Itoa(i + 2)})
		}
		return operations
	}
	without := func(subject string) []string {
		return slices.DeleteFunc(slices.Clone(endpoints), func(each string) bool { return each == subject })
	}
	for _, tc := range []struct {
		name       string
		operations []wirerecord.Operation
		want       []int
	}{
		{"every endpoint", subscriptions(catchupQueueGroup, append(slices.Clone(endpoints), "envoy.catchup.v1.read.>")...), []int{0, 1, 2, 3, 4}},
		{"no inherited endpoint", subscriptions(catchupQueueGroup, without("envoy.catchup.v1.inherited.session.*.*")...), []int{0, 2, 3, 4}},
		{"inherited outside the service's queue group", append(subscriptions(catchupQueueGroup, without("envoy.catchup.v1.inherited.session.*.*")...),
			subscriptions("", "envoy.catchup.v1.inherited.session.*.*")...), []int{0, 2, 3, 4}},
		{"no subscription", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := servedCatchupEndpoints(endpoints, tc.operations); !slices.Equal(got, tc.want) {
				t.Fatalf("served endpoints %v, want %v", got, tc.want)
			}
		})
	}
}
