package lockwaits

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

const lockedSessions = `  for lock_input_session_id in
    select distinct named.id from (
%s
    ) named where named.id is not null order by named.id
  loop
    perform 1 from public.agent_sessions named where named.id = lock_input_session_id for key share;
    if not found then
      perform pg_advisory_xact_lock_shared(%d, hashtext(lock_input_session_id));
    end if;
  end loop;
`

const lockedRows = `  perform 1 from %s p
  join (
    select distinct %s from (
%s
    ) candidates
  ) lock_input_keys using (%s)
  order by %s
  for key share of p;
`

func TestAFunctionThatOnlyTakesKeySharesIsALockFunction(t *testing.T) {
	t.Parallel()
	const sources = "select input_request_id as request_id, source.kind, source.item_id\nfrom unnest(source_kinds, source_ids) as source(kind, item_id)"
	const posts = "select input_request_id as request_id, post.id as comment_id, null::uuid as message_id\nfrom unnest(comment_ids) as post(id)\nunion all\n" +
		"select input_request_id, null::uuid, post.id from unnest(message_ids) as post(id)"
	const declared = "declare\n  lock_input_session_id text;\n"
	sessions := fmt.Sprintf(lockedSessions, "select (t.item_id)::text as id from (\n"+sources+"\n) t where t.kind = 'session' and t.item_id is not null", 1397048147)
	comments := fmt.Sprintf(lockedRows, `"public"."comments"`, `"created_at", "id"`,
		`select p."created_at", p."id" from (`+"\n"+posts+"\n"+`) t join "public"."comments" p on (p.id = t.comment_id) where (t.comment_id is not null)`+"\nunion all\n"+
			`select p."created_at", p."id" from (`+"\n"+sources+"\n"+`) t join "public"."comments" p on (t.kind in ('block', 'comment_block') and t.item_id like 'comment/%' and p.id::text = split_part(split_part(t.item_id, '#', 1), '/', 2)) where (true)`,
		`"created_at", "id"`, `p."created_at", p."id"`)
	requests := fmt.Sprintf(lockedRows, `"public"."going_requests"`, `"id"`,
		`select p."id" from (`+"\n"+sources+"\n"+`) t join "public"."going_requests" p on (p.id = t.request_id) where (true)`, `"id"`, `p."id"`)
	generated := "create or replace function public.dispatch_lock_going_inputs(\n  input_request_id uuid, source_kinds text[], source_ids text[], comment_ids uuid[], message_ids uuid[])\n" +
		"returns void\nlanguage plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $going_inputs$\n" +
		declared + "begin\n" + sessions + comments + requests + "end;\n$going_inputs$;\n" +
		"revoke all on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) from public;\n"
	for _, test := range []struct {
		name, from, to string
		locks          bool
	}{
		{"as generated", "", "", true},
		{"with no session named", declared + "begin\n" + sessions, "begin\n", true},
		{"with an update in the loop", "  loop\n", "  loop\n    update public.agent_sessions set title = title where id = lock_input_session_id;\n", false},
		{"with an update after the lock in the loop", "    end if;\n", "    end if;\n    update public.agent_sessions set title = title where id = lock_input_session_id;\n", false},
		{"with an update beside the row locks", requests, requests + "  update public.going_requests set question = question where id = input_request_id;\n", false},
		{"with for update of the session", "lock_input_session_id for key share", "lock_input_session_id for update", false},
		{"with for update of the rows", "for key share of p", "for update of p", false},
		{"with for no key update of the rows", "for key share of p", "for no key update of p", false},
		{"with a row lock that does not wait", "for key share of p", "for key share of p skip locked", false},
		{"with a stronger lock inside the read", "from unnest(comment_ids) as post(id)", "from (select id from public.comments for update) as post", false},
		{"with a call of another function", "end;\n$", "  perform public.bump(input_request_id);\nend;\n$", false},
		{"with another function in the rows read", "p.id = t.comment_id", "p.id = public.bump(t.comment_id)", false},
		{"with another function in the sessions read", "(t.item_id)::text as id", "bump(t.item_id)::text as id", false},
		{"with another function in the declaration", "lock_input_session_id text;", "lock_input_session_id text := public.bump();", false},
		{"with an execute", "end;\n$", "  execute 'select 1';\nend;\n$", false},
		{"with a lock on another id", "hashtext(lock_input_session_id)", "hashtext(source_ids[1])", false},
		{"with no look for the session's row", "    if not found then\n", "    if true then\n", false},
		{"in a trigger function", "returns void", "returns trigger", false},
		{"in a function that answers a value", "returns void", "returns integer", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(generated, test.from) {
				t.Fatalf("the generated function does not hold %q", test.from)
			}
			var want []string
			if test.locks {
				want = []string{"dispatch_lock_going_inputs"}
			}
			migration := strings.Replace(generated, test.from, test.to, 1)
			if got := LockFunctionsIn([]string{migration}); !slices.Equal(got, want) {
				t.Errorf("LockFunctionsIn = %q, want %q, of\n%s", got, want, migration)
			}
		})
	}
}

