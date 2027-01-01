package topology

import "strconv"

// CatchupTopicDurables are the names of the twelve pull durables of the notification stream that are
// kept for catch-up's reads of its topics: catchup-topic-1 to catchup-topic-12. Each call returns a list
// of its own.
func CatchupTopicDurables() []string {
	names := make([]string, 12)
	for index := range names {
		names[index] = "catchup-topic-" + strconv.Itoa(index+1)
	}
	return names
}
