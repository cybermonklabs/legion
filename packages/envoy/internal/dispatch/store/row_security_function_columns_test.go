//go:build testhooks

package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	pgquery "github.com/wasilibs/go-pgquery"
)

type analysedTrigger struct{ function, table, sql string }

var (
	rowTypeVariable = regexp.MustCompile(`(?im)^(\s*)(\w+)\s+(?:public\.)?"?\w+"?%rowtype`)
	rowPlace        = regexp.MustCompile(`\b(?:new|old)\.ctid\b`)
	triggerValues   = []string{"tg_op text", "tg_table_name text", "tg_name text", "tg_when text", "tg_level text", "tg_relid oid", "tg_nargs integer", "tg_argv text[]"}
)

const mostVariables = 80

type parsedStatement struct {
	mode float64
	sql  string
}

const (
	parsedExpression      = 2
	parsedFirstAssignment = 3
)

func analyseTrigger(function, table, definition string, transitions []string) (analysedTrigger, error) {
	typed := []string{"new", "old"}
	for _, variable := range rowTypeVariable.FindAllStringSubmatch(definition, -1) {
		typed = append(typed, variable[2])
	}
	parsed, err := pgquery.ParsePlPgSqlToJSON(rowTypeVariable.ReplaceAllString(definition, "${1}${2} record"))
	if err != nil {
		return analysedTrigger{}, fmt.Errorf("parse %s: %w", function, err)
	}
	var tree any
	if err := json.Unmarshal([]byte(parsed), &tree); err != nil {
		return analysedTrigger{}, fmt.Errorf("read the parse of %s: %w", function, err)
	}
	var statements []parsedStatement
	var records []string
	variables := map[string]string{}
	var walk func(any)
	walk = func(node any) {
		switch node := node.(type) {
		case []any:
			for _, item := range node {
				walk(item)
			}
		case map[string]any:
			for _, name := range slices.Sorted(maps.Keys(node)) {
				fields, _ := node[name].(map[string]any)
				switch name {
				case "PLpgSQL_expr":
					mode, _ := fields["parseMode"].(float64)
					statements = append(statements, parsedStatement{mode, fields["query"].(string)})
					continue
				case "PLpgSQL_stmt_dynexecute":
					continue
				case "PLpgSQL_rec":
					if record := fields["refname"].(string); !slices.Contains(typed, record) {
						records = append(records, regexp.QuoteMeta(record))
					}
				case "PLpgSQL_var":
					name := fields["refname"].(string)
					kind := fields["datatype"].(map[string]any)["PLpgSQL_type"].(map[string]any)["typname"].(string)
					variables[name] = strings.TrimSpace(strings.NewReplacer("pg_catalog.", "", `"`, "").Replace(kind))
					if strings.HasPrefix(name, "__Case__") {
						variables[name] = "text"
					}
				}
				walk(node[name])
			}
		}
	}
	walk(tree)
	parameters := slices.Clone(triggerValues)
	var typedNull *regexp.Regexp
	var stamped []string
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		if len(variables) > mostVariables && strings.HasPrefix(name, "source_") {
			stamped = append(stamped, regexp.QuoteMeta(name))
			continue
		}
		parameters = append(parameters, pgx.Identifier{name}.Sanitize()+" "+variables[name])
	}
	if len(stamped) != 0 {
		typedNull = regexp.MustCompile(`\b(?:` + strings.Join(stamped, "|") + `)\b`)
	}
	for _, row := range typed {
		parameters = append(parameters, pgx.Identifier{row}.Sanitize()+" "+table)
	}
	var body []string
	add := func(sql string) {
		sql = rowPlace.ReplaceAllString(sql, "'(0,0)'::tid")
		if len(records) != 0 {
			member := `\b(?:` + strings.Join(records, "|") + `)\.\w+`
			sql = regexp.MustCompile(member+`(\s*(?:->|\?))`).ReplaceAllString(sql, "null::jsonb$1")
			sql = regexp.MustCompile(`\bcardinality\(`+member).ReplaceAllString(sql, "cardinality(null::text[]")
			sql = regexp.MustCompile(member).ReplaceAllString(sql, "null")
		}
		if typedNull != nil {
			sql = typedNull.ReplaceAllStringFunc(sql, func(name string) string { return "(null::" + variables[name] + ")" })
		}
		if sql = strings.TrimSuffix(strings.TrimSpace(sql), ";"); !slices.Contains(body, sql) {
			body = append(body, sql)
		}
	}
	for _, statement := range statements {
		switch {
		case statement.mode >= parsedFirstAssignment:
			target, value, found := strings.Cut(statement.sql, ":=")
			if !found {
				target, value, found = strings.Cut(statement.sql, "=")
			}
			if !found {
				return analysedTrigger{}, fmt.Errorf("%s assigns in another form: %s", function, statement.sql)
			}
			if target = strings.TrimSpace(target); !slices.Contains(records, regexp.QuoteMeta(target)) {
				add("select " + target)
			}
			add("select " + value)
		case statement.mode == parsedExpression:
			add("select " + statement.sql)
		default:
			add(statement.sql)
		}
	}
	var before, after string
	for _, transition := range transitions {
		name := pgx.Identifier{transition}.Sanitize()
		before += "create temp table " + name + " (like " + table + ");\n"
		after += "; drop table pg_temp." + name
	}
	return analysedTrigger{function, table, before + "create function pg_temp.analysed(" + strings.Join(parameters, ", ") +
		") returns void language sql as $analysed$\n" + strings.Join(body, ";\n") + "\n$analysed$; drop function pg_temp.analysed" + after}, nil
}

