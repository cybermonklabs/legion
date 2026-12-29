package api

import (
	"regexp"
	"strings"
)

const searchWordsFirstLead = 0.5

var searchExactNumberPattern = regexp.MustCompile(`^[0-9]{10,}$`)

func (p searchParameters) listsWordsFirst() bool {
	return !p.kindsNamed && searchExactNumberPattern.MatchString(strings.TrimSpace(p.text))
}

func searchExactNumberHoldsSQL(text string) string {
	return `regexp_replace(
           regexp_replace(` + text + `, '\]\((?:[^()]|\([^()]*\))*\)', ']', 'g'),
           '(?:[[:alpha:]][[:alnum:]+.-]*://|mailto:|www\.)(?:[^[:space:]<>"]|(?<=_) )+', ' ', 'gi')
         ~ ('\m' || substring($1 from '[0-9]+') || '\M')`
}

var searchLiteralItemsSQL = `literal_items as materialized (
  select candidate.kind, candidate.id,
         case when (select words_first from placement) then coalesce((
           select ` + searchExactNumberHoldsSQL(`case when s.kind = 'comment' then `+
	searchStatusCommentBodySQL("s.text", "s.author", searchViewer)+` else s.text end`) + `
             from search_items s
            where s.kind = candidate.kind and s.id = candidate.id
            offset 0), false)
         else false end as literal
    from (select distinct kind, id from legs) candidate
),
`
