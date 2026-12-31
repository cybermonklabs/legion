package topology

// The buckets of the role service's own records. Package bus says what each holds.
const (
	RoleLeasesBucket     = "envoy_role_leases"
	RoleSuccessionBucket = "envoy_role_succession"
	RoleGroupsBucket     = "envoy_role_groups"
	RoleGroupsCopyBucket = "envoy_role_groups_copy"
	RoleOutcomesBucket   = "envoy_role_outcomes"
)

// Whoever makes the stream of RoleGroupsBucket writes the records of the groups after it. While the stream's
// metadata holds RoleGroupKeysMetadataKey with the value RoleGroupKeysUnwritten, they are not written yet, and
// the role service does not start: it would take a new store for a lost one.
const (
	RoleGroupKeysMetadataKey = "envoy_group_keys"
	RoleGroupKeysUnwritten   = "unwritten"
)

// RoleServiceStreams are the names of the streams that hold the role service's own records: the leases, the
// succession, both stores of the groups, the outcomes, and the streams of role mail.
func RoleServiceStreams() []string {
	streams := []string{
		"KV_" + RoleLeasesBucket, "KV_" + RoleSuccessionBucket, "KV_" + RoleGroupsBucket, "KV_" + RoleGroupsCopyBucket, "KV_" + RoleOutcomesBucket,
	}
	for n := range RoleMailStreams {
		streams = append(streams, n.Name())
	}
	return streams
}
