//go:build testhooks

package store

// peoplePolicies are the rules of people, whose rows hold no key of a project: an email says whose a row is. No request
// writes the table, so the rule for requests is for reading alone.
func peoplePolicies() []RowSecurityPolicy {
	return []RowSecurityPolicy{
		{Name: RowSecurityPolicyName, Command: "SELECT", Permissive: true, Roles: []string{RequestRole},
			Using: requestRowViewer.Open + " or email = (select public.dispatch_viewer_person())"},
		{Name: "dispatch_other_roles", Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: notARequest},
		openRolePolicy,
	}
}

const peopleReadersHeader = `-- Of people, a limited member reads their own row alone, and so does an agent or a token that acts for them. Every other
-- reader reads each row. A request reads the email, the name and the member kind, and writes nothing: sign-ins, sessions
-- and the list of members work on the server's own pool.
--
-- A column that a request has to read later needs a grant of its own.
--
-- Most requests read people, so this file locks no other table, and gives way after half a second. The runner tries again.
set local lock_timeout = '500ms';
`

const peopleReadersRights = `revoke select, insert, update, delete on "public"."people" from dispatch_app;
grant select (email, name, member_kind) on "public"."people" to dispatch_app;
`

// RowSecurityPeopleSQL renders the policies of people and the rights of a request on it.
func RowSecurityPeopleSQL(classes RowSecurityList) (string, error) {
	policies, err := rowSecurityPolicySQL(classes, "people")
	if err != nil {
		return "", err
	}
	return peopleReadersHeader + policies + peopleReadersRights, nil
}
