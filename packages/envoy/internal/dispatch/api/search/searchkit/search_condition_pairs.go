package searchkit

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var searchConditionToken = regexp.MustCompile(`'(?:[^']|'')*'(?::[*A-D]+)?|<(?:-|[0-9]+)>|[&|!()]`)

type searchPairsTest struct {
	sql       string
	arguments []any
	exact     bool
}

func searchPairsTests(tests []searchPairsTest, with string) searchPairsTest {
	joined := searchPairsTest{exact: true}
	for at, test := range tests {
		if test.sql == "" {
			return searchPairsTest{}
		}
		if at > 0 {
			joined.sql += with
		}
		joined.sql, joined.arguments = joined.sql+test.sql, append(joined.arguments, test.arguments...)
		joined.exact = joined.exact && test.exact
	}
	return joined
}

type searchConditionReader struct {
	tokens []string
	pair   func(first, second string) searchPairsTest
	words  func(condition string) searchPairsTest
}

func (r *searchConditionReader) test(conditions string) (searchPairsTest, bool) {
	r.tokens = searchConditionToken.FindAllString(conditions, -1)
	test := r.either()
	return test, len(r.tokens) == 0
}

func (r *searchConditionReader) next() string {
	if len(r.tokens) == 0 {
		return ""
	}
	return r.tokens[0]
}

func (r *searchConditionReader) take(token string) bool {
	if r.next() != token {
		return false
	}
	r.tokens = r.tokens[1:]
	return true
}

func (r *searchConditionReader) either() searchPairsTest {
	var tests []searchPairsTest
	var sides []string
	paired, excludes := false, false
	for more := true; more; more = r.take("|") {
		from := r.tokens
		test := r.both()
		side := slices.Clone(from[:len(from)-len(r.tokens)])
		for at, token := range side {
			if strings.HasPrefix(token, "<") {
				side[at] = "&"
			}
			excludes = excludes || token == "!"
		}
		tests, sides = append(tests, test), append(sides, strings.Join(side, " "))
		paired = paired || test.sql != ""
	}
	if len(tests) == 1 {
		return tests[0]
	}
	if !paired || excludes {
		return searchPairsTest{}
	}
	for at, test := range tests {
		if test.sql == "" {
			tests[at] = r.words(sides[at])
		}
	}
	joined := searchPairsTests(tests, " or ")
	joined.sql = "(" + joined.sql + ")"
	return joined
}

func (r *searchConditionReader) both() searchPairsTest {
	tests := []searchPairsTest{r.phrase()}
	for r.take("&") {
		tests = append(tests, r.phrase())
	}
	return searchPairsTests(tests, " and ")
}

func (r *searchConditionReader) phrase() searchPairsTest {
	word, test := r.term()
	words, tests, near := []string{word}, []searchPairsTest{test}, []bool{}
	for strings.HasPrefix(r.next(), "<") {
		near = append(near, r.next() == "<->")
		r.tokens = r.tokens[1:]
		word, test = r.term()
		words, tests = append(words, word), append(tests, test)
	}
	var pairs []searchPairsTest
	covered := make([]bool, len(words))
	for at, beside := range near {
		if !beside || words[at] == "" || words[at+1] == "" {
			continue
		}
		if pair := r.pair(words[at], words[at+1]); pair.sql != "" {
			pairs, covered[at], covered[at+1] = append(pairs, pair), true, true
		}
	}
	for at, test := range tests {
		if !covered[at] {
			pairs = append(pairs, test)
		}
	}
	test = searchPairsTests(pairs, " and ")
	test.exact = test.exact && len(pairs) == 1 && len(words) <= 2
	return test
}

func (r *searchConditionReader) term() (word string, test searchPairsTest) {
	switch {
	case r.take("!"):
		r.term()
	case r.take("("):
		test = r.either()
		r.take(")")
	case strings.HasPrefix(r.next(), "'"):
		if word = r.next(); !strings.HasSuffix(word, "'") {
			word = ""
		}
		r.tokens = r.tokens[1:]
	}
	return word, test
}

var searchPairKeysSQL = `select ` + store.SearchWordPairsSQL("p.beside::tsvector") + `
  from unnest($1::text[]) with ordinality p(beside, at)
 where ` + store.SearchWordPairsReadableSQL + `
 order by p.at`

func readSearchPairKeys(ctx context.Context, tx pgx.Tx, conditions string) ([][]int64, error) {
	var beside []string
	reader := searchConditionReader{pair: func(first, second string) searchPairsTest {
		beside = append(beside, first+":1 "+second+":2")
		return searchPairsTest{}
	}}
	if _, whole := reader.test(conditions); !whole || len(beside) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, searchPairKeysSQL, beside)
	if err != nil {
		return nil, fmt.Errorf("read the pairs of common words of the search's condition: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[[]int64])
	if err != nil {
		return nil, fmt.Errorf("read the pairs of common words of the search's condition: %w", err)
	}
	return keys, nil
}

func searchPairsTestOf(conditions string, keys [][]int64, arguments []any) (searchPairsTest, []any) {
	if len(keys) == 0 {
		return searchPairsTest{}, arguments
	}
	reader := searchConditionReader{
		pair: func(string, string) searchPairsTest {
			numbers := keys[0]
			if keys = keys[1:]; len(numbers) == 0 {
				return searchPairsTest{}
			}
			return searchPairsTest{sql: store.SearchWordPairsSQL("s.search") + " && ?::int8[]", arguments: []any{numbers}, exact: true}
		},
		words: func(condition string) searchPairsTest {
			return searchPairsTest{sql: "s.search @@ ?::tsquery", arguments: []any{condition}}
		},
	}
	test, _ := reader.test(conditions)
	if test.sql == "" {
		return searchPairsTest{}, arguments
	}
	for _, argument := range test.arguments {
		arguments = append(arguments, argument)
		test.sql = strings.Replace(test.sql, "?", "$"+strconv.Itoa(len(arguments)), 1)
	}
	test.sql = store.SearchWordPairsAskedSQL + " and " + test.sql
	return test, arguments
}
