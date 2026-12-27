package contractsource

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	"golang.org/x/tools/go/ssa"
)

func (a *analyzer) givenEach(texts []string, call executionCall) []string {
	var statements []string
	for _, text := range texts {
		statements = append(statements, a.given(text, call)...)
	}
	return statements
}

func (a *analyzer) given(text string, call executionCall) []string {
	if !strings.Contains(text, "regclass") && !strings.Contains(text, "ts_stat") {
		return []string{text}
	}
	parameters, err := sqltree.TextParameters(text)
	if err != nil || len(parameters) == 0 {
		return []string{text}
	}
	arguments, known := a.arguments(call)
	if !known {
		return []string{text}
	}
	slices.SortFunc(parameters, func(left, right sqltree.TextParameter) int { return right.Offset - left.Offset })
	statements := []string{text}
	for _, parameter := range parameters {
		if parameter.Number < 1 || parameter.Number > len(arguments) {
			return []string{text}
		}
		values, known := a.spelled(arguments[parameter.Number-1], parameter.Query)
		if !parameter.Query {
			values = slices.DeleteFunc(slices.Clone(values), func(name string) bool { return !a.parses("select from " + name) })
		}
		if !known || len(values) == 0 || len(values)*len(statements) > textsLimit {
			return []string{text}
		}
		var next []string
		for _, statement := range statements {
			after := parameter.Offset + len("$"+strconv.Itoa(parameter.Number))
			for _, value := range values {
				next = append(next, statement[:parameter.Offset]+"'"+strings.ReplaceAll(value, "'", "''")+"'"+statement[after:])
			}
		}
		statements = next
	}
	return statements
}

func (a *analyzer) arguments(call executionCall) ([]ssa.Value, bool) {
	last := len(call.args) - 1
	if !call.object.Signature().Variadic() || call.argument.Index+1 != last {
		return nil, false
	}
	values, known := a.optionValues(call.args[last], call.source)
	values = slices.Clone(values)
	for index, value := range values {
		if boxed, ok := value.(*ssa.MakeInterface); ok {
			value = boxed.X
		}
		if pkg, _ := typeIdentity(value.Type()); apiPackage(pkg) {
			return nil, false
		}
		values[index] = value
	}
	return values, known
}

const nameOfTheCatalog = "a name of the catalog"

func (a *analyzer) spelled(value ssa.Value, query bool) ([]string, bool) {
	if texts, known := a.flow.texts(value, map[ssa.Value]bool{}); known {
		return texts, true
	}
	if !textType(value.Type()) {
		return nil, false
	}
	composed, unread := a.textFlow().composition(framedValue{value: value})
	texts, few := composed.spell(textsLimit)
	for index := range texts {
		if !query {
			texts[index] = strings.ReplaceAll(texts[index], TextCatalogName, nameOfTheCatalog)
		}
	}
	return exactTexts(texts), len(unread) == 0 && len(texts) != 0 && few && !slices.ContainsFunc(texts, inexact)
}
