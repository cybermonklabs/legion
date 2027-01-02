package topology

// LeftoverStream is a stream of earlier releases that no program uses any more, and LeftoverStreamReader the
// reader that they gave it. Outside a writer hold no other login may delete the stream, so envoy-infra
// topology apply does where it was never used.
const (
	LeftoverStream       = "ENVOY_CI_REVISIONS"
	LeftoverStreamReader = "dispatch-ci-revisions"
)
