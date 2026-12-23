package store

import (
	"strconv"
	"strings"
)

// StorageIdentity names the storage that a value kept across requests was read from, the tables
// that hold it and the triggers that mark each write of them, so that a later reader can tell
// whether every write since was marked. SQL hashes, as one statement runs, the oid and file node
// of each table, the oid and xmin of each trigger with its function's oid and xmin, the oid and
// xmin of each function, the oid, xmin and definition of each function named as a definition, and
// the row each extra part selects. It answers the empty string where
// one of them is missing or a trigger does not fire in every session (`tgenabled` other than
// `A`): a trigger disabled, or turned back on for ordinary sessions only, as a data-only restore
// with --disable-triggers leaves it (ENABLE TRIGGER ALL), misses writes and changes nothing the
// hash reads. A table's relfilenode changes when it is truncated or rewritten (VACUUM FULL,
// CLUSTER, a rewriting ALTER TABLE); a trigger's row is written again when it is disabled or
// enabled, and a function's when it is replaced; a restore with --clean makes each of them again.
// So an empty identity matches nothing a reader keeps, and any of those changes gives another one.
//
// A table answers its part only where the statement's snapshot of pg_class names the file node the
// relation stands in (pg_relation_filenode): a TRUNCATE, or a rewrite by ALTER TABLE such as SET
// LOGGED, SET UNLOGGED or SET ACCESS METHOD, is not MVCC-safe, so a reader or a worker whose
// snapshot is older than it reads the table empty and must not take it for the table it was, nor
// store what it read under the identity the table has since. Such a snapshot gets the empty
// identity. An unlogged table gets it too: a crash resets it to empty in the file node it had,
// firing no trigger. A function the reader's own statement runs is hashed by its definition for a
// like reason, since a statement runs a function as it stands, whatever its snapshot, and by its
// row's xmin: a body replaced and then restored has its old definition again, while a count made
// between the two ran the replaced body. Definitions names such functions.
//
// Each object is looked up by its name as the statement runs (to_regclass, to_regprocedure),
// through the search path that resolves the statement's own table names: a '...'::regclass
// literal is resolved when a statement is prepared, and a statement a connection keeps would go
// on naming a table a restore dropped. The comment lists (api's commentListStorageSQL) and the
// kept backlink counts (refs' keptCountStorage) are each one.
type StorageIdentity struct {
	Tables    []string
	Triggers  []StorageTrigger
	Functions []string
	// Definitions are functions the reader's own statement calls, hashed by their definition
	// (pg_get_functiondef), which a setting or a new body changes, and by their row's xmin.
	Definitions []string
	// Parts are selects of one text column named part, each answering one row, hashed beside
	// the catalog's rows: a value of the storage's own, such as an epoch a worker raises. A part
	// that answers no row, or a null, empties the identity, as a missing object does.
	Parts []string
}

// StorageTrigger is one trigger of a StorageIdentity: the table it is on and its name.
type StorageTrigger struct {
	Table, Name string
}

// SQL is the identity as one expression of type text.
func (s StorageIdentity) SQL() string {
	arms := make([]string, 0, 4+len(s.Parts))
	if len(s.Tables) > 0 {
		// The file node is compared in the select list, not the join: a condition on pg_class
		// alone is pushed into its scan, which would run pg_relation_filenode on every row of the
		// catalog instead of the tables named here.
		arms = append(arms, `select case when c.relfilenode = pg_relation_filenode(c.oid) and c.relpersistence = 'p'
			then concat_ws(' ', 'table', c.relname, c.oid, c.relfilenode) end as part
		from unnest(array[`+QuoteLiterals(s.Tables)+`]) as kept(name)
		join pg_class c on c.oid = to_regclass(kept.name)`)
	}
	if len(s.Triggers) > 0 {
		values := make([]string, len(s.Triggers))
		for i, trigger := range s.Triggers {
			values[i] = `(` + QuoteLiterals([]string{trigger.Table, trigger.Name}) + `)`
		}
		arms = append(arms, `select concat_ws(' ', 'trigger', t.tgname, t.oid, t.xmin, p.oid, p.xmin)
		from (values `+strings.Join(values, ", ")+`) as kept(rel, name)
		join pg_trigger t on t.tgrelid = to_regclass(kept.rel) and t.tgname = kept.name and t.tgenabled = 'A'
		join pg_proc p on p.oid = t.tgfoid`)
	}
	if len(s.Functions) > 0 {
		arms = append(arms, `select concat_ws(' ', 'function', p.proname, p.oid, p.xmin)
		from unnest(array[`+QuoteLiterals(s.Functions)+`]) as kept(signature)
		join pg_proc p on p.oid = to_regprocedure(kept.signature)`)
	}
	if len(s.Definitions) > 0 {
		arms = append(arms, `select concat_ws(' ', 'definition', p.proname, p.oid, p.xmin, md5(pg_get_functiondef(p.oid)))
		from unnest(array[`+QuoteLiterals(s.Definitions)+`]) as kept(signature)
		join pg_proc p on p.oid = to_regprocedure(kept.signature)`)
	}
	arms = append(arms, s.Parts...)
	want := len(s.Tables) + len(s.Triggers) + len(s.Functions) + len(s.Definitions) + len(s.Parts)
	return `coalesce((
	select case when count(part) = ` + strconv.Itoa(want) + ` then md5(string_agg(part, ',' order by part)) end
	from (
		` + strings.Join(arms, "\n\t\tunion all\n\t\t") + `
	) as storage
), '')`
}
