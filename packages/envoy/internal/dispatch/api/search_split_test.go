package api

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var searchKeywordLegsSQL = searchroutes.KeywordLegs(searchroutes.SearchKeywordRank)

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
		return store.QuoteLiteral(string(v))
	case int:
		return strconv.Itoa(v)
	case int64:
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

const searchSplitVectorVariable = ":'query_vector'"

func searchSplitValues(literals []string, vector string) []string {
	values := slices.Clone(literals)
	for index, literal := range values {
		if literal == searchSplitVectorVariable {
			values[index] = store.QuoteLiteral(vector)
		}
	}
	return values
}

var searchSplitTextLiteral = regexp.MustCompile(`^'((?:[^']|'')*)'::text$`)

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
