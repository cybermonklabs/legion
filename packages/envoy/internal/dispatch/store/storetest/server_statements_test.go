package storetest

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func sentAs(sql string, args ...string) SentStatement {
	statement := SentStatement{SQL: sql}
	for _, arg := range args {
		statement.values = append(statement.values, []byte(arg))
	}
	return statement
}

func TestAnotherSetterOfARoleAndARetiredTableAreFaults(t *testing.T) {
	t.Parallel()
	reads := `select r.rolname::text, r.rolsuper from pg_catalog.pg_roles r where r.rolname = current_user`
	for _, row := range []struct {
		name, want string
		sent       []SentStatement
	}{
		{"a column named role", "", []SentStatement{sentAs(`update artifacts set role = $2 where id = $1`, "a", "plan")}},
		{"a setting of the server", "", []SentStatement{sentAs(`select set_config('statement_timeout', $1, true)`, "5s")}},
		{"a bound name of another setting", "", []SentStatement{sentAs(`select set_config($1, $2, true)`, "work_mem", "64MB")}},
		{"a longer name than a retired table's", "", []SentStatement{sentAs(`select from agent_session_projects_of`)}},
		{"the test of a role as the pool opens", "", []SentStatement{sentAs(`begin`), sentAs(testsARole, "dispatch_open"), sentAs(reads), sentAs(`commit`)}},

		{"set role", "in a way of its own (set role)", []SentStatement{sentAs(`set role dispatch`)}},
		{"set local role", "in a way of its own (set local role)", []SentStatement{sentAs(`set local role dispatch_app`)}},
		{"set role behind a begin", "in a way of its own (set role)", []SentStatement{sentAs(`begin; set role none`)}},
		{"reset role", "in a way of its own (reset role)", []SentStatement{sentAs(`reset role`)}},
		{"the migration runner's resets", "", []SentStatement{sentAs(loginAgain[0]), sentAs(loginAgain[1]), sentAs(loginAgain[2])}},
		{"what the migration runner gives back", "",
			[]SentStatement{sentAs(restoresASetting, "session_authorization", "owner"), sentAs(restoresASetting, "role", "none")}},
		{"another role given back", "sets role by a bound name", []SentStatement{sentAs(restoresASetting, "role", "dispatch_open")}},
		{"another login given back", "sets session_authorization by a bound name",
			[]SentStatement{sentAs(restoresASetting, "session_authorization", "dispatch")}},
		{"the runner's reset in a transaction, for a request", "in a way of its own", []SentStatement{sentAs(opensForARequest), sentAs(loginAgain[0])}},
		{"the runner's reset for a request", "in a way of its own", []SentStatement{sentAs(opensForARequest), sentAs(loginAgain[1])}},
		{"discard all for a request", "in a way of its own (discard all)", []SentStatement{sentAs(opensForARequest), sentAs(loginAgain[2])}},
		{"the login's role given back to a request", "sets role by a bound name",
			[]SentStatement{sentAs(opensForARequest), sentAs(restoresASetting, "role", "none")}},
		{"one more setter behind the runner's", "in a way of its own", []SentStatement{sentAs(loginAgain[1] + `set role dispatch`)}},
		{"a session authorization", "in a way of its own", []SentStatement{sentAs(`set session authorization default`)}},
		{"a session authorization by its setting's name", "in a way of its own", []SentStatement{sentAs(`set session_authorization = dispatch`)}},
		{"a block that sets one", "in a way of its own", []SentStatement{sentAs(`do $$ begin set local role none; end $$`)}},
		{"the owner past the transaction", "in a way of its own", []SentStatement{sentAs(`select set_config('role', 'none', false)`)}},
		{"a role in the text", "in a way of its own", []SentStatement{sentAs(`select set_config('role', 'dispatch_open', true)`)}},
		{"a second setter beside the server's", "in a way of its own",
			[]SentStatement{sentAs(`select set_config('role', 'none', true), set_config('role', 'dispatch', true)`)}},
		{"a setter in a statement that failed", "in a way of its own", []SentStatement{{SQL: `set role dispatch`, Failed: true}}},
		{"a bound name of the role", "sets role by a bound name", []SentStatement{sentAs(`select set_config($2, $1, true)`, "none", "Role")}},
		{"a bound name of the role in a text that passed before", "sets role by a bound name",
			[]SentStatement{sentAs(`select set_config($1, $2, true)`, "work_mem", "64MB"), sentAs(`select set_config($1, $2, true)`, "role", "none")}},
		{"a bound name that is null", "binds no name", []SentStatement{sentAs(`select set_config($1, 'none', true)`)}},
		{"a name from a column", "by an expression", []SentStatement{sentAs(`select set_config(name, value, true) from kept`)}},
		{"another role when the pool opens", `takes the role "dispatch"`,
			[]SentStatement{sentAs(`begin`), sentAs(testsARole, "dispatch"), sentAs(reads), sentAs(`commit`)}},
		{"a tested role that then works", "does more than test it",
			[]SentStatement{sentAs(`begin`), sentAs(testsARole, "dispatch_open"), sentAs(reads), sentAs(`select from issues`), sentAs(`commit`)}},

		{"a retired table", "names session_projects", []SentStatement{sentAs(`select from public.session_projects`)}},
		{"a function that reads the retired tables", "names session_clause_visible", []SentStatement{sentAs(`select public.session_clause_visible($1, $2, true)`, "a", "{}")}},
		{"the function that took its place", "", []SentStatement{sentAs(`select public.dispatch_session_content_visible($1, $2)`, "a", "{}")}},
		{"the retired roster", "names route_roster_session_projects", []SentStatement{sentAs(`insert into route_roster_session_projects values ($1)`, "a")}},
	} {
		judged := ServerStatements{login: "owner"}
		judged.judge([]RoundTrip{{Connection: 1, Statements: row.sent}})
		faults := judged.Faults()
		switch {
		case row.want == "" && len(faults) != 0:
			t.Errorf("%s: %q, want no fault", row.name, faults)
		case row.want != "" && (len(faults) != 1 || !strings.Contains(faults[0], row.want)):
			t.Errorf("%s: %q, want one fault that says %q", row.name, faults, row.want)
		}
	}
}