// readAComment are functions of several tables that read a column only comments has, in a branch that no row of another table
// reaches: the trigger's argument names the table, or the branch is for the copies that the bridge of the direct posts makes.
var readAComment = []string{"block_grammar_owe", "refs_forms_owe", "refs_grammar_owe", "search_items_queue_by_id"}

func analysedTriggers(t *testing.T, database *Store) []analysedTrigger {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select p.proname::text, t.tgrelid::regclass::text, pg_get_functiondef(p.oid),
			array(select distinct name::text from pg_trigger every_use, unnest(array[every_use.tgoldtable, every_use.tgnewtable]) name
				where every_use.tgfoid = p.oid and name is not null)
		from pg_trigger t join pg_proc p on p.oid = t.tgfoid join pg_language l on l.oid = p.prolang
		where not t.tgisinternal and p.pronamespace = 'public'::regnamespace and l.lanname = 'plpgsql' and p.prosrc !~* 'tg_table_name'
			and (p.proname <> all ($1::text[]) or t.tgrelid = 'public.comments'::regclass)
		group by p.oid, p.proname, t.tgrelid order by 1, 2`, readAComment)
	if err != nil {
		t.Fatal(err)
	}
	var triggers []analysedTrigger
	var function, table, definition string
	var transitions []string
	if _, err := pgx.ForEachRow(rows, []any{&function, &table, &definition, &transitions}, func() error {
		trigger, err := analyseTrigger(function, table, definition, transitions)
		triggers = append(triggers, trigger)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return triggers
}

func refusedTriggers(t *testing.T, database *Store, triggers []analysedTrigger, change string) map[string]string {
	t.Helper()
	refused := map[string]string{}
	inRolledBack(t, database, func(tx pgx.Tx) {
		if change != "" {
			ownerExec(t, tx, change)
		}
		for _, trigger := range triggers {
			if err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), trigger.sql)
				return err
			}); err != nil {
				refused[trigger.function] = err.Error()
			}
		}
	})
	return refused
}

func TestEveryTriggerFunctionNamesWhatTheMigrationsBeforeItMade(t *testing.T) {
	t.Parallel()
	stage, err := strconv.Atoi(joinedRowSecurity[:len("20060102150405")])
	if err != nil {
		t.Fatal(err)
	}
	for name, version := range map[string]int{"after the stage of the triggers": stage, "after every migration": latestVersion} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, version)
			triggers := analysedTriggers(t, database)
			if len(triggers) < 100 {
				t.Fatalf("the database holds %d trigger functions", len(triggers))
			}
			for function, reason := range refusedTriggers(t, database, triggers, "") {
				t.Errorf("%s: %s", function, reason)
			}
			for _, control := range []struct{ change, function string }{
				{`alter table messages rename column in_reply_to to gone`, "messages_row_security_stamp"},
				{`alter table pull_request_items rename column words_unread to gone`, "merge_window_stack_lending_row_security_stamp"},
				{`alter table key_fills rename column started_at to gone`, "pull_request_items_row_security_propagate"},
				{`alter function dispatch_viewer_project() rename to gone`, "messages_row_security_stamp"},
			} {
				if refusedTriggers(t, database, triggers, control.change)[control.function] == "" {
					t.Errorf("control: after %q the check finds nothing wrong with %s", control.change, control.function)
				}
			}
		})
	}
}
