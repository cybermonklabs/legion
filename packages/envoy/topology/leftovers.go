package topology

// LeftoverStream is a stream of earlier releases that no program uses any more, and LeftoverStreamReader the
// reader that they gave it. Outside a writer hold no other login may delete the stream, so envoy-infra
// topology apply does where it was never used.
const (
	LeftoverStream       = "ENVOY_CI_REVISIONS"
	LeftoverStreamReader = "dispatch-ci-revisions"
)

// RetiredBuckets are the buckets of the listener's earlier way to deliver messages. No program of this
// release makes one, and only Dispatch still reads any: envoy_roles and envoy_sessions. envoy-infra
// buckets retire deletes each. legion_agents and legion_tasks are not among them: both stay, with their data.
func RetiredBuckets() []string {
	return []string{
		"envoy_interests",
		"envoy_roles",
		"envoy_sessions",
		"envoy_known_sessions",
		"envoy_listener",
		"envoy_last_seen",
		"envoy_refusals",
		"envoy_consumer_repairs",
		"envoy_session_consumers",
	}
}
