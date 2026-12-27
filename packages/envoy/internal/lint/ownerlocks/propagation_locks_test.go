package ownerlocks

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestAPropagationsLocksAreForAKeyChangeInKeyOrder(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	const file = "internal/dispatch/store/row_security_propagation.go"
	const moved = "changedColumns(passed)"
	const guard = "it is not taken only for an insert or a change of a key column"
	const order = "its rows are not taken in the table's KeyOrder"
	const assembly = "it is not assembled into a trigger function"
	const notTheSelfRow = "its lock is not perform 1 from .* held where held\\.ctid = new\\.ctid for update"
	const notKeyShare = "its lock is not a for key share"
	below, above, upper := propagationKinds["below"], propagationKinds["above"], propagationKinds["upper"]
	unguarded := func(lock string) string {
		return strings.TrimSuffix(strings.TrimPrefix(lock, "if %s then\n"), "end if;\n")
	}
	anotherTablesOrder := below
	anotherTablesOrder.order = `row, "t"`
	cases := []struct {
		name                   string
		kind                   propagationKind
		text, arguments, fault string
		changed                []string
	}{
		{"belowAlways", below, below.lock, below.arguments, guard, []string{`"true"`}},
		{"belowOnAnyUpdate", below, below.lock, below.arguments, guard, []string{`"tg_op = 'UPDATE'"`}},
		{"belowByAFlag", below, below.lock, below.arguments, guard, []string{`"rows_moved"`}},
		{"belowOnATitle", below, below.lock, below.arguments, guard, []string{`changedColumns([]string{"title"})`}},
		{"belowFromTwoCallers", below, below.lock, below.arguments, guard, []string{moved, `"true"`}},
		{"belowInRowOrder", below, below.lock, `changed, child, row, on, "t.ctid"`, order, []string{moved}},
		{"belowInAnotherTablesOrder", anotherTablesOrder, below.lock, below.arguments, order, []string{moved}},
		{"belowUnordered", below, strings.Replace(below.lock, " order by %s", "", 1), "changed, child, row, on", notTheSelfRow, []string{moved}},
		{"belowWithoutAnIf", below, unguarded(below.lock), "child, row, on, order", notTheSelfRow, []string{moved}},
		{"belowForNoKeyUpdate", below, strings.Replace(below.lock, "for update", "for no key update", 1), below.arguments, notKeyShare, []string{moved}},
		{"belowNeverAssembled", below, below.lock, below.arguments, assembly, nil},
		{"belowInAVoidFunction", below, below.lock, below.arguments, assembly, nil},
		{"belowThenSent", below, below.lock, below.arguments, "Go can send it: sendBelow passes it to query", nil},
		{"belowAsAValue", below, below.lock, below.arguments, guard, nil},
		{"unlistedBelow", below, below.lock, below.arguments, "", []string{moved}},
		{"aboveAlways", above, above.lock, above.arguments, guard, []string{`"true"`}},
		{"aboveForShare", above, strings.Replace(above.lock, "for update", "for share", 1), above.arguments, notKeyShare, []string{moved}},
		{"upperAlways", upper, upper.lock, upper.arguments, guard, []string{`"true"`}},
		{"upperInRowOrder", upper, upper.lock, `changed, child, row, on, upper, changesOn, "p.ctid"`, order, []string{moved}},
		{"upperForUpdate", upper, strings.Replace(upper.lock, "for no key update", "for update", 1), upper.arguments, notTheSelfRow, []string{moved}},
		{"upperUnordered", upper, strings.Replace(upper.lock, " order by %s", "", 1), "changed, child, row, on, upper, changesOn", notKeyShare, []string{moved}},
		{"upperWithoutAnIf", upper, unguarded(upper.lock), "child, row, on, upper, changesOn, order", notKeyShare, []string{moved}},
		{"unlistedUpper", upper, upper.lock, upper.arguments, "", []string{moved}},
	}
	listed := map[string]map[string][]string{file: {
		"RowSecurityList.propagateSQL": {"function public.%s_row_security_propagate("},
		"RowSecurityList.lockBelow":    {below.entry},
		"RowSecurityList.lockAbove":    {above.entry},
		"RowSecurityList.lockUpper":    {upper.entry}}}
	var source, assembled strings.Builder
	source.WriteString(propagationFixture)
	for _, fixture := range cases {
		want := "^ownerlocks: the statement in RowSecurityList\\." + fixture.name + " (?:takes a row lock on|locks a row of) .*, and "
		if fixture.fault == "" {
			want += "no entry of ownerlocks\\.TriggerLocks names it$"
		} else {
			want += "its entry of ownerlocks\\.TriggerLocks does not hold: " + fixture.fault + "$"
			listed[file]["RowSecurityList."+fixture.name] = []string{fixture.kind.entry}
		}
		source.WriteString(fixture.kind.method(fixture.name, fixture.text, fixture.arguments, "`"+want+"`"))
		for _, changed := range fixture.changed {
			fmt.Fprintf(&assembled, "\tparts = append(parts, %q + %s + %q)\n", propagationPrefix, fixture.kind.callOf(fixture.name, changed), propagationSuffix)
		}
	}
	const passed = "\tpassed := slices.Clone(l.KeyColumns(parent))\n"
	fmt.Fprintf(&source, "\nfunc (l RowSecurityList) adversariesSQL(parent string) string {\n%s\tvar parts []string\n%s\treturn strings.Join(parts, \"\\n\")\n}\n", passed, assembled.String())
	fmt.Fprintf(&source, "\nfunc (l RowSecurityList) lockOnlySQL(parent string) string {\n%s\treturn %q + %s + %q\n}\n", passed, "create function public.lock_rows_below() returns void language plpgsql as $$ begin ", below.callOf("belowInAVoidFunction", moved), " end $$;")
	fmt.Fprintf(&source, "\nfunc (l RowSecurityList) neverAssembledSQL(parent string) {\n%s\t_ = %s\n}\n", passed, below.callOf("belowNeverAssembled", moved))
	fmt.Fprintf(&source, "\nfunc sendBelow(l RowSecurityList, parent string, query func(string)) {\n%s\tquery(%q + %s + %q)\n}\n", passed, propagationPrefix, below.callOf("belowThenSent", moved), propagationSuffix)
	fmt.Fprintf(&source, "\nfunc (l RowSecurityList) valueSQL(parent string) string {\n%s\ttake := l.belowAsAValue\n\treturn %q + take(%s, %s) + %q\n}\n", passed, propagationPrefix, moved, below.call, propagationSuffix)
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{module + file: source.String()})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	analysistest.Run(t, dir, newAnalyzer(listed), module+"internal/dispatch/store")
}

