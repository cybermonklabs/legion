package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// rlsOwnerRunQuery reads each function of schema public that runs as its owner (prosecdef) and
// that no extension owns: its signature, its name, and whether PUBLIC may run it.
const rlsOwnerRunQuery = `
	select p.oid::regprocedure::text, p.proname::text, has_function_privilege('public'::name, p.oid, 'EXECUTE')
	from pg_catalog.pg_proc p
	where p.pronamespace = 'public'::regnamespace and p.prosecdef
		and not exists (select from pg_catalog.pg_depend d
			where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	order by 1`

// rlsOwnerRun is one row of rlsOwnerRunQuery.
type rlsOwnerRun struct {
	signature, name string
	public          bool
}

// readOwnerRunFunctions runs rlsOwnerRunQuery on from, a pool or a transaction.
func readOwnerRunFunctions(ctx context.Context, from Queryer) ([]rlsOwnerRun, error) {
	rows, err := from.Query(ctx, rlsOwnerRunQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var functions []rlsOwnerRun
	for rows.Next() {
		var function rlsOwnerRun
		if err := rows.Scan(&function.signature, &function.name, &function.public); err != nil {
			return nil, err
		}
		functions = append(functions, function)
	}
	return functions, rows.Err()
}

// rlsProbeFunction is the owner-run function TestNoOwnerRunFunctionIsOpenToTheReadLogin makes,
// with PUBLIC's default EXECUTE, in a transaction it rolls back.
const rlsProbeFunction = "rls_probe_open_definer"

// TestNoOwnerRunFunctionIsOpenToTheReadLogin: no function of schema public that runs as its owner
// (prosecdef) and that no extension owns keeps PUBLIC's EXECUTE, but the ones
// store.ReadLoginHelpers lists, which stays empty. Postgres gives PUBLIC EXECUTE on every function a
// migration makes, so the read login, which holds SELECT alone, would run such a function as its
// owner, past every policy. So the test first shows its enumeration can see an open one: in a
// transaction it rolls back, it makes rlsProbeFunction as security definer with PUBLIC's default
// EXECUTE, and the same query (rlsOwnerRunQuery) must name that function as one PUBLIC may run. It
// logs how many owner-run functions it read, and fails where it read no key trigger function
// (dispatch_keys_*, slice 2k's, which revoke PUBLIC's EXECUTE), so a read that found none of the
// closed ones is not taken for a pass. Each function ReadLoginHelpers lists is an owner-run function
// PUBLIC may run.
func TestNoOwnerRunFunctionIsOpenToTheReadLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)

	func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the probe's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `create function public.`+rlsProbeFunction+`() returns boolean
			language sql stable security definer set search_path = pg_catalog, public
			as $$ select true $$`); err != nil {
			t.Fatalf("make the probe %s: %v", rlsProbeFunction, err)
		}
		probed, err := readOwnerRunFunctions(ctx, tx)
		if err != nil {
			t.Fatalf("read the owner-run functions of schema public in the probe's transaction: %v", err)
		}
		if !slices.ContainsFunc(probed, func(function rlsOwnerRun) bool { return function.name == rlsProbeFunction && function.public }) {
			t.Fatalf("the enumeration does not name %s, an owner-run function this test made with PUBLIC's default EXECUTE, as one PUBLIC may run (it read %v), so it cannot see an open owner-run function", rlsProbeFunction, probed)
		}
	}()

	functions, err := readOwnerRunFunctions(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the owner-run functions of schema public: %v", err)
	}
	t.Logf("read %d owner-run functions of schema public", len(functions))
	if !slices.ContainsFunc(functions, func(function rlsOwnerRun) bool { return strings.HasPrefix(function.name, "dispatch_keys_") }) {
		t.Errorf("the enumeration read no key trigger function (dispatch_keys_*) among the %d owner-run functions of schema public, which slice 2k's migrations make, so it cannot see a closed owner-run function", len(functions))
	}
	helpers := map[string]bool{}
	for _, helper := range ReadLoginHelpers {
		helpers[helper] = true
	}
	found := map[string]bool{}
	closedHelpers := map[string]bool{}
	var open []string
	for _, function := range functions {
		if function.name == rlsProbeFunction {
			t.Errorf("the probe %s outlived the transaction that made it", function.signature)
			continue
		}
		if helpers[function.name] {
			found[function.name] = true
			if !function.public {
				closedHelpers[function.name] = true
			}
			continue
		}
		if function.public {
			open = append(open, function.signature)
		}
	}
	if len(open) > 0 {
		t.Errorf("%d owner-run functions of schema public keep PUBLIC's EXECUTE, so the read login runs each as its owner, past every policy: %s; make no function security definer, or revoke EXECUTE from PUBLIC on it",
			len(open), strings.Join(open, ", "))
	}
	for _, helper := range ReadLoginHelpers {
		switch {
		case !found[helper]:
			t.Errorf("store.ReadLoginHelpers lists %s, which is no owner-run function of schema public", helper)
		case closedHelpers[helper]:
			t.Errorf("store.ReadLoginHelpers lists %s, which PUBLIC may not run", helper)
		}
	}
}

// rlsOwnerRunPathQuery reads each function of schema public that runs as its owner (prosecdef) and
// that no extension owns, with the value of the search_path its proconfig sets, empty where it sets
// none.
const rlsOwnerRunPathQuery = `
	select p.oid::regprocedure::text, p.proname::text,
		coalesce((select substr(c, length('search_path=') + 1) from unnest(p.proconfig) c
			where c like 'search_path=%'), '')
	from pg_catalog.pg_proc p
	where p.pronamespace = 'public'::regnamespace and p.prosecdef
		and not exists (select from pg_catalog.pg_depend d
			where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	order by 1`

// rlsOwnerRunPath is the search_path every owner-run function sets: pg_temp named last, since a
// search_path that leaves pg_temp out searches the caller's temporary schema first, so a temporary
// object of the caller's would run with the owner's rights.
var rlsOwnerRunPath = []string{"pg_catalog", "public", "pg_temp"}

// rlsOwnerRunPathProbe and rlsOwnerRunPinnedProbe are the owner-run functions
// TestEveryOwnerRunFunctionPinsItsPath makes in a transaction it rolls back: the first sets the path
// without pg_temp, the second the pinned path.
const (
	rlsOwnerRunPathProbe   = "rls_probe_unpinned_definer"
	rlsOwnerRunPinnedProbe = "rls_probe_pinned_definer"
)

// unpinnedOwnerRunFunctions runs rlsOwnerRunPathQuery on from and answers each function whose
// search_path is not rlsOwnerRunPath, with the path it sets, and the names of every function it read.
func unpinnedOwnerRunFunctions(ctx context.Context, from Queryer) (unpinned []string, read []string, err error) {
	rows, err := from.Query(ctx, rlsOwnerRunPathQuery)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var signature, name, setting string
		if err := rows.Scan(&signature, &name, &setting); err != nil {
			return nil, nil, err
		}
		read = append(read, name)
		var path []string
		for part := range strings.SplitSeq(setting, ",") {
			if part = strings.Trim(strings.TrimSpace(part), `"`); part != "" {
				path = append(path, part)
			}
		}
		if !slices.Equal(path, rlsOwnerRunPath) {
			if setting == "" {
				setting = "none"
			}
			unpinned = append(unpinned, signature+" (search_path "+setting+")")
		}
	}
	return unpinned, read, rows.Err()
}

