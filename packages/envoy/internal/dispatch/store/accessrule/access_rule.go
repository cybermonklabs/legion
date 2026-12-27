package accessrule

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

// RestrictedSQL is the boolean SQL condition answering whether a project is private or a person limited.
const RestrictedSQL = `exists (select 1 from public.projects where visibility = 'private')
	or exists (select 1 from public.people where member_kind = 'restricted')`

// PrivacyRequiredSQL is the boolean SQL condition answering whether the database requires
// recipient checks, including a project's latest closing preparation.
const PrivacyRequiredSQL = RestrictedSQL + `
	or exists (
		select 1 from (
			select distinct on (project_key) state
			from public.project_privacy_preparations
			order by project_key, revision desc
		) latest where state in ('preparing', 'committed')
	)`

const SessionOwnerLock = "dispatch-session-owner"

func RecordReachedProjects(ctx context.Context, tx pgx.Tx, keys, people []string) error {
	if len(keys) == 0 || len(people) == 0 {
		return nil
	}
	if err := store.ExecLockWait(ctx, tx, lockSessionOwnersSQL(`from unnest($1::text[]) as tied (login)`), people); err != nil {
		return fmt.Errorf("lock the sessions of the people who lost a project: %w", err)
	}
	lost := lostProjectSQL(`
		join projects lost on lost.key = any($1::text[])`, `tied.login = any($2::text[])`, "lost")
	if _, err := tx.Exec(ctx, insertReachedSQL("lost.key", lost), keys, people); err != nil {
		return fmt.Errorf("record the projects the sessions of the people who lost one reached: %w", err)
	}
	return nil
}

func lostProjectSQL(join, who, projectAlias string) string {
	return `from session_owners tied` + join + `
		left join people tied_person on tied_person.email = tied.login
		where ` + who + `
			and not coalesce(` + PersonSeesProjectSQLIn("", "tied.login", "coalesce(tied_person.member_kind, 'full')", projectAlias) + `, false)`
}

func lockSessionOwnersSQL(people string) string {
	return `select count(pg_advisory_xact_lock(hashtext('` + SessionOwnerLock + `'), hashtext(lost.login)))
	from (select distinct tied.login ` + people + `
		order by tied.login offset 0) as lost`
}

func insertReachedSQL(key, lost string) string {
	return `insert into session_reached_projects (session_id, project_key)
	select distinct tied.session_id, ` + key + ` ` + lost + `
		and not exists (
			select 1 from session_reached_projects recorded
			where recorded.session_id = tied.session_id and recorded.project_key = ` + key + `)`
}
