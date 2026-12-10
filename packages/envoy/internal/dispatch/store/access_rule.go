package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PersonSeesProjectSQL is the rule for one person over one project row: true when the person,
// whose member kind memberExpr answers, sees the project projectAlias names. The group arm
// counts a member only through a people row of a full member, so a restricted member, or a login
// nobody has signed in as, is never admitted by a group (v24 R2). It is the access package's
// rule (access: the package comment), written here because the store's own RecordReachedProjects
// reads it too, as a later slice's writes of a person's member kind (PgPeopleStore) do, and the
// access package imports this one. It starts with the access package's marker and its own
// name (access.Marker), as every fragment of that package does
// (access.TestEverySQLFragmentStartsWithTheMarker).
func PersonSeesProjectSQL(personExpr, memberExpr, projectAlias string) string {
	return PersonSeesProjectSQLIn("", personExpr, memberExpr, projectAlias)
}

// PersonSeesProjectSQLIn is PersonSeesProjectSQL with every table it reads named under schema: ""
// in a statement, which names its tables as the rest of the statement does, and "public." in a
// function's body (access: sessionContentFunctionBody, projectMadePrivateFunctionBody), which runs
// under its caller's search_path and so names each table by its schema, as session_clause_visible
// does, rather than setting one.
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

// SessionOwnerLock names the advisory lock, one per person by login, that orders a session's tie
// to that person (access.TieSession, which takes it shared) with a change that takes a project
// from them (RecordReachedProjects, which takes it exclusive): a tie committed first is one the
// change reads, and a tie written after waits for the change to commit, so the request it was
// written for reads what the person sees after the change. The switch to private's trigger takes
// no such lock.
const SessionOwnerLock = "dispatch-session-owner"

// RecordReachedProjects writes, in tx, a pair (session, project) in session_reached_projects for
// every session tied to one of people (session_owners) and every project of keys that person does
// not see as tx left it (PersonSeesProjectSQL; a person no people row holds reads as a full member,
// as a broker token's person does in access.VisibleProjectsSQL). Its callers name only people who
// saw the project before the change: the access package's writes name the person taken off the
// list, a group's full members, the members taken out of a group and the owner the project was
// taken from; a later slice's writes of a member kind (PgPeopleStore) are to name the person whose
// kind they change, with the projects that person saw under the kind the row held. A switch of a
// project to private records nothing for the people tied to a session (access:
// projectMadePrivateFunctionBody). A session's transcript holds what it read while its person saw
// the project, so the content rule reads each pair as a project the session acted in
// (access.SessionContentClause); nothing removes one.
//
// It first takes each person's SessionOwnerLock, exclusive, in login order
// (lockSessionOwnersSQL), so two changes that lock the same people never wait on each other in a
// cycle; it is the last advisory lock its callers take. A pair is written only where no row holds
// it, as session_projects' are. A caller that must not wait for that lock inside its transaction
// records through TryRecordReachedProjects instead.
func RecordReachedProjects(ctx context.Context, tx pgx.Tx, keys, people []string) error {
	if len(keys) == 0 || len(people) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, lockSessionOwnersSQL(`from unnest($1::text[]) as tied (login)`), people); err != nil {
		return fmt.Errorf("lock the sessions of the people who lost a project: %w", err)
	}
	return recordReached(ctx, tx, keys, people)
}

// SessionOwnersHeldError is TryRecordReachedProjects finding another transaction holding the
// SessionOwnerLock of People, a session's tie to each (access.TieSession) or another change of
// theirs: it recorded nothing, and its caller's transaction, which holds the locks taken before it,
// rolls back, waits for those people outside any transaction (WaitForSessionOwners) and runs again.
// Its text names no person, so a caller that logs it writes no email.
type SessionOwnersHeldError struct {
	People []string
}

func (e *SessionOwnersHeldError) Error() string {
	return fmt.Sprintf("another transaction holds the sessions of %d of the people who lost a project", len(e.People))
}

