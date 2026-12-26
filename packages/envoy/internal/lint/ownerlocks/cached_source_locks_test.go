package ownerlocks

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestACachedSourceReadChecksItsEffectiveLockCondition(t *testing.T) {
	t.Parallel()
	const sourceFile = "internal/dispatch/store/row_security_stamp_sources.go"
	const module = "github.com/sjawhar/envoy/"
	const lockedRead = "if %s then\n  if %s then\n    with source_rows as materialized (\n      select %s\n      from public.%s p\n      where %s\n      order by %s\n      for key share\n    )\n    select (select count(*) <> 0 from source_rows), %s\n      into %s;\n  else\n    %s\n  end if;\nend if;\n"
	const method = `
func (l RowSecurityList) @NAME@(name string, source stampSource, lock sourceLock, sourceColumns, nativeKeyOrder, factExpressions, factVariables, unlockedRead, proof string) string {
	when, err := l.lockCondition(name, source, lock)
	if err != nil { return "" }
	_, second := reasonAndCondition()
	_, _ = when, second
	var sql strings.Builder
	fmt.Fprintf(&sql, @FORMAT@, @ARGS@)@WANT@
	return sql.String()
}
`
	const arguments = "source.When, when, sourceColumns, source.Table, source.Join, nativeKeyOrder, factExpressions, factVariables, unlockedRead"
	const guardFault = "its for key share is not only for an insert, a changed source, a replacement or a row with no keys yet"
	cases := []struct {
		name, text, arguments, fault string
		assembled, listed            bool
	}{
		{"stampSourceReadSQL", lockedRead, arguments, "", true, true},
		{"cachedFreshReadSQL", "if %s then\n  if %s then\n    perform 1 from public.%s p where %s order by %s for key share;\n  end if;\n  %s\nend if;\n", "source.When, when, source.Table, source.Join, nativeKeyOrder, unlockedRead", "", true, true},
		{"cachedReadAlways", lockedRead, strings.Replace(arguments, "when,", `"true",`, 1), guardFault, true, true},
		{"cachedReadOnUpdate", lockedRead, strings.Replace(arguments, "when,", `"tg_op = 'UPDATE'",`, 1), guardFault, true, true},
		{"cachedReadProofFlag", lockedRead, strings.Replace(arguments, "when,", "proof,", 1), guardFault, true, true},
		{"cachedReadOnASecondAnswer", lockedRead, strings.Replace(arguments, "when,", "second,", 1), guardFault, true, true},
		{"cachedReadOnTheOldRowsCopy", lockedRead, strings.Replace(arguments, "when,", `l.everyProjectCopyPending(name, "old"),`, 1), guardFault, true, true},
		{"cachedReadChildOnly", strings.Replace(strings.Replace(lockedRead, "  if %s then\n", "", 1), "  else\n    %s\n  end if;\n", "", 1), "source.When, sourceColumns, source.Table, source.Join, nativeKeyOrder, factExpressions, factVariables", "it is not the text of a trigger function", true, true},
		{"cachedReadWithoutGuard", "with source_rows as materialized (select %s from public.%s p where %s order by %s for key share) select (select count(*) <> 0 from source_rows), %s into %s;", "sourceColumns, source.Table, source.Join, nativeKeyOrder, factExpressions, factVariables", "it is not the text of a trigger function", true, true},
		{"cachedReadInElse", strings.Replace(strings.Replace(lockedRead, "    with source_rows", "    %s\n  else\n    with source_rows", 1), "  else\n    %s\n  end if;\n", "  end if;\n", 1), "source.When, when, unlockedRead, sourceColumns, source.Table, source.Join, nativeKeyOrder, factExpressions, factVariables", "it is not the text of a trigger function", true, true},
		{"cachedReadForShare", strings.Replace(lockedRead, "for key share", "for share", 1), arguments, "its lock is not a for key share", true, true},
		{"cachedReadForNoKeyUpdate", strings.Replace(lockedRead, "for key share", "for no key update", 1), arguments, "its lock is not a for key share", true, true},
		{"cachedReadForUpdate", strings.Replace(lockedRead, "for key share", "for update", 1), arguments, "its lock is not perform 1 from .* held where held.ctid = new.ctid for update", true, true},
		{"cachedReadWithSecondRowLock", strings.Replace(lockedRead, "into %s;", "into %s; perform 1 from public.issues extra for key share;", 1), arguments, "the text takes 2 locks that wait", true, true},
		{"cachedReadWithAdvisoryLock", strings.Replace(lockedRead, "into %s;", "into %s; perform pg_advisory_xact_lock(17);", 1), arguments, "the text takes 2 locks that wait", true, true},
		{"cachedReadWithoutCount", strings.Replace(lockedRead, "(select count(*) <> 0 from source_rows)", "exists (select from source_rows)", 1), arguments, "it is not the text of a trigger function", true, true},
		{"cachedReadWithoutOrder", strings.Replace(lockedRead, "      order by %s\n", "", 1), strings.Replace(arguments, "nativeKeyOrder, ", "", 1), "it is not the text of a trigger function", true, true},
		{"cachedReadNeverAssembled", lockedRead, arguments, "it is not assembled into a trigger function", false, true},
		{"cachedReadInVoidFunction", lockedRead, arguments, "it is not assembled into a trigger function", false, true},
		{"cachedReadThenSent", lockedRead, arguments, "Go can send it: sendCachedSource passes it to query", false, true},
		{"unlistedCachedRead", lockedRead, arguments, "", true, false},
	}
	listed := map[string]map[string][]string{sourceFile: {}}
	var source, assembled strings.Builder
	source.WriteString(cachedSourceLockFixture)
	for _, fixture := range cases {
		want := ""
		switch {
		case !fixture.listed:
			want = " // want `^ownerlocks: the statement in RowSecurityList\\." + fixture.name + " takes a row lock on .*, and no entry of ownerlocks\\.TriggerLocks names it$`"
		case fixture.fault != "":
			want = " // want `^ownerlocks: the statement in RowSecurityList\\." + fixture.name + " (?:takes a row lock on|locks a row of) .*, and its entry of ownerlocks\\.TriggerLocks does not hold: " + fixture.fault + "$`"
		}
		source.WriteString(strings.NewReplacer("@NAME@", fixture.name, "@FORMAT@", strconv.Quote(fixture.text), "@ARGS@", fixture.arguments, "@WANT@", want).Replace(method))
		if fixture.listed {
			listed[sourceFile]["RowSecurityList."+fixture.name] = []string{"from public.%s p where %s"}
		}
		if fixture.assembled && fixture.name != "stampSourceReadSQL" {
			fmt.Fprintf(&assembled, "parts = append(parts, %q + %s + %q)\n", cachedTriggerPrefix, cachedSourceCall(fixture.name), cachedTriggerSuffix)
		}
	}
	fmt.Fprintf(&source, "\nfunc CachedSourceTriggerSQL() string {\n%s\nreturn %q + %s + %q\n}\n", cachedSourceSetup, cachedTriggerPrefix, cachedSourceCall("stampSourceReadSQL"), cachedTriggerSuffix)
	fmt.Fprintf(&source, "\nfunc cachedAdversariesSQL() string {\n%s\nvar parts []string\n%sreturn strings.Join(parts, \"\\n\")\n}\n", cachedSourceSetup, assembled.String())
	fmt.Fprintf(&source, "\nfunc cachedVoidFunctionSQL() string {\n%s\nreturn %q + %s + %q\n}\n", cachedSourceSetup, "create function public.cached_lock_executor() returns void language plpgsql as $$ begin ", cachedSourceCall("cachedReadInVoidFunction"), " end $$;")
	fmt.Fprintf(&source, "\nfunc sendCachedSource(query func(string)) {\n%s\nquery(%q + %s + %q)\n}\n", cachedSourceSetup, cachedTriggerPrefix, cachedSourceCall("cachedReadThenSent"), cachedTriggerSuffix)
	source.WriteString(`
func sendCachedClientQuery(query func(string)) {
	query("with source_rows as materialized (select p.project_key from public.issues p where p.key = $1 order by p.key for key share) select count(*) from source_rows") // want ` + "`^ownerlocks: the statement in sendCachedClientQuery takes a row lock on .*, and its entry of ownerlocks\\.TriggerLocks does not hold: it is not the text of a trigger function$`" + `
}
`)
	listed[sourceFile]["sendCachedClientQuery"] = []string{"from public.issues p"}
	files := map[string]string{
		module + sourceFile: source.String(),
		module + "internal/dispatch/cachedrelay/relay.go": `package cachedrelay
import "github.com/sjawhar/envoy/internal/dispatch/store"
func TriggerSQL() string { return store.CachedSourceTriggerSQL() }
`,
		module + "internal/dispatch/dashboard/cached.go": `package dashboard
import "github.com/sjawhar/envoy/internal/dispatch/cachedrelay"
func sendCachedTrigger(query func(string)) {
	query(cachedrelay.TriggerSQL()) // want ` + "`^ownerlocks: internal/dispatch/dashboard/cached.go holds the trigger function's text of internal/dispatch/store/row_security_stamp_sources.go RowSecurityList\\.stampSourceReadSQL, which only a migration may install, and Go can send it: sendCachedTrigger passes it to query$`" + `
}
`,
	}
	dir, cleanup, err := analysistest.WriteFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	analysistest.Run(t, dir, newAnalyzer(listed), module+"internal/dispatch/store", module+"internal/dispatch/cachedrelay", module+"internal/dispatch/dashboard")
}

