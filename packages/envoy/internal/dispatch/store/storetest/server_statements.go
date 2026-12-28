package storetest

import (
	"context"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ServerStatements judges every statement that a server sends to its database: it names no table or function of the retired session
// storage, and it sets the role that PostgreSQL judges it as in one of five ways only. These are the answer of
// public.dispatch_role_for_build; store.RequestRole as a connection of the request pool opens; the owner, for an owner
// operation; each of the two roles of a request once as the request pool opens, in a transaction that only tests it; and the
// login's own role again as the migration runner starts and ends, on a connection that no request uses.
type ServerStatements struct {
	sent   SentStatements
	mu     sync.Mutex
	seen   map[string]bool
	login  string
	judged serverJudgement
}

type serverJudgement struct {
	faults   map[string]bool
	tested   map[string]int
	requests map[int]bool
	answered bool
}

// Store opens database again with every statement judged, those of a request pool that is opened beside it too.
func (s *ServerStatements) Store(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return SentStore(t, database, &s.sent, func(config *pgxpool.Config) { s.login = config.ConnConfig.User })
}

// JudgedStore opens database again for a job whose statements t has to judge, and fails t for each fault once t ends.
func JudgedStore(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	var sent ServerStatements
	t.Cleanup(func() {
		for _, fault := range sent.Faults() {
			t.Errorf("the job: %s", fault)
		}
		if len(sent.seen) == 0 {
			t.Error("the job sent no statement, so nobody has judged what it sends")
		}
	})
	return sent.Store(t, database)
}

// ReadLogin reads the server's connections, each made with login and not encrypted, through the conns that it returns.
func (s *ServerStatements) ReadLogin(login string) func(net.Conn) net.Conn {
	s.login = login
	return func(conn net.Conn) net.Conn { return newSendingConn(conn, &s.sent) }
}

// Judge judges what was sent since the call before and forgets it, so that a long walk does not hold all of it.
func (s *ServerStatements) Judge() {
	s.sent.mu.Lock()
	trips := s.sent.trips
	s.sent.sent, s.sent.trips = nil, nil
	s.sent.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.judge(trips)
}

// Require fails t for each fault, and where the check saw no request.
func (s *ServerStatements) Require(t testing.TB, what string, requestPools int) {
	t.Helper()
	for _, fault := range s.Faults() {
		t.Errorf("%s: %s", what, fault)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.judged.answered {
		t.Errorf("%s: no transaction takes the role that public.dispatch_role_for_build answers, so the check saw no request", what)
	}
	if want := map[string]int{store.RequestRole: requestPools, store.OpenRole: requestPools}; !maps.Equal(s.judged.tested, want) {
		t.Errorf("%s: a transaction tests the roles %v times, want %v: once each as a request pool opens", what, s.judged.tested, want)
	}
}

// Faults are the faults of everything sent so far, each with its statement, and what the recorder could not read.
func (s *ServerStatements) Faults() []string {
	s.Judge()
	s.mu.Lock()
	defer s.mu.Unlock()
	faults := slices.Sorted(maps.Keys(s.judged.faults))
	for _, unread := range s.sent.Blind() {
		faults = append(faults, "the recorder could not read all that was sent: "+unread)
	}
	return faults
}

// serverRoleForms are the texts of the first three ways. They are written out, not taken from store, so that a change of
// one there has to be made here too.
var serverRoleForms = []*regexp.Regexp{
	regexp.MustCompile(`set_config\('role', set_config\('dispatch\.request_role', ` +
		`coalesce\(public\.dispatch_role_for_build\(\d+\), 'dispatch_app'\), true\), true\)`),
	// The same answer, given back after an owner operation.
	regexp.MustCompile(`set_config\('role', case current_setting\('dispatch\.request_role', true\) ` +
		`when 'dispatch_open' then 'dispatch_open' when 'none' then 'none' else 'dispatch_app' end, true\)`),
	regexp.MustCompile(`^set role dispatch_app$`),
	// store.AsOwner refuses an owner operation that the route does not declare.
	regexp.MustCompile(`set_config\('role', 'none', true\)`),
}

const (
	testsARole       = `select set_config('role', $1, true)`
	opensForARequest = `set role ` + store.RequestRole
	restoresASetting = `select set_config($1, $2, false)`
)

// loginAgain are the texts by which pgmigrate gives a connection the login's own role before a migration and after it.
var loginAgain = []string{
	`set local session_authorization to default;set local role to default;set local search_path to default;`,
	`set session_authorization to default;set role to default;set search_path to default;`,
	`discard all`,
}

var (
	readsItsRole          = regexp.MustCompile(`^select r\.rolname::text, [^;]* from pg_catalog\.pg_roles r where r\.rolname = current_user$`)
	retiredSessionStorage = regexp.MustCompile(`\b(session_projects|session_reached_projects|route_roster_session_projects|session_projects_filled|session_clause_visible|session_content_visible)\b`)
	// `update … set role = …` writes a column of that name, so a bare `set role` counts only where a statement begins.
	roleSetter = regexp.MustCompile(`(?i)\bset_config\s*\(\s*'(role|session_authorization)'` +
		`|(^|[;']|\$\$|\b(begin|then|else|loop)\b)\s*((set|reset)\s+((session|local)\s+)?(role|session[\s_]+authorization)\b|(reset|discard)\s+all\b)` +
		`|\bset\s+local\s+(role|session_authorization)\b`)
	namedSetting = regexp.MustCompile(`(?i)\bset_config\s*\(\s*(?:\$(\d+)|([a-z_"(]))`)
)

func (s *ServerStatements) judge(trips []RoundTrip) {
	if s.seen == nil {
		s.seen, s.judged = map[string]bool{}, serverJudgement{faults: map[string]bool{}, tested: map[string]int{}, requests: map[int]bool{}}
	}
	connections := map[int][]SentStatement{}
	for _, trip := range trips {
		connections[trip.Connection] = append(connections[trip.Connection], trip.Statements...)
		for _, refused := range trip.Refused {
			connections[trip.Connection] = append(connections[trip.Connection], SentStatement{SQL: refused.SQL, Failed: true})
		}
	}
	for connection, statements := range connections {
		for at, statement := range statements {
			fault := ""
			text := strings.TrimSpace(statement.SQL)
			s.judged.requests[connection] = s.judged.requests[connection] || text == opensForARequest
			switch {
			case text == testsARole:
				fault = s.judged.testOfARole(statements, at)
			case !s.judged.requests[connection] && (slices.Contains(loginAgain, text) || s.restoresLogin(statement)):
			case s.seen[statement.SQL] && !namedSetting.MatchString(statement.SQL):
			default:
				s.seen[statement.SQL] = true
				fault = s.judged.statement(statement)
			}
			if fault != "" {
				s.judged.faults[fault+": "+excerpt(statement.SQL)] = true
			}
		}
	}
}

// restoresLogin holds where statement gives back what pgmigrate read before a migration: a login's own role.
func (s *ServerStatements) restoresLogin(statement SentStatement) bool {
	name, _ := statement.Text(0)
	value, _ := statement.Text(1)
	return strings.TrimSpace(statement.SQL) == restoresASetting &&
		(name == "role" && value == "none" || name == "session_authorization" && value != "" && value == s.login)
}

func (j *serverJudgement) testOfARole(statements []SentStatement, at int) string {
	role, _ := statements[at].Text(0)
	if role != store.RequestRole && role != store.OpenRole {
		return fmt.Sprintf("a statement takes the role %q", role)
	}
	alone := at > 0 && at+2 < len(statements) && strings.TrimSpace(statements[at-1].SQL) == "begin" &&
		readsItsRole.MatchString(strings.Join(strings.Fields(statements[at+1].SQL), " ")) &&
		slices.Contains([]string{"commit", "rollback"}, strings.TrimSpace(statements[at+2].SQL))
	if !alone {
		return "a statement takes the role " + role + " in a transaction that does more than test it"
	}
	j.tested[role]++
	return ""
}

func (j *serverJudgement) statement(statement SentStatement) string {
	if table := retiredSessionStorage.FindString(statement.SQL); table != "" {
		return "a statement names " + table + ", which belongs to the retired session storage"
	}
	rest := strings.TrimSpace(statement.SQL)
	for index, form := range serverRoleForms {
		if cut := form.ReplaceAllLiteralString(rest, ""); cut != rest {
			rest = cut
			j.answered = j.answered || index == 0
		}
	}
	if setter := roleSetter.FindString(rest); setter != "" {
		return fmt.Sprintf("a statement sets a role in a way of its own (%s)", strings.TrimLeft(setter, "; \n\t"))
	}
	for _, named := range namedSetting.FindAllStringSubmatch(rest, -1) {
		if named[1] == "" {
			return "a statement names the setting that it changes by an expression, so nobody can tell whether it is the role"
		}
		place, err := strconv.Atoi(named[1])
		if err != nil {
			return "a statement binds the setting that it changes at no place: " + named[1]
		}
		switch setting, known := statement.Text(place - 1); {
		case !known && !statement.Failed:
			return "a statement binds no name for the setting that it changes"
		case strings.EqualFold(setting, "role"), strings.EqualFold(setting, "session_authorization"):
			return "a statement sets " + strings.ToLower(setting) + " by a bound name"
		}
	}
	return ""
}

// RoleSettingFunctions are the functions of the database, those of PostgreSQL and its extensions left out, that set a role:
// in their body or for the time of their call.
func RoleSettingFunctions(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `
		select p.oid::regprocedure::text, coalesce(p.prosrc, '') || coalesce(pg_catalog.pg_get_function_sqlbody(p.oid), ''),
			exists (select from unnest(p.proconfig) as setting where setting ~* '^(role|session_authorization)=')
		from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid = p.pronamespace
		where n.nspname not in ('pg_catalog', 'information_schema') and p.prokind in ('f', 'p')
			and not exists (select from pg_catalog.pg_depend d
				where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		order by 1`)
	if err != nil {
		return nil, fmt.Errorf("read the functions of the database: %w", err)
	}
	defer rows.Close()
	var setters []string
	for rows.Next() {
		var name, body string
		var forItsCall bool
		if err := rows.Scan(&name, &body, &forItsCall); err != nil {
			return nil, fmt.Errorf("read a function of the database: %w", err)
		}
		if forItsCall || roleSetter.MatchString(body) || namedSetting.MatchString(body) {
			setters = append(setters, name)
		}
	}
	return setters, rows.Err()
}