// TryRecordReachedProjects is RecordReachedProjects for a caller whose transaction takes the
// SessionOwnerLocks last, after locks and rows of its own, and so cannot hold them before it
// begins: it takes each person's lock without waiting, in login order, and records the pairs once
// it holds every one. Where another transaction holds any, it records nothing and answers a
// *SessionOwnersHeldError naming those people. The locks taken meanwhile are the transaction's,
// which its caller rolls back.
func TryRecordReachedProjects(ctx context.Context, tx pgx.Tx, keys, people []string) error {
	if len(keys) == 0 || len(people) == 0 {
		return nil
	}
	var held []string
	if err := tx.QueryRow(ctx, trySessionOwnersSQL, people).Scan(&held); err != nil {
		return fmt.Errorf("lock the sessions of the people who lost a project: %w", err)
	}
	if len(held) > 0 {
		return &SessionOwnersHeldError{People: held}
	}
	return recordReached(ctx, tx, keys, people)
}

// WaitForSessionOwners waits, outside any transaction of its caller's, until no transaction holds
// the SessionOwnerLock of each of people, one person after another: it holds each in session-level
// tries on a connection of pool's before a transaction begins (Pool.BeginHolding,
// sessionOwnerKey), and gives it back at once by ending that transaction. It holds nothing else
// while it waits, so its wait closes no cycle; a tie written after it gives a lock back is one the
// caller's next try meets.
func WaitForSessionOwners(ctx context.Context, pool *Pool, people []string) error {
	for _, login := range people {
		tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(sessionOwnerKey(login)))
		if err != nil {
			return fmt.Errorf("wait for the sessions of a person who lost a project: %w", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			return fmt.Errorf("give back the sessions of a person who lost a project: %w", err)
		}
	}
	return nil
}

// sessionOwnerKey is the SessionOwnerLock of the person login, exclusive, as RecordReachedProjects
// takes it. It names no person in an error.
func sessionOwnerKey(login string) AdvisoryKey {
	return AdvisoryKey{
		What:    "the sessions of a person who lost a project",
		Session: `select pg_advisory_lock(hashtext('` + SessionOwnerLock + `'), hashtext($1::text))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('` + SessionOwnerLock + `'), hashtext($1::text))`,
		Unlock:  `select pg_advisory_unlock(hashtext('` + SessionOwnerLock + `'), hashtext($1::text))`,
		Args:    []any{login},
	}
}

// trySessionOwnersSQL takes the SessionOwnerLock of each person $1 names without waiting, in login
// order, as lockSessionOwnersSQL takes them waiting, and answers the people whose lock another
// transaction holds.
const trySessionOwnersSQL = `select coalesce(array_agg(login) filter (where not taken), '{}')
	from (select lost.login, pg_try_advisory_xact_lock(hashtext('` + SessionOwnerLock + `'), hashtext(lost.login)) as taken
		from (select distinct tied.login from unnest($1::text[]) as tied (login)
			order by tied.login offset 0) as lost) as tried`

// recordReached writes the pairs of RecordReachedProjects once its caller holds the people's
// SessionOwnerLocks.
func recordReached(ctx context.Context, tx pgx.Tx, keys, people []string) error {
	lost := lostProjectSQL(`
		join projects lost on lost.key = any($1::text[])`, `tied.login = any($2::text[])`, "lost")
	if _, err := tx.Exec(ctx, insertReachedSQL("lost.key", lost), keys, people); err != nil {
		return fmt.Errorf("record the projects the sessions of the people who lost one reached: %w", err)
	}
	return nil
}

// lostProjectSQL is the from and where of the sessions (tied, with its person's row tied_person)
// of the people who lost the project projectAlias names: join brings that project in, who names
// the people, and the person no longer sees it (PersonSeesProjectSQLIn, a person no people row
// holds reading as a full member).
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
