//go:build testhooks

package store

import "fmt"

const statusCommentsHeader = `-- The statement that ranks a search's keyword candidates runs as the tables' owner, so it reads no table itself. This
-- function gives it the ids and the bodies of the status comments that the caller's policy admits.
`

// RowSecurityStatusCommentsSQL renders the owner-run function that gives a search the bodies of Dispatch's own status
// comments that its caller may read. The search takes the hidden issues out of a body before it ranks it, and the search
// table does not hold the body as it was written.
func RowSecurityStatusCommentsSQL(classes RowSecurityList) (string, error) {
	predicate, err := RowSecurityPredicate(classes, "comments", "t", requestRowViewer)
	if err != nil {
		return "", err
	}
	return statusCommentsHeader + requestReadSQL("dispatch_status_comments", "", "", "table (id uuid, body text)", "", fmt.Sprintf(
		`  select t.id, t.body
    from public.comments t
   where %s
     and t.deleted_at is null
     and (%s)`, statusCommentAuthor, predicate)), nil
}

// RowSecurityStatusCommentsDownSQL drops what RowSecurityStatusCommentsSQL creates.
func RowSecurityStatusCommentsDownSQL() string {
	return "drop function public.dispatch_status_comments();\n"
}
