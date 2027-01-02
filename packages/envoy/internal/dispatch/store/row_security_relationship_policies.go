//go:build testhooks

package store

var relationshipPolicies = tableStage{
	Step: "relationship_policy", First: "20270102030011", Other: "20270102030010", Wait: "500ms",
	About:      "A row of %s is read by who sees the project of each item that it names.",
	AboutOther: "A row of these tables is read by who sees the project of each item that it names.",
}

var relationshipPolicyTables = []string{
	"graph_nodes", "graph_tuples", "merge_window_stack_lending", "message_block_refs", "priority_members", "pull_request_heads",
}

// RowSecurityRelationshipPolicyMigrations renders one file a busy table, and one for the others.
func RowSecurityRelationshipPolicyMigrations() ([]RowSecurityMigration, error) {
	policies := map[string]string{}
	for _, name := range relationshipPolicyTables {
		policy, err := rowSecurityPolicySQL(RowSecurityClasses, name)
		if err != nil {
			return nil, err
		}
		policies[name] = policy
	}
	return RowSecurityClasses.tableMigrations(relationshipPolicies, policies)
}
