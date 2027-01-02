package natsgrant

import "github.com/sjawhar/envoy/natscred"

// The kinds of identity the NATS auth service admits: each BROKER_NATS_SERVICES kind, and
// ClickHouse's reader, admitted by its own credential. They are named here, beside the grants,
// because the layout declaration places identities by kind, and internal/cipher/config, which the
// declaration may not import, takes each kind's string from this list, so a kind has one spelling.
// The auth service admits no client of KindCatchupCensus; the declaration places it all the same.
const (
	KindDispatch            = "dispatch"
	KindDispatchListener    = "dispatch-listener"
	KindListener            = "listener"
	KindWebhookListener     = "webhook-listener"
	KindIntakeReceiver      = "intake-receiver"
	KindBrokerWake          = "broker-wake"
	KindDaemon              = "daemon"
	KindMeasure             = "measure"
	KindJSRead              = "jsread"
	KindProofFrontier       = "proof-frontier"
	KindStepDown            = "stepdown"
	KindOSSVFind            = "ossv-find"
	KindOSSVFindConsumers   = "ossv-find-consumers"
	KindLinuxFlush          = "linux-flush"
	KindLinuxFlushConsumers = "linux-flush-consumers"
	KindTopology            = "topology"
	KindEdgeListener        = "edge-listener"
	KindOperator            = "operator"
	KindProbe               = "probe"
	KindConsumerAge         = "consumer-age"
	KindConsumerDrill       = "consumer-drill"
	KindWakeAdvisories      = "wake-advisories"
	KindCaptureRead         = natscred.CaptureReadUser
	KindRoleService         = natscred.RoleServiceUser
	KindRoleStorage         = natscred.RoleStorageUser
	KindAuditRead           = "audit-read"
	KindAuditDrill          = natscred.AuditDrillUser
	KindAuditDrillControl   = natscred.AuditDrillControlUser
	KindConnectionCut       = natscred.ConnectionCutUser
	KindSessionMove         = "session-move"
	KindSessionWatch        = "session-watch"
	KindClickHouse          = natscred.ClickHouseUser
	KindFanout              = natscred.FanoutUser
	KindFanoutAnswer        = natscred.FanoutAnswerUser
	KindCatchupStore        = natscred.CatchupStoreUser
	KindCatchupAnswer       = natscred.CatchupAnswerUser
	KindCatchupCensus       = "catchup-census"
)
