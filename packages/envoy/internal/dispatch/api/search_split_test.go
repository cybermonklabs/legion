package api

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchKeywordLegsSQL is search's own keyword legs, each arm ranked by ts_rank_cd with length
// normalisation (searchKeywordRank): the legs of the weighted statements this split and the
// package's other tests build, which no search of the present runs.
var searchKeywordLegsSQL = searchKeywordLegs(searchKeywordRank)

// searchSplitLiteral is value as split.sql writes it into an EXECUTE, the literal Postgres reads
// into the prepared statement's parameter of that place: each kind of value search binds
// (searchQueryArguments, searchMeaningQueryArguments). The query vector is psql's query_vector
// variable, set once at the top of the script, rather than its 1,536 numbers in every run.
func searchSplitLiteral(t *testing.T, value any, vector string) string {
	t.Helper()
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case string:
		if v == vector {
			return searchSplitVectorVariable
		}
		return store.QuoteLiteral(v)
	case []byte:
		// Project visibility is JSON bytes. EXECUTE infers jsonb from the statement's
		// parameter, so quote the JSON as text rather than as PostgreSQL bytea.
		return store.QuoteLiteral(string(v))
	case int:
		return strconv.Itoa(v)
	case int64:
		// The capped count's answer, which a statement of the present binds after the bm25 read's
		// (searchBM25StatementArguments).
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case []string:
		elements := make([]string, len(v))
		for index, element := range v {
			elements[index] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(element) + `"`
		}
		return store.QuoteLiteral("{" + strings.Join(elements, ",") + "}")
	case []time.Time:
		elements := make([]string, len(v))
		for index, value := range v {
			elements[index] = value.Format(time.RFC3339Nano)
		}
		return searchSplitLiteral(t, elements, vector)
	case *time.Time:
		if v == nil {
			return "null"
		}
		return store.QuoteLiteral(v.Format(time.RFC3339Nano))
	}
	t.Fatalf("split.sql has no literal for a %T (%v)", value, value)
	return ""
}

// searchSplitVectorVariable is the query vector as split.sql writes it, psql's variable.
const searchSplitVectorVariable = ":'query_vector'"

// searchSplitValues is literals as the production form writes them in: split.sql's own, so both
// forms explain each run with the same values, with the query vector written whole where
// split.sql reads psql's variable, since the production form sets no variable.
func searchSplitValues(literals []string, vector string) []string {
	values := slices.Clone(literals)
	for index, literal := range values {
		if literal == searchSplitVectorVariable {
			values[index] = store.QuoteLiteral(vector)
		}
	}
	return values
}

// searchSplitTextLiteral is one text literal as a VERBOSE plan prints it in an Output list,
// `'issue'::text`. A node projecting the column a literal fills prints it in parentheses,
// `('issue'::text)`, which is no arm of its own and is not matched.
var searchSplitTextLiteral = regexp.MustCompile(`^'((?:[^']|'')*)'::text$`)

// searchSplitLiterals is the kind and the list an arm's Output begins with, ok when it begins with
// two text literals.
func searchSplitLiterals(output []string) (kind, list string, ok bool) {
	if len(output) < 2 {
		return "", "", false
	}
	first, second := searchSplitTextLiteral.FindStringSubmatch(output[0]), searchSplitTextLiteral.FindStringSubmatch(output[1])
	if first == nil || second == nil {
		return "", "", false
	}
	return strings.ReplaceAll(first[1], "''", "'"), strings.ReplaceAll(second[1], "''", "'"), true
}
