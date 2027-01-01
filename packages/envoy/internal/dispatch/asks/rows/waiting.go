// Package rows holds the SQL that reads an ask beside the other things a list shows. It imports
// neither asks nor refs, so that both may build their statements from it.
package rows

// NewestReply selects the newest comment in the thread of the ask aliased a: the one that
// committed last, since a comment's created_at is when its insert ran (migration 0065) and every
// comment insert first takes the owner's lock. A hand-back records its id.
const NewestReply = `select c.id, c.author, c.created_at, c.turn from comments c
			where c.ask_id = a.id
			order by c.created_at desc, c.id desc
			limit 1`

// AskedOfPersonExpression is the one rule for which person a question reaches, resolved as the
// question is read, in three steps: its explicit recipient, the assignee of its issue when no
// recipient is named, and the default assignee of the question's project when the issue holds
// nobody or there is no issue, as for a question on a project document. Every
// project names a default and the column refuses nothing
// (store/migrations/20261111210103_projects_default_assignee_not_null.up.sql), so every question
// reaches a person.
//
// The expression requires the ask as a, its issue as i and its project as p. Build those joins
// from AskedOfPersonJoins: an issue-owned ask has no document row and a document-owned ask has no
// issue row, so the project must be reached through coalesce(i.project_key, ar.project_key).
// A missing join fails only at run time.
//
// It compares with = rather than wrapping either column in lower(btrim(...)): asks.asked_of,
// issues.assignee and projects.default_assignee all hold what model.CanonicalLogin returns, so
// the sides match as they are stored. The expression spans three tables, so no index on
// issues.assignee (store/migrations/0034_issue_assignee.up.sql:6) serves a filter on it.
var AskedOfPersonExpression = askedOfPerson(`p.default_assignee`)

func askedOfPerson(defaultAssignee string) string {
	return `coalesce(a.asked_of, i.assignee, ` + defaultAssignee + `)`
}

// WaitsOn is the test that the ask a waits on the login, for a select with AskedOf and Person. An ask
// that names its recipient names them in its own row, so the test of the recipient comes first and
// spares an ask of somebody else the look-up of its issue and its document.
func WaitsOn(login string) string {
	return `coalesce(a.asked_of, ` + login + `) = ` + login + ` and a.person = ` + login
}

// OwnerProjectJoin attaches the projects row as p for a row already joined to its issue as i and
// its document as ar. Both AskedOfPersonJoins and projectOfComment (api/conversations/project_scope.go) append
// it so the join has one spelling across the module.
const OwnerProjectJoin = `
	left join projects p on p.key = coalesce(i.project_key, ar.project_key)`

// AskedOfPersonJoins keeps the aliases required by AskedOfPersonExpression in one SQL fragment.
//
// Each is an outer join: an issue-owned ask has no document row and a document-owned ask has no
// issue row. The asks_one_owner constraint guarantees exactly one owner, so coalesce reaches the
// project either way. The leading newline lets callers append the fragment to `from <table> a`.
const AskedOfPersonJoins = `
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id` + OwnerProjectJoin
