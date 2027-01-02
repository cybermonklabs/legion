//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequestRoles records the database role of each transaction that the watched requests run, so that a test of a state
// can prove which role it tested. The database decides the role anew for each transaction: the switch, or one limited
// person in a test's world, is enough to turn store.OpenRole into store.RequestRole, and no answer says so.
type RequestRoles struct {
	mu   sync.Mutex
	runs map[requestRun]string
}

type requestRun struct {
	request, role string
	reader        bool
}

// Watch returns ctx under which each transaction of request on a request pool reports its role to roles. The name of the
// request is for the failure text.
func (roles *RequestRoles) Watch(ctx context.Context, request string) context.Context {
	return watchRequestViewers(ctx, func(sql, role string, viewer store.Viewer) {
		run := requestRun{request: request, role: role,
			reader: viewer.Open || len(viewer.Sees) > 0 || viewer.Person != "" || viewer.Session != "" || viewer.HeldTo != ""}
		roles.mu.Lock()
		defer roles.mu.Unlock()
		if roles.runs == nil {
			roles.runs = map[requestRun]string{}
		}
		if _, known := roles.runs[run]; !known {
			roles.runs[run] = sql
		}
	})
}

// Take returns what the watched requests ran until now, and roles starts again. So a test that stands between two statements
// of one request requires the role of each.
func (roles *RequestRoles) Take() *RequestRoles {
	roles.mu.Lock()
	defer roles.mu.Unlock()
	taken := &RequestRoles{runs: roles.runs}
	roles.runs = nil
	return taken
}

// Require fails t unless the watched requests ran as role: store.OpenRole, store.RequestRole, or Login's for a pool of
// RequestAsOwner. For the first two it passes over a transaction that a route's owner rule runs as the tables' owner,
// and over one without a reader, which gets store.RequestRole in every state.
func (roles *RequestRoles) Require(t testing.TB, when, role string) {
	t.Helper()
	if faults := roles.faults(role); len(faults) > 0 {
		t.Errorf("%s, the requests have to run as %s, but\n  %s", when, role, strings.Join(faults, "\n  "))
	}
}

// RequireNone fails t if a watched request ran a transaction on a request pool.
func (roles *RequestRoles) RequireNone(t testing.TB, when string) {
	t.Helper()
	roles.mu.Lock()
	defer roles.mu.Unlock()
	for run, sql := range roles.runs {
		t.Errorf("%s, no request may ask the request pool, but %s ran as %s: %.160s", when, run.request, run.role, strings.Join(strings.Fields(sql), " "))
	}
}

func (roles *RequestRoles) faults(role string) []string {
	roles.mu.Lock()
	defer roles.mu.Unlock()
	ofRequests := []string{store.RequestRole, store.OpenRole}
	var held bool
	var faults []string
	for run, sql := range roles.runs {
		switch {
		case run.role == role:
			held = held || run.reader
		case slices.Contains(ofRequests, role) && !slices.Contains(ofRequests, run.role):
		case slices.Contains(ofRequests, role) && !run.reader && run.role == store.RequestRole:
		default:
			faults = append(faults, fmt.Sprintf("%s ran as %s: %.160s", run.request, run.role, strings.Join(strings.Fields(sql), " ")))
		}
	}
	slices.Sort(faults)
	if !held {
		faults = append(faults, "no request with a reader ran as it, so the test proves nothing about it")
	}
	return faults
}

// Login is the role that database's own pool works as, which owns the tables.
func Login(t testing.TB, database *store.Store) string {
	t.Helper()
	var login string
	if err := database.Pool.QueryRow(context.Background(), `select current_user::text`).Scan(&login); err != nil {
		t.Fatalf("read the role of the test's own pool: %v", err)
	}
	return login
}

// RequireRoleOf sends one read of a full member through requests and fails t unless it runs as role. A test that cannot
// put its own requests under RequestRoles.Watch, such as one of a socket, asks before and after them.
func RequireRoleOf(t testing.TB, requests *store.Store, when, role string) {
	t.Helper()
	var roles RequestRoles
	ctx := roles.Watch(store.WithViewer(context.Background(), store.Viewer{Person: "alice@example.com", Open: true}), "a full member's read")
	if _, err := requests.Pool.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("%s, send a full member's read: %v", when, err)
	}
	roles.Require(t, when, role)
}

// WithoutAPolicy is the SQL that leaves a table to a request as a closed one is: with row security, and without the policy that opens each
// row of a table that no other policy of a request judges.
func WithoutAPolicy(table string) string {
	return "alter table " + table + " enable row level security; drop policy if exists " + store.EveryRowPolicy + " on " + table
}

// HideFromRequests hides the rows of table that fit the condition rows from the role of requests. A statement that runs as the tables' owner
// still finds them, the server's own access checks among them, so what is missing afterwards was read in the role of requests. rows names
// columns of the table alone, and a test calls this once for each table. A table without row security gets it, open but for those rows.
func HideFromRequests(t testing.TB, database *store.Store, table, rows string) {
	t.Helper()
	changeState(t, database, `do $$ begin
			if not (select relrowsecurity from pg_catalog.pg_class where oid = 'public.`+table+`'::regclass) then
				alter table public.`+table+` enable row level security;
				create policy open_in_a_test on public.`+table+` using (true) with check (true);
			end if;
		end $$`,
		`create policy hidden_in_a_test on public.`+table+` as restrictive for select to `+store.RequestRole+` using ((`+rows+`) is not true)`)
}
