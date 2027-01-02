//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	peopleFixture = `insert into people (email, member_kind, name, refresh_token, confirmed_at) values
		('alice@example.com', 'full', 'Alice', 'sealed-alice', now()), ('bob@example.com', 'full', null, 'sealed-bob', now()),
		('carol@example.com', 'restricted', 'Carol', 'sealed-carol', now())`
	connectionFixture = `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, refresh_token, connection_generation, token_generation)
		values ('https://issuer.example', 'alice', 'connected', 7, 'alice-on-github', 'gh1:access', 'gh1:refresh', 1, 1)`
)

var everybody = []string{"alice@example.com", "bob@example.com", "carol@example.com"}

var readersOfPeople = []struct {
	name   string
	viewer Viewer
	want   []string
}{
	{"a full member", Viewer{Person: "alice@example.com", Open: true}, everybody},
	{"an agent of a full member", Viewer{Person: "alice@example.com", Session: "alices-agent", Open: true}, everybody},
	{"a service of no person", Viewer{Open: true}, everybody},
	{"a limited member", Viewer{Person: "carol@example.com", Sees: []string{"OPEN"}}, []string{"carol@example.com"}},
	{"an agent of a limited member", Viewer{Person: "carol@example.com", Session: "carols-agent"}, []string{"carol@example.com"}},
	{"a token of a limited member for one project", Viewer{Person: "carol@example.com", HeldTo: "OPEN", Sees: []string{"OPEN"}}, []string{"carol@example.com"}},
	{"a limited reader who has no row", Viewer{Person: "dave@example.com"}, nil},
	{"a request that names no reader", Viewer{}, nil},
}

// inChange runs check in a transaction whose changes nobody else sees.
func inChange(t *testing.T, database *Store, check func(tx pgx.Tx)) {
	t.Helper()
	if err := rolledBack(t, database.Pool, func(tx pgx.Tx) error {
		check(tx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// asRole runs statement for viewer in the database role role and gives its first column.
func asRole(ctx context.Context, tx pgx.Tx, role string, viewer Viewer, statement string) (values []string, err error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, savepoint.Rollback(ctx)) }()
	if err := SetViewer(ctx, savepoint, viewer); err != nil {
		return nil, err
	}
	if _, err := savepoint.Exec(ctx, `select set_config('role', $1, true)`, role); err != nil {
		return nil, err
	}
	rows, err := savepoint.Query(ctx, statement)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func peopleReadFaults(t *testing.T, tx pgx.Tx) (faults []string) {
	t.Helper()
	const read = `select email from people where email is not null and member_kind is not null and coalesce(name, '') is not null order by email`
	for _, reader := range readersOfPeople {
		got, err := asRole(t.Context(), tx, RequestRole, reader.viewer, read)
		if err != nil {
			t.Fatalf("%s reads people: %v", reader.name, err)
		}
		if !slices.Equal(got, reader.want) {
			faults = append(faults, reader.name)
		}
	}
	for _, role := range []string{OpenRole, "dispatch_reader"} {
		got, err := asRole(t.Context(), tx, role, Viewer{}, read)
		if err != nil {
			t.Fatalf("%s reads people: %v", role, err)
		}
		if !slices.Equal(got, everybody) {
			faults = append(faults, role)
		}
	}
	return faults
}

// TestALimitedMemberReadsTheirOwnRowOfPeopleAlone reads the table in each role that has a right on it, for each kind of reader.
func TestALimitedMemberReadsTheirOwnRowOfPeopleAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, peopleFixture)
	for _, test := range []struct {
		name, change string
		want         []string
	}{
		{"as released", ``, nil},
		{"control: the rule lets everybody through", `alter policy dispatch_row_security on people using (true)`,
			[]string{"a limited member", "an agent of a limited member", "a token of a limited member for one project", "a limited reader who has no row", "a request that names no reader"}},
		{"control: the table has no row security", `alter table people disable row level security`,
			[]string{"a limited member", "an agent of a limited member", "a token of a limited member for one project", "a limited reader who has no row", "a request that names no reader"}},
		{"control: the rule knows a person alone", `alter policy dispatch_row_security on people using (email = (select public.dispatch_viewer_person()))`,
			[]string{"a full member", "an agent of a full member", "a service of no person"}},
		{"control: no policy for the open role", `drop policy dispatch_open_role on people; alter policy dispatch_other_roles on people to dispatch_reader`, []string{OpenRole}},
		{"control: no policy for other logins", `drop policy dispatch_other_roles on people`, []string{"dispatch_reader"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			inChange(t, database, func(tx pgx.Tx) {
				if test.change != "" {
					rankReadersExec(t, tx, test.change)
				}
				if got := peopleReadFaults(t, tx); !slices.Equal(got, test.want) {
					t.Errorf("these read other rows of people than they may: %q, want %q", got, test.want)
				}
			})
		})
	}
}

// requestRightsSQL lists each right of a role on people and on github_connections, by the column where a column can hold it.
const requestRightsSQL = `select lower(held.privilege) || ' ' || c.relname || '.' || a.attname
	from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
	cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'REFERENCES']) held(privilege)
	where c.oid in ('public.people'::regclass, 'public.github_connections'::regclass) and has_column_privilege($1::name, c.oid, a.attnum, held.privilege)
	union all
	select lower(held.privilege) || ' ' || c.relname from pg_class c
	cross join unnest(array['DELETE', 'TRUNCATE', 'TRIGGER', 'MAINTAIN']) held(privilege)
	where c.oid in ('public.people'::regclass, 'public.github_connections'::regclass) and has_table_privilege($1::name, c.oid, held.privilege)
	order by 1`

var (
	columnsForRequests  = []string{"select people.email", "select people.member_kind", "select people.name"}
	tokensOfConnections = []string{"select github_connections.access_token", "select github_connections.refresh_token"}
)

func requestRights(t *testing.T, q Queryer, role string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), requestRightsSQL, role)
	if err != nil {
		t.Fatal(err)
	}
	rights, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(rights)
	return rights
}

func requestRightFaults(t *testing.T, tx pgx.Tx) (faults []string) {
	t.Helper()
	held := requestRights(t, tx, RequestRole)
	for _, right := range held {
		if strings.Contains(right, " people") && !slices.Contains(columnsForRequests, right) || slices.Contains(tokensOfConnections, right) {
			faults = append(faults, "a request may "+right)
		}
	}
	for _, right := range append(slices.Clone(columnsForRequests), "select github_connections.state") {
		if !slices.Contains(held, right) {
			faults = append(faults, "a request may not "+right)
		}
	}
	if open := requestRights(t, tx, OpenRole); !slices.Equal(open, held) {
		for _, right := range open {
			if !slices.Contains(held, right) {
				faults = append(faults, OpenRole+" alone may "+right)
			}
		}
		for _, right := range held {
			if !slices.Contains(open, right) {
				faults = append(faults, RequestRole+" alone may "+right)
			}
		}
	}
	return faults
}

// TestARequestHoldsThreeColumnsOfPeopleAndNoSignInToken reads the rights from the catalogue, and compares both roles of a
// request column by column.
func TestARequestHoldsThreeColumnsOfPeopleAndNoSignInToken(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, test := range []struct {
		name, change string
		want         []string
	}{
		{"as released", ``, nil},
		{"control: one more column of people", `grant select (sub) on people to dispatch_app, dispatch_open`, []string{"a request may select people.sub"}},
		{"control: a right to write people", `grant update (member_kind), delete on people to dispatch_app, dispatch_open`,
			[]string{"a request may delete people", "a request may update people.member_kind"}},
		{"control: both tokens", `grant select on github_connections to dispatch_app, dispatch_open`,
			[]string{"a request may select github_connections.access_token", "a request may select github_connections.refresh_token"}},
		{"control: no name", `revoke select (name) on people from dispatch_app, dispatch_open`, []string{"a request may not select people.name"}},
		{"control: the open role alone has a column", `grant select (confirmed_at) on people to dispatch_open`, []string{"dispatch_open alone may select people.confirmed_at"}},
		{"control: the open role lacks a column", `revoke select (github_login) on github_connections from dispatch_open`,
			[]string{"dispatch_app alone may select github_connections.github_login"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			inChange(t, database, func(tx pgx.Tx) {
				if test.change != "" {
					rankReadersExec(t, tx, test.change)
				}
				if got := requestRightFaults(t, tx); !slices.Equal(got, test.want) {
					t.Errorf("the rights of a request differ: %q, want %q", got, test.want)
				}
			})
		})
	}
}

// TestPostgresRefusesARequestWhatItMayNotReadOfPeople runs the statements themselves, each way in which a token could reach an
// answer among them.
func TestPostgresRefusesARequestWhatItMayNotReadOfPeople(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, peopleFixture)
	changeRow(t, database, connectionFixture)
	full := Viewer{Person: "alice@example.com", Open: true}
	refused := []string{
		`select to_jsonb(people)::text from people`, `select email from people where refresh_token is not null`, `select email from people order by sub`,
		`select email from people for share`, `select email from people for no key update`, `insert into people (email) values ('eve@example.com') returning email`,
		`update people set member_kind = 'full' where email = 'carol@example.com' returning email`, `delete from people returning email`,
		`select access_token from github_connections`, `select refresh_token from github_connections`, `select to_jsonb(c)::text from github_connections c`,
		`update github_connections set github_login = access_token returning github_login`, `select github_login from github_connections where access_token like 'gh1:%'`,
	}
	inChange(t, database, func(tx pgx.Tx) {
		for _, column := range readNames(t, tx, `select attname::text from pg_attribute where attrelid = 'public.people'::regclass and attnum > 0
			and not attisdropped and attname not in ('email', 'name', 'member_kind')`) {
			refused = append(refused, fmt.Sprintf(`select %s::text from people`, pgx.Identifier{column}.Sanitize()))
		}
		for _, role := range requestRoles {
			for _, statement := range refused {
				if got, err := asRole(t.Context(), tx, role, full, statement); !refusedByPolicy(err) {
					t.Errorf("as %s, %s answers %q (%v), want it refused with SQLSTATE 42501", role, statement, got, err)
				}
			}
			for _, statement := range []string{
				`select coalesce(name, email) || member_kind from people order by email`, `select count(*)::text from people`,
				`select github_login || state || connection_generation || coalesce(refresh_claim_until::text, '') from github_connections`,
			} {
				if got, err := asRole(t.Context(), tx, role, full, statement); err != nil || len(got) == 0 {
					t.Errorf("as %s, %s answers %q (%v), want rows", role, statement, got, err)
				}
			}
		}
	})
}

// TestAServerOfStepOneKeepsPeopleAndItsTokens: a server of the release before sends step 1. While nothing is hidden it works as
// the tables' owner, and the rights and the rule reach it only where the policies judge every request. There it reads the
// kind of its caller's own person (access.VisibleProjectsSQL), and nothing else of people.
func TestAServerOfStepOneKeepsPeopleAndItsTokens(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, peopleFixture)
	changeRow(t, database, connectionFixture)
	const (
		ownKind = `select coalesce((select member_kind from people where email = public.dispatch_viewer_person()), 'none')`
		tokens  = `select refresh_token from people where email = 'alice@example.com' union all select access_token from github_connections order by 1`
		seen    = `update people set last_request_at = now() where email = 'alice@example.com' returning email`
	)
	alice, carol := Viewer{Person: "alice@example.com", Open: true}, Viewer{Person: "carol@example.com"}
	for _, state := range []struct {
		name, enter string
		step        int
		role        string
		owner       bool
	}{
		{"nothing is hidden, step 1", `update people set member_kind = 'full'`, 1, "", true},
		{"nothing is hidden, step 2", `update people set member_kind = 'full'`, 2, OpenRole, false},
		{"a person is limited, step 1", ``, 1, RequestRole, false},
		{"row security is on, step 1", `update people set member_kind = 'full'; update row_security_switch set turned_on_at = now()`, 1, RequestRole, false},
	} {
		t.Run(state.name, func(t *testing.T) {
			inChange(t, database, func(tx pgx.Tx) {
				if state.enter != "" {
					rankReadersExec(t, tx, state.enter)
				}
				if err := SetViewer(t.Context(), tx, alice); err != nil {
					t.Fatal(err)
				}
				var role, owner string
				if err := tx.QueryRow(t.Context(), `select public.dispatch_role_for_build($1), current_user::text`, state.step).Scan(&role, &owner); err != nil {
					t.Fatal(err)
				}
				if want := state.role; want != "" && role != want || want == "" && role != "none" {
					t.Fatalf("the build works as %s, want %q", role, want)
				}
				for _, reader := range []Viewer{alice, carol} {
					want := "full"
					if reader.Person == carol.Person && state.enter == "" {
						want = "restricted"
					}
					if got, err := asRole(t.Context(), tx, role, reader, ownKind); err != nil || !slices.Equal(got, []string{want}) {
						t.Errorf("%s reads the kind %q of their own person (%v), want %s", reader.Person, got, err, want)
					}
				}
				for _, statement := range []string{tokens, seen} {
					got, err := asRole(t.Context(), tx, role, alice, statement)
					if state.owner && (err != nil || len(got) == 0) {
						t.Errorf("%s answers %q (%v), want the server of the release before to go on", statement, got, err)
					}
					if !state.owner && !refusedByPolicy(err) {
						t.Errorf("%s answers %q (%v), want it refused with SQLSTATE 42501", statement, got, err)
					}
				}
			})
		})
	}
}

// TestThePoliciesOfPeopleAreThoseOfItsRenderer compares the migration and the policies of a migrated database with the registry.
func TestThePoliciesOfPeopleAreThoseOfItsRenderer(t *testing.T) {
	t.Parallel()
	rendered, err := RowSecurityPeopleSQL(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20270102063100_people_read_by_their_readers.up.sql", rendered)
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "people")
	if err != nil {
		t.Fatal(err)
	}
	inChange(t, openTestStore(t), func(tx pgx.Tx) {
		differences, err := contentPolicyDifferences(t.Context(), tx, "people", metadata.Policies)
		if err != nil {
			t.Fatal(err)
		}
		for _, difference := range differences {
			t.Error(difference)
		}
	})
}
