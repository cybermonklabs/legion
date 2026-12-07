package natsgrant

// Webhook intake's names: the stream its receiver stores each delivery in and the processor's two
// durables on it, the object store of the bodies above 512 KiB, the held bucket, the state bucket,
// and each program's reply inbox (the spec of dispatch://INFRA-8421, Design, "The stores and their
// limits" and "Names a reader needs"). They are here, beside the grants that name them, because
// this package is one both those grants and internal/intake/stores read: the session listener
// links this package, and links no package of internal/intake.
const (
	// IntakeDeliveriesStream is the stream of stored deliveries: interest retention, no age
	// limit, a 2-minute duplicate window keyed on each delivery's sender id.
	IntakeDeliveriesStream = "ENVOY_INTAKE_DELIVERIES"
	// IntakeDeliverySubjects is the root of the delivery subjects, outside notifications. so that
	// no session follows them. Each stored attempt has a subject of its own under it, which
	// internal/intake/delivery's Subject names: envoy.intake.deliveries.<route>.<token>.<attempt>.
	IntakeDeliverySubjects = "envoy.intake.deliveries"
	// IntakeGitHubDurable and IntakeSlackDurable are the processor's durables on the stream,
	// each filtered to its route's subjects, so a GitHub backlog never delays a Slack event.
	IntakeGitHubDurable = "envoy-intake-github"
	IntakeSlackDurable  = "envoy-intake-slack"
	// IntakeBodiesBucket is the object store of each body above 512 KiB, one object for each
	// attempt of the receiver (stream OBJ_envoy_intake_bodies, subjects $O.envoy_intake_bodies.>).
	IntakeBodiesBucket = "envoy_intake_bodies"
	// IntakeHeldBucket is the bucket of the deliveries NATS refused an envelope of for good
	// (stream KV_envoy_intake_held, subjects $KV.envoy_intake_held.>).
	IntakeHeldBucket = "envoy_intake_held"
	// IntakeStateBucket is the processor's own state: the taken-over record, its leases, its
	// backoffs, its pacing and its reconcile's progress.
	IntakeStateBucket = "envoy_intake_state"
	// IntakeReceiverInbox and IntakeProcessorInbox are the two programs' reply inbox prefixes
	// (nats.CustomInboxPrefix), each under ReplyRoot and each outside every subscribe of the
	// grants of sessions, hosts, daemons, edges, Dispatch, listeners, the measure job and the
	// read-only reader.
	IntakeReceiverInbox  = ReplyRoot + "._intake_receiver"
	IntakeProcessorInbox = ReplyRoot + "._intake_processor"
)
