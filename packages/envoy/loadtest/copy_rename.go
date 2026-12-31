package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type copyRename struct{ old, new string }

type copyNameForm struct {
	before, after string
	fold          bool
	name          func(byte) bool
	gitSuffix     bool
}

var copyRepoNameForm = copyNameForm{
	before:    `(^|[^A-Za-z0-9_.-])`,
	after:     `(?=$|[^A-Za-z0-9_.-]|\.(?:git)?(?:$|[^A-Za-z0-9_.-]))`,
	fold:      true,
	name:      func(c byte) bool { return copyAlnum(c) || c == '_' || c == '.' || c == '-' },
	gitSuffix: true,
}

var copyKeyNameForm = copyNameForm{before: `(^|[^A-Za-z0-9])`, after: `(?=$|[^A-Za-z0-9])`, name: copyAlnum}

func copyAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func (form copyNameForm) renameIn(text string, renames []copyRename) string {
	for _, rename := range renames {
		if rename.old == "" {
			continue
		}
		var out strings.Builder
		last := 0
		for at := 0; at+len(rename.old) <= len(text); at++ {
			if !form.holds(text, at, rename.old) {
				continue
			}
			out.WriteString(text[last:at])
			out.WriteString(rename.new)
			at += len(rename.old) - 1
			last = at + 1
		}
		if last > 0 {
			out.WriteString(text[last:])
			text = out.String()
		}
	}
	return text
}

func (form copyNameForm) holds(text string, at int, name string) bool {
	end := at + len(name)
	held := text[at:end] == name
	if form.fold {
		held = asciiFoldEqual(text[at:end], name)
	}
	if !held || at > 0 && form.name(text[at-1]) {
		return false
	}
	if end == len(text) || !form.name(text[end]) {
		return true
	}
	if !form.gitSuffix || text[end] != '.' {
		return false
	}
	end++
	if end+3 <= len(text) && asciiFoldEqual(text[end:end+3], "git") {
		end += 3
	}
	return end == len(text) || !form.name(text[end])
}

func asciiFoldEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range len(a) {
		x, y := a[index], b[index]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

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

func sqlLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

type copyRepoColumn struct {
	table, name, typ, category string
	array                      bool
}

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

func repoValueSQL(c copyRepoColumn, fold bool) (set, changed string, ok bool) {
	col := quoteIdent(c.name)
	var held, before, after string
	elem := func(x string) string {
		switch c.typ {
		case "json", "jsonb":
			return fmt.Sprintf("pg_temp.loadtest_rename(%s::text)::%s", x, c.typ)
		case "bytea":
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
		set = fmt.Sprintf("case when %[1]s is null then null else array(select %[2]s from unnest(%[1]s) with ordinality u(x, o) order by o)::%[3]s[] end", col, elem("x"), quoteIdent(c.typ))
		held = fmt.Sprintf("exists (select 1 from unnest(%s) x where %s like any($1::text[]))", col, text("x"))
		before, after = col+"::text", set+"::text"
	default:
		set = elem(col)
		held = fmt.Sprintf("%s like any($1::text[])", text(col))
		before, after = col+"::text", set+"::text"
	}
	return set, fmt.Sprintf("(%s and %s is distinct from %s)", held, after, before), true
}

func keptTextColumns(ctx context.Context, pool *store.Pool) (map[string][]copyRepoColumn, error) {
	rows, err := pool.Query(ctx, copyRepoColumnsSQL)
	if err != nil {
		return nil, fmt.Errorf("read the columns: %w", err)
	}
	byTable := map[string][]copyRepoColumn{}
	var c copyRepoColumn
	if _, err := pgx.ForEachRow(rows, []any{&c.table, &c.name, &c.typ, &c.category, &c.array}, func() error {
		rule, ok := copyRules[c.table]
		if !ok || (rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal) || slices.Contains(copyDocumentRoomTables, c.table) || copyVersionTextColumns[c.table] == c.name {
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

func copyHoldsColumn(byTable map[string][]copyRepoColumn, table, name string) bool {
	return slices.ContainsFunc(byTable[table], func(c copyRepoColumn) bool { return c.name == name })
}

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
	var updates []string
	versions := "select null::uuid where false"
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		cols := slices.DeleteFunc(slices.Clone(byTable[table]), func(c copyRepoColumn) bool { return copyBranchColumn(table, c.name) })
		if len(cols) == 0 {
			continue
		}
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
		var sets, where, inputsChanged []string
		for i, c := range cols {
			if holds[i] {
				set, held, _ := repoValueSQL(c, form.fold)
				if (table == "pull_request_heads" && (c.name == "repo" || c.name == "title" || c.name == "head_sha")) ||
					(table == "pull_request_texts" && (c.name == "repo" || c.name == "title" || c.name == "body")) {
					inputsChanged = append(inputsChanged, fmt.Sprintf("%s is distinct from %s", quoteIdent(c.name), set))
				}
				sets = append(sets, fmt.Sprintf("%s = %s", quoteIdent(c.name), set))
				where = append(where, held)
			}
		}
		if len(inputsChanged) > 0 {
			changed := strings.Join(inputsChanged, " or ")
			if table == "pull_request_heads" {
				sets = append(sets, "read_inputs_digest = case when read_inputs_digest is not null and ("+changed+") then '' else read_inputs_digest end")
			} else if _, err := tx.Exec(ctx, `update pull_request_heads h set read_inputs_digest = ''
				where h.read_inputs_digest is not null and exists (
					select 1 from pull_request_texts where repo = h.repo and number = h.number and (`+changed+`))`); err != nil {
				return nil, fmt.Errorf("invalidate the read inputs of renamed pull request texts: %w", err)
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

func copyDocumentSeed(document, markdown string) ([]byte, error) {
	seed, err := docs.CopySeedUpdate(markdown)
	if err != nil {
		return nil, fmt.Errorf("CopySeedUpdate for %s: %w", document, errDocumentUnread)
	}
	return seed, nil
}

func reseedDocuments(ctx context.Context, database *store.Store, ids []string) error {
	persist := docs.NewPgVersioned(database)
	for _, id := range ids {
		_, newest, _, err := versions.Newest(ctx, database.Pool, id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the newest version of document %s: %w", id, err)
		}
		seedUpdate, err := copyDocumentSeed(id, newest.Text)
		if err != nil {
			return err
		}
		if err := reseedOneDocumentRoom(ctx, database.Pool, persist, id, seedUpdate); err != nil {
			return fmt.Errorf("reseed document %s: %w", id, err)
		}
	}
	return nil
}
