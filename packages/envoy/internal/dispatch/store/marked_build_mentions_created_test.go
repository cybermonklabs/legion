package store

import (
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// createdKey is a primary key or a unique constraint that is not deferrable, written in its table's
// own create table: the table as the statement names it, and the key's columns. Only such a key
// holds a key for sure, since the guard refuses no create table, while it can refuse a key an alter
// table adds on a large table, and a superseded entry then leaves only the marked build.
type createdKey struct {
	table   pgmigrate.RelationName
	columns []string
}

// createdKeyReadings keeps each text's createdKeys, read once per process.
var createdKeyReadings memo[[]createdKey]

// createdKeysIn is each createdKey of the top-level create table statements of sql: a table
// constraint primary key (…) or unique (…), named or not, and a column's own primary key or unique.
// A create table … as, … of a type and … partition of writes no key of its own here.
func createdKeysIn(sql string) []createdKey {
	return createdKeyReadings.get(sql, readCreatedKeys)
}

func readCreatedKeys(sql string) []createdKey {
	var keys []createdKey
	for _, piece := range readLater(sql).pieces {
		if piece.err != nil {
			continue
		}
		tokens, err := pgmigrate.SignificantTokens(piece.text)
		if err != nil {
			continue
		}
		keys = append(keys, createTableKeys(tokens)...)
	}
	return keys
}

// createTableKeys is each createdKey of tokens, one statement, where it is a create table with an
// element list.
func createTableKeys(tokens []pgmigrate.Token) []createdKey {
	i := 0
	if !isWord(tokens, i, "create") {
		return nil
	}
	i++
	if isWord(tokens, i, "global") || isWord(tokens, i, "local") {
		i++
	}
	if isWord(tokens, i, "temporary") || isWord(tokens, i, "temp") || isWord(tokens, i, "unlogged") {
		i++
	}
	if !isWord(tokens, i, "table") {
		return nil
	}
	i++
	if isWord(tokens, i, "if") && isWord(tokens, i+1, "not") && isWord(tokens, i+2, "exists") {
		i += 3
	}
	table, i, ok := nameAt(tokens, i)
	if !ok || !isPunct(tokens, i, "(") {
		return nil
	}
	var keys []createdKey
	for _, element := range listElements(tokens, i) {
		if columns := elementKey(element); len(columns) > 0 {
			keys = append(keys, createdKey{table: table, columns: columns})
		}
	}
	return keys
}

// listElements is each comma-separated element of the list whose parenthesis opens at tokens[open].
func listElements(tokens []pgmigrate.Token, open int) [][]pgmigrate.Token {
	end := closingParen(tokens, open)
	var elements [][]pgmigrate.Token
	from, depth := open+1, 0
	for k := open + 1; k < end; k++ {
		switch {
		case isPunct(tokens, k, "("), isPunct(tokens, k, "["):
			depth++
		case isPunct(tokens, k, ")"), isPunct(tokens, k, "]"):
			depth--
		case depth == 0 && isPunct(tokens, k, ","):
			elements = append(elements, tokens[from:k])
			from = k + 1
		}
	}
	return append(elements, tokens[from:end])
}

// elementKey is the columns of the primary key or the unique constraint that is not deferrable an
// element of a create table writes: a table constraint's list, or a column's own name.
func elementKey(element []pgmigrate.Token) []string {
	if deferrable(element) {
		return nil
	}
	i := 0
	if isWord(element, i, "constraint") {
		i += 2
	}
	switch {
	case isWord(element, i, "primary") && isWord(element, i+1, "key"):
		return listNames(element, i+2)
	case isWord(element, i, "unique"):
		i++
		if isWord(element, i, "nulls") {
			i++
			if isWord(element, i, "not") {
				i++
			}
			i++
		}
		return listNames(element, i)
	case i > 0, isWord(element, i, "like"), isWord(element, i, "check"), isWord(element, i, "foreign"), isWord(element, i, "exclude"):
		return nil
	}
	if !isName(element, 0) {
		return nil
	}
	depth := 0
	for k := 1; k < len(element); k++ {
		switch {
		case isPunct(element, k, "("):
			depth++
		case isPunct(element, k, ")"):
			depth--
		case depth == 0 && (isWord(element, k, "primary") && isWord(element, k+1, "key") || isWord(element, k, "unique")):
			return []string{element[0].Value}
		}
	}
	return nil
}

// deferrable says whether element declares its constraint deferrable.
func deferrable(element []pgmigrate.Token) bool {
	for k := range element {
		if isWord(element, k, "deferrable") && !isWord(element, k-1, "not") {
			return true
		}
	}
	return false
}

// listNames is each name of the parenthesized list that opens at element[open].
func listNames(element []pgmigrate.Token, open int) []string {
	if !isPunct(element, open, "(") {
		return nil
	}
	var names []string
	for k := open + 1; k < len(element) && !isPunct(element, k, ")"); k++ {
		if isName(element, k) {
			names = append(names, element[k].Value)
		}
	}
	return names
}
