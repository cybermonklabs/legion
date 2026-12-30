package refs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ShownCommentBody is StatusCommentBodySQL in Go, for a statement that reads a comment's whole text:
// body, which author wrote, as viewer reads it.
func ShownCommentBody(viewer model.Viewer, author model.Actor, body string) string {
	if !contracts.IsDispatchStatusCommentActor(author.Kind, author.ID) || access.SeesEveryRow(viewer) {
		return body
	}
	shown, _ := contracts.RedactDispatchStatusComment(body, func(project string) bool {
		return project == "" || slices.Contains(viewer.Sees, project)
	})
	return shown
}

// StatusCommentAuthorSQL is true of author, a stored actor, where Dispatch wrote the comment as a
// status comment (contracts.IsDispatchStatusCommentActor).
func StatusCommentAuthorSQL(author string) string {
	return `((` + author + `->>'kind' = 'system' and ` + author + `->>'id' = ` +
		store.QuoteLiteral(contracts.DispatchStatusCommentActor) + `) is true)`
}

// ViewerHidesProjectsSQL is true of viewer, a bound access.VisibilityArgument, where it does not see
// every project (access.SeesEveryRow).
func ViewerHidesProjectsSQL(viewer string) string {
	return `(not (` + access.ViewerFlag(viewer, "all") + ` or (` +
		access.ViewerFlag(viewer, "open") + ` and not ` + access.ViewerFlag(viewer, "private") + `)))`
}

// StatusCommentBodySQL is body as viewer reads it: a status comment's text by
// StatusCommentProjectedSQL, and any other comment's as it is.
func StatusCommentBodySQL(body, author, viewer string) string {
	return `(case when ` + ViewerHidesProjectsSQL(viewer) + ` and ` + StatusCommentAuthorSQL(author) +
		` then ` + StatusCommentProjectedSQL(body, viewer) + ` else ` + body + ` end)`
}

type statusCommentStandIns struct{ repair, issue, move, unlink, bullet string }

var shownStandIns = statusCommentStandIns{
	repair: contracts.DispatchStatusCommentHiddenRepair, issue: contracts.DispatchStatusCommentHiddenIssue,
	move: contracts.DispatchStatusCommentHiddenMove, unlink: contracts.DispatchStatusCommentHiddenUnlink,
	bullet: contracts.DispatchStatusCommentHiddenBullet,
}

// StatusCommentProjectedSQL is contracts.RedactDispatchStatusComment in SQL, for body, the text of a
// status comment or of one block of it, and the projects viewer sees.
func StatusCommentProjectedSQL(body, viewer string) string {
	return statusCommentProjection(body, viewer, shownStandIns)
}

// StatusCommentCountedSQL is StatusCommentProjectedSQL with nothing in place of what viewer does not
// see: the text whose words a status comment gives to a word count of viewer's. A hidden part then
// counts as a missing part does, and each word it gives is a word of body.
func StatusCommentCountedSQL(body, viewer string) string {
	return statusCommentProjection(body, viewer, statusCommentStandIns{})
}

func statusCommentProjection(body, viewer string, standIns statusCommentStandIns) string {
	literal := store.QuoteLiteral
	keyPattern := strings.TrimSuffix(strings.TrimPrefix(contracts.ProjectKeyPattern, "^"), "$") + `-[0-9]+`
	introKeyPattern := literal(`^(` + keyPattern + `)(?:[` + contracts.DispatchStatusCommentIntroDelimiters + `]|$)`)
	starts := func(value, prefix string) string {
		return `starts_with(` + value + `, ` + literal(prefix) + `)`
	}
	hidden := func(key string) string {
		return key + ` is not null and not ` + access.ProjectClause(`split_part(`+key+`, '-', 1)`, viewer)
	}
	bullet := contracts.DispatchStatusCommentBulletPrefix
	bulletKey := `substring(substr(line.text, ` + strconv.Itoa(len(bullet)+1) + `) collate "C" from ` + literal(`^(`+keyPattern+`)(?: |$)`) + `)`
	verb := fmt.Sprintf(`substr(line.text, %d + char_length(b.key))`, len(bullet)+2)
	repair := contracts.DispatchStatusCommentRepairPrefix
	repairLine := starts("line.text", repair)
	repairKey := `substring(substr(line.text, ` + strconv.Itoa(len(repair)+1) + `) collate "C" from ` + introKeyPattern + `)`
	var intro strings.Builder
	intro.WriteString("with intro0 as materialized (select line.text)")
	phrases := contracts.DispatchStatusCommentIntroPhrases()
	for index, phrase := range phrases {
		fmt.Fprintf(&intro, `,
    intro%[1]d as materialized (
      select case when %[6]s
        then overlay(i.text placing %[7]s from key.at for char_length(m.name))
        else i.text end as text
      from intro%[2]d i
      cross join lateral (select strpos(i.text, %[3]s) as at) p
      cross join lateral (select case when p.at > 0 then p.at + %[4]d end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from %[5]s) as name) m
    )`, index+1, index, literal(phrase), len(phrase), introKeyPattern,
			hidden("m.name"), literal(standIns.issue))
	}
	fmt.Fprintf(&intro, " select text from intro%d", len(phrases))
	return `(select coalesce(string_agg(case
    when ` + repairLine + ` then case when ` + hidden("b.key") + `
      then ` + literal(standIns.repair) + ` else line.text end
    when ` + hidden("b.key") + ` then case
      when ` + starts(verb, contracts.DispatchStatusCommentMovePrefix) + ` then ` + literal(standIns.move) + `
      when ` + starts(verb, contracts.DispatchStatusCommentUnlinkPrefix) + ` then ` + literal(standIns.unlink) + `
      else ` + literal(standIns.bullet) + ` end
    when ` + starts("line.text", contracts.DispatchStatusCommentIntroPrefix) + ` then
      (` + intro.String() + `)
    else line.text end, chr(10) order by line.n), ` + body + `)
    from string_to_table(` + body + `, chr(10)) with ordinality line(text, n)
    cross join lateral (select case
      when ` + repairLine + ` then ` + repairKey + `
      when ` + starts("line.text", bullet) + ` then ` + bulletKey + ` end as key) b)`
}
