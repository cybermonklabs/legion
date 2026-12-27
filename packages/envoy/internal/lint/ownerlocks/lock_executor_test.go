package ownerlocks

import (
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestALockFunctionOfTheMigrationsMayLockAnOwnersRow(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	const file = "internal/dispatch/store/row_security_lock_inputs.go"
	const lockedRows = "  perform 1 from %s p\n  join (\n    select distinct %s from (\n%s\n    ) candidates\n  ) lock_input_keys using (%s)\n  order by %s\n  for key share of p;\n"
	const parameters = "(candidates []string, table, keys, order string)"
	const call = `(candidates, "issues", "key", "p.key")`
	const going = `"create or replace function public.dispatch_lock_going_inputs(input_request_id uuid) returns void language plpgsql as $$ begin %s end $$;"`
	const other = `"create or replace function public.planted_lock_inputs(input_request_id uuid) returns void language plpgsql as $$ begin %s end $$;"`
	const trigger = `"create or replace function public.planted_stamp() returns trigger language plpgsql as $$ begin %s return new; end $$;"`
	const unnamed = "no entry of ownerlocks\\.TriggerLocks names it, and it is not only in the text of functions that lockwaits\\.LockFunctions names$"
	const noEntry = "and no entry of ownerlocks\\.TriggerLocks names it$"
	source := "package store\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n"
	for _, test := range []struct {
		name, text string
		wrappers   []string
		fault      string
	}{
		{"RowSecurityLockBodySQL", lockedRows, []string{going}, ""},
		{"inAnUnlistedFunction", lockedRows, []string{other}, unnamed},
		{"inATriggerFunction", lockedRows, []string{trigger}, unnamed},
		{"inAListedAndAnUnlistedFunction", lockedRows, []string{going, other}, unnamed},
		{"inNoFunction", lockedRows, nil, unnamed},
		{"withAnUpdate", lockedRows + "  update public.issues set title = title;\n", []string{going}, noEntry},
		{"withAnotherFunction", strings.Replace(lockedRows, "  order by", "  where public.bump(p.key)\n  order by", 1), []string{going}, noEntry},
		{"forUpdate", strings.Replace(lockedRows, "for key share of p", "for update of p", 1), []string{going}, noEntry},
		{"underAnEntry", lockedRows, []string{going}, "and its entry of ownerlocks\\.TriggerLocks does not hold: its for key share is not only for an insert, a changed source, a replacement or a row with no keys yet$"},
	} {
		want := ""
		if test.fault != "" {
			want = " // want `^ownerlocks: the statement in " + test.name + " (?:takes a row lock on|locks a row of) .*, " + test.fault + "`"
		}
		source += "\nfunc " + test.name + parameters + " string {\n\tvar body strings.Builder\n" +
			"\tfmt.Fprintf(&body, " + strconv.Quote(test.text) + `, table, keys, strings.Join(candidates, "\nunion all\n"), keys, order)` + want + "\n" +
			"\treturn body.String()\n}\n"
		for index, wrapper := range test.wrappers {
			source += "\nfunc " + test.name + "Wrapper" + strconv.Itoa(index) + "(candidates []string) string {\n\treturn fmt.Sprintf(" + wrapper + ", " + test.name + call + ")\n}\n"
		}
	}
	source += "\nfunc sentByGo" + parameters + " string {\n" +
		"\treturn fmt.Sprintf(" + strconv.Quote(lockedRows) + `, table, keys, strings.Join(candidates, "\nunion all\n"), keys, order)` +
		" // want `^ownerlocks: the statement in sentByGo takes a row lock on .*, no entry of ownerlocks\\.TriggerLocks names it, and Go can send it: sendLocks passes it to query$`\n}\n" +
		"\nfunc sendLocks(query func(string), candidates []string) {\n\tquery(fmt.Sprintf(" + going + ", sentByGo" + call + "))\n}\n"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{module + file: source})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	analysistest.Run(t, dir, newAnalyzer(map[string]map[string][]string{file: {"underAnEntry": {"perform 1 from %s p join ("}}}), module+"internal/dispatch/store")
}
