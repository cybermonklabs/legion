package onesource

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const (
	keptIn      = "values_kept"
	atStart     = "start_"
	goneRow     = "(no row)"
	factProject = "project"
	followersOf = "ask_followers"
	cleaning    = "suggestion-outcomes"
)

var tableOf = map[Word]string{aComment: "comments", aQuestion: "asks", aQueuedRun: "going_runs", aShortAnswer: "going_requests"}

var factsIn = map[Word]map[string][]string{
	aComment: {"author": {factAuthor}, "created_at": {factMade}, "artifact_id": {factDocument}, "anchor": {factAnchor}},
	aQuestion: {
		"author": {factAuthor}, "created_at": {factMade}, "artifact_id": {factDocument}, "anchor": {factAnchor}, "block_artifact_id": {factBlock}, "state": {factState},
		"answer": {factSelected, factText, factAnswered, factAnswerer, factAct}, "resolution": {factResolution},
	},
	aQueuedRun:   {"author_login": {factAuthor}, "created_at": {factMade}, "conversation_id": {factConversation}, "project_key": {factProject}},
	aShortAnswer: {"author": {factAuthor}, "created_at": {factMade}, "project": {factProject}, "words": {factWords}, "ends_at": {factEnds}, "card_person": {factCard}},
}

func (k *Keep) holdTheCleaning(ctx context.Context) (func(), error) {
	db, err := connect(ctx, k.Database)
	if err != nil {
		return nil, err
	}
	free := func() { _ = db.Close(context.WithoutCancel(ctx)) }
	var held bool
	if err := db.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`, duty.LeaseNamespace, cleaning).Scan(&held); err != nil {
		free()
		return nil, Fail("the lease of the cleaning", err)
	}
	if !held {
		free()
		return nil, Refuse("a server of another program cleans this database already")
	}
	return free, nil
}

func (k *Keep) noted(ctx context.Context) error {
	statements := []string{"drop schema if exists " + keptIn + " cascade", "create schema " + keptIn}
	for _, kind := range everyKind {
		statements = append(statements, "create table "+keptIn+"."+atStart+tableOf[kind]+" as select id from public."+tableOf[kind])
	}
	return k.each(ctx, "the ids of the rows at the start", statements)
}

func (k *Keep) still(ctx context.Context, v *verdict) error {
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, kind := range everyKind {
			var all, there int
			if err := db.QueryRow(ctx, `select count(*), count(n.id) from `+keptIn+`.`+atStart+tableOf[kind]+` b left join public.`+tableOf[kind]+` n on n.id = b.id`).Scan(&all, &there); err != nil {
				return Fail("the rows of the start", err)
			}
			k.Log.Say("rows of before the first build", Name("kind", kind), Count("at_the_start", all), Count("when_saved", there))
			v.want(all == there, "rows of the copy went before they were saved")
		}
		return nil
	})
}

func (k *Keep) each(ctx context.Context, what Word, statements []string) error {
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, statement := range statements {
			if _, err := db.Exec(ctx, statement); err != nil {
				return Fail(what, err)
			}
		}
		return nil
	})
}

const thereNow = `from pg_class c join pg_attribute a on a.attrelid = c.oid
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition and a.attnum > 0 and not a.attisdropped`

func (k *Keep) countColumns(ctx context.Context, db *pgx.Conn) error {
	tables := map[string]bool{}
	for _, one := range copies() {
		tables[one.table] = true
	}
	for _, table := range tableOf {
		tables[table] = true
	}
	for table := range tables {
		columns, err := columnsOf(ctx, db, "public."+table)
		if err != nil {
			return err
		}
		if len(columns) == 0 {
			continue
		}
		var counts []string
		for _, column := range columns {
			counts = append(counts, "count("+pgx.Identifier{column}.Sanitize()+")")
		}
		if _, err := db.Exec(ctx, `update `+keptIn+`.columns k set filled = n.filled
			from (select unnest($2::text[]) as name, unnest((select array[`+strings.Join(counts, ", ")+`] from public.`+table+`)) as filled) n
			where k.table_name = $1 and k.column_name = n.name`, table, columns); err != nil {
			return Fail("the number of the values in each column", err)
		}
	}
	return nil
}

func (k *Keep) copyTables(ctx context.Context) error {
	statements := []string{
		"drop schema if exists " + keptIn + " cascade", "create schema " + keptIn,
		"create table " + keptIn + ".migrations as select version from public.schema_migrations",
		"create table " + keptIn + ".columns as select c.relname::text as table_name, a.attname::text as column_name, null::bigint as filled " + thereNow,
	}
	for _, kind := range everyKind {
		statements = append(statements, "create table "+keptIn+"."+tableOf[kind]+" as table public."+tableOf[kind])
	}
	if err := k.each(ctx, "a copy of the tables before the migration", statements); err != nil {
		return err
	}
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error { return k.countColumns(ctx, db) })
}

type goneColumn struct {
	table, column string
	filled        *int64
	tableToo      bool
}

const (
	goneCompared Word = "its values from before the migration, with the graph"
	goneUnseen   Word = "nothing"
	goneByMain   Word = "nothing, since the list of this run says that a migration of main deletes it"
)

const (
	itsNode     Word = "nothing, since it repeats ask_id and the kind of that node, where the node is there"
	itsReaders  Word = "nothing, since a trigger makes it from the row's question, or from its short answer, and it says who may read the row"
	rowSecurity      = "project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties"
)

// Deletion is a table, or one column of it, that a migration of somebody else deletes with its values.
type Deletion struct{ Table, Column, Migration string }

func (d Deletion) covers(one goneColumn) bool {
	return d.Table == one.table && (d.Column == one.column || d.Column == "" && one.tableToo)
}

func (d Deletion) fields() []Field {
	fields := []Field{Name("table", Word(d.Table)), Name("migration", Word(d.Migration))}
	if d.Column != "" {
		fields = append(fields, Name("column", Word(d.Column)))
	}
	return fields
}

func comparesTable(table string) bool {
	if table == "graph_nodes" || table == "graph_tuples" {
		return true
	}
	for _, one := range copies() {
		if one.table == table {
			return true
		}
	}
	return slices.Contains(slices.Collect(maps.Values(tableOf)), table)
}

func (k *Keep) leftOut(v *verdict) {
	for at, one := range k.MainDeletes {
		k.Log.Say("left out, since a migration of main deletes it", append(one.fields(), Count("columns", v.leftOut[at]))...)
	}
}

func (k *Keep) ran(ctx context.Context, db *pgx.Conn, v *verdict, used []string) error {
	rows, err := db.Query(ctx, `select name from public.schema_migrations where name is not null and version not in (select version from `+keptIn+`.migrations)`)
	if err != nil {
		return Fail("the migrations that ran", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return Fail("the migrations that ran", err)
	}
	for _, name := range used {
		if !slices.Contains(names, name+".up.sql") {
			k.Log.Say("a migration of the list did not run here", Name("migration", Word(name)))
			v.want(false, "a migration that the list names did not run here")
		}
	}
	return nil
}

func madeFrom(one goneColumn) Word {
	switch {
	case one.table == "ask_followers" && (one.column == "node_kind" || one.column == "node_address"):
		return itsNode
	case one.table == "ask_followers" && one.column == "project_key", one.table == "going_events" && slices.Contains(strings.Fields(rowSecurity), one.column):
		return itsReaders
	}
	return ""
}

func goneWith(one goneColumn) (Word, Word) {
	if why := madeFrom(one); why != "" {
		return why, ""
	}
	for _, copied := range copies() {
		if copied.covers(one.table, one.column) {
			return goneCompared, ""
		}
	}
	for kind, table := range tableOf {
		if table == one.table && len(factsIn[kind][one.column]) > 0 {
			return goneCompared, kind
		}
	}
	return goneUnseen, ""
}

func (k *Keep) gone(ctx context.Context, db *pgx.Conn, v *verdict, changed []string) error {
	rows, err := db.Query(ctx, `select table_name, column_name, filled, table_name not in (select c.relname::text `+thereNow+`) from `+keptIn+`.columns
		where (table_name, column_name) not in (select c.relname::text, a.attname::text `+thereNow+`) order by 1, 2`)
	if err != nil {
		return Fail("the columns that the migration deletes", err)
	}
	all, err := pgx.CollectRows(rows, func(from pgx.CollectableRow) (one goneColumn, err error) {
		return one, from.Scan(&one.table, &one.column, &one.filled, &one.tableToo)
	})
	if err != nil {
		return Fail("the columns that the migration deletes", err)
	}
	facts, unseen := map[Word][]string{}, false
	v.leftOut = make([]int, len(k.MainDeletes))
	used := slices.Clone(k.Ours)
	for _, one := range all {
		with, kind := goneWith(one)
		if kind != "" {
			facts[kind] = append(facts[kind], factsIn[kind][one.column]...)
		}
		if with == goneUnseen {
			if at := slices.IndexFunc(k.MainDeletes, func(d Deletion) bool { return d.covers(one) }); at >= 0 {
				with = goneByMain
				if v.leftOut[at]++; !slices.Contains(used, k.MainDeletes[at].Migration) {
					used = append(used, k.MainDeletes[at].Migration)
				}
			}
		}
		fields := []Field{Name("table", Word(one.table)), Name("column", Word(one.column)), Name("compared", with)}
		if one.filled != nil {
			fields = append(fields, Count("rows_with_a_value", *one.filled))
		}
		k.Log.Say("the migration deletes a column", fields...)
		unseen = unseen || with == goneUnseen && (one.filled == nil || *one.filled > 0)
	}
	v.want(!unseen, "the migration deletes values that nobody compares")
	if err := k.ran(ctx, db, v, used); err != nil {
		return err
	}
	for _, kind := range everyKind {
		if len(facts[kind]) == 0 {
			continue
		}
		faults, read, err := k.againstGraph(ctx, db, kind, keptIn+"."+tableOf[kind], lacking(comparedFacts, facts[kind]), changed)
		if err != nil {
			return err
		}
		k.differences("deleted columns as they were before the migration, against the graph", kind, k.Builds[len(k.Builds)-1], read, faults)
		v.want(len(faults) == 0, "a value of a deleted column is not in the graph")
	}
	return nil
}

func columnsOf(ctx context.Context, db *pgx.Conn, table string) ([]string, error) {
	columns, err := column(ctx, db, `select attname::text from pg_attribute where attrelid = to_regclass($1) and attnum > 0 and not attisdropped order by attnum`, table)
	if err != nil {
		return nil, Fail("the columns of a table", err)
	}
	return columns, nil
}

func lacking(all, others []string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(one string) bool { return slices.Contains(others, one) })
}

func (k *Keep) moved(ctx context.Context, db *pgx.Conn, kind Word, changed []string) ([]Difference, error) {
	table := tableOf[kind]
	then, err := columnsOf(ctx, db, keptIn+"."+table)
	if err != nil {
		return nil, err
	}
	now, err := columnsOf(ctx, db, "public."+table)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `select b.id::text, case when n.id is null then array['`+goneRow+`']
			else array(select o.key from jsonb_each(to_jsonb(b) - $1::text[]) o where to_jsonb(n)->o.key is distinct from o.value order by 1) end
		from `+keptIn+`.`+table+` b left join public.`+table+` n on n.id = b.id
		where b.id::text <> all($3::text[]) and (to_jsonb(b) - $1::text[]) is distinct from (to_jsonb(n) - $2::text[]) order by b.id`,
		append(lacking(then, now), ""), append(lacking(now, then), ""), append(slices.Clone(changed), ""))
	if err != nil {
		return nil, Fail("the table before and after the migration", err)
	}
	differ, err := pgx.CollectRows(rows, func(from pgx.CollectableRow) (Difference, error) {
		one := Difference{Kind: kind}
		return one, from.Scan(&one.ID, &one.Fields)
	})
	if err != nil {
		return nil, Fail("the table before and after the migration", err)
	}
	k.Saver.Marks.know(append(then, goneRow)...)
	return differ, nil
}

func rowAs(kind Word, from string, followers bool) string {
	list := `'[]'::jsonb`
	if followers {
		list = `(select coalesce(jsonb_agg(f), '[]') from public.` + followersOf + ` f where f.ask_id = r.id)`
	}
	object := map[Word]string{
		aComment: `jsonb_build_object('comment', to_jsonb(r) - array['body', 'search'])`,
		aQuestion: `jsonb_build_object('ask', (to_jsonb(r) - array['question', 'options', 'search']) || jsonb_build_object('block_artifact', jsonb_build_object('id', r.block_artifact_id)),
			'followers', ` + list + `)`,
		aQueuedRun:   `to_jsonb(r) || jsonb_build_object('conversation_id', coalesce(r.conversation_id, r.id))`,
		aShortAnswer: `to_jsonb(r)`,
	}[kind]
	return `select r.id::text, (` + object + `)::text from ` + from + ` r where r.id = any($1::uuid[])`
}

func inRow(kind Word, held map[string]any, documents map[string]string) facts {
	text := func(key string) string {
		text, _ := held[key].(string)
		return text
	}
	switch kind {
	case aQueuedRun:
		return facts{factAuthor: canonical(text("author_login")), factMade: timeText(text("created_at")), factConversation: canonical(text("conversation_id")), factProject: text("project_key")}
	case aShortAnswer:
		author, _ := held["author"].(map[string]any)
		return facts{
			factAuthor: canonical(person(author)), factMade: timeText(text("created_at")), factProject: text("project"),
			factWords: text("words"), factEnds: timeText(text("ends_at")), factCard: text("card_person"),
		}
	}
	return shown(kind, held, documents)
}

func (g *graphItem) columns(kind Word) facts {
	switch kind {
	case aQueuedRun:
		out := g.stated(kind)
		out[factAuthor], out[factProject] = canonical(g.by["id"]), g.project
		return out
	case aShortAnswer:
		out := facts{factAuthor: canonical(person(g.by)), factProject: g.project}
		for _, one := range g.ever(kind) {
			if one.fact != factPart && one.fact != factPartMade {
				out[one.fact] = one.text
			}
		}
		return out
	}
	return g.stated(kind)
}

func (k *Keep) againstGraph(ctx context.Context, db *pgx.Conn, kind Word, from string, apartFrom, leftOut []string) (differ []Difference, read int, err error) {
	there, err := columnsOf(ctx, db, from)
	if err != nil {
		return nil, 0, err
	}
	without := slices.Clone(apartFrom)
	for name, all := range factsIn[kind] {
		if !slices.Contains(there, name) {
			without = append(without, all...)
		}
	}
	follows, err := columnsOf(ctx, db, "public."+followersOf)
	if err != nil {
		return nil, 0, err
	}
	if len(follows) == 0 {
		without = append(without, factFollowers)
	}
	ids, err := column(ctx, db, `select id::text from `+from+` where id::text <> all($1::text[]) order by id`, append(slices.Clone(leftOut), ""))
	if err != nil {
		return nil, 0, Fail("the ids of each "+kind, err)
	}
	statement := rowAs(kind, from, len(follows) > 0)
	waiting := 0
	for batch := range slices.Chunk(ids, k.Saver.Batch) {
		rows, err := db.Query(ctx, statement, batch)
		if err != nil {
			return nil, 0, Fail("the columns of each "+kind, err)
		}
		held, documents := map[string]map[string]any{}, map[string]string{}
		var id, text string
		if _, err := pgx.ForEachRow(rows, []any{&id, &text}, func() error {
			held[strings.Clone(id)] = object([]byte(text))
			return nil
		}); err != nil {
			return nil, 0, Fail("the columns of each "+kind, err)
		}
		for _, one := range held {
			documentsIn(kind, one, documents)
		}
		if err := addresses(ctx, db, documents); err != nil {
			return nil, 0, err
		}
		items, err := fromGraph(ctx, db, nodeOf[kind], batch)
		if err != nil {
			return nil, 0, err
		}
		var bare []string
		for _, id := range batch {
			if held[id] == nil {
				continue
			}
			read++
			if items[id] == nil {
				bare = append(bare, id)
			} else if !items[id].stands(kind) {
				differ = append(differ, Difference{kind, id, []string{factNode}})
			} else if fields := apart(inRow(kind, held[id], documents), items[id].columns(kind), without); len(fields) > 0 {
				differ = append(differ, Difference{kind, id, fields})
			}
		}
		faults, owed, err := nodeless(ctx, db, kind, bare)
		if err != nil {
			return nil, 0, err
		}
		differ, waiting = append(differ, faults...), waiting+owed
	}
	k.owes(waiting)
	return differ, read, nil
}

func (k *Keep) owes(comments int) {
	if comments > 0 {
		k.owed = max(k.owed, comments)
		k.Log.Say("comments that a release made from messages have no node yet, and nobody compares their facts", Count("comments", comments))
	}
}

func (k *Keep) tables(ctx context.Context, v *verdict, changed []string) error {
	head := k.Builds[len(k.Builds)-1]
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, kind := range everyKind {
			differ, err := k.moved(ctx, db, kind, changed)
			if err != nil {
				return err
			}
			var before int
			if err := db.QueryRow(ctx, `select count(*) from `+keptIn+`.`+tableOf[kind]).Scan(&before); err != nil {
				return Fail("the copy of the tables", err)
			}
			k.differences("rows of the table before and after the migration", kind, head, before, differ)
			v.want(len(differ) == 0, "a column of a row is another one after the migration")
			if before > 0 || slices.Contains(k.kinds(), kind) {
				if err := k.tableControl(ctx, db, v, kind, changed, differ); err != nil {
					return err
				}
			}
			faults, read, err := k.againstGraph(ctx, db, kind, "public."+tableOf[kind], k.Saver.Later, nil)
			if err != nil {
				return err
			}
			k.differences("rows of the table against the graph", kind, head, read, faults)
			v.want(len(faults) == 0, "a column of a row says something else than the graph")
		}
		return k.gone(ctx, db, v, changed)
	})
}

var spoilt = map[Word]struct{ column, to string }{
	aComment: {"author", `jsonb_set(author, '{id}', '"the control"')`}, aQuestion: {"state", `'the control'`},
	aQueuedRun: {"author_login", `'the control'`}, aShortAnswer: {"author", `jsonb_set(author, '{id}', '"the control"')`},
}

func (k *Keep) tableControl(ctx context.Context, db *pgx.Conn, v *verdict, kind Word, changed []string, before []Difference) error {
	known := map[string]bool{}
	for _, one := range before {
		known[one.ID] = true
	}
	k.Saver.Marks.know(spoilt[kind].column)
	if _, err := db.Exec(ctx, "begin"); err != nil {
		return Fail("the control of the table", err)
	}
	defer func() { _, _ = db.Exec(context.WithoutCancel(ctx), "rollback") }()
	var id string
	err := db.QueryRow(ctx, `update `+keptIn+`.`+tableOf[kind]+` set `+spoilt[kind].column+` = `+spoilt[kind].to+`
		where id = (select id from `+keptIn+`.`+tableOf[kind]+` where id::text <> all($1::text[]) order by id limit 1) returning id::text`,
		slices.Concat([]string{""}, changed, slices.Collect(maps.Keys(known)))).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		v.want(len(before) > 0, "no row is there for the control")
		return nil
	}
	if err != nil {
		return Fail("the control of the table", err)
	}
	after, err := k.moved(ctx, db, kind, changed)
	if err != nil {
		return err
	}
	after = slices.DeleteFunc(after, func(one Difference) bool { return known[one.ID] })
	named := len(after) == 1 && after[0].ID == id && slices.Equal(after[0].Fields, []string{spoilt[kind].column})
	k.Log.Say("the control of the table", Name("kind", kind), ID("changed", id), Name("field", Word(spoilt[kind].column)), Count("named", len(after)), Yes("as_wanted", named))
	v.want(named, "the comparison of the table does not name the row that the control changed, and it alone")
	return nil
}

func (k *Keep) dropCopies(ctx context.Context) error {
	return k.each(ctx, "the copy of the tables", []string{"drop schema if exists " + keptIn + " cascade"})
}
