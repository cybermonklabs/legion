package topology

// The names of catch-up's stores and durables that the account layout places and no row of
// Declared makes: the requests stream, the one pull durable catch-up takes requests from, its
// pull durable of the notification stream's retirement requests, and the bucket of each sender's
// budget. The transfers bucket's name is native.TransfersBucket.
const (
	CatchupRequestsStream     = "ENVOY_CATCHUP_REQUESTS"
	CatchupRequestsDurable    = "envoy-catchup"
	CatchupRetirementsDurable = "catchup-retirements"
	SenderBudgetBucket        = "envoy_sender_budget"
)

// CatchupServiceName is the NATS Services name catch-up's replicas answer under: the name of their
// ping, $SRV.PING.envoy-catchup, which catch-up sends and answers and natsgrant grants.
const CatchupServiceName = "envoy-catchup"
