package route

import (
	"fmt"
	"testing"
)

func BenchmarkFollowersWithThirtyLongLists(b *testing.B) {
	var lists [][]string
	for i := range 30 {
		topics := make([]string, 266, 267)
		for n := range topics {
			topics[n] = fmt.Sprintf("notifications.dispatch.issue.P%02d-%d", (i+n)%40, i*31+n*17)
		}
		lists = append(lists, append(topics, "notifications.team.alpha"))
	}
	for b.Loop() {
		for _, topics := range lists {
			if len(MatchingTopics(topics, "notifications.team.alpha")) != 1 {
				b.Fatal("no match")
			}
		}
	}
}
