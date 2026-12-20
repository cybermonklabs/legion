package main

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyRename is one made-up name the copy writes over a name wherever a value names it whole.
type copyRename struct{ old, new string }

// copyNameForm is how a kind of name stands in a value: the SQL regular expressions of the
// characters before it (a group, written back) and after it (a lookahead), and whether a name is
// matched in any case, its renames then holding it lower-cased.
type copyNameForm struct {
	before, after string
	fold          bool
}

// copyRepoNameForm is a repository's name, which stands between characters no repository name
// holds, whatever the value's length: as the value itself, in a GitHub URL or remote, as
// owner/repo#42 or owner/repo@sha, in prose, or as a JSON string; a trailing .git is its remote's.
// GitHub matches a repository in any case.
var copyRepoNameForm = copyNameForm{
	before: `(^|[^A-Za-z0-9_.-])`,
	after:  `(?=$|[^A-Za-z0-9_.-]|\.(?:git)?(?:$|[^A-Za-z0-9_.-]))`,
	fold:   true,
}

// copyKeyNameForm is a project's key, which stands between characters that are no letter or digit:
// alone, in each of its issue keys (KEY-12), and in a reference to either.
var copyKeyNameForm = copyNameForm{before: `(^|[^A-Za-z0-9])`, after: `(?=$|[^A-Za-z0-9])`}

// renameFunctionsSQL are form's functions, in the session's own schema: each writes, for each row
// of pg_temp.loadtest_rename_map, its new name over each place a value names its old one whole.
// The bytea form reads a value as UTF-8 text and leaves one that is no such text as it is.
func renameFunctionsSQL(form copyNameForm) string {
	held, flags := "strpos(o, m.old) > 0", "g"
	if form.fold {
		held, flags = "strpos(lower(o), m.old) > 0", "gi"
	}
	return fmt.Sprintf(`
create function pg_temp.loadtest_rename(v text) returns text language plpgsql stable as $f$
declare
	m record;
	o text := v;
begin
	if v is null then
		return v;
	end if;
	for m in select old, new, pattern from pg_temp.loadtest_rename_map loop
		if %s then
			o := regexp_replace(o, %s || m.pattern || %s, '\1' || m.new, %s);
		end if;
	end loop;
	return o;
end
$f$;
create function pg_temp.loadtest_rename_bytea(v bytea) returns bytea language plpgsql stable as $f$
begin
	return convert_to(pg_temp.loadtest_rename(convert_from(v, 'UTF8')), 'UTF8');
exception when others then
	return v;
end
$f$;`, held, sqlLiteral(form.before), sqlLiteral(form.after), sqlLiteral(flags))
}

// sqlLiteral is s as a SQL string literal.
func sqlLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// copyRepoColumn is one column a rename reads: its table, name and type, and the type's category
// (pg_type.typcategory) or its elements' for an array.
type copyRepoColumn struct {
	table, name, typ, category string
	array                      bool
}

// copyRepoColumnsSQL lists every column of a base table of public with its type's category, an
// array's being its elements'. A partition is left out: a statement on its partitioned table
// reaches its rows, and two statements of one query must not write one row.
const copyRepoColumnsSQL = `
	select c.relname::text, a.attname::text, coalesce(el.typname, ty.typname)::text,
		coalesce(el.typcategory, ty.typcategory)::text, el.oid is not null
	from pg_attribute a
	join pg_class c on c.oid = a.attrelid
	join pg_namespace ns on ns.oid = c.relnamespace
	join pg_type ty on ty.oid = a.atttypid
	left join pg_type el on el.oid = ty.typelem and ty.typcategory = 'A'
	where ns.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition and a.attnum > 0 and not a.attisdropped
	  and a.attgenerated = ''
	order by 1, 2`

// repoValueSQL is the value of column c with each name of pg_temp.loadtest_rename_map renamed, and
// the test that a row's c names one ($1, the names as like patterns, lower-cased where fold) and
// changes: text of the string category, and arrays of it; JSON, and arrays of it; and bytea read as
// UTF-8 text. ok is false for a type that can hold no name: an enum, whose labels the schema fixes,
// and every type that is no text, such as a number, a time, a UUID or a vector.
func repoValueSQL(c copyRepoColumn, fold bool) (set, changed string, ok bool) {
	col := quoteIdent(c.name)
	var held, before, after string
	elem := func(x string) string {
		switch {
		case c.typ == "json" || c.typ == "jsonb":
			return fmt.Sprintf("pg_temp.loadtest_rename(%s::text)::%s", x, c.typ)
		case c.typ == "bytea":
			return fmt.Sprintf("pg_temp.loadtest_rename_bytea(%s)", x)
		default:
			return fmt.Sprintf("pg_temp.loadtest_rename(%s)::%s", x, quoteIdent(c.typ))
		}
	}
	text := func(x string) string {
		if c.typ == "bytea" {
			x = fmt.Sprintf("encode(%s, 'escape')", x)
		} else {
			x += "::text"
		}
		if fold {
			return "lower(" + x + ")"
		}
		return x
	}
	switch {
	case c.category != "S" && c.typ != "json" && c.typ != "jsonb" && c.typ != "bytea":
		return "", "", false
	case c.array:
		set = fmt.Sprintf("array(select %s from unnest(%s) with ordinality u(x, o) order by o)::%s[]", elem("x"), col, quoteIdent(c.typ))
		held = fmt.Sprintf("exists (select 1 from unnest(%s) x where %s like any($1::text[]))", col, text("x"))
		before, after = col+"::text", set+"::text"
	default:
		set = elem(col)
		held = fmt.Sprintf("%s like any($1::text[])", text(col))
		before, after = col+"::text", set+"::text"
	}
	return set, fmt.Sprintf("(%s and %s is distinct from %s)", held, after, before), true
}

