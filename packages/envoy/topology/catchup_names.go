package topology

import "strconv"

// The names of catch-up's stores and durables that no row of Declared makes: the requests stream,
// the one pull durable catch-up takes requests from, its pull durable of the notification stream's
// retirement requests, the durable of the mailbox stream that is kept for its reads of old mail,
// and the bucket of each sender's budget. The account layout places each of them but the durable
// for old mail. The records of session moves (native.TransfersBucket) are no store of catch-up's: it
// may read them, and the tool that moves a session writes them.
const (
	CatchupRequestsStream     = "ENVOY_CATCHUP_REQUESTS"
	CatchupRequestsDurable    = "envoy-catchup"
	CatchupRetirementsDurable = "catchup-retirements"
	CatchupOldMailDurable     = "catchup-old-mail"
	SenderBudgetBucket        = "envoy_sender_budget"
)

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
