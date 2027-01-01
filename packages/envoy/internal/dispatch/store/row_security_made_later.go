package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

var contentMadeLater = []string{"text_editions"}

func beforeMadeLater(classes RowSecurityList, name string) RowSecurityList {
	earlier := maps.Clone(classes)
	for _, later := range contentMadeLater[max(slices.Index(contentMadeLater, name), 0):] {
		delete(earlier, later)
	}
	return earlier
}

// RowSecurityMadeLaterSQL gives the table name its stamp, and has its parents pass their keys on to it.
func RowSecurityMadeLaterSQL(name, head string) (string, error) {
	index := slices.Index(contentMadeLater, name)
	if index < 0 {
		return "", fmt.Errorf("row security: %s has no stamp of its own file", name)
	}
	classes := RowSecurityClasses
	if index+1 < len(contentMadeLater) {
		classes = beforeMadeLater(classes, contentMadeLater[index+1])
	}
	stamp, err := classes.stampSQL(name)
	if err != nil {
		return "", err
	}
	passes, err := passesToMadeLater(name, classes)
	if err != nil {
		return "", err
	}
	return head + passes + stamp, nil
}

// RowSecurityMadeLaterDownSQL takes the stamp of the table name away, and has its parents pass their
// keys on as before.
func RowSecurityMadeLaterDownSQL(name, head string) (string, error) {
	passes, err := passesToMadeLater(name, beforeMadeLater(RowSecurityClasses, name))
	if err != nil {
		return "", err
	}
	return head + passes + dropStampSQL(name), nil
}

func passesToMadeLater(name string, classes RowSecurityList) (string, error) {
	const trigger = "\ncreate or replace trigger "
	active := activePropagationTables(classes)
	var sql strings.Builder
	for _, parent := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if len(RowSecurityClasses.passesTo(parent, name)) == 0 {
			continue
		}
		propagation, err := classes.propagateSQL(parent, active)
		if err != nil {
			return "", err
		}
		function, _, found := strings.Cut(propagation, trigger)
		if !found {
			return "", fmt.Errorf("row security: %s passed no keys on before %s", parent, name)
		}
		sql.WriteString(function + "\n")
	}
	return sql.String(), nil
}

const textEditionsKeysHead = `-- 20270101090001_text_editions_keys.up.sql: a row of text_editions takes the project of its comment or its question.
-- Each of the two has one function that passes its keys on, and this replaces both by ones that also pass them to
-- text_editions. It locks no table that stood before.
`

const textEditionsKeysDownHead = `-- Puts back the functions that pass the keys of comments and asks on, as they stood before, and drops the stamp of
-- text_editions. An operator runs it by hand before the down file of the table. No release asks for it.
`

const textEditionsKeysDownTail = "delete from public.schema_migrations where version = 20270101090001;\n"

// RowSecurityTextEditionsSQL gives text_editions its stamp, and has comments and asks pass their keys on to it.
func RowSecurityTextEditionsSQL() (string, error) {
	return RowSecurityMadeLaterSQL("text_editions", textEditionsKeysHead)
}

// RowSecurityTextEditionsDownSQL takes them away again.
func RowSecurityTextEditionsDownSQL() (string, error) {
	sql, err := RowSecurityMadeLaterDownSQL("text_editions", textEditionsKeysDownHead)
	return sql + textEditionsKeysDownTail, err
}
