package api

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const sharedCatalogueSignInOnly = "sign-in-only"

var sharedCatalogueControl = flag.String("shared-catalogue-control", "",
	"break the shared catalogue's rule as the named control of sharedCatalogueBreak does, so that TestALimitedMemberUsesTheSharedCatalogueAlone must fail")

var sharedCataloguePolicies = []string{store.SharedCataloguePolicyName, store.SharedCatalogueTargetPolicyName}

func breakSharedCatalogue(t *testing.T, database *store.Store) {
	t.Helper()
	control := *sharedCatalogueControl
	if control == "" || control == sharedCatalogueSignInOnly {
		return
	}
	statement, known := sharedCatalogueBreak(control)
	if !known {
		t.Fatalf("-shared-catalogue-control names %q, which is no control", control)
	}
	seedExec(t, database, "the control "+control, statement)
}

// sharedCatalogueBreak is the SQL that breaks the rule in one way. A control "term:<text>" makes one term of the
// catalogue's functions, as their source spells it, true of every row.
func sharedCatalogueBreak(control string) (statement string, known bool) {
	const (
		member    = `not (select public.dispatch_viewer_open()) and (select public.dispatch_viewer_person()) is not null`
		catalogue = `(select public.dispatch_shared_catalogue())::text[]`
	)
	respell := func(from, to string) string {
		return `do $control$
			declare
				held record;
				changed boolean := false;
			begin
				for held in select pg_get_functiondef(p.oid) as definition from pg_proc p
					where p.pronamespace = 'public'::regnamespace and p.proname like 'dispatch\_shared\_catalogue%' loop
					if position(` + store.QuoteLiteral(from) + ` in held.definition) > 0 then
						execute replace(held.definition, ` + store.QuoteLiteral(from) + `, ` + store.QuoteLiteral(to) + `);
						changed := true;
					end if;
				end loop;
				if not changed then raise exception 'no function of the shared catalogue holds that text'; end if;
			end
			$control$`
	}
	narrow := func(tables, condition string) string {
		return `do $control$
			declare held record;
			begin
				for held in select tablename, qual from pg_policies
					where policyname = '` + store.SharedCatalogueTargetPolicyName + `' and tablename like ` + store.QuoteLiteral(tables) + ` loop
					execute format('alter policy ` + store.SharedCatalogueTargetPolicyName + ` on public.%1$I using ((%2$s) and (%3$s)) with check ((%2$s) and (%3$s))',
						held.tablename, held.qual, ` + store.QuoteLiteral(condition) + `);
				end loop;
			end
			$control$`
	}
	if term, named := strings.CutPrefix(control, "term:"); named {
		return respell(term, "true"), true
	}
	switch control {
	case "no-exception":
		return `do $control$
			declare held record;
			begin
				for held in select tablename, policyname from pg_policies where policyname like 'dispatch\_shared\_catalogue%' loop
					execute format('drop policy %I on public.%I', held.policyname, held.tablename);
				end loop;
			end
			$control$`, true
	case "own-relations-only":
		return narrow("graph_tuples", `who ->> 'id' = '`+sharedCatalogueMember+`'`), true
	case "entries-only-as-targets":
		return narrow("%", `to_kind = 'lens_kind'`), true
	case "every-deployment-row":
		return `do $control$
			declare held record;
			begin
				for held in select c.relname from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attname = 'owner'
					where c.relnamespace = 'public'::regnamespace and c.relrowsecurity and c.relkind in ('r', 'p') loop
					execute format('create policy shared_catalogue_control on public.%I for select to dispatch_app using (` + member + ` and owner = ''deployment'')', held.relname);
				end loop;
			end
			$control$`, true
	case "sources-of-any-entry":
		return respell("select distinct n.id from entries",
			"select distinct n.id from (select kinds.id from public.graph_nodes kinds where kinds.kind = 'lens_kind') entries"), true
	case "sources-once-named":
		return respell("where named.asserted", "where true"), true
	case "target-alone":
		return `alter policy ` + store.SharedCatalogueTargetPolicyName + ` on public.graph_tuples
			using (` + member + ` and (to_kind || '/' || to_id) = any(` + catalogue + `))
			with check (` + member + ` and (to_kind || '/' || to_id) = any(` + catalogue + `))`, true
	case "writes":
		return `create policy shared_catalogue_control on public.graph_nodes for all to dispatch_app
				using (` + member + ` and (kind || '/' || id) = any(` + catalogue + `))
				with check (` + member + ` and kind in ('lens_kind', 'constraint'));
			create policy shared_catalogue_control on public.graph_tuples for all to dispatch_app
				using (` + member + ` and (from_kind || '/' || from_id) = any(` + catalogue + `))
				with check (` + member + ` and (from_kind || '/' || from_id) = any(` + catalogue + `))`, true
	case "no-person":
		return `alter policy ` + store.SharedCataloguePolicyName + ` on public.graph_nodes using ((kind || '/' || id) = any(` + catalogue + `))`, true
	case "read-only-login":
		return `alter policy ` + store.SharedCataloguePolicyName + ` on public.graph_nodes to dispatch_app, dispatch_row_limited;
			grant execute on function public.dispatch_shared_catalogue() to dispatch_row_limited`, true
	}
	return "", false
}

