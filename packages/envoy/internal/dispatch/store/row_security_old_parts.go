//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
)

func (l RowSecurityList) keysEnded() []string {
	var ended []string
	for _, name := range slices.Sorted(maps.Keys(l)) {
		if l[name].KeysEnded {
			ended = append(ended, name)
		}
	}
	return ended
}

func withKeysOfOldParts(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, table := range classes {
		table.KeysEnded = false
		classes[name] = table
	}
	return classes
}

const oldPartsKeysHead = `-- 20270102095000_old_parts_keys_ended.up.sql: the old tables of parts take no keys any more.
--
-- This release reads the parts and the earlier words of comments and questions from text_editions alone, and the next one
-- drops the seven tables. So the key fill passes them by: their steps in key_fills are marked as ended before anything
-- else, since a batch of the fill takes that row before it takes the table. started_at stays as it is.
--
-- The parents of the seven have one function each that passes their keys on, and this replaces it by one that leaves the
-- seven out. Their stamps, their policies and their rights stay, because a server of the release before still writes them,
-- and its rows need their keys.
--
-- A rollback is an image rollback. That release passes no keys on by itself: these functions do. So where a comment
-- or a question changes its project after this, its rows in the seven keep the keys of the old one.
set local lock_timeout = '500ms';

`

const oldPartsKeysDownHead = `-- Has the parents of the old tables of parts pass their keys on to them again. An operator runs it by hand. No release asks
-- for it. The key fill then takes a step for each of the seven again, so their rows in key_fills are open.
set local lock_timeout = '500ms';

`

const oldPartsKeysMigration = "20270102095000_old_parts_keys_ended"

func oldPartsSteps() string {
	steps := make([]string, 0, 7)
	for _, name := range RowSecurityClasses.keysEnded() {
		steps = append(steps, QuoteLiteral(name))
	}
	return strings.Join(steps, ", ")
}

// RowSecurityOldPartsSQL ends the key fill of the old tables of parts and takes them out of the functions of their parents.
func RowSecurityOldPartsSQL() (string, error) {
	passes, err := changedStatements(withKeysOfOldParts(contentNewestRegistry()), contentNewestRegistry())
	return oldPartsKeysHead + "insert into public.key_fills as fill (table_name, done_at) select step, now() from unnest(array[" + oldPartsSteps() +
		"]) step\n  on conflict (table_name) do update set done_at = coalesce(fill.done_at, excluded.done_at);\n\n" + passes, err
}

// RowSecurityOldPartsDownSQL has the parents pass their keys on to the old tables again.
func RowSecurityOldPartsDownSQL() (string, error) {
	passes, err := changedStatements(contentNewestRegistry(), withKeysOfOldParts(contentNewestRegistry()))
	version, _, _ := strings.Cut(oldPartsKeysMigration, "_")
	return oldPartsKeysDownHead + passes + "update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name in (" + oldPartsSteps() +
		");\ndelete from public.schema_migrations where version = " + version + ";\n", err
}