// keptTextColumns is each column that can hold text (repoValueSQL) of each table the copy keeps,
// by table, but the document rooms (copyDocumentRoomTables), whose Yjs state no text rule can
// rewrite. A column of a composite type is refused by name, since no rule can read its fields.
func keptTextColumns(ctx context.Context, pool *store.Pool) (map[string][]copyRepoColumn, error) {
	rows, err := pool.Query(ctx, copyRepoColumnsSQL)
	if err != nil {
		return nil, fmt.Errorf("read the columns: %w", err)
	}
	byTable := map[string][]copyRepoColumn{}
	var c copyRepoColumn
	if _, err := pgx.ForEachRow(rows, []any{&c.table, &c.name, &c.typ, &c.category, &c.array}, func() error {
		rule, ok := copyRules[c.table]
		if !ok || (rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal) || slices.Contains(copyDocumentRoomTables, c.table) {
			return nil
		}
		if c.category == "C" {
			return fmt.Errorf("%s.%s is of the composite type %s, which the copy's text rules cannot read: give the copy a rule for its fields", c.table, c.name, c.typ)
		}
		if _, _, ok := repoValueSQL(c, false); ok {
			byTable[c.table] = append(byTable[c.table], c)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the columns: %w", err)
	}
	return byTable, nil
}

// renameWholeNames writes, in tx, each rename's new name over its old one wherever a value of a
// column of byTable names it whole, as form says a name stands, in every table that holds one in
// one statement, so a foreign key that does not cascade is checked once every table holds the new
// name. It answers the documents whose newest version's markdown it changed, whose rooms then need
// seeding again from that markdown (reseedDocuments).
func renameWholeNames(ctx context.Context, tx pgx.Tx, byTable map[string][]copyRepoColumn, renames []copyRename, form copyNameForm) ([]string, error) {
	if len(renames) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `create temp table loadtest_rename_map (old text primary key, new text not null, pattern text not null) on commit drop`); err != nil {
		return nil, err
	}
	likes := make([]string, len(renames))
	for i, r := range renames {
		if _, err := tx.Exec(ctx, `insert into pg_temp.loadtest_rename_map (old, new, pattern) values ($1, $2, $3)`, r.old, r.new, regexp.QuoteMeta(r.old)); err != nil {
			return nil, err
		}
		likes[i] = "%" + r.old + "%"
	}
	if _, err := tx.Exec(ctx, renameFunctionsSQL(form)); err != nil {
		return nil, fmt.Errorf("make the rename's functions: %w", err)
	}
	// Each table's update is a data-modifying query of one statement; the documents whose versions
	// it changes are the ones artifact_versions' update returns.
	var updates []string
	versions := "select null::uuid where false"
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		cols := byTable[table]
		helds := make([]string, len(cols))
		for i, c := range cols {
			_, helds[i], _ = repoValueSQL(c, form.fold)
		}
		holds := make([]bool, len(cols))
		dest := make([]any, len(cols))
		probe := make([]string, len(cols))
		for i, held := range helds {
			dest[i] = &holds[i]
			probe[i] = "coalesce(bool_or(" + held + "), false)"
		}
		if err := tx.QueryRow(ctx, fmt.Sprintf("select %s from %s where %s", strings.Join(probe, ", "), quoteIdent(table), strings.Join(helds, " or ")), likes).Scan(dest...); err != nil {
			return nil, fmt.Errorf("find the names %s holds: %w", table, err)
		}
		var sets, where []string
		for i, c := range cols {
			if holds[i] {
				set, held, _ := repoValueSQL(c, form.fold)
				sets = append(sets, fmt.Sprintf("%s = %s", quoteIdent(c.name), set))
				where = append(where, held)
			}
		}
		if len(sets) == 0 {
			continue
		}
		name := fmt.Sprintf("u%d", len(updates))
		returning := "1"
		if table == "artifact_versions" {
			returning, versions = "artifact_id", "select artifact_id from "+name
		}
		updates = append(updates, fmt.Sprintf("%s as (update %s set %s where %s returning %s)", name, quoteIdent(table), strings.Join(sets, ", "), strings.Join(where, " or "), returning))
	}
	var reseed []string
	if len(updates) > 0 {
		rows, err := tx.Query(ctx, "with "+strings.Join(updates, ",\n")+"\nselect a.id::text from artifacts a where a.kind = 'doc' and a.id in ("+versions+") order by 1", likes)
		if err != nil {
			return nil, err
		}
		if reseed, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `drop function pg_temp.loadtest_rename_bytea(bytea); drop function pg_temp.loadtest_rename(text); drop table pg_temp.loadtest_rename_map`); err != nil {
		return nil, err
	}
	return reseed, nil
}

// reseedDocuments gives each document of ids a room of one update made from its newest version's
// markdown, as a private document is reseeded: the document rooms (copyDocumentRoomTables) hold
// Yjs state, which no text rule can rewrite.
func reseedDocuments(ctx context.Context, database *store.Store, ids []string) error {
	persist := docs.NewPgVersioned(database)
	for _, id := range ids {
		var markdown string
		if err := database.Pool.QueryRow(ctx, `select coalesce(markdown, '') from artifact_versions where artifact_id = $1::uuid order by number desc limit 1`, id).Scan(&markdown); err != nil {
			return fmt.Errorf("read the newest version of document %s: %w", id, err)
		}
		seedUpdate, err := docs.CopySeedUpdate(markdown)
		if err != nil {
			return fmt.Errorf("CopySeedUpdate for %s: %w", id, err)
		}
		if err := reseedOneDocumentRoom(ctx, database.Pool, persist, id, seedUpdate); err != nil {
			return fmt.Errorf("reseed document %s: %w", id, err)
		}
	}
	return nil
}
