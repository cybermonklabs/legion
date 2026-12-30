package accessrule

import "fmt"

func PersonSeesProjectSQL(personExpr, memberExpr, projectAlias string) string {
	return PersonSeesProjectSQLIn("", personExpr, memberExpr, projectAlias)
}

func PersonSeesProjectSQLIn(schema, personExpr, memberExpr, projectAlias string) string {
	return fmt.Sprintf(`/* project access: PersonSeesProjectSQL */ (%[3]s.owner = %[1]s
		or exists (
			select 1 from %[4]sproject_access listed
			where listed.project_key = %[3]s.key and listed.principal_kind = 'person' and listed.principal = %[1]s
			offset 0)
		or exists (
			select 1
			from %[4]sproject_access listed
			join %[4]saccess_group_members member on member.group_name = listed.principal
			where listed.project_key = %[3]s.key and listed.principal_kind = 'group' and member.person = %[1]s
			offset 0)
		or (%[3]s.visibility = 'public' and %[2]s = 'full'))`, personExpr, memberExpr, projectAlias, schema)
}

// PeopleSeeingProjectsSQLIn selects each person who sees at least one row of projects, a relation with the columns key,
// owner and visibility. It is PersonSeesProjectSQLIn read from the projects' side, for a question about many people.
func PeopleSeeingProjectsSQLIn(schema, projects string) string {
	return fmt.Sprintf(`/* project access: PeopleSeeingProjectsSQLIn */ select p.owner as person from %[2]s p where p.owner is not null
		union select listed.principal from %[2]s p
			join %[1]sproject_access listed on listed.project_key = p.key and listed.principal_kind = 'person'
		union select member.person from %[2]s p
			join %[1]sproject_access listed on listed.project_key = p.key and listed.principal_kind = 'group'
			join %[1]saccess_group_members member on member.group_name = listed.principal
		union select everyone.email from %[1]speople everyone
			where everyone.member_kind = 'full' and exists (select from %[2]s p where p.visibility = 'public')`, schema, projects)
}

// SessionOwnerLock names the advisory lock of the sessions of one person.
const SessionOwnerLock = "dispatch-session-owner"
