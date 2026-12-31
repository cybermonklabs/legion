package topology

// The names of catch-up's stores and durables that the account layout places and no row of
// Declared makes: the requests stream, the one pull durable catch-up takes requests from, its
// pull durable of the notification stream's retirement requests, and the bucket of each sender's
// budget. The records of session moves (native.TransfersBucket) are no store of catch-up's: it may
// read them, and the tool that moves a session writes them.
const (
	CatchupRequestsStream     = "ENVOY_CATCHUP_REQUESTS"
	CatchupRequestsDurable    = "envoy-catchup"
	CatchupRetirementsDurable = "catchup-retirements"
	SenderBudgetBucket        = "envoy_sender_budget"
)