type propagationKind struct {
	lock, arguments, entry, parameters, order, call string
}

var propagationKinds = map[string]propagationKind{
	"below": {
		lock:       "if %s then\n  perform 1 from public.%s t, (select (%s).*) p where %s order by %s for update of t;\nend if;\n",
		arguments:  "changed, child, row, on, order",
		entry:      "perform 1 from public.%s t, (select (%s).*) p",
		parameters: "child, row, on",
		order:      `child, "t"`,
		call:       `"comments", "new", "p.id = t.reply_to"`,
	},
	"above": {
		lock:       "if %s then\n  perform 1 from public.%s p, (select (%s).*) t where %s order by %s for update of p;\nend if;\n",
		arguments:  "changed, target, row, on, order",
		entry:      "perform 1 from public.%s p, (select (%s).*) t",
		parameters: "target, row, on",
		order:      `target, "p"`,
		call:       `"going_requests", "new", "p.id = t.request_id"`,
	},
	"upper": {
		lock:       "if %s then\n  perform 1 from (select t.* from public.%s t, (select (%s).*) p where %s) t, public.%s p where %s order by %s for no key update of p;\nend if;\n",
		arguments:  "changed, child, row, on, upper, changesOn, order",
		entry:      "perform 1 from (select t.* from public.%s t, (select (%s).*) p",
		parameters: "child, row, on, upper, changesOn",
		order:      `upper, "p"`,
		call:       `"going_request_posts", "new", "p.id = t.comment_id", "going_requests", "p.id = t.request_id"`,
	},
}

func (k propagationKind) method(name, text, arguments, want string) string {
	return strings.NewReplacer("@NAME@", name, "@PARAMETERS@", k.parameters, "@ORDER@", k.order, "@FORMAT@", strconv.Quote(text), "@ARGS@", arguments, "@WANT@", want).Replace(`
func (l RowSecurityList) @NAME@(changed, @PARAMETERS@ string) string {
	order, err := l.propagationOrder(@ORDER@)
	if err != nil {
		return ""
	}
	_ = order
	var sql strings.Builder
	fmt.Fprintf(&sql, @FORMAT@, @ARGS@) // want @WANT@
	return sql.String()
}
`)
}

