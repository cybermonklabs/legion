package store

var sessionMemberMigrationRegistry RowSecurityList

func init() {
	sessionMemberMigrationRegistry = cloneRowSecurityClasses(RowSecurityClasses)
	activateSessionMemberRowSecurity(RowSecurityClasses)
}

func activateSessionMemberRowSecurity(classes RowSecurityList) {
	member := classes["delivery_session_group_members"]
	member.Unkeyed, member.Activated = false, true
	classes["delivery_session_group_members"] = member
}

// RowSecuritySessionMemberSQL installs member protection while preserving the supplied installed propagation graph.
func RowSecuritySessionMemberSQL(installed RowSecurityList) (string, error) {
	classes := cloneRowSecurityClasses(installed)
	activateSessionMemberRowSecurity(classes)
	rendered, err := RowSecuritySQL(classes, []string{"delivery_session_group_members"})
	if err != nil {
		return "", err
	}
	return "-- Delivery session-group membership retains its session's canonical protection.\n" + rendered, nil
}