// TestEveryOwnerRunFunctionPinsItsPath: every function of schema public that runs as its owner
// (prosecdef) and that no extension owns sets exactly `search_path = pg_catalog, public, pg_temp`.
// Postgres searches pg_temp first wherever a search_path leaves it out, so a function that sets
// `pg_catalog, public` still resolves an unqualified name in the caller's temporary schema before
// public, and a caller's temporary function of that name would run with the owner's rights. Slice
// 1a's migrations make no owner-run function, so the test first shows its check can fail: in a
// transaction it rolls back, it makes one owner-run function with the path `pg_catalog, public` and
// one with the pinned path, and the same check must name the first and not the second. On a later
// slice that makes owner-run functions, the check reads each of them.
func TestEveryOwnerRunFunctionPinsItsPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)

	func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the probe's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for name, path := range map[string]string{rlsOwnerRunPathProbe: "pg_catalog, public", rlsOwnerRunPinnedProbe: "pg_catalog, public, pg_temp"} {
			if _, err := tx.Exec(ctx, `create function public.`+name+`() returns boolean
				language sql stable security definer set search_path = `+path+`
				as $$ select true $$`); err != nil {
				t.Fatalf("make the probe %s: %v", name, err)
			}
		}
		unpinned, read, err := unpinnedOwnerRunFunctions(ctx, tx)
		if err != nil {
			t.Fatalf("read the owner-run functions of schema public in the probe's transaction: %v", err)
		}
		if !slices.Contains(read, rlsOwnerRunPathProbe) || !slices.Contains(read, rlsOwnerRunPinnedProbe) {
			t.Fatalf("the check does not read the two owner-run functions this test made (it read %v), so it cannot see an owner-run function", read)
		}
		if !slices.ContainsFunc(unpinned, func(function string) bool { return strings.HasPrefix(function, rlsOwnerRunPathProbe+"()") }) {
			t.Fatalf("the check does not name %s, whose search_path leaves out pg_temp (it named %v)", rlsOwnerRunPathProbe, unpinned)
		}
		if slices.ContainsFunc(unpinned, func(function string) bool { return strings.HasPrefix(function, rlsOwnerRunPinnedProbe+"()") }) {
			t.Fatalf("the check names %s, whose search_path is the pinned one (it named %v)", rlsOwnerRunPinnedProbe, unpinned)
		}
	}()

	unpinned, _, err := unpinnedOwnerRunFunctions(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the owner-run functions of schema public: %v", err)
	}
	if len(unpinned) > 0 {
		t.Errorf("%d owner-run functions of schema public do not set search_path = %s, so each searches the caller's temporary schema before public: %s",
			len(unpinned), strings.Join(rlsOwnerRunPath, ", "), strings.Join(unpinned, ", "))
	}
}