// withoutException takes the policies of the exception off the fixture's database and returns what puts them back.
func (f *sharedCatalogueFixture) withoutException(t *testing.T) (restore func()) {
	t.Helper()
	awaitBackgroundWrites(t, f.tour.served)
	var drop, create *string
	if err := f.tour.database.Pool.QueryRow(t.Context(), `
		select string_agg(format('drop policy %I on public.%I;', policyname, tablename), ' '),
			string_agg(format('create policy %I on public.%I for %s to %s using (%s)%s;', policyname, tablename, cmd,
				array_to_string(roles, ', '), qual, coalesce(' with check (' || with_check || ')', '')), ' ')
		from pg_policies where schemaname = 'public' and policyname = any($1)`, sharedCataloguePolicies).Scan(&drop, &create); err != nil {
		t.Fatal(err)
	}
	if drop == nil || create == nil {
		t.Fatal("the database holds no policy of the exception, so nothing can be compared with its absence")
	}
	seedExec(t, f.tour.database, "a database without the exception", *drop)
	return func() { seedExec(t, f.tour.database, "the exception again", *create) }
}

// otherCallers holds the answers of every caller that the exception leaves out, and of the two public lists for every
// caller, to the answers of the same database without it.
func (f *sharedCatalogueFixture) otherCallers(t *testing.T) {
	t.Helper()
	service := newBrokerCaller(t)
	f.tour.brokerSays("catalogue-service-token", serviceOnlyToken(service.jkt))
	unnamed := tourCaller{Token: "catalogue-service-token", Broker: service}
	outside := map[string]tourCaller{"an anonymous caller": {}, "a credential that names no member": unnamed}
	everyone := map[string]tourCaller{"the member's sign-in": {Cookie: f.cookie}, "the member's token": tourBearer(f.personal)}
	maps.Copy(everyone, outside)
	answers := func() map[string]string {
		held := map[string]string{}
		read := func(callers map[string]tourCaller, path string) {
			for name, as := range callers {
				response := f.call(t, as, http.MethodGet, path, nil)
				held[name+" at "+path] = fmt.Sprintf("%d %s", response.Code, response.Body.String())
			}
		}
		for _, address := range []string{sharedCatalogueEntry, "dispatch://constraint/" + f.source, "dispatch://lens/" + f.fullLens} {
			read(outside, "/api/v1/references?"+url.Values{"from": {address}}.Encode())
			read(outside, "/api/v1/reference-targets?"+url.Values{"ref": {address}}.Encode())
		}
		read(everyone, "/api/v1/schema/blocks")
		read(everyone, "/api/v2/lens-kinds")

		f.under(t, nil, func(tx pgx.Tx) { held["a raw read with no viewer set"] = sharedCatalogueRows(t, tx) })
		f.under(t, &store.Viewer{Session: "catalogue-session", Sees: []string{"CATALOGUE"}}, func(tx pgx.Tx) {
			held["a raw read whose viewer has no person"] = sharedCatalogueRows(t, tx)
		})
		held["the read-only login"] = f.readOnlyLogin(t)
		return held
	}
	with := answers()
	restore := f.withoutException(t)
	without := answers()
	restore()
	for what, want := range without {
		if got := with[what]; got != want {
			t.Errorf("%s answers %.400s, and %.400s on a database without the exception", what, got, want)
		}
	}
}

// sharedCatalogueRows are the graph rows that tx's role and viewer read, with the nodes of the catalogue counted.
func sharedCatalogueRows(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var read string
	if err := tx.QueryRow(t.Context(), `
		select format('%s of the catalogue, nodes %s, tuples %s',
			(select count(*) from graph_nodes n where n.kind in ('lens_kind', 'constraint')),
			(select count(*) || ' ' || coalesce(md5(string_agg(n::text, ',' order by n.kind, n.id)), '') from graph_nodes n),
			(select count(*) || ' ' || coalesce(md5(string_agg(t::text, ',' order by t.seq)), '') from graph_tuples t))`).Scan(&read); err != nil {
		return err.Error()
	}
	return read
}

// The read-only login may set the member's settings itself, so only its role keeps the exception from it.
func (f *sharedCatalogueFixture) readOnlyLogin(t *testing.T) string {
	t.Helper()
	tx, err := f.tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	login := "catalogue_login_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := tx.Exec(t.Context(), strings.ReplaceAll(`
		create role LOGIN nologin nosuperuser nobypassrls;
		grant LOGIN to current_user with set true;
		grant `+store.LimitedReaderRole+` to LOGIN;
		grant usage on schema public to LOGIN;
		grant select on public.graph_nodes, public.graph_tuples to LOGIN`, "LOGIN", login)); err != nil {
		t.Fatalf("make a read-only login: %v", err)
	}
	if err := store.SetViewer(t.Context(), tx, sharedCatalogueViewer); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `set local role `+login); err != nil {
		t.Fatal(err)
	}
	var may bool
	if err := tx.QueryRow(t.Context(), `select bool_or(has_function_privilege(p.oid, 'EXECUTE')) from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname like 'dispatch\_shared\_catalogue%'`).Scan(&may); err != nil {
		t.Fatal(err)
	}
	if may {
		t.Error("the read-only login may run a function of the shared catalogue")
	}
	return sharedCatalogueRows(t, tx)
}