func TestACallOfTheGoingLockFunctionReachesALockWaitHelper(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	const file = "internal/dispatch/api/going.go"
	const call = "`select public.dispatch_lock_going_inputs($1::uuid, $2::text[], $3::text[], $4::uuid[], $5::uuid[])`, id"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{module + file: "package api\n\n" +
		"type transaction interface {\n\tExec(sql string, args ...any) error\n}\n\n" +
		"func ExecLockWait(tx transaction, sql string, args ...any) error { return tx.Exec(sql, args...) }\n\n" +
		"func recordGoingSources(tx transaction, id string) error {\n" +
		"\tif err := ExecLockWait(tx, " + call + "); err != nil {\n\t\treturn err\n\t}\n" +
		"\treturn ExecLockWait(tx, `select 1 from going_requests where id = $1::uuid for no key update`, id)\n}\n\n" +
		"func recordPlainly(tx transaction, id string) error {\n" +
		"\treturn tx.Exec(" + call + ") // want `^lockwaits: internal/dispatch/api/going\\.go recordPlainly takes a lock that waits, outside the lock-wait helpers and on neither list: select public\\.dispatch_lock_going_inputs`\n}\n\n" +
		"func recordListedPlainly(tx transaction, id string) error {\n" +
		"\treturn tx.Exec(" + call + ") // want `^lockwaits: internal/dispatch/api/going\\.go recordListedPlainly runs select public\\.dispatch_lock_going_inputs.* through tx\\.Exec, which is not a lock-wait helper$`\n}\n"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	analysistest.Run(t, dir, newAnalyzer(map[string][]string{file: {"recordGoingSources", "recordListedPlainly"}}, nil, LockFunctions), module+"internal/dispatch/api")
}

const lockExecutorFile = "internal/dispatch/store/row_security_lock_inputs.go"

const (
	sessionArguments = `strings.Join(sessions, "\nunion all\n"), SessionLockNamespace`
	rowArguments     = `table, keys, strings.Join(candidates, "\nunion all\n"), keys, order`
	lockParameters   = `sessions, candidates []string, table, keys, order string`
	lockCall         = `(sessions, candidates, "going_requests", "id", "p.id")`
	goingWrapper     = `"create or replace function public.dispatch_lock_going_inputs(input_request_id uuid)\nreturns void\nlanguage plpgsql as $going_inputs$\nbegin\n%s\nend;\n$going_inputs$;\n"`
	lockPackage      = "package store\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\nconst SessionLockNamespace int32 = 0x53455353\n"
)

func lockWriter(name, wantSessions, wantRows string) string {
	return "\nfunc " + name + "(" + lockParameters + ") string {\n\tvar body strings.Builder\n" +
		"\tfmt.Fprintf(&body, " + strconv.Quote(lockedSessions) + ", " + sessionArguments + ")" + wantSessions + "\n" +
		"\tfmt.Fprintf(&body, " + strconv.Quote(lockedRows) + ", " + rowArguments + ")" + wantRows + "\n" +
		"\treturn body.String()\n}\n"
}

func goingLocks(name, body string) string {
	return "\nfunc " + name + "(" + lockParameters + ") string {\n\treturn fmt.Sprintf(" + goingWrapper + ", " + body + lockCall + ")\n}\n"
}

func TestALockFunctionThatIsNoTriggerTakesNoTriggerReason(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	refused := func(function, why, fault string) string {
		return " `^lockwaits: internal/dispatch/store/row_security_lock_inputs\\.go " + function + " is in lockwaits\\.Exemptions as " + why + ", but " + fault + ": `"
	}
	const noTrigger = "it is in the text of a function that does not return trigger"
	exemptions := map[string]map[string][]exemption{lockExecutorFile: {
		"triggerLockBody": {
			{"perform 1 from public.agent_sessions named", triggerFunctionText},
			{"perform pg_advisory_xact_lock_shared(%d", absentSessionLock},
			{"perform 1 from %s p join (", triggerFunctionText}},
		"propagatedLockBody": {
			{"perform 1 from public.agent_sessions named", triggerFunctionText},
			{"perform pg_advisory_xact_lock_shared(%d", absentSessionLock},
			{"perform 1 from %s p join (", "an ordered lock of a propagation on the rows above or below a changed row, in a trigger function that a migration installs"}}}}
	sessions := func(function string) string {
		return " // want" + refused(function, "the one for key share .*", noTrigger) + refused(function, "the one shared lock .*", noTrigger)
	}
	source := lockPackage +
		lockWriter("triggerLockBody", sessions("triggerLockBody"), " // want"+refused("triggerLockBody", "the one for key share .*", noTrigger)) +
		goingLocks("triggerLocks", "triggerLockBody") +
		lockWriter("propagatedLockBody", sessions("propagatedLockBody"),
			" // want"+refused("propagatedLockBody", "an ordered lock of a propagation .*", "its lock is not one that a propagation takes on the rows above or below a changed row")) +
		goingLocks("propagatedLocks", "propagatedLockBody") +
		lockWriter("unlistedLockBody",
			" // want `^lockwaits: .* unlistedLockBody takes a lock that waits, outside the lock-wait helpers and on neither list: ` `^lockwaits: .* unlistedLockBody takes a lock that waits, outside the lock-wait helpers and on neither list: `",
			" // want `^lockwaits: .* unlistedLockBody takes a lock that waits, outside the lock-wait helpers and on neither list: `") +
		goingLocks("unlistedLocks", "unlistedLockBody")
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{module + lockExecutorFile: source})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	analysistest.Run(t, dir, newAnalyzer(nil, exemptions, nil), module+"internal/dispatch/store")
}