const cachedSourceLockFixture = `package store
import (
	"fmt"
	"strings"
)
type RowSecurityList map[string]bool
type stampSource struct {
	When, Table, Join, On string
	live, reversed, copied bool
}
type sourceLock struct { orders, requires bool }
func (s sourceLock) held() bool { return s.orders || s.requires }
func columnsRead(on, row string) ([]string, error) { return []string{"suggested_id", "suggested_kind"}, nil }
func changedColumns(columns []string) string {
	if len(columns) == 0 { return "false" }
	changes := make([]string, len(columns))
	for index, column := range columns { changes[index] = "new." + column + " is distinct from old." + column }
	return "(" + strings.Join(changes, " or ") + ")"
}
func reasonAndCondition() (string, string) { return "tg_op = 'INSERT'", "true" }
func everyProjectRow(name, row string) string {
	if name == "write_suggestions" { return "'*' = any(" + row + ".target_project_keys)" }
	return row + ".target_project_key = '*'"
}
func (l RowSecurityList) everyProjectCopyPending(name, row string) string {
	if !l[name] { return "" }
	return "(" + everyProjectRow(name, row) + ") and (" + row + ".copied_project_keys is null or array_position(" + row + ".copied_project_keys, null) is not null)"
}
func (l RowSecurityList) lockCondition(name string, source stampSource, lock sourceLock) (string, error) {
	if !lock.held() { return "", nil }
	if !lock.orders { return "tg_op = 'INSERT' or replacing", nil }
	named, err := columnsRead(source.On, "t")
	if err != nil { return "", err }
	when := "tg_op = 'INSERT' or replacing or copy_replacing"
	if len(named) != 0 { when += " or " + changedColumns(named) }
	if source.copied {
		if pending := l.everyProjectCopyPending(name, "new"); pending != "" { when += " or (" + pending + ")" }
	}
	if source.live || source.reversed { return when, nil }
	when += " or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null"
	return when, nil
}
`

const cachedSourceSetup = `var l RowSecurityList
source := stampSource{When: "t.suggested_kind = 'comment'", Table: "comments", Join: "p.id::text = t.suggested_id", On: "p.id::text = t.suggested_id", live: true}
`

const cachedTriggerPrefix = "create function public.cached_source_stamp() returns trigger language plpgsql as $$ declare t public.write_suggestions; replacing boolean; copy_replacing boolean; was_unfilled boolean; source_0_present boolean; source_0_projects text[]; begin t := new; "
const cachedTriggerSuffix = " return new; end $$; create trigger cached_source_stamp before insert or update on public.write_suggestions for each row execute function public.cached_source_stamp();"

func cachedSourceCall(method string) string {
	return "l." + method + `("write_suggestions", source, sourceLock{orders: true}, "p.project_key", "p.created_at, p.id", "array(select p.project_key from source_rows p)", "source_0_present, source_0_projects", "with source_rows as materialized (select p.project_key from public.comments p where p.id::text = t.suggested_id order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select p.project_key from source_rows p) into source_0_present, source_0_projects;", "stamp_ready")`
}
