package searchkit

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var searchAsOfReadingSQL = `select numnode(r.query), exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0),
       r.query::text,
       exists (select from pg_index i where i.indexrelid = to_regclass('public.search_text_versions_word_pairs') and ` + pgmigrate.BuiltIndexSQL("i", "false") + `)
  from (select websearch_to_tsquery('english', ` + searchWebsearchText + `) as query offset 0) r`

type searchWordPairs []searchWordPairsSide

type searchWordPairsSide struct{ words, phrases string }

var searchQueryToken = regexp.MustCompile(`^ *('(?:[^']|'')*'|<(?:-|[0-9]+)>|[!&|()])`)

func searchWordPairsOf(query string) searchWordPairs {
	const notExcluded = -1
	var sides searchWordPairs
	var words, phrases []string
	paired, anyPaired, wanted := false, false, false
	place, distance, depth, excluded := 0, 0, 0, notExcluded
	endSide := func() {
		side := searchWordPairsSide{words: strings.Join(words, " & ")}
		if paired {
			side.phrases = strings.Join(phrases, " ")
		}
		sides, anyPaired = append(sides, side), anyPaired || paired
		words, phrases, paired = nil, nil, false
	}
	for rest := query; rest != ""; {
		found := searchQueryToken.FindStringSubmatch(rest)
		if found == nil {
			return nil
		}
		rest = rest[len(found[0]):]
		switch token := found[1]; {
		case token == "(":
			depth++
		case token == ")":
			depth--
			if excluded == depth {
				excluded, wanted = notExcluded, false
			}
		case token == "!":
			if excluded == notExcluded {
				if distance > 0 {
					return nil
				}
				excluded = depth
			}
		case excluded != notExcluded:
			if token[0] == '\'' && excluded == depth {
				excluded, wanted = notExcluded, false
			}
		case token == "&":
			if depth > 0 {
				return nil
			}
			distance = 0
		case token == "|":
			if depth > 0 || len(words) == 0 {
				return nil
			}
			endSide()
			distance = 0
		case token == "<->":
			if !wanted {
				return nil
			}
			distance, paired = 1, true
		case token[0] == '<':
			far, err := strconv.Atoi(token[1 : len(token)-1])
			if err != nil || far < 2 || !wanted {
				return nil
			}
			distance = far
		default:
			if distance == 0 {
				distance = 2
			}
			place += distance
			words, phrases = append(words, token), append(phrases, token+":"+strconv.Itoa(place))
			wanted, distance = true, 0
		}
	}
	if len(words) == 0 {
		return nil
	}
	if endSide(); !anyPaired {
		return nil
	}
	return sides
}

type searchTextsByWords struct{ declared, from, holdWords, ofKinds string }

func (pairs searchWordPairs) texts(versions store.TextVersions, kinds SearchKinds, param int) searchTextsByWords {
	ofKinds := kinds.versionsOn("v.stored_kind")
	if pairs == nil {
		return searchTextsByWords{from: "text_versions", holdWords: "v.match_search @@ " + searchAsOfQueryWords, ofKinds: ofKinds}
	}
	const from, held = "text_versions_by_pairs", "word_pairs(v.match_search, v.stored_kind) @> "
	issues := ""
	if kinds&(1<<searchIssueKind) == 0 {
		issues = " or " + held + "'{-1}'::integer[]"
	}
	texts := searchParam(param) + "::text[]"
	sides := make([]string, len(pairs))
	for index, side := range pairs {
		sides[index] = fmt.Sprintf("v.match_search @@ (%s)[%d]::tsquery", texts, 2*index+1)
		if side.phrases != "" {
			sides[index] += fmt.Sprintf(" and (%sword_pairs((%s)[%d]::tsvector, 'comment')%s)", held, texts, 2*index+2, issues)
		}
	}
	return searchTextsByWords{
		declared:  from + " as not materialized " + versions.SQLWithStartTestedOnTheRow() + ",\n",
		from:      from,
		holdWords: "(" + strings.Join(sides, "\n              or ") + ")",
		ofKinds:   "(" + ofKinds + ") is true",
	}
}

func (pairs searchWordPairs) addedTo(arguments []any) []any {
	if pairs == nil {
		return arguments
	}
	texts := make([]string, 0, 2*len(pairs))
	for _, side := range pairs {
		texts = append(texts, side.words, side.phrases)
	}
	return append(arguments, texts)
}
