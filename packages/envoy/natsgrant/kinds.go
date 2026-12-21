package natsgrant

import "github.com/sjawhar/envoy/natscred"

// The kinds of identity the NATS auth service admits: each BROKER_NATS_SERVICES kind, and
// ClickHouse's reader, admitted by its own credential. They are named here, beside the grants,
// because the layout declaration places identities by kind, and internal/cipher/config, which the
// declaration may not import, takes each kind's string from this list, so a kind has one spelling.
// The auth service does not admit KindFanout, KindCatchupStore, KindCatchupAnswer or
// KindCatchupCensus yet: the declaration places each, and that placement takes effect when the
// kind's own change adds its admission.
const (
	KindDispatch          = "dispatch"
	KindListener          = "listener"
	KindWebhookListener   = "webhook-listener"
	KindIntakeReceiver    = "intake-receiver"
	KindDaemon            = "daemon"
	KindMeasure           = "measure"
	KindJSRead            = "jsread"
	KindProofFrontier     = "proof-frontier"
	KindStepDown          = "stepdown"
	KindOSSVFind          = "ossv-find"
	KindOSSVFindConsumers = "ossv-find-consumers"
	KindTopology          = "topology"
	KindEdgeListener      = "edge-listener"
	KindOperator          = "operator"
	KindProbe             = "probe"
	KindConsumerAge       = "consumer-age"
	KindClickHouse        = natscred.ClickHouseUser
	KindFanout            = "fanout"
	KindCatchupStore      = "catchup-store"
	KindCatchupAnswer     = "catchup-answer"
	KindCatchupCensus     = "catchup-census"
)
