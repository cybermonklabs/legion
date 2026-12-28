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

// RestrictedSQL is the boolean SQL condition answering whether a project is not public or a person limited.
const RestrictedSQL = `exists (select 1 from public.projects where visibility is distinct from 'public') or ` + limitedPersonSQL

// PrivacyRequiredSQL is the boolean SQL condition answering whether the database requires
// recipient checks, including a project's latest closing preparation.
const PrivacyRequiredSQL = `public.dispatch_privacy_active() or ` + limitedPersonSQL

const limitedPersonSQL = `exists (select 1 from public.people where member_kind is distinct from 'full')`
