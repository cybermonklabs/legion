//go:build testhooks

package store

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

func beforeTextEditions(classes RowSecurityList) RowSecurityList {
	earlier := withKeysOfOldParts(classes)
	delete(earlier, "text_editions")
	return earlier
}

func contentBeforeTextEditions() RowSecurityList {
	return beforeTextEditions(contentNewestRegistry())
}

const textEditionsKeysHead = `-- 20270102062101_text_editions_keys.up.sql: a row of text_editions takes every key of its comment or its question. A
-- comment of a conversation with an agent has no project, and its owner and its parties say who may read its old words.
-- Each of the two has one function that passes its keys on, and this replaces both by ones that also pass them to
-- text_editions. It locks no table that stood before.
--
-- The key fill gives the rows their keys that are copied before their comment or their question has any. That is a step of
-- its own, and its row in key_fills is unfinished, so that no build takes the key fill for done before the step has run.
set local lock_timeout = '500ms';
`

const textEditionsKeysDownHead = `-- Puts back the functions that pass the keys of comments and asks on, as they stood before, and drops the keys of
-- text_editions with their stamp and its policies. An operator runs it by hand before the down file of the table. No
-- release asks for it.
`

const textEditionsKeysDownTail = "delete from public.key_fills where table_name = 'text_editions';\ndelete from public.schema_migrations where version = 20270102062101;\n"

// RowSecurityTextEditionsSQL gives text_editions its keys, their stamp and its policies, and has comments and asks pass
// their keys on to it. The key fill takes the table as a step of its own behind those of its parents, since a row that is
// copied before them has no keys to take.
func RowSecurityTextEditionsSQL() (string, error) {
	classes := withKeysOfOldParts(RowSecurityClasses)
	keys, err := rowSecuritySQL(classes, []string{"text_editions"})
	if err != nil {
		return "", err
	}
	stamp, err := classes.stampSQL("text_editions")
	if err != nil {
		return "", err
	}
	passes, err := changedStatements(contentBeforeTextEditions(), withKeysOfOldParts(contentNewestRegistry()))
	if err != nil {
		return "", err
	}
	policies, err := rowSecurityPolicySQL(classes, "text_editions")
	if err != nil {
		return "", err
	}
	return textEditionsKeysHead + "insert into public.key_fills (table_name) values ('text_editions') on conflict (table_name) do nothing;\n" +
		keys.Columns["text_editions"] + keys.Grants + passes + stamp + policies, nil
}

// RowSecurityTextEditionsDownSQL takes them away again, and has the parents pass their keys on as before.
func RowSecurityTextEditionsDownSQL() (string, error) {
	passes, err := changedStatements(withKeysOfOldParts(contentNewestRegistry()), contentBeforeTextEditions())
	if err != nil {
		return "", err
	}
	policies, err := rowSecurityPolicies(RowSecurityClasses, "text_editions")
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	sql.WriteString(textEditionsKeysDownHead + passes + dropStampSQL("text_editions"))
	for _, policy := range policies {
		fmt.Fprintf(&sql, "drop policy %s on \"public\".\"text_editions\";\n", policy.Name)
	}
	sql.WriteString("alter table \"public\".\"text_editions\" disable row level security;\n")
	for _, column := range rowSecurityStoredColumns(RowSecurityClasses, "text_editions") {
		fmt.Fprintf(&sql, "alter table \"public\".\"text_editions\" drop column %s;\n", pgx.Identifier{column.Name}.Sanitize())
	}
	return sql.String() + textEditionsKeysDownTail, nil
}