// TestTheRequestPoolSetsItsRoleInTheFourWays sends the four ways through the pools of store itself, so a text that changes
// there fails here.
func TestTheRequestPoolSetsItsRoleInTheFourWays(t *testing.T) {
	t.Parallel()
	var sent ServerStatements
	requests := Request(t, sent.Store(t, Open(t)))
	ctx := requestContext(t.Context())
	if err := pgx.BeginFunc(ctx, requests.Pool, func(tx pgx.Tx) error {
		return store.AsOwner(ctx, tx, store.OwnerReadsAccess, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1`)
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	sent.Require(t, "the request pool", 1)
}

func TestTheDatabasesFunctionsSetNoRole(t *testing.T) {
	t.Parallel()
	ctx, database := t.Context(), Open(t)
	setters := func() string {
		t.Helper()
		found, err := RoleSettingFunctions(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(found, " ")
	}
	if found := setters(); found != "" {
		t.Errorf("these functions of the database set a role: %s", found)
	}
	for _, create := range []string{
		`create function public.in_its_body() returns text language sql as $$ select set_config('role', 'dispatch_open', true) $$`,
		`create function public.in_its_parsed_body() returns text language sql return set_config('role', 'dispatch_open', true)`,
		`create function public.in_its_block() returns void language plpgsql as $$ begin set local role dispatch_open; end $$`,
		`create function public.for_its_call() returns void language sql set role = dispatch_open as $$ $$`,
	} {
		if _, err := database.Pool.Exec(ctx, create); err != nil {
			t.Fatalf("%s: %v", create, err)
		}
	}
	if found, want := setters(), "for_its_call() in_its_block() in_its_body() in_its_parsed_body()"; found != want {
		t.Errorf("the check names %q, want the four functions that set a role, %q", found, want)
	}
}
