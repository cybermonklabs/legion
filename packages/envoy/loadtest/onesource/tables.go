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

// holdTheCleaning keeps the servers from deleting the runs of the command bar that are older than a week: it
// holds the lease under which they do that, until the function that it gives is called.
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

// noted keeps the id of each row that is there before the first build starts.
func (k *Keep) noted(ctx context.Context) error {
	statements := []string{"drop schema if exists " + keptIn + " cascade", "create schema " + keptIn}
	for _, kind := range k.kinds() {
		statements = append(statements, "create table "+keptIn+"."+atStart+tableOf[kind]+" as select id from public."+tableOf[kind])
	}
	return k.each(ctx, "the ids of the rows at the start", statements)
}

// still wants each row of the start to be there when the rows are saved.
func (k *Keep) still(ctx context.Context, v *verdict) error {
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, kind := range k.kinds() {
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

func (k *Keep) copyTables(ctx context.Context) error {
	statements := []string{"drop schema if exists " + keptIn + " cascade", "create schema " + keptIn}
	for _, kind := range k.kinds() {
		statements = append(statements, "create table "+keptIn+"."+tableOf[kind]+" as table public."+tableOf[kind])
	}
	return k.each(ctx, "a copy of the tables before the migration", statements)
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

// Moved are the rows of which a column that both tables have holds another value than before the
// migration, with the names of these columns.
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
		where b.id::text <> all($3::text[]) and (n.id is null or (to_jsonb(b) - $1::text[]) is distinct from (to_jsonb(n) - $2::text[])) order by b.id`,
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

const heldByRow = `select r.id::text, (%s)::text from public.%s r where r.id = any($1::uuid[])`

func rowAs(kind Word, followers bool) string {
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
	return strings.NewReplacer("%s)::text", object+")::text", "public.%s", "public."+tableOf[kind]).Replace(heldByRow)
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
			if one.fact != factPart {
				out[one.fact] = one.text
			}
		}
		return out
	}
	return g.stated(kind)
}

// AgainstGraph compares what each row of the kind says in its own columns with the graph, for the
// columns that are there. No row is left out: the server need not show it to anybody.
func (k *Keep) againstGraph(ctx context.Context, db *pgx.Conn, kind Word) (differ []Difference, read int, err error) {
	there, err := columnsOf(ctx, db, "public."+tableOf[kind])
	if err != nil {
		return nil, 0, err
	}
	without := slices.Clone(k.Saver.Later)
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
	ids, err := column(ctx, db, `select id::text from public.`+tableOf[kind]+` order by id`)
	if err != nil {
		return nil, 0, Fail("the ids of each "+kind, err)
	}
	statement := rowAs(kind, len(follows) > 0)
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
		for _, id := range batch {
			if held[id] == nil {
				continue
			}
			read++
			if items[id] == nil {
				differ = append(differ, Difference{kind, id, []string{factNode}})
			} else if fields := apart(inRow(kind, held[id], documents), items[id].columns(kind), without); len(fields) > 0 {
				differ = append(differ, Difference{kind, id, fields})
			}
		}
	}
	return differ, read, nil
}

// Tables compares the tables themselves, before a server of the head runs: with their copy from
// before the migration, and with the graph.
func (k *Keep) tables(ctx context.Context, v *verdict, changed []string) error {
	head := k.Builds[len(k.Builds)-1]
	return onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, kind := range k.kinds() {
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
			if err := k.tableControl(ctx, db, v, kind, changed, differ); err != nil {
				return err
			}
			faults, read, err := k.againstGraph(ctx, db, kind)
			if err != nil {
				return err
			}
			k.differences("rows of the table against the graph", kind, head, read, faults)
			v.want(len(faults) == 0, "a column of a row says something else than the graph")
		}
		return nil
	})
}

// A column that a later migration deletes is none for the control.
var spoilt = map[Word]struct{ column, to string }{
	aComment: {"author", `jsonb_set(author, '{id}', '"the control"')`}, aQuestion: {"state", `'the control'`},
	aQueuedRun: {"author_login", `'the control'`}, aShortAnswer: {"author", `jsonb_set(author, '{id}', '"the control"')`},
}

// TableControl changes one row of the copy, and wants it named, and it alone.
func (k *Keep) tableControl(ctx context.Context, db *pgx.Conn, v *verdict, kind Word, changed []string, before []Difference) error {
	known := map[string]bool{}
	for _, one := range before {
		known[one.ID] = true
	}
	k.Saver.Marks.know(spoilt[kind].column)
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
