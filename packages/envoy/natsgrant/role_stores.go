package natsgrant

// RoleServiceStores are the streams of the role service's nine stores, each by its exact name. The
// administrator's login (Operator) may delete each of them in the phases released and prepare, so
// that after a loss a person can delete those that are left. A deploy that is told to then makes all
// nine again. The login gets no other right to them there. The list is exported so that a table which
// declares these stores can be compared with it both ways, so it holds nothing else. Each call
// returns a list of its own.
func RoleServiceStores() []string {
	return []string{
		"KV_envoy_role_groups",
		"KV_envoy_role_groups_copy",
		"KV_envoy_role_leases",
		"KV_envoy_role_outcomes",
		"KV_envoy_role_succession",
		"ENVOY_ROLE_MAILBOXES_0",
		"ENVOY_ROLE_MAILBOXES_1",
		"ENVOY_ROLE_MAILBOXES_2",
		"ENVOY_ROLE_MAILBOXES_3",
	}
}

func roleServiceStoreDeletes() []string {
	var deletes []string
	for _, stream := range RoleServiceStores() {
		deletes = append(deletes, jsAPI+"STREAM.DELETE."+stream)
	}
	return deletes
}