func (k propagationKind) callOf(method, changed string) string {
	return "l." + method + "(" + changed + ", " + k.call + ")"
}

const propagationPrefix = "create function public.rows_moved() returns trigger language plpgsql as $$ begin "

const propagationSuffix = " return null; end $$; create trigger rows_moved after insert or update on public.comments for each row execute function public.rows_moved();"

const propagationFixture = `package store

import (
	"fmt"
	"slices"
	"strings"
)

type RowSecurityList map[string][]string

func (l RowSecurityList) KeyColumns(name string) []string {
	return []string{"project_key", "target_project_keys"}
}

func columnsRead(on, row string) ([]string, error) { return []string{"id"}, nil }

func changedColumns(columns []string) string {
	if len(columns) == 0 {
		return "false"
	}
	changes := make([]string, len(columns))
	for i, column := range columns {
		changes[i] = "new." + column + " is distinct from old." + column
	}
	return "(" + strings.Join(changes, " or ") + ")"
}

func (l RowSecurityList) rowOrder(name string) ([]string, error) {
	order := l[name]
	if len(order) == 0 {
		return nil, fmt.Errorf("row security: %s has no KeyOrder", name)
	}
	return slices.Clone(order), nil
}

func (l RowSecurityList) propagationOrder(name, alias string) (string, error) {
	columns, err := l.rowOrder(name)
	if err != nil {
		return "", err
	}
	for index := range columns {
		columns[index] = alias + "." + columns[index]
	}
	return strings.Join(columns, ", "), nil
}

func (l RowSecurityList) lockBelow(changed, child, row, on string) (string, error) {
	order, err := l.propagationOrder(child, "t")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("if %s then\n  perform 1 from public.%s t, (select (%s).*) p where %s order by %s for update of t;\nend if;\n", changed, child, row, on, order), nil
}

func (l RowSecurityList) lockAbove(changed, target, row, on string) (string, error) {
	order, err := l.propagationOrder(target, "p")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("if %s then\n  perform 1 from public.%s p, (select (%s).*) t where %s order by %s for update of p;\nend if;\n", changed, target, row, on, order), nil
}

func (l RowSecurityList) lockUpper(changed, child, row, on, upper, changesOn string) (string, error) {
	order, err := l.propagationOrder(upper, "p")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("if %s then\n  perform 1 from (select t.* from public.%s t, (select (%s).*) p where %s) t, public.%s p where %s order by %s for no key update of p;\nend if;\n", changed, child, row, on, upper, changesOn, order), nil
}

func (l RowSecurityList) propagationWrite(above bool, changed, table, row, on string) (string, error) {
	if above {
		taken, err := l.lockAbove(changed, table, row, on)
		return taken + fmt.Sprintf("update public.%s p set project_key = p.project_key from (select (%s).*) t where %s;\n", table, row, on), err
	}
	taken, err := l.lockBelow(changed, table, row, on)
	return taken + fmt.Sprintf("update public.%s t set project_key = t.project_key from (select (%s).*) p where %s;\n", table, row, on), err
}

func (l RowSecurityList) propagateSQL(parent, child, on, upper, changesOn string) (string, error) {
	joins, err := columnsRead(on, "p")
	if err != nil {
		return "", err
	}
	passed := slices.Clone(l.KeyColumns(parent))
	for _, column := range joins {
		passed = append(passed, column)
	}
	changed := changedColumns(passed)
	var inserted, updated strings.Builder
	write, err := l.propagationWrite(false, "tg_op = 'INSERT'", child, "new", on)
	if err != nil {
		return "", err
	}
	inserted.WriteString(write)
	first, err := l.lockUpper(changed, child, "new", on, upper, changesOn)
	if err != nil {
		return "", err
	}
	updated.WriteString(first)
	for _, row := range []string{"new", "old"} {
		above, err := l.propagationWrite(true, changed, upper, row, changesOn)
		if err != nil {
			return "", err
		}
		below, err := l.propagationWrite(false, changed, child, row, on)
		if err != nil {
			return "", err
		}
		updated.WriteString(above + below)
	}
	return fmt.Sprintf("create or replace function public.%s_row_security_propagate() returns trigger language plpgsql as $$ begin if tg_op = 'INSERT' then %s else if not %s then return null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; %s end if; return null; end $$; create or replace trigger zz_row_security_propagate after insert or update on public.%s for each row execute function public.%s_row_security_propagate();", parent, inserted.String(), changedColumns(passed), parent, updated.String(), parent, parent), nil
}
`
