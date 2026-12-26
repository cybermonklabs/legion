package lockwaits

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestAPropagationsLocksAreOnlyExemptInTheirThreeForms(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	const file = "internal/dispatch/store/row_security_propagation.go"
	const propagationLock reason = "an ordered lock of a propagation on the rows above or below a changed row, in a trigger function that a migration installs"
	const shape = "its lock is not one that a propagation takes on the rows above or below a changed row"
	const assembly = "it is not assembled into a trigger function"
	const twoLocks = "the text takes 2 locks that wait"
	below, above, upper := propagationKinds["below"], propagationKinds["above"], propagationKinds["upper"]
	with := func(second string) string {
		return strings.Replace(below.lock, "end if;", "  "+second+";\nend if;", 1)
	}
	cases := []struct {
		name                             string
		kind                             propagationKind
		text, arguments, fault, unlisted string
		assembled                        bool
	}{
		{"belowUnordered", below, strings.Replace(below.lock, " order by %s", "", 1), "changed, child, row, on", shape, "", true},
		{"belowWithoutAnIf", below, strings.TrimSuffix(strings.TrimPrefix(below.lock, "if %s then\n"), "end if;\n"), "child, row, on, order", shape, "", true},
		{"belowForNoKeyUpdate", below, strings.Replace(below.lock, "for update", "for no key update", 1), below.arguments, shape, "", true},
		{"belowForKeyShare", below, strings.Replace(below.lock, "for update", "for key share", 1), below.arguments, shape, "", true},
		{"belowWithASecond", below, with("perform 1 from public.issues extra for update"), below.arguments, twoLocks, "perform 1 from public\\.issues extra for update", true},
		{"belowWithAnAdvisory", below, with("perform pg_advisory_xact_lock(17)"), below.arguments, twoLocks, "perform pg_advisory_xact_lock\\(17\\)", true},
		{"belowNeverAssembled", below, below.lock, below.arguments, assembly, "", false},
		{"belowInAVoidFunction", below, below.lock, below.arguments, assembly, "", false},
		{"belowThenSent", below, below.lock, below.arguments, "Go can send it: sendBelow passes it to query", "", false},
		{"unlistedBelow", below, below.lock, below.arguments, "", "", true},
		{"aboveForShare", above, strings.Replace(above.lock, "for update", "for share", 1), above.arguments, shape, "", true},
		{"upperForUpdate", upper, strings.Replace(upper.lock, "for no key update", "for update", 1), upper.arguments, shape, "", true},
		{"upperUnordered", upper, strings.Replace(upper.lock, " order by %s", "", 1), "changed, child, row, on, upper, changesOn", shape, "", true},
		{"unlistedUpper", upper, upper.lock, upper.arguments, "", "", true},
	}
	exemptions := map[string]map[string][]exemption{file: {
		"propagateSQL": {
			{"function public.%s_row_security_propagate(", generatedSelfRowUpgrade},
			{"function public. _row_security_propagate(", generatedSelfRowUpgrade}},
		"lockBelow": {{below.entry, propagationLock}, {"perform 1 from public. t, (select (", propagationLock}},
		"lockAbove": {{above.entry, propagationLock}, {"perform 1 from public. p, (select (", propagationLock}},
		"lockUpper": {{upper.entry, propagationLock}, {"perform 1 from (select t.* from public. t, (select (", propagationLock}}}}
	var source, assembled strings.Builder
	source.WriteString(propagationFixture)
	for _, fixture := range cases {
		where := "`^lockwaits: " + file + " " + fixture.name + " "
		want := where + "is in lockwaits\\.Exemptions as " + string(propagationLock) + ", but " + fixture.fault + ": `"
		if fixture.fault == "" {
			want = where + "takes a lock that waits, outside the lock-wait helpers and on neither list: `"
		} else {
			exemptions[file][fixture.name] = []exemption{{fixture.kind.entry, propagationLock}}
		}
		if fixture.unlisted != "" {
			want += " " + where + "takes a lock that waits, .* no entry of its location in lockwaits\\.Exemptions names it: " + fixture.unlisted + "`"
		}
		source.WriteString(fixture.kind.method(fixture.name, fixture.text, fixture.arguments, want))
		if fixture.assembled {
			fmt.Fprintf(&assembled, "\tparts = append(parts, %q + %s + %q)\n", propagationPrefix, fixture.kind.callOf(fixture.name), propagationSuffix)
		}
	}
	const passed = "\tpassed := slices.Clone(l.KeyColumns(parent))\n"
	fmt.Fprintf(&source, "\nfunc (l RowSecurityList) adversariesSQL(parent string) string {\n%s\tvar parts []string\n%s\treturn strings.Join(parts, \"\\n\")\n}\n", passed, assembled.String())
	fmt.Fprintf(&source, "\nfunc (l RowSecurityList) lockOnlySQL(parent string) string {\n%s\treturn %q + %s + %q\n}\n", passed, "create function public.lock_rows_below() returns void language plpgsql as $$ begin ", below.callOf("belowInAVoidFunction"), " end $$;")
	fmt.Fprintf(&source, "\nfunc sendBelow(l RowSecurityList, parent string, query func(string)) {\n%s\tquery(%q + %s + %q)\n}\n", passed, propagationPrefix, below.callOf("belowThenSent"), propagationSuffix)
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{module + file: source.String()})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	analysistest.Run(t, dir, newAnalyzer(nil, exemptions, nil), module+"internal/dispatch/store")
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

func (k propagationKind) callOf(method string) string {
	return "l." + method + "(changedColumns(passed), " + k.call + ")"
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