func TestTheTextOfALockFunctionIsExemptInItsTwoForms(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	const lockFunctionText reason = "a lock of a lock function that a migration installs"
	const form = "its text holds a statement that is neither a perform 1 for key share of one alias nor the loop that locks the sessions of a list"
	rows := []exemption{{"perform 1 from %s p", lockFunctionText}}
	sessions := []exemption{{"perform 1 from public.agent_sessions named", lockFunctionText}, {"perform pg_advisory_xact_lock_shared(%d", lockFunctionText}}
	exemptions := map[string][]exemption{"RowSecurityLockBodySQL": append(slices.Clone(sessions), rows...), "sentLockBody": append(slices.Clone(sessions), rows...)}
	source := lockPackage + lockWriter("RowSecurityLockBodySQL", "", "") + goingLocks("rowSecurityGoingLocksSQL", "RowSecurityLockBodySQL")

	refused := func(function, fault string) string {
		return " `^lockwaits: internal/dispatch/store/row_security_lock_inputs\\.go " + function + " is in lockwaits\\.Exemptions as a lock of a lock function that a migration installs, but " + fault + ": `"
	}
	sent := refused("sentLockBody", "Go can send it: sendLocks passes it to query")
	source += lockWriter("sentLockBody", " // want"+sent+sent, " // want"+sent) +
		"\nfunc sendLocks(query func(string), " + lockParameters + ") {\n\tquery(fmt.Sprintf(" + goingWrapper + ", sentLockBody" + lockCall + "))\n}\n"

	for _, test := range []struct {
		name, text, arguments string
		entries               []exemption
	}{
		{"writesInTheLoop", strings.Replace(lockedSessions, "  loop\n", "  loop\n    update public.agent_sessions set title = title where id = lock_input_session_id;\n", 1), sessionArguments, sessions},
		{"writesBesideTheRows", lockedRows + "  update public.going_requests set question = question;\n", rowArguments, rows},
		{"locksForUpdate", strings.Replace(lockedRows, "for key share of p", "for update of p", 1), rowArguments, rows},
		{"callsAFunction", strings.Replace(lockedRows, "  order by", "  where public.bump(p.id)\n  order by", 1), rowArguments, rows},
		{"callsAFunctionBesideTheRows", lockedRows + "  perform pg_notify('locked', '');\n", rowArguments, rows},
	} {
		exemptions[test.name] = test.entries
		source += "\nfunc " + test.name + "(" + lockParameters + ") string {\n\tvar body strings.Builder\n" +
			"\tfmt.Fprintf(&body, " + strconv.Quote(test.text) + ", " + test.arguments + ") // want" + strings.Repeat(refused(test.name, form), len(test.entries)) + "\n" +
			"\treturn body.String()\n}\n" + goingLocks(test.name+"Locks", test.name)
	}
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{module + lockExecutorFile: source})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	analysistest.Run(t, dir, newAnalyzer(nil, map[string]map[string][]exemption{lockExecutorFile: exemptions}, nil), module+"internal/dispatch/store")
}

func TestMigrationSettlementFunctionExemptionRefusesSentAndBareSQL(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	const file = "internal/dispatch/delivery/item_claim_marks_sql.go"
	const fn = "`create function public.settle_pull_request_item_claim_marks(p_repo text, p_number integer) returns void language plpgsql as $$ begin perform pg_advisory_xact_lock(1); perform 1 from public.pull_request_items for no key update; end $$;`"
	source := "package delivery\n\n" +
		"func installedOnly() string {\n\treturn " + fn + "\n}\n\n" +
		"func sentByGo() string {\n\treturn " + fn + " // want `^lockwaits: .* sentByGo is in lockwaits\\.Exemptions as locks of a settlement function that a migration installs, never sent by Go, but Go can send it: `\n}\n\n" +
		"func send(exec func(string)) {\n\texec(sentByGo())\n}\n\n" +
		"func bareLock(exec func(string)) {\n\texec(`select 1 from public.pull_request_items for no key update`) // want `^lockwaits: .* bareLock is in lockwaits\\.Exemptions as locks of a settlement function that a migration installs, never sent by Go, but it is not a plpgsql function definition that a migration installs: `\n}\n"
	exemptions := map[string]map[string][]exemption{file: {
		"installedOnly": {{"function public.settle_pull_request_item_claim_marks(", migrationFunctionText}},
		"sentByGo":      {{"function public.settle_pull_request_item_claim_marks(", migrationFunctionText}},
		"bareLock":      {{"from public.pull_request_items for no key update", migrationFunctionText}},
	}}
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{module + file: source})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	analysistest.Run(t, dir, newAnalyzer(nil, exemptions, nil), module+"internal/dispatch/delivery")
}
