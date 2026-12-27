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
			join %[4]speople full_member on full_member.email = member.person and full_member.member_kind = 'full'
			where listed.project_key = %[3]s.key and listed.principal_kind = 'group' and member.person = %[1]s
			offset 0)
		or (%[3]s.visibility = 'public' and %[2]s = 'full'))`, personExpr, memberExpr, projectAlias, schema)
}

const SessionOwnerLock = "dispatch-session-owner"

// LockSessionOwners orders grant changes with both session ties and command publications.
func LockSessionOwners(ctx context.Context, tx pgx.Tx, people []string) error {
	return store.ExecLockWait(ctx, tx, lockSessionOwnersSQL(`from unnest($1::text[]) as tied (login)`), people)
}

// LockGroupChanges locks exactly the members whose grants change. A nil replacement
// means a new project grant for all current members of the group.
func LockGroupChanges(ctx context.Context, tx pgx.Tx, group string, replacement []string) error {
	return store.ExecLockWait(ctx, tx, lockSessionOwnersSQL(`from (
		select person from access_group_members where group_name = $1
		union all select unnest($2::text[])
	) as tied(login) group by tied.login having count(*) = 1`), group, replacement)
}

func RecordReachedProjects(ctx context.Context, tx pgx.Tx, keys, people []string) error {
	if len(keys) == 0 || len(people) == 0 {
		return nil
	}
	if err := LockSessionOwners(ctx, tx, people); err != nil {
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
	return `select count(pg_advisory_xact_lock(hashtext('` + SessionOwnerLock + `'), lost.key))
	from (select distinct hashtext(tied.login) as key ` + people + `
		order by 1 offset 0) as lost`
}

func insertReachedSQL(key, lost string) string {
	return `insert into session_reached_projects (session_id, project_key)
	select distinct tied.session_id, ` + key + ` ` + lost + `
		and not exists (
			select 1 from session_reached_projects recorded
			where recorded.session_id = tied.session_id and recorded.project_key = ` + key + `)`
}
