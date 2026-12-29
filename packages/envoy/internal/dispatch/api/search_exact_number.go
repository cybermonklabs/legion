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

const searchWithoutLinkAddressesSQL = `regexp_replace(
                    regexp_replace(
                      regexp_replace(own.text, '((?:[A-Za-z0-9.-]+_){16}) ', '\1', 'g'),
                      '\]\((?:[^[:space:]()]|\([^[:space:]()]*\))*(?:[/:?#.]|\([^[:space:]()]*[/:?#.][^[:space:]()]*\))(?:[^[:space:]()]|\([^[:space:]()]*\))*(?:[[:space:]]+(?:"[^"]*"|''[^'']*''))?\)', ']', 'g'),
                    '(?:[[:alpha:]][[:alnum:]+.-]*://|mailto:|www\.)[^[:space:]<>"]+', ' ', 'gi')`

func searchExactNumberHoldsSQL(text string) string {
	holds := `public.search_vector('', public.search_text(` + searchWithoutLinkAddressesSQL + `)) @@ phraseto_tsquery('english', own.number)`
	return `(select case when position(own.number in own.text) > 0
                        then ` + holds + `
                        else false end
              from (select ` + text + ` as text, substring($1 from '[0-9]+') as number offset 0) own)`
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
    from fused_unplaced candidate
),
`