// TestTheRequestRolesCreateNothingInPublic: neither RequestRole nor LimitedReaderRole may create an
// object in schema public, directly, through PUBLIC or through a role it is a member of
// (20261219093207_request_roles_create_nothing). An owner-run function's search_path names public,
// so a role that could create there could put a function or an operator where that function
// resolves a name, and have it run with the owner's rights.
func TestTheRequestRolesCreateNothingInPublic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	for _, role := range []string{RequestRole, LimitedReaderRole} {
		var create bool
		if err := database.Pool.QueryRow(ctx, `select has_schema_privilege($1, 'public', 'CREATE')`, role).Scan(&create); err != nil {
			t.Fatalf("read whether %s may create in schema public: %v", role, err)
		}
		if create {
			t.Errorf("%s may create in schema public, where every owner-run function's search_path resolves names; revoke CREATE on schema public from it and from PUBLIC", role)
		}
	}
}

// TestThePolicyRoleHoldsNothing: after every migration, pg_shdepend holds no row of deptype a (a
// privilege, in an ACL that is not its owner's) or o (an object it owns) whose refobjid is the
// role LimitedReaderRole. The read login inherits each privilege of that role, its rights as an
// owner included, so the role exists only to be named by limited_reader policies, and a policy
// that names it is no such row. The query is the read-back of theorem-labs/agent-infra's grants
// job, legion/dispatch-read.sh:1561-1570 at 17dcfd98, which refuses to finish while it prints a row;
// its :'policy_role' and :policy_oid are LimitedReaderRole and its oid here. A role is shared by
// every database of the cluster, so, as in that job, a row of another database is named by its
// database.
func TestThePolicyRoleHoldsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	var policyOID uint32
	if err := database.Pool.QueryRow(ctx, `select oid from pg_catalog.pg_roles where rolname = $1`, LimitedReaderRole).Scan(&policyOID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("the role %s does not exist after every migration, so this test reads nothing it holds", LimitedReaderRole)
		}
		t.Fatalf("read the role %s: %v", LimitedReaderRole, err)
	}
	rows, err := database.Pool.Query(ctx, `
		select pg_catalog.format('role %s %s %s', $1::text, case when d.deptype = 'o' then 'owns' else 'holds a privilege on' end,
				case when d.dbid in (0, (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database()))
					then pg_catalog.pg_describe_object(d.classid, d.objid, d.objsubid)
					else pg_catalog.format('an object of database %s', (select datname from pg_catalog.pg_database where oid = d.dbid)) end)
			from pg_catalog.pg_shdepend d
			where d.refclassid = 'pg_catalog.pg_authid'::pg_catalog.regclass and d.refobjid = $2::oid and d.deptype in ('a', 'o')`,
		LimitedReaderRole, policyOID)
	if err != nil {
		t.Fatalf("read what the role %s holds: %v", LimitedReaderRole, err)
	}
	defer rows.Close()
	var holds []string
	for rows.Next() {
		var hold string
		if err := rows.Scan(&hold); err != nil {
			t.Fatalf("read what the role %s holds: %v", LimitedReaderRole, err)
		}
		holds = append(holds, hold)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what the role %s holds: %v", LimitedReaderRole, err)
	}
	if len(holds) > 0 {
		t.Errorf("the policy role %s holds %d things the read login inherits, and agent-infra's grants job refuses to finish while it does: %s",
			LimitedReaderRole, len(holds), strings.Join(holds, "; "))
	}
}
