package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// tableRowSecurity is what the catalog holds of one table's row security: whether it is enabled
// and forced, whether a policy named viewer is on it, and whether that policy is for all commands,
// to public and permissive, as the row-security migrations write every policy.
type tableRowSecurity struct {
	enabled, forced, viewer, forAllToPublic bool
}

// TestEveryTableIsClassedForRowSecurity: every table of schema public in a freshly
// migrated database is in exactly one class of RowSecurityClasses and every name there is a table;
// each table of the classes P to R-repo has row security enabled and not forced (the owner, the
// old build and the read login meet no policy), with its policy named viewer, for all commands and
// to public, so it can be made before dispatch_app exists; each table of class N has row security
// off. An entry whose reason is still UNREVIEWED fails until it is reviewed. The two views,
// graph_edges and graph_edge_links, read their base tables under their caller's row security
// (security_invoker).
func TestEveryTableIsClassedForRowSecurity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	rows, err := store.Pool.Query(ctx, `
		select c.relname::text, c.relrowsecurity, c.relforcerowsecurity,
			exists (select from pg_policy p where p.polrelid = c.oid and p.polname = 'viewer'),
			exists (select from pg_policy p where p.polrelid = c.oid and p.polname = 'viewer'
				and p.polcmd = '*' and p.polroles = '{0}'::oid[] and p.polpermissive)
		from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`)
	if err != nil {
		t.Fatalf("read the tables of schema public: %v", err)
	}
	catalog := map[string]tableRowSecurity{}
	for rows.Next() {
		var name string
		var held tableRowSecurity
		if err := rows.Scan(&name, &held.enabled, &held.forced, &held.viewer, &held.forAllToPublic); err != nil {
			t.Fatalf("read a table of schema public: %v", err)
		}
		catalog[name] = held
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables of schema public: %v", err)
	}
	if len(catalog) == 0 {
		t.Fatal("the migrated database holds no table of schema public, so this test compares nothing")
	}

	var unclassed, missing []string
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if _, ok := RowSecurityClasses[name]; !ok {
			unclassed = append(unclassed, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if _, ok := catalog[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(unclassed) > 0 {
		t.Errorf("schema public holds %d tables that store.RowSecurityClasses does not class; give each its class of plan D4 and its reason: %s",
			len(unclassed), strings.Join(unclassed, ", "))
	}
	if len(missing) > 0 {
		t.Errorf("store.RowSecurityClasses classes %d names that are no table of schema public after the migrations: %s",
			len(missing), strings.Join(missing, ", "))
	}

	known := map[RowSecurityClass]bool{}
	for _, class := range []RowSecurityClass{
		RowSecurityProject, RowSecurityIssue, RowSecurityTwoIssues, RowSecurityIssueOrDocument, RowSecurityDocuments,
		RowSecurityThroughDocument, RowSecurityThroughComment, RowSecurityThroughAsk, RowSecurityMessages,
		RowSecurityThroughMessage, RowSecurityCommentOrMessage, RowSecurityEvents, RowSecurityThroughEvent,
		RowSecurityGraphNodes, RowSecurityGraphTuples, RowSecurityReferences, RowSecurityWorkflow, RowSecurityPriorities,
		RowSecurityGoingRequests, RowSecurityCheckResults, RowSecurityEmbeddings, RowSecurityBroadcasts, RowSecuritySessions,
		RowSecurityListenerAnswer, RowSecurityRepositories, RowSecurityProjectCounters, RowSecuritySearchRecords,
		RowSecurityThroughSearchRecord, RowSecurityFastPath, RowSecurityOwnerOnly, RowSecurityNoPrivilege, RowSecurityNone,
		RowSecurityPriorityProjects,
	} {
		known[class] = true
	}
	var unreviewed, offWithAPolicyClass, forced, noViewerPolicy, notForAllToPublic, onWithoutAPolicyClass, privileged []string
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		classed := RowSecurityClasses[name]
		switch {
		case !known[classed.Class]:
			t.Errorf("store.RowSecurityClasses puts %s in class %q, which is no class of plan D4", name, classed.Class)
			continue
		case strings.TrimSpace(classed.Reason) == "":
			t.Errorf("store.RowSecurityClasses puts %s in class %s with no reason", name, classed.Class)
		case strings.HasPrefix(classed.Reason, "UNREVIEWED"):
			unreviewed = append(unreviewed, fmt.Sprintf("%s (class %s)", name, classed.Class))
		}
		held, ok := catalog[name]
		if !ok {
			continue
		}
		if classed.Class == RowSecurityNone || classed.Class == RowSecurityNoPrivilege {
			if held.enabled {
				onWithoutAPolicyClass = append(onWithoutAPolicyClass, fmt.Sprintf("%s (class %s)", name, classed.Class))
			}
			if classed.Class == RowSecurityNoPrivilege {
				var granted bool
				if err := store.Pool.QueryRow(ctx, `
					select has_table_privilege('dispatch_app', $1, 'SELECT') or has_table_privilege('dispatch_app', $1, 'INSERT')
						or has_table_privilege('dispatch_app', $1, 'UPDATE') or has_table_privilege('dispatch_app', $1, 'DELETE')`,
					"public."+name).Scan(&granted); err != nil {
					t.Fatalf("read dispatch_app's privileges on %s: %v", name, err)
				}
				if granted {
					privileged = append(privileged, name)
				}
			}
			continue
		}
		label := fmt.Sprintf("%s (class %s)", name, classed.Class)
		if !held.enabled {
			offWithAPolicyClass = append(offWithAPolicyClass, label)
		}
		if held.forced {
			forced = append(forced, label)
		}
		if !held.viewer {
			noViewerPolicy = append(noViewerPolicy, label)
		} else if !held.forAllToPublic {
			notForAllToPublic = append(notForAllToPublic, label)
		}
	}
	for _, problem := range []struct {
		names []string
		says  string
	}{
		{unreviewed, "store.RowSecurityClasses holds tables plan D4 does not class, each put in the class whose definition fits it best and still to be reviewed (a comment on the plan's block a names the table and the reason)"},
		{offWithAPolicyClass, "tables of the classes P to R-repo have no row security enabled (relrowsecurity false)"},
		{forced, "tables of the classes P to R-repo force row security (relforcerowsecurity true), so the owner, the old build and the read login meet the policy"},
		{noViewerPolicy, "tables of the classes P to R-repo hold no policy named viewer"},
		{notForAllToPublic, "tables hold a viewer policy that is not a permissive policy for all commands to public"},
		{onWithoutAPolicyClass, "tables of class N or X have row security enabled, where plan D4 keeps it off"},
		{privileged, "tables of class X give dispatch_app a privilege (select, insert, update or delete), where the role migration revokes every one"},
	} {
		if len(problem.names) > 0 {
			t.Errorf("%d %s: %s", len(problem.names), problem.says, strings.Join(problem.names, ", "))
		}
	}
	t.Run("priority_members_has_only_its_two_policies", func(t *testing.T) {
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `create temporary table priority_policy_expected (rule_projects text[]);
			create policy viewer on priority_policy_expected for all to public
				using ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()))
				with check ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()));
			create policy viewer_project on priority_policy_expected for select to public
				using ((select dispatch_viewer_open()) and cardinality(rule_projects) > 0
					and (select dispatch_viewer_project_keys()) @> rule_projects)`); err != nil {
			t.Fatal(err)
		}
		var equal bool
		if err := tx.QueryRow(ctx, `with policies as (
			select polrelid, polname, polcmd, polpermissive, polroles,
				pg_get_expr(polqual, polrelid) as qual, pg_get_expr(polwithcheck, polrelid) as checked
			from pg_policy where polrelid in ('public.priority_members'::regclass, 'pg_temp.priority_policy_expected'::regclass)
		)
		select not exists (
			(select polname, polcmd, polpermissive, polroles, qual, checked from policies where polrelid = 'public.priority_members'::regclass
			 except select polname, polcmd, polpermissive, polroles, qual, checked from policies where polrelid = 'pg_temp.priority_policy_expected'::regclass)
			union all
			(select polname, polcmd, polpermissive, polroles, qual, checked from policies where polrelid = 'pg_temp.priority_policy_expected'::regclass
			 except select polname, polcmd, polpermissive, polroles, qual, checked from policies where polrelid = 'public.priority_members'::regclass)
		)`).Scan(&equal); err != nil {
			t.Fatal(err)
		}
		if !equal {
			t.Error("priority_members policies differ from fast-path ALL plus open, nonempty, contained-project SELECT")
		}
	})
	t.Run("copied_project_policy_set", func(t *testing.T) {
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `create temporary table link_policy_expected (x int);
			create policy viewer_project on link_policy_expected for all to public
				using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is not null)
				with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is not null)`); err != nil {
			t.Fatal(err)
		}
		var linkOnlyQual string
		if err := tx.QueryRow(ctx, `select pg_get_expr(polqual, polrelid)
			from pg_policy
			where polrelid = 'pg_temp.link_policy_expected'::regclass and polname = 'viewer_project'`).Scan(&linkOnlyQual); err != nil {
			t.Fatal(err)
		}
		linkTables := map[string]bool{
			"issue_links":                    true,
			"graph_tuples":                   true,
			"refs":                           true,
			"priority_tuples":                true,
			"pull_request_attribution_moves": true,
		}
		copied := map[string]bool{"embeddings": true, "going_requests": true}
		fillRows, err := store.Pool.Query(ctx, `select table_name from public.rule_project_fill`)
		if err != nil {
			t.Fatalf("read rule_project_fill tables: %v", err)
		}
		for fillRows.Next() {
			var name string
			if err := fillRows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			copied[name] = true
		}
		fillRows.Close()
		if err := fillRows.Err(); err != nil {
			t.Fatal(err)
		}
		type policySpec struct {
			name, cmd, qual, check string
			permissive, toPublic   bool
		}
		byTable := map[string]map[string]policySpec{}
		polRows, err := store.Pool.Query(ctx, `
			select c.relname::text, p.polname::text, p.polcmd::text, p.polpermissive,
				p.polroles = array[0::oid], coalesce(pg_get_expr(p.polqual, p.polrelid), ''),
				coalesce(pg_get_expr(p.polwithcheck, p.polrelid), '')
			from pg_policy p
			join pg_class c on c.oid = p.polrelid
			where c.relnamespace = 'public'::regnamespace`)
		if err != nil {
			t.Fatalf("read pg_policy: %v", err)
		}
		for polRows.Next() {
			var table string
			var spec policySpec
			if err := polRows.Scan(&table, &spec.name, &spec.cmd, &spec.permissive, &spec.toPublic, &spec.qual, &spec.check); err != nil {
				t.Fatal(err)
			}
			if byTable[table] == nil {
				byTable[table] = map[string]policySpec{}
			}
			byTable[table][spec.name] = spec
		}
		polRows.Close()
		if err := polRows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, table := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
			classed := RowSecurityClasses[table]
			if classed.Class == RowSecurityNone || classed.Class == RowSecurityNoPrivilege {
				if len(byTable[table]) != 0 {
					t.Errorf("%s (class %s) holds policies %v, want none", table, classed.Class, slices.Sorted(maps.Keys(byTable[table])))
				}
				continue
			}
			policies := byTable[table]
			names := slices.Sorted(maps.Keys(policies))
			switch {
			case copied[table]:
				want := []string{"viewer", "viewer_project", "viewer_project_gate"}
				if !slices.Equal(names, want) {
					t.Errorf("%s holds policies %v, want %v", table, names, want)
					continue
				}
				gate := policies["viewer_project_gate"]
				if gate.permissive || gate.cmd != "*" || !gate.toPublic || gate.qual != gate.check {
					t.Errorf("%s viewer_project_gate: permissive=%t cmd=%q toPublic=%t equal=%t", table, gate.permissive, gate.cmd, gate.toPublic, gate.qual == gate.check)
				}
				held := policies["viewer_project"]
				if !held.permissive || held.cmd != "*" || !held.toPublic || held.qual != held.check {
					t.Errorf("%s viewer_project: permissive=%t cmd=%q toPublic=%t equal=%t", table, held.permissive, held.cmd, held.toPublic, held.qual == held.check)
				}
				isLinkOnly := held.qual == linkOnlyQual
				if linkTables[table] && !isLinkOnly {
					t.Errorf("link table %s viewer_project is %s, want %s", table, held.qual, linkOnlyQual)
				}
				if !linkTables[table] && isLinkOnly {
					t.Errorf("non-link table %s viewer_project has link-only qual %s", table, held.qual)
				}
			case table == "projects":
				want := []string{"own_project", "viewer"}
				if !slices.Equal(names, want) {
					t.Errorf("projects holds policies %v, want %v", names, want)
				}
			case table == "priority_members":
				want := []string{"viewer", "viewer_project"}
				if !slices.Equal(names, want) {
					t.Errorf("priority_members holds policies %v, want %v", names, want)
				}
			default:
				if !slices.Equal(names, []string{"viewer"}) {
					t.Errorf("%s (class %s) holds policies %v, want viewer alone", table, classed.Class, names)
				}
			}
		}
	})

	// Each view reads its base tables under its caller's row security: graph_edges and
	// graph_edge_links, the arms of graph_edges whose edge kind is a column, which the keyed edge
	// reads take in its place.
	for _, view := range []string{"graph_edges", "graph_edge_links"} {
		t.Run(view+"_is_security_invoker", func(t *testing.T) {
			var kind string
			var invoker bool
			if err := store.Pool.QueryRow(ctx, `
				select c.relkind::text, coalesce((select o.option_value::boolean from pg_options_to_table(c.reloptions) o
					where o.option_name = 'security_invoker'), false)
				from pg_class c where c.oid = ('public.' || $1)::regclass`, view).Scan(&kind, &invoker); err != nil {
				t.Fatalf("read %s: %v", view, err)
			}
			if kind != "v" {
				t.Fatalf("%s is a relation of relkind %q, want the view (v)", view, kind)
			}
			if !invoker {
				t.Errorf("%s does not set security_invoker: its arms read their base tables as the view's owner, past the caller's row security (plan D4, departure 17: each view is made or stated with security_invoker = on)", view)
			}
		})
	}
}

// reviewedUnownedSequences ties a standalone ordering sequence to the table whose work it
// numbers. Its privileges follow that table's class, without inventing catalog ownership.
var reviewedUnownedSequences = map[string]struct{ table, reason string }{
	"merge_window_queue_requests":        {"pull_request_window_facts", "its next value is the table's queue_request ordering token, so an older queue read cannot clear a newer move"},
	"pull_request_link_read_generations": {"pull_request_link_reads", "its next value is the table's generation, so an old head read cannot end newer owed work"},
	"merge_window_judgements":            {"merge_bot_judgements", "the evaluator allocates a judgement on its lease connection; the bot's system-only marker accepts it, and the request role holds no sequence privilege"},
}

// TestTheRequestRoleHoldsExactlyTheGrantsOfEachClass compares the fully migrated catalog with
// the table classes and reviewed function inventories, including default grants on a later
// table and its sequence. Requests must hold every privilege their class needs and no privilege
// that bypasses its boundary; PUBLIC must not gain an owner-run call the review forbids.
func TestTheRequestRoleHoldsExactlyTheGrantsOfEachClass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	// The migrating login creates later objects under the role migration's default privileges.
	// Give this table a local class so those defaults meet the same comparison as migrated ones.
	if _, err := store.Pool.Exec(ctx, `create table public.rls_later_table (id bigserial primary key, note text)`); err != nil {
		t.Fatalf("make a table after the migrations: %v", err)
	}
	classes := maps.Clone(RowSecurityClasses)
	classes["rls_later_table"] = RowSecurityTable{RowSecurityNone, reasonMachinery}
	rows, err := store.Pool.Query(ctx, `
		select c.relname::text, c.relkind::text,
			coalesce(own.relnamespace::regnamespace::text, ''), coalesce(own.relname::text, ''),
			array(select privilege
				from unnest(case when c.relkind = 'S' then array['USAGE', 'SELECT', 'UPDATE']
					else array['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'REFERENCES', 'TRIGGER'] end)
					with ordinality as privileges(privilege, position)
				where case when c.relkind = 'S' then has_sequence_privilege($1, c.oid, privilege)
					else has_table_privilege($1, c.oid, privilege) end
				order by position)
		from pg_class c
		left join pg_depend d on c.relkind = 'S' and d.classid = 'pg_class'::regclass
			and d.objid = c.oid and d.objsubid = 0 and d.refclassid = 'pg_class'::regclass
			and d.refobjsubid > 0 and d.deptype in ('a', 'i')
		left join pg_class own on own.oid = d.refobjid and own.relkind in ('r', 'p')
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'S')
		order by c.relname`, requestRole)
	if err != nil {
		t.Fatalf("read %s's table and sequence privileges: %v", requestRole, err)
	}
	var differences []string
	tableGrants := []string{"SELECT", "INSERT", "UPDATE", "DELETE"}
	sequenceGrants := []string{"USAGE", "SELECT", "UPDATE"}
	tables := 0
	for rows.Next() {
		var name, kind, ownerSchema, ownerTable string
		var held []string
		if err := rows.Scan(&name, &kind, &ownerSchema, &ownerTable, &held); err != nil {
			t.Fatalf("read a table or sequence's privileges: %v", err)
		}
		label, className := "table public."+name, name
		want := tableGrants
		if kind == "S" {
			label = "sequence public." + name
			switch {
			case ownerSchema == "public" && ownerTable != "":
				label += " (owned by public." + ownerTable + ")"
				className = ownerTable
			case ownerTable == "":
				reviewed, ok := reviewedUnownedSequences[name]
				if !ok || strings.TrimSpace(reviewed.reason) == "" {
					differences = append(differences, fmt.Sprintf("%s: %s holds %v; want an owning table or an explicit reviewed using table and reason in reviewedUnownedSequences", label, requestRole, held))
					continue
				}
				label += " (used by public." + reviewed.table + ")"
				className = reviewed.table
			default:
				differences = append(differences, fmt.Sprintf("%s: %s holds %v; owning table %s.%s has no class in RowSecurityClasses", label, requestRole, held, ownerSchema, ownerTable))
				continue
			}
			want = sequenceGrants
		} else if name != "rls_later_table" {
			tables++
		}
		classed, ok := classes[className]
		if !ok {
			differences = append(differences, fmt.Sprintf("%s: %s holds %v; want a class in RowSecurityClasses for %s", label, requestRole, held, className))
			continue
		}
		if classed.Class == RowSecurityNoPrivilege {
			want = nil
		}
		if !slices.Equal(held, want) {
			differences = append(differences, fmt.Sprintf("%s: %s holds %v; class %s gives %v", label, requestRole, held, classed.Class, want))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's table and sequence privileges: %v", requestRole, err)
	}
	if tables == 0 {
		t.Fatal("the migrated database holds no table of schema public, so this test compares no table")
	}

	rows, err = store.Pool.Query(ctx, `
		select p.proname::text, p.oid::regprocedure::text,
			p.prorettype = 'trigger'::regtype, p.prosecdef, p.provolatile = 'v',
			has_function_privilege($1, p.oid, 'EXECUTE'),
			has_function_privilege('public', p.oid, 'EXECUTE')
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
			and not exists (select from pg_depend d
				where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		order by 2`, requestRole)
	if err != nil {
		t.Fatalf("read function EXECUTE privileges: %v", err)
	}
	functions := 0
	publicCalls := map[string]bool{}
	for rows.Next() {
		var name, signature string
		var trigger, owner, volatile, requestExecute, publicExecute bool
		if err := rows.Scan(&name, &signature, &trigger, &owner, &volatile, &requestExecute, &publicExecute); err != nil {
			t.Fatalf("read a function's EXECUTE privileges: %v", err)
		}
		functions++
		reviewed, ok := reviewedFunctionSecurity[name]
		if !ok {
			differences = append(differences, fmt.Sprintf("function %s: %s holds EXECUTE=%t, PUBLIC holds EXECUTE=%t; want an entry in reviewedFunctionSecurity", signature, requestRole, requestExecute, publicExecute))
			continue
		}
		_, publicCall := reviewedPublicCalls[name]
		if publicCall {
			publicCalls[name] = true
			if !owner || trigger || volatile {
				differences = append(differences, fmt.Sprintf("function %s: owner-run=%t, trigger=%t, volatile=%t; reviewedPublicCalls requires a non-trigger owner-run read-only function", signature, owner, trigger, volatile))
			}
		}
		wantPublic := !reviewed.ownerOnly && (!reviewed.definer || trigger || publicCall)
		wantRequest := !reviewed.ownerOnly && (wantPublic || reviewed.requestCall)
		if requestExecute != wantRequest {
			differences = append(differences, fmt.Sprintf("function %s: %s holds EXECUTE=%t; reviewedFunctionSecurity and reviewedPublicCalls give EXECUTE=%t", signature, requestRole, requestExecute, wantRequest))
		}
		if publicExecute != wantPublic {
			differences = append(differences, fmt.Sprintf("function %s: PUBLIC holds EXECUTE=%t; reviewedFunctionSecurity and reviewedPublicCalls give EXECUTE=%t", signature, publicExecute, wantPublic))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read function EXECUTE privileges: %v", err)
	}
	if functions == 0 {
		t.Fatal("the migrated database holds no application function of schema public, so this test compares no function")
	}
	for _, name := range slices.Sorted(maps.Keys(reviewedPublicCalls)) {
		if !publicCalls[name] {
			differences = append(differences, fmt.Sprintf("function %s: absent from the migrated function catalog; reviewedPublicCalls requires its public read-only call", name))
		}
	}
	if len(differences) > 0 {
		t.Errorf("the migrated catalog's grants differ from their classes or inventories:\n  %s", strings.Join(differences, "\n  "))
	}
}

// functionSecurity is how a function of schema public runs under the request role: as its owner
// (security definer, with the reason it must see what the caller cannot), or as its invoker.
// requestCall admits an owner-run call withheld from PUBLIC; ownerOnly withholds both grants.
type functionSecurity struct {
	definer     bool
	reason      string
	requestCall bool
	ownerOnly   bool
}

// invoker is a function that runs as its caller: its reads and writes meet the caller's row
// security, and a trigger's writes stay within the row the request wrote.
var invoker = functionSecurity{}

// definer is a function that runs as its owner, for reason, with search_path pinned.
func definer(reason string) functionSecurity { return functionSecurity{definer: true, reason: reason} }

// requestDefiner reviews an owner-run call that dispatch_app needs even though PUBLIC may not
// call it: an invoker trigger's helper, or a direct request lookup.
func requestDefiner(reason string) functionSecurity {
	return functionSecurity{definer: true, reason: reason, requestCall: true}
}

// reviewedOwnerRunSettings pins owner-run functions to the catalog and application schema,
// so a request's search_path cannot substitute a table or function of another schema.
var reviewedOwnerRunSettings = []string{"search_path=pg_catalog, public"}

// reviewedFunctionSecurity is each function of schema public, by name, and how it runs under the
// request role, as a person reviewed it: definer with the reason it must read or write
// what the caller cannot, or invoker. A function a migration adds fails
// TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole until it is reviewed here.
var reviewedFunctionSecurity = map[string]functionSecurity{
	"dispatch_bm25_sql":          {ownerOnly: true, reason: "the typed SQL renderer is called only by the owner-run BM25 readers and owner plan tests; neither dispatch_app nor PUBLIC may call it"},
	"dispatch_bm25_candidates":   definer("the present search's BM25 body/title/newest discovery and cached-text/name rescoring read owner-only search_items; the typed owner-only renderer applies the existing item-policy functions and graph author reservation before every depth/few-name limit, and returns only list, kind, id, rank and written_at, the cached timestamp main uses for document metadata and tie order; request statements re-read original items by primary key"),
	"dispatch_bm25_matches":      definer("the present search's capped total reads owner-only search_items through search_items_search, and reads none while that index is missing; the same typed renderer applies existing item-policy functions, live-owner filters and graph author reservation before the count limit, and returns only matching kind/id keys, never text, name or written_at"),
	"dispatch_bm25_item_matches": definer("the present search's meaning-condition and unmatched-fused probes, and its count of the fused hits while search_items_search is missing, read owner-only search_items by its kind/id primary key, apply the existing item-policy function and return keys alone, never text, name or written_at; their caller already reads those items under row security"),
	// A send's claim needs deployment facts, not the sender's or recipient's filtered rows.
	"dispatch_delivery_frame_limits": definer("each API delivery try reads whether any project is private and any project or limited member can require a frame mask, beside its existing claim statement; the sender's viewer may see neither, so both probes run as the owner, write nothing and return an explicit read failure for the sender's existing retry"),

	// Main's moved-address walk and decisions-document read run under their caller's policies.
	"moved_to_reach":      invoker,
	"block_moved_to":      invoker,
	"decisions_documents": invoker,
	// Argument-only parsing; a same-document approval walk under the invoker's row security;
	// and assignment to NEW alone. None needs owner privileges.
	"artifact_review_named_version":    invoker,
	"artifact_review_carried_version":  invoker,
	"artifact_reviews_carries_version": invoker,
	// main's fill of a copied approval's carries_version (20261210180602), each run as its
	// invoker. asks_approved_review_identity_readable is SQL over its argument alone and reads no
	// table. The trigger function reads artifact_reviews only for an approval request whose
	// approval.approved is an object without the key carries_version: every write of this build
	// names it, null included (model.AskApprovalApproved through docs.EncodeApproval: the insert
	// of api's openApprovalAsk and the updates of api's handBackApprovalAsk and docs'
	// rewriteApprovalAsk), so only an older release's write and the migration's own backfill
	// reach that read, both as the owner, which bypasses row security. Were a request's write to
	// reach it, the reviews it reads are those of approval.artifact_id, the document the request
	// was opened on, which belongs to the ask's own issue, or is the ask's own document: their
	// policy (dispatch_artifact_visible, through dispatch_artifact_row_visible) is then the rule
	// of the ask's own policy (dispatch_issue_or_document_visible), which that write passes, so it
	// sees every review the copy can name.
	"asks_approved_review_identity_readable":  invoker,
	"asks_normalize_approved_carries_version": invoker,
	// The keyed-answer trigger rewrites NEW alone, with no table read or cross-scope write.
	"request_keys_wire_answer": invoker,
	// The relay reads only the deleted sources; insert triggers owe their transition rows.
	// Their queues are class N and none needs owner privileges.
	"refs_decisions_forms_relay":                           invoker,
	"refs_decisions_forms_owe_inserted_block_refs":         invoker,
	"refs_decisions_forms_owe_inserted_comment_block_refs": invoker,
	"refs_decisions_forms_owe_inserted_message_block_refs": invoker,
	"refs_decisions_forms_owe_inserted_ask_block_refs":     invoker,
	// main's relays of refs_forms_owed into refs_store_forms_owed (20261206140100) and
	// refs_result_forms_owed (20261211023100) read only the deleted sources and write those class N
	// queues, as the decisions relay does.
	"refs_store_forms_relay":                 invoker,
	"refs_result_forms_relay":                invoker,
	"dispatch_pull_request_heads_in_repo":    definer("ReadWindow's open heads by lower(repo), through the expression index: returns only primary keys passing the head's policy, for the request-role read to probe"),
	"dispatch_merge_bot_queue_head_reads":    definer("queue-entry history reads JSON containment through its GIN index as owner, applies the existing repository policy, and returns only primary keys re-read under row security"),
	"dispatch_merge_bot_queue_unnamed_reads": definer("queue-entry uncertainty reads the partial unnamed-history index as owner, applies the existing repository policy, and returns only primary keys re-read under row security"),
	"dispatch_document_version_event":        definer("decisionread's event of a visible document version, found through the JSON expression index as owner; checks the document policy and returns an event id alone"),
	"dispatch_post_created_event":            definer("keyed post recovery's audience: reads only the named post's creation events through the JSON expression indexes, applies the existing event rule to each candidate, and returns one id alone, which the request re-reads by primary key under row security"),
	"dispatch_decision_actor_relations":      definer("only the newest standing decided_by/authored_by actor kind/id of a source passing its project/party policy and canonical author reservation under the authenticated request viewer; reads no target-node detail"),
	"dispatch_graph_author":                  invoker,
	// Main's mirror of issue_role_holders by session (20261203183106) writes the session set's row
	// of the row its invoker wrote, under issue_role_session_holders' policy, which is that row's
	// rule (20261206113005).
	"role_holders_mirror": invoker,
	// The owner lookups of main's reads through deploys_repository_deployed, events_issue_parent
	// and events_issue_blocked_by (20261206113007, 20261206113010).
	"dispatch_repository_first_deploy": definer("delivery's pullRequestShipColumns: the first deploy of the repository of a deploy its caller read under row security, through deploys_repository_deployed by lower(repo), which the request role cannot read by; every deploy of that repository passes the read deploy's rule, and it writes nothing and answers one time"),
	"dispatch_issues_naming_parent":    definer("an issue's children at a cut (asof.IssuesNamingParent): reads events_issue_parent by ->> and the cut, which the request role cannot read by, applies events' own policy to each event, and answers issue keys alone, which the statement reads under row security"),
	"dispatch_issues_naming_blocker":   definer("the issues an issue blocks at a cut (asof.IssuesNamingBlocker): reads events_issue_blocked_by by -> containment and the cut, which the request role cannot read by, applies events' own policy to each event, and answers issue keys alone, which the statement reads under row security"),
	// The owner-run functions: each is called by a policy, or is a trigger function that
	// reads or writes rows of another scope.
	"session_clause_visible":                definer("SessionClause, which policies call, asks it: it reads a session's pairs, its listener record and the private projects, which the caller reads under row security, and no policy may recurse"),
	"session_content_visible":               definer("SessionContentClause and PartyClause, which policies call, ask it: it reads a session's pairs, ties, reached projects and listener record, which the caller reads under row security"),
	"dispatch_sees_project":                 definer("every policy but projects' asks it: it probes projects by its primary key as the owner, so no policy reads projects under row security and none recurses (D4)"),
	"dispatch_going_request_visible":        definer("going_requests' policy asks it: every non-empty project key passes the project rule, whether or not a project holds it; only a question about every project ('') passes by its own author, the viewer's caller (dispatch_viewer_credential) compared as model.Actor.SameCredential compares it; dispatch_sees_project reads projects as the owner, so no policy reads projects under row security"),
	"dispatch_repo_visible":                 definer("the repository rule of class R-repo and the GitHub proxy: it reads which issues of every project resolve to a repository, and answers only whether the viewer may read it (D11)"),
	"record_project_made_private":           definer("the trigger of a switch to private: it writes session_reached_projects for every session whose listener list names the project, rows of sessions the writer does not see"),
	"sync_route_roster_session_projects":    definer("route_roster's trigger: it rewrites the projection of every session's listed projects and records reached projects, rows of sessions the writer does not see"),
	"projects_session_projects_swept":       definer("projects' trigger (projects_session_projects_swept): it sweeps the session_projects pairs of every session for the project, rows of sessions the writer does not see"),
	"user_threads_record":                   requestDefiner("the user_threads bump (0095_user_threads.up.sql:73-77): a reply moves replied_at on every other participant's row of the thread, rows of other logins"),
	"events_session_title":                  definer("events' constraint trigger, deferred to the commit (20261117100015, replaced by 20261202060310, 20261203094538, 20261203200909, 20261206010101 and 20261206095646): it upserts the session_titles row of the session the event's actor names, with the title that actor's origin carries, a row no viewer but the session's own passes while a project is private (dispatch_session_visible), so a write of a session that a shared-token request names in its body could not commit; it writes that one row, the session's own record of its own write, reads no other and returns nothing, and session_titles' policy judges every read as before; first it takes priority_members_lock_shared, as the issue-field triggers take it, so it holds no session's title row while it waits for that lock (store.sessionTitleFunctionBody); then it asks store.ClaimedSessionHiddenSQL of the event's actor, reading the fill's marker (session_projects_filled), that session's session_projects pairs and its listener record (route_roster_session_projects), which the caller need not see, and writes nothing for a claimed session that the session rule hides from the request's viewer by a tie to a project that viewer does not see, or while that tie cannot be known, whose title is a row the request may not move (TestTheSessionTitleTriggerIsTheBodyGoRenders)"),
	"dispatch_node_visible":                 definer("graph_nodes' policy, and graph_tuples' through dispatch_tuple_end_visible: a node's rule by its kind reads its item's node, a recorded result's own issue and check issue from check_results by uuid, a role's held_by tuples and a session's pairs, so no policy reads graph_tuples, graph_nodes or check_results under row security and none recurses"),
	"dispatch_tuple_end_visible":            definer("graph_tuples' policy: it reads the node an end of the tuple names as the owner, then judges it by dispatch_node_visible"),
	"dispatch_broadcast_visible":            definer("broadcasts' policy: access.BroadcastClause reads the broadcast and every copy of it, and a copy to a session the viewer may not read must refuse the broadcast, not be skipped under row security; a policy of broadcasts may not read broadcasts again"),
	"dispatch_workflow_node_visible":        definer("workflow_nodes' policy: it reads the node's part_of tuple, whose policy reads workflow_nodes, so the node's issue is resolved as the owner"),
	"dispatch_message_visible":              definer("messages' policy for a message on no issue: it reads the message's node and its thread root, rows the caller reads under row security, to find its conversation's parties"),
	"dispatch_going_request_id_visible":     definer("going_events' and going_request_posts' policies: reads going_requests by id as the owner and delegates to dispatch_going_request_visible, keeping child policies from recursively expanding parent policies"),
	"dispatch_session_visible":              definer("the one rule of a session, access.SessionClause over dispatch_viewer(): the policies of every row of a session ask it, and so does every function that judges a session a rule names (a party, a role's holder, a broadcast's copy, a graph node of a session or a page of one)"),
	"dispatch_session_content_visible":      definer("the one rule of a session's content, access.SessionContentClause over dispatch_viewer(): a session party of a conversation (dispatch_party_visible) and an event addressed to a session (dispatch_event_row_visible) ask it"),
	"dispatch_party_visible":                definer("the one rule of a conversation's parties, access.PartyClause over dispatch_viewer(), which asks the two session rules for each session party: artifacts, messages and graph nodes ask it"),
	"dispatch_role_visible":                 definer("the one rule of a role, access.RoleClause over dispatch_viewer(): reads a role's held_by tuples as the owner, and asks dispatch_session_visible of each holder; a graph node of a role and a page of a role ask it"),
	"dispatch_uuid_of":                      invoker,
	"dispatch_issue_visible":                definer("a row that belongs to an issue: reads the issue by key as the owner and asks dispatch_sees_project of its project, the rule issues' own policy asks too, so no policy reads issues under row security to reach it"),
	"dispatch_artifact_row_visible":         definer("the one rule of a document's row, artifacts' policy: an issue's document by dispatch_issue_visible, a project's by dispatch_sees_project, a file of an agent's conversation by dispatch_party_visible"),
	"dispatch_artifact_visible":             definer("a row that belongs to a document: reads the document by id as the owner and asks dispatch_artifact_row_visible, the rule artifacts' own policy asks"),
	"dispatch_issue_or_document_visible":    definer("the one rule of a row that belongs to an issue, else to a document, which asks', comments' and comment watermarks' policies ask, and dispatch_comment_visible and dispatch_ask_visible ask for the rows that belong to them"),
	"dispatch_issue_or_repo_visible":        definer("the one rule of a pull request, which pull_request_heads' and delivery_pull_requests' policies and the owner lookups of pull_request_heads ask: one with an issue by dispatch_issue_visible, one with none by dispatch_repo_visible, each of which reads as the owner"),
	"dispatch_pull_request_visible":         definer("the rule of a pull request for a row that holds no issue column, which pull_request_texts' and pull_request_reads_owed's policies ask: it reads the pull request's stored head row by its primary key as the owner and answers that row's own rule (dispatch_issue_or_repo_visible), or the repository rule where no head row is stored, so no policy reads pull_request_heads under row security"),
	"dispatch_comment_visible":              definer("a row that belongs to a comment: reads the comment by id as the owner and asks dispatch_issue_or_document_visible, the rule comments' own policy asks"),
	"dispatch_ask_visible":                  definer("a row that belongs to an ask: reads the ask by id as the owner and asks dispatch_issue_or_document_visible, the rule asks' own policy asks"),
	"dispatch_message_row_visible":          definer("the one rule of a message, messages' policy: a message on an issue by dispatch_issue_visible, one on no issue by dispatch_message_visible and dispatch_message_source_visible"),
	"dispatch_message_id_visible":           definer("a row that belongs to a message: reads the message by id as the owner and asks dispatch_message_row_visible, the rule messages' own policy asks"),
	"dispatch_message_source_visible":       definer("a message on no issue that carries a project's text: reads the message's source_project by its primary key as the owner, so no policy reads messages under row security to reach it, and asks dispatch_sees_project of it; messages' rule, a message node's and a message event's ask it beside the conversation's"),
	"dispatch_event_row_visible":            definer("the one rule of an event, events' policy: by its project, its issue (dispatch_issue_visible), its document (dispatch_artifact_visible), open for a priority's or a group's write, an ownerless references.published by dispatch_artifact_visible of its payload's artifact_id through dispatch_uuid_of, else by dispatch_session_content_visible of the session it is addressed to, and a message's event by dispatch_message_source_visible of the message it names as well"),
	"dispatch_event_visible":                definer("a row that belongs to an event: reads the event by id as the owner and asks dispatch_event_row_visible, the rule events' own policy asks"),
	"dispatch_check_result_visible":         definer("check_result_retractions' policy: reads the check result by id as the owner and asks dispatch_issue_visible of its issue, the rule check_results' own policy asks"),
	"dispatch_priority_tuple_visible":       definer("priority_tuples' policy: applies the priority-tuple rule over both ends as the owner without inlining issues' policy into issue and priority listings"),
	"dispatch_workflow_tuple_visible":       definer("workflow_tuples' policy: probes workflow_nodes by primary key as the owner and delegates to dispatch_workflow_node_visible"),
	"dispatch_ref_visible":                  definer("refs' policy: checks from and to ends by kind as the owner in plpgsql, keeping refs statements from recursively expanding every referenced table's policy"),
	"dispatch_embedding_visible":            definer("embeddings' policy: checks project_key or embedded item by kind as the owner in plpgsql, keeping embedding writes and triggers from recursively expanding every item table's policy"),
	"dispatch_embedding_window_visible":     definer("embedding_window_states' policy: checks owner_key by kind as the owner in plpgsql without recursively expanding parent policies"),
	"dispatch_search_record_made_by_viewer": invoker,
	"dispatch_search_record_visible":        definer("search_records' policy: a key a record's filters name is held to the projects the viewer sees, and a record whose search named more projects than it kept to every project of the deployment, which it reads as the owner, so a private project the viewer does not see is not read as a key no project holds"),
	"dispatch_search_record_id_visible":     definer("search_opened_hits' policy: reads the search record by id as the owner and asks dispatch_search_record_visible, the rule search_records' own policy asks, keeping the child policy from expanding the parent's"),

	// The strict maker match of a search record that names no project (20261202081226): the
	// viewer's session or person, never a caller that names no viewer; it reads the viewer's
	// settings alone.
	"dispatch_search_record_maker_is_viewer": invoker,

	// The candidate functions (form F3, 20261129015910): each reads a GIN index that row
	// security takes from the request role, a condition that is not leakproof, so it runs as its
	// owner, applies its table's policy itself through the rule function that policy calls, and
	// answers keys alone, which the statement reads under row security.
	"dispatch_issue_matches":          definer("the keyword arms' issue candidates: issues.search @@ is ts_match_vq, not leakproof, so only the owner reads issues_search; it answers the keys of the matches of issues the viewer sees (dispatch_sees_project, issues' policy), which the statement reads by key under row security"),
	"dispatch_comment_matches":        definer("the keyword arms' comment candidates: comments_search serves only the owner; it answers the ids of the matches comments' policy passes (dispatch_issue_or_document_visible), which the statement reads by key under row security"),
	"dispatch_ask_matches":            definer("the keyword arms' ask candidates: asks_search serves only the owner; it answers the ids of the matches asks' policy passes (dispatch_issue_or_document_visible), which the statement reads by key under row security"),
	"dispatch_issue_message_matches":  definer("the keyword arms' message candidates: messages_search serves only the owner; it answers the ids of the matching messages on an issue that messages' policy passes (dispatch_message_row_visible), which the statement reads by key under row security"),
	"dispatch_document_matches":       definer("the keyword arms' document candidates: document_search_vector serves only the owner; it answers the documents whose latest version matches and that artifacts' policy passes (dispatch_artifact_row_visible), which the statement reads by key under row security"),
	"dispatch_text_version_matches":   definer("the keyword search at a past time: search_text_versions_search serves only the owner; it answers the keys of the matching versions begun by the cut of projects the viewer sees (search_text_versions' policy), which the statement reads by primary key under row security"),
	"dispatch_open_approval_asks":     definer("the open approval requests naming a document: jsonb_exists_any (?|) is not leakproof, so only the owner reads asks_open_approval_documents; it answers the ids of the requests asks' policy passes (dispatch_issue_or_document_visible), which the statement reads by key under row security"),
	"dispatch_person_words_to":        definer("a session's answers: arraycontains (@>) and the predicate's ->> are not leakproof, so only the owner reads events_person_words_destinations; it answers the ids of the events events' policy passes (dispatch_event_row_visible), which the statement reads by key under row security"),
	"dispatch_person_words_to_at_cut": definer("a session's answers at a past time: dispatch_person_words_to's read bounded by the cut too, which the events shadow cannot give a function that reads public.events; it answers the ids of the events events' policy passes (dispatch_event_row_visible), which the statement reads by key under row security"),
	// The candidate reads of the failed receipts that main's command outcomes list (form F3,
	// 20261207104620), through main's events_session_failed_message_deliveries (20261203222218).
	"dispatch_session_failed_deliveries":        definer("a session's answers with command outcomes (sessionanswers' failedReceiptEvents): the actor's ->> and the predicate's ->> are not leakproof, so only the owner reads events_session_failed_message_deliveries by the session and the window's start; it answers the ids of the failed deliveries the session reported that events' policy passes (dispatch_event_row_visible), which the statement reads by key under row security"),
	"dispatch_session_failed_deliveries_at_cut": definer("a session's answers with command outcomes at a past time: dispatch_session_failed_deliveries' read bounded by the cut too, which the events shadow cannot give a function that reads public.events; it answers the ids of the events events' policy passes (dispatch_event_row_visible), which the statement reads by key under row security"),

	// The owner lookups by visible keys (form F2, 20261129015910, 20261129152640,
	// 20261129165558 and 20261129170856): each is given only keys of rows the caller read under row
	// security, applies no rule, and answers keys alone, which the statement reads under row
	// security.
	"dispatch_ask_answered_events":        definer("a session's answers count an ask's answers: the payload id's ->> is not leakproof, so only the owner reads events_ask_payload_id; it is given the ids of the asks the events the caller read under row security name, and answers the ids of those asks' ask.answered events, which the statement reads by key under row security"),
	"dispatch_ask_edit_events":            definer("an ask node's last editor (refs.loadAskNodes): the payload id's ->> is not leakproof, so only the owner reads events_ask_payload_id; it is given the id of an ask the caller read under row security, and answers the ids of that ask's ask.edited events, which the statement reads by key under row security"),
	"dispatch_block_refs_by_source":       definer("heldByABlock's probe of block_refs: the document's uuid cast to text, which block_refs_to_source keys, calls uuid_out, which is not leakproof, so only the owner reads that index by all three columns; it is given the target and the from_id of a mention edge the caller read under row security, and answers the primary keys of that document's links to the target, which the probe reads by block_refs_pkey under row security"),
	"dispatch_document_anchored_asks":     definer("graph_edges' anchored_to arm from an ask and the count of a document's anchored asks (refs' backlinkArms): the anchor's ->> and its cast are not leakproof, so only the owner reads asks_anchor_artifact; it is given the id of a document the caller read under row security, and answers the ids of the asks anchored to it, which the arm reads by key under row security"),
	"dispatch_document_anchored_comments": definer("graph_edges' anchored_to arm, refs' backlinkArms and docs' anchor reads: the anchor's ->> and cast are not leakproof, so only the owner reads comments_anchor_artifact; it is given a document id the caller read under row security, and answers ids alone, which each statement re-reads by primary key under row security"),

	// Docs keys an ask by its anchor target, not its optional block document.
	"dispatch_document_anchor_target_asks": definer("docs' anchor reads: the anchor's extraction, regex and cast are not leakproof, so only the owner reads asks_anchor_artifact_id; it is given a document id the caller holds under its owner's lock, applies no new visibility rule, and answers only ids of asks whose anchor names it, which each statement re-reads by primary key under row security with its original text and mark filters"),

	// The asks' opening events at the present (form F2, 20261203222830): it is given only the ids of
	// asks the caller read under row security, applies no rule, and answers an id of each such ask's
	// own events.
	"dispatch_ask_opened_event_ids": definer("every read of an ask at the present resolves its opening event (events.OpenedEventIDs): the payload id's ->> is not leakproof, so only the owner reads events_ask_payload_id; it is given the ids of the asks the caller read under row security, and answers the lowest id of each such ask's events of that index's types, the ask's opening event"),

	// The api readers' lookups (20261129182417). Each F2 one is given a key
	// of a row the caller read under row security and answers the keys of that row's indexed rows;
	// each F3 one applies the table's own rule function to every row it answers. The statement
	// reads every row they answer by key under row security.
	"dispatch_issue_backlog_move":     definer("the priorities read's backlog fault and the issue listing's ?moved=true (api's backlogMoveLateral): events_backlog_moves's predicate is not leakproof; it is given the key of an issue the caller read under row security, and answers that issue's newest move into a parked status with its actor"),
	"dispatch_document_block_anchors": definer("a document's block reference counts (api's blockReferences): the anchors spell the block's document as text, which only the owner reads through asks_anchor_block_id_idx and comments_anchor_block_id_idx; it is given the id of a document the caller read under row security, and answers the kind and id of each comment and ask anchored to its blocks"),
	"dispatch_session_asks":           definer("the agents list's open ask counts (api's agentOpenAskCounts), the open asks of an author session (api's listOpenAsks) and the ask list's author_session filter (api's listAsksV2): it is given the sessions the request names, keeps those the caller sees (dispatch_session_visible), and answers the ids of their asks through asks_session_author_created_at_id_idx, which the statement reads by key under row security"),
	"dispatch_owner_windows":          definer("a document's or an item's block states, the windows a write of its windows drops (refs' BlockEmbeddingStates, windowsStatement), and a present search's own-window counts and nearest-window probes (api's searchOwnWindowLeg): split_part is not leakproof, so only the owner reads embeddings_window_owner; it is given the address of a document or an item the caller read or writes under row security, and answers the ids of its windows of one kind, which the statement reads or deletes by key under row security; search applies covered-block visibility before its count limit"),
	"dispatch_session_last_event":     definer("the agents list's last activity and the known sessions (api's agentLastActivityQuery, knownSessionsStatement): it reads events_session_actor_created_at_idx as the owner and answers the newest event of the session that events' own rule function passes (F3)"),
	"dispatch_person_answer_events":   definer("a person's answers (api's readMyAnswers): it reads events_ask_answered_by_user as the owner by the canonical login, and answers the ask.answered events that events' own rule function passes (F3)"),
	"dispatch_person_ask_replies":     definer("a person's answers (api's readMyAnswers): it reads comments_ask_replies_by_user as the owner by the canonical login, and answers the replies that comments' own rule function passes (F3)"),
	"dispatch_person_direct_roots":    definer("a person's Agent replies (api's unreadDirectRepliesCTE, myAgentRootFilter's reads): it reads messages_direct_roots as the owner by the lower-cased login, of one session or of every one, and answers the roots that messages' own rule function passes (F3)"),

	// The owner lookup of a session write's advice count (form F2, 20261210105051).
	"dispatch_session_writes_since_person": definer("a session write's advice count (api's sessionWritesSinceHumanQuery): the session's id keys main's events_issue_session_writes as actor->>'id', which is not leakproof, so only the owner walks it and events_issue_person_events; it is given the key of the issue the write read under row security and the caller's own session, applies no rule, and answers at most 100 ids of that issue's events, which the statement counts by key under row security"),

	// The results path's lookups (20261129182417). Each reads its index by a
	// comparison without case (lower, not leakproof) as the owner, applies the table's own policy
	// to every row, and answers keys alone, which the statement reads again under row security; a
	// read-only caller's read lays the heads its request learned from GitHub beside them.
	"dispatch_pull_request_heads_at_commit":   definer("delivery's HeadStoredAt: it is given a repository and a commit of a result of an issue the caller read, reads pull_request_heads_repo_head by the repository compared without case and the commit, and answers the keys of the stored heads pull_request_heads' policy passes"),
	"dispatch_pull_request_head_of":           definer("delivery's linked heads (linkedHeadJoin, given each pull request an issue's external links name, which the statement read under row security) and MergedPullRequestOf: it reads pull_request_heads_repo_head's leading column by the repository compared without case, and answers the key of the pull request's stored head where pull_request_heads' policy passes it"),
	"dispatch_pull_request_heads_merged_from": definer("delivery's LandingOf: it is given a repository and a branch of a merge the caller read, reads pull_request_heads_merged_head_ref by the repository compared without case and the branch, and answers the keys of the merged heads pull_request_heads' policy passes"),
	"dispatch_issue_links_at_url":             definer("delivery's attributionCandidates: it is given the spellings of a pull request's URL, or of a GitHub issue its text cites, reads issue_external_links_url_lower, and answers the URLs of the links issue_external_links' policy passes, which the statement reads by URL under row security"),

	// The reads at a past time (20261129182417): each shadow reads
	// its present rows under row security and each row's events at the cut through a function
	// given that row's values alone (form F2), which reads the event log as the owner: the
	// payload's ->> keys of the partial indexes events_ask_state, events_comment_state,
	// events_message_state, events_ask_follower and events_artifact_renamed are not leakproof, and
	// a read of events by its owner under row security runs the events rule for each event. Each
	// event lookup answers only what the row's own events say of that row; the rank setting lookup
	// reads the visible project's present-row fallback under the setting's project rule.
	"dispatch_issue_state_at":               definer("the issues shadow and the shadows of an issue's links and attachment: it is given the key of an issue the caller read under row security and a cut, and answers that issue's newest whole-issue event at the cut (events_issue_state)"),
	"dispatch_issue_claim_at":               definer("the issues shadow's claim: it is given the key of an issue the caller read under row security and a cut, and answers that issue's newest claim event at the cut (events_issue_claim)"),
	"dispatch_issue_changed_at":             definer("the issues shadow's updated_at: it is given the key of an issue the caller read under row security and a cut, and answers the latest created_at of that issue's events at the cut (events_issue_activity, events_issue_state)"),
	"dispatch_issue_activity_seq_at":        definer("the issues shadow's last_seq: it is given the key of an issue the caller read under row security and a cut, and answers the newest seq of that issue's other events at the cut (events_issue_activity)"),
	"dispatch_project_issues_created_after": definer("the projects shadow's next_number: it is given the key of a project the caller read under row security and a cut, and answers how many of that project's issues were created after the cut"),
	"dispatch_project_last_seq_at":          definer("the projects shadow's last_seq: it is given the key of a project the caller read under row security and a cut, and answers the newest seq of that project's own events at the cut"),
	"dispatch_project_default_assignee_at":  definer("the projects shadow's default assignee: it is given the key of a project the caller read under row security and a cut, and answers that project's newest default assignee at the cut and whether a later one exists (events_project_setting)"),
	"dispatch_project_settings_at":          definer("the projects shadow's gated steps, default repository and proven sessions, and the project_rank_orders shadow's rows and rank_order: it is given the key of a project the caller read under row security and two times, and answers that project's newest project.created or project.updated payloads at the cut and whether a later one exists (events_project_setting)"),
	"dispatch_project_rank_order":           requestDefiner("the project_rank_orders shadow's present-row fallback: it is given the bare text key of a project the caller read under row security and reads only that project's setting through project_rank_orders_pkey; it applies the setting's own project rule, including the caller-role and all-public fast paths, since projects' own_project policy can pass a newly created project before the viewer lists it; PUBLIC cannot execute it, and dispatch_app needs its direct shadow call"),
	"dispatch_ask_state_at":                 definer("the asks shadow and the statements of an ask's wording and anchor at a cut: it is given the id of an ask the caller read under row security and a cut, and answers that ask's newest state event at the cut (events_ask_state)"),
	"dispatch_ask_state_after":              definer("the statements of an ask's wording and anchor at a cut: it is given the id of an ask the caller read under row security and a cut, and answers that ask's first state event after the cut (events_ask_state)"),
	"dispatch_ask_handed_back_at":           definer("the asks shadow's handed_back_reply_id: it is given the id of an ask the caller read under row security and a cut, and answers the id of that ask's newest hand-back at the cut (events_ask_state)"),
	"dispatch_ask_opened_by_session_at":     definer("the ask_followers shadow: it is given the id of an ask the caller read under row security and a cut, and answers the session that opened it, if a session did, at the cut (events_ask_state)"),
	"dispatch_ask_follows_at":               definer("the ask_followers shadow: it is given the id of an ask the caller read under row security and a cut, and answers that ask's follows and unfollows at the cut (events_ask_follower)"),
	"dispatch_ask_events_at":                definer("the reads at a cut built on asof.AskEventsAtCut (an ask's edits and answers, the asks' opening events, a copied ask's history, a session's answers): it is given the id of an ask the caller read under row security and a cut, and answers that ask's state events at the cut (events_ask_state)"),
	"dispatch_comment_created_at":           definer("the shadows of comments, asks, ask followers and comment deliveries: it is given the id of a comment the caller read under row security, or of the reply a delivery the caller read names, and a cut, and answers that comment's creating event at the cut (events_comment_state)"),
	"dispatch_comment_state_at":             definer("the comments shadow and the statements of a comment's body and anchor at a cut: it is given the id of a comment the caller read under row security and a cut, and answers that comment's newest state event at the cut (events_comment_state)"),
	"dispatch_comment_state_after":          definer("the statements of a comment's anchor at a cut: it is given the id of a comment the caller read under row security and a cut, and answers that comment's first state event after the cut (events_comment_state)"),
	"dispatch_comment_rewrite_after":        definer("the comments shadow's body and the statement of a comment's body at a cut: it is given the id of a comment the caller read under row security and a cut, and answers that comment's first edit or delete after the cut (events_comment_state)"),
	"dispatch_comment_rewrites_at":          definer("the comments shadow's body and a comment's history at a cut: it is given the id of a comment the caller read under row security, a cut and the time post_body_history began (which the caller reads, so no migration names schema_migrations), and answers how many of that comment's edits and deletes since that time are at the cut (events_comment_state)"),
	"dispatch_comment_unchanged_after":      definer("a meaning search's test at a cut of a window's comment (asof.CommentCreatedAndUnchanged): it is given the id of a comment the caller read under row security and a cut, and answers whether every state event of that comment began at or before the cut and one of them creates it (events_comment_state)"),
	"dispatch_message_state_at":             definer("the messages shadow: it is given the id of a message the caller read under row security and a cut, and answers that message's newest state event at the cut (events_message_state)"),
	"dispatch_message_rewrite_after":        definer("the messages shadow's body: it is given the id of a message the caller read under row security and a cut, and answers that message's first edit or delete after the cut (events_message_state)"),
	"dispatch_message_rewrites_at":          definer("the messages shadow's body and a message's history at a cut: it is given the id of a message the caller read under row security, a cut and the time post_body_history began (which the caller reads, so no migration names schema_migrations), and answers how many of that message's edits and deletes since that time are at the cut (events_message_state)"),
	"dispatch_text_version_later_at":        definer("a keyword search's test at a cut of a version its words match (store.TextVersions.Holds): it is given the kind, id and event_seq of a version of search_text_versions the caller read under row security and a cut, and answers a later version of that version's item begun by the cut (search_text_versions_item_start, which holds no project_key, the column the table's policy reads); the search reads one bit of it, whether a later version exists, which may come from a version of a project the caller does not see: it only drops the older version from the search, as it does for a caller who sees every project, and reads nothing of the later version"),
	"dispatch_comment_delivery_at":          definer("the comment_deliveries shadow: it is given the comment, target and attempt of a delivery the caller read under row security, the owner of that delivery's comment and a cut, and answers that attempt's newest receipt at the cut"),
	"dispatch_message_delivery_at":          definer("the message_deliveries shadow: it is given the message and attempt of a delivery the caller read under row security, that message's issue and a cut, and answers that attempt's newest receipt at the cut"),
	"dispatch_artifact_renamed_after":       definer("the artifacts shadow's name: it is given the id of a document the caller read under row security and a cut, and answers the name that document's first rename after the cut replaced (events_artifact_renamed)"),
	"dispatch_artifact_last_seq_at":         definer("the artifacts shadow's last_seq: it is given the id of a document the caller read under row security and a cut, and answers the newest seq of that document's own events at the cut"),
	"dispatch_artifact_first_retirement":    definer("the artifacts shadow's role before its first retirement: it is given the id and issue_key of a document the caller read under row security and answers the role recorded by that document's first document.retired event on its owner"),
	"dispatch_artifact_retirement_at":       definer("the artifact_retirements shadow: it is given the id and issue_key of a document and its retirement the caller read under row security and a cut, and answers the time and payload of that document's newest document.retired event at the cut on its owner"),
	"dispatch_artifact_deletes_at":          definer("the artifact_deletions shadow's count: receives a document key read under row security, reads only that document's delete/restore events through events_artifact_deleted with a generic plan, and returns only the ids of its deletes at the cut"),
	"dispatch_artifact_deletion_at":         definer("the artifact_deletions shadow's mark: receives a document key read under row security, reads only that document's delete/restore events through events_artifact_deleted with a generic plan, and returns its newest event's type, time and actor at the cut"),

	// The search coverage counts' functions (20261124011834, replaced by 20261128230939).
	// The refresh and the three that write delta rows run inside a request's write
	// and write deployment-wide rows of every project, so they run as their owner.
	"search_coverage_issue_refresh":    requestDefiner("an issue's coverage state is computed from every input of the issue (its title, its primary document's latest version, its embeddings row and recorded source) and written to search_coverage_issues whatever the writer sees: it runs inside a request's write of any of those inputs, as dispatch_app"),
	"search_coverage_issue_classes":    definer("search_coverage_issues' trigger: it writes the old and the new class of an issue as delta rows of search_coverage_project_deltas under the issue's project, rows of a deployment-wide count whatever the writer's viewer passes"),
	"search_coverage_count_embeddings": definer("embeddings' statement triggers: they write the window classes a statement moved as delta rows under each row's project, '' for a row of no project, which a limited member's viewer does not pass, and refresh the issues the statement's rows name"),
	"search_coverage_count_rows":       definer("the statement triggers of components, artifact_versions, check_results and handoffs: they write delta rows under each row's project, read from its document or its issue as the owner, '' for a conversation's file, which a limited member's viewer does not pass"),
	// Pure SQL over its arguments: it reads no table.
	"search_coverage_issue_inputs": invoker,
	// The row triggers of issues and artifacts: they read OLD and NEW alone and call
	// search_coverage_issue_refresh, which runs as its owner.
	"search_coverage_issues_refresh":    invoker,
	"search_coverage_artifacts_refresh": invoker,
	// artifact_versions' row trigger: it reads the version's own document, which the writer sees,
	// since the version's policy passes only a version of a document the viewer reads, and calls
	// search_coverage_issue_refresh.
	"search_coverage_artifact_versions_refresh": invoker,
	// The truncate triggers: they fire only on TRUNCATE, which dispatch_app is not granted, so the
	// invoker is the owner that truncates.
	"search_coverage_truncated": invoker,

	// The readers of the viewer settings: each reads only its own setting.
	"dispatch_viewer_sees":       invoker,
	"dispatch_viewer_open":       invoker,
	"dispatch_viewer_person":     invoker,
	"dispatch_viewer_session":    invoker,
	"dispatch_viewer_private":    invoker,
	"dispatch_viewer_credential": invoker,
	"dispatch_request_role":      invoker,
	"dispatch_viewer":            invoker,

	// SQL the statement that calls it inlines, so each runs as its caller and reads no table:
	// dispatch_canonical_login is model.CanonicalLogin's rule over its argument, which the rules
	// above compare a stored login by; dispatch_caller_reads_every_row is the first two arms of
	// every policy as an owner-run function applies them itself, reading the role setting, which a
	// security definer call leaves as its caller set it, and two of the readers above.
	"dispatch_canonical_login":        invoker,
	"dispatch_caller_reads_every_row": invoker,

	// Every other function on main, each run as its invoker: a trigger function's writes
	// stay within the row the request wrote, and a helper reads what its caller may read.
	"artifact_review_content_sha256_insert":   invoker,
	"artifact_review_content_sha256_update":   invoker,
	"artifact_reviews_event_seq":              invoker,
	"artifact_reviews_own_row":                invoker,
	"artifact_version_text_sha256":            invoker,
	"artifact_versions_document_search":       invoker,
	"artifact_versions_issues_search":         invoker,
	"artifact_versions_search":                invoker,
	"artifacts_ref_key":                       invoker,
	"ask_search_suffix":                       invoker,
	"asks_default_approval_requested_version": invoker,
	"asks_normalize_approval_documents":       invoker,
	"asks_search":                             invoker,
	"asks_search_term_queue":                  invoker,
	"asks_written_version":                    invoker,
	"block_grammar_owe":                       invoker,
	"block_id_key":                            invoker,
	"block_pointer_targets":                   invoker,
	"block_ref_listed":                        invoker,
	"block_schema_changed":                    invoker,
	"broker_revocations_notify":               invoker,
	"comment_side_table_watermark":            invoker,
	"comment_watermark_bump":                  invoker,
	"comments_search":                         invoker,
	"comments_search_term_queue":              invoker,
	"comments_watermark":                      invoker,
	"comments_written_version":                invoker,
	"delivery_change_log":                     requestDefiner("each Delivery table's trigger calls it to write the change log's row of the write that fired it, which it writes as the owner (20261202234015) and alone: a session group's and the delivery settings' row names no repository, which delivery_changes' policy passes only to an open viewer, so a limited member's own write of either failed the policy's WITH CHECK; it reads no row and returns none"),
	"delivery_pull_requests_changed":          invoker,
	"delivery_run_jobs_changed":               invoker,
	"delivery_runs_changed":                   invoker,
	"delivery_session_groups_changed":         invoker,
	"delivery_settings_changed":               invoker,
	"document_block_versions_owe":             invoker,
	"document_edit_notices_notify":            invoker,
	"document_search_term_queue":              invoker,
	"embeddings_enqueue":                      invoker,
	"embeddings_enqueue_issue":                invoker,
	"embeddings_enqueue_issue_spec":           invoker,
	"embeddings_enqueue_window":               invoker,
	"embeddings_label_project_key":            invoker,
	"embeddings_owner_project_key":            invoker,
	"events_notify":                           invoker,
	"github_read_attempts_notify":             invoker,
	"issue_embedding_spec":                    invoker,
	"issue_embedding_text":                    invoker,
	"issue_search_vector":                     invoker,
	"issues_open_notify":                      invoker,
	"issues_search":                           invoker,
	"issues_search_term_queue":                invoker,
	"item_blocks_owe":                         invoker,
	"legion_observations_current":             invoker,
	// The merge-window statement trigger: only the delivery intake and WindowReconcile write the
	// five merge-window tables, on the system store, so the request role never writes them; it
	// inspects only its own statement's changed transition table and calls pg_notify.
	"merge_window_notify":                       invoker,
	"messages_search":                           invoker,
	"messages_search_term_queue":                invoker,
	"owner_lock":                                invoker,
	"owner_lock_fleet":                          invoker,
	"owner_lock_fleet_read":                     invoker,
	"owner_lock_legacy_arrival":                 invoker,
	"owner_lock_legacy_registration":            invoker,
	"projects_owner_from_default":               invoker,
	"projects_owner_kept":                       invoker,
	"projects_private_since":                    invoker,
	"refs_excerpts_owed_notify":                 invoker,
	"refs_forms_owe":                            invoker,
	"refs_forms_owe_deleted":                    invoker,
	"refs_forms_owe_deleted_ask_block_refs":     invoker,
	"refs_forms_owe_deleted_block_refs":         invoker,
	"refs_forms_owe_deleted_comment_block_refs": invoker,
	"refs_forms_owe_deleted_message_block_refs": invoker,
	"refs_forms_owe_version":                    invoker,
	"refs_grammar_owe":                          invoker,
	"refs_grammar_owe_ask_scope":                invoker,
	"refs_grammar_owe_version":                  invoker,
	"search_document_text":                      invoker,
	"search_text":                               invoker,
	"search_vector":                             invoker,
	"title_lexemes":                             invoker,
	"user_agent_thread_dismissed_clear":         invoker,
	"user_threads_ask":                          invoker,
	"user_threads_comment":                      invoker,
	"user_threads_login":                        invoker,
	"user_threads_message":                      invoker,

	// GitHub's reads of a pull request (20261130131122 to 20261130131134), each run as its
	// invoker.
	//
	// attribution_database_refusal reads pg_database alone (the migration's guard calls it),
	// attribution_keys is a function of its arguments alone, and attribution_reading
	// reads pg_proc alone: none reads a table of schema public, so none reads what its caller
	// cannot.
	"attribution_database_refusal": invoker,
	"attribution_keys":             invoker,
	"attribution_reading":          invoker,
	// pull_request_texts' row trigger: it sets the key columns and the reading of the row its
	// statement writes, from that row's own texts (attribution_keys, attribution_reading), and
	// writes no other row.
	"pull_request_texts_keys": invoker,
	// pull_request_heads' two row triggers (before update): each owes a read of GitHub, one row of
	// pull_request_reads_owed, for the pull request its statement updates. The request role
	// writes pull_request_heads on the results path (delivery.Attributor.ReadThroughCommitPulls
	// on the request store), so that insert meets pull_request_reads_owed's policy, which is the
	// rule of the pull request's stored head row (dispatch_pull_request_visible), the row that
	// passed pull_request_heads' policy for the statement. The owed row stays within the pull
	// request the request wrote, and no write the head's policy admits is refused for it (api's
	// TestDispatchRLSReadsWritesAndSearch/a_head_write_the_viewer_reads_by_its_issue_owes_its_read_under_the_request_role).
	"pull_request_heads_older_read":   invoker,
	"pull_request_heads_unread_write": invoker,

	// The live-socket retirement trigger on server_processes deletes (20261130115613): only
	// processes.Registration.Deregister (on its own one-connection pool opened from the system
	// pool's configuration, processes.Register refuses a request pool) and processes.RunPrune (on
	// the system pool) delete server_processes rows, so dispatch_app never fires it. Both
	// server_processes and dashboard_builds are RowSecurityNone machinery.
	"dashboard_builds_last_live": invoker,

	// The Legion facts consumer and change-log outbox (migrations 20261117100001,
	// 20261117100002, 20261117100019, 20261127133240), each run as its invoker:
	// - delivery_change_log_pending inserts into delivery_changes_pending (class N, no policy) and
	//   notifies delivery_changes, so it passes under any role, including a trigger fired by a
	//   request write.
	// - delivery_changes_drain moves pending rows from delivery_changes_pending into
	//   delivery_changes under the change log's lock; only the system pool calls it (cmd/dispatch
	//   boot, legionfacts.Run, and deliveryHub.catchUpChanges under store.WithSystemWork).
	// - issue_facts_changed and issue_filings_changed are the row triggers of issue_facts and
	//   issue_filings (both class P); only legionfacts.Run writes those tables on the system pool,
	//   and under dispatch_app their writes to delivery_changes_pending (class N) and
	//   issue_facts_changed's read of issue_filings stay within the writer's visible project.
	"delivery_change_log_pending": invoker,
	"delivery_changes_drain":      invoker,
	"issue_facts_changed":         invoker,
	"issue_filings_changed":       invoker,

	// The search_items queue triggers (migration 20261201082432), each run as its invoker:
	// each inserts at most one (kind, item_id) pair into search_items_queue (class N, no policy)
	// from the OLD or NEW row the statement wrote, reading no other table, so it passes under any
	// role including a request write as dispatch_app.
	"document_search_items_queue": invoker,
	"issues_search_items_queue":   invoker,
	// main's 20261203165018 gives this function the owner bump of a message as well: it calls
	// question_owner_bump with its own row's issue keys alone, which dispatch_app may call
	// (20261211150005_dispatch_app_role) and which runs as its owner.
	"messages_search_items_queue": invoker,
	"search_items_queue_by_id":    invoker,

	// The stored priority membership, fields and rank writers run as the owner (20261206095646).
	// The lock helpers write no table. The two invoker trigger functions only call the owner-run recompute.
	"issues_priority_members_recompute":          invoker,
	"priority_members_lock":                      invoker,
	"priority_members_recompute":                 requestDefiner("the deferred issue and priority-tuple triggers and membership fill call it. It reads every issue and tuple, including hidden ancestors, writes membership with all current-base fields and chain copies, and appends its root debt in the same transaction; it returns void"),
	"priority_tuples_priority_members_recompute": invoker,
	"priority_members_mark_exclusive":            invoker, // It only marks the transaction's advisory lock mode with set_config.
	"priority_members_lock_shared":               invoker, // It only takes the advisory transaction lock, shared or exclusive.
	"priority_members_trigger_lock":              invoker, // It checks the isolation level and takes the advisory transaction lock.
	"issues_priority_members_delete":             definer("the deferred issue-delete trigger deletes the old issue's member rows. The fast-path policy can hide those rows from the writer. It writes only that issue's rows and returns nothing (20261206095646)"),
	"issues_priority_members_fields":             definer("the deferred issue-fields trigger updates the written issue's member rows. The fast-path policy can hide those rows from the writer. It writes only that issue's project, status, close and claim fields and returns nothing (20261206095646)"),
	"issues_priority_members_pair":               definer("the deferred newest-event trigger updates the written issue's member rows. The fast-path policy can hide those rows from the writer. It writes only that issue's last_seq and newest-event pair and returns nothing (20261206095646)"),
	"issues_priority_members_rank":               definer("the deferred rank trigger (20261206095643) updates the written issue's member rows. The fast-path policy can hide those rows from the writer. It writes only that issue's rank and returns nothing (20261206095646)"),
	"priority_members_key_same":                  invoker,
	"priority_members_chain_projects":            invoker,
	"priority_members_owe":                       definer("appends a bounded inline issue key, or null for every key, to owner-only debt; reads no content and returns void"),
	"issues_priority_members_owe":                definer("the issue source triggers record only owed keys, including old keys and the all-rows truncate sentinel; no member or chain is read"),
	"priority_tuples_priority_members_owe":       definer("tuple source updates, deletes and truncates record only owed issue keys; no member or chain is read"),
	"priority_members_copy":                      definer("only Dispatch-marked upkeep reads all issues and tuples to derive the copy; every ordinary insert clears it and every ordinary update preserves OLD"),
	"priority_members_copy_key":                  definer("a key-naming ordinary update clears the copy using headers alone; no chain is read"),
	"priority_members_owed":                      definer("after real ordinary inserts and key changes, records debt in the writer's own transaction and returns no project"),

	// The writers of issue_sessions (20261204124951), which 20261204124955 replaces as security
	// definer. events' constraint triggers on insert, update and delete run three of them, deferred
	// to the commit of the write that fires them, a request's among them, where as their invoker
	// their statements on issue_sessions met its policy (class I) as the issue stood at the commit,
	// so a write of an event on an issue that turned hidden from its writer before the commit failed
	// there. Each writes only a row derived from the event row the writer was allowed to write, and
	// reads events only by that row's own keys.
	"recompute_issue_session":         definer("the update and delete triggers' recompute of one (issue_key, session_id) pair, the pair of the event row the writer was allowed to update or delete: it reads events only by that pair's own keys, every event of the pair as the owner, and writes only that pair's row of issue_sessions, the earliest created_at of the pair's events or none, which is the owner's group by over events whatever the writer sees; it returns nothing"),
	"events_issue_sessions_inserted":  definer("events' constraint trigger on insert, deferred to the commit: it upserts the issue_sessions row of the inserted event row's own (issue_key, session_id) pair with that row's created_at, a row derived from the event row the writer was allowed to write, and reads no other row; as its invoker its upsert met issue_sessions' policy at the commit, so a write whose issue turned hidden from the writer before the commit failed; it returns nothing"),
	"events_issue_sessions_updated":   definer("events' constraint trigger on an update of issue_key, actor or created_at, deferred to the commit: it calls recompute_issue_session for the old and the new (issue_key, session_id) pair of the updated event row, keyed only by that row's own values, and reads no table itself; it returns nothing"),
	"events_issue_sessions_deleted":   definer("events' constraint trigger on delete, deferred to the commit: it calls recompute_issue_session for the deleted event row's own (issue_key, session_id) pair, keyed only by that row's own values, and reads no table itself; it returns nothing"),
	"events_issue_sessions_truncated": definer("events' truncate trigger: it deletes every row of issue_sessions, each derived from the events the truncate removed, and reads no table; dispatch_app holds no TRUNCATE on events, so only the owner fires it, as before; it returns nothing"),

	// main's stored projection of what each issue resolves by its chain (20261205103100,
	// 20261205103101), whose writer and trigger functions 20261205103150 replaces as security
	// definer. The deferred constraint triggers on issues and on issue_components run the two
	// trigger functions at the commit of each write that fires them, a request's among them, and
	// each calls issue_resolved_recompute, whose walk and climb along issues.parent_key read issues,
	// and whose owners read issue_components, under the writer's row security as its invoker.
	"issue_resolved_recompute":        definer("the deferred constraint triggers on issues (issues_issue_resolved_insert, issues_issue_resolved_update) and on issue_components (issue_components_issue_resolved, issue_components_issue_resolved_moved) reach it at the commit of each write, a request's among them, and as its invoker its walk down the subtree and its climb along issues.parent_key read issues, and its owners issue_components, under row security, so for a writer who does not see a parent in another project it stored a child's row without the priority and source that parent gives; it reads every issue and attachment as the owner (20261205103150), writes only issue_resolved and returns nothing"),
	"issues_issue_resolved":           definer("the deferred constraint triggers on issues (issues_issue_resolved_insert, issues_issue_resolved_update), at the commit: it calls issue_resolved_recompute for the inserted or updated issue row's own key, a row the writer was allowed to write, and reads no table itself, so the recompute it calls runs as the owner whatever the writer sees; it returns nothing"),
	"issue_components_issue_resolved": definer("the deferred constraint triggers on issue_components (issue_components_issue_resolved, issue_components_issue_resolved_moved), at the commit: it calls issue_resolved_recompute for the inserted, deleted or moved attachment row's own issue keys, a row the writer was allowed to write, and reads no table itself, so the recompute it calls runs as the owner whatever the writer sees; it returns nothing"),

	"rule_project_arrival":                             definer("dashboard_builds' trigger for a publish before copied projects: it takes the gate exclusively and stamps the owner-only rule_project_earlier_mark and rule_project_reading; it returns the row unchanged"),
	"rule_project_registration":                        definer("server_processes' trigger for an earlier registration: it takes the gate exclusively under a 5 second lock_timeout and stamps the owner-only rule_project_earlier_mark and rule_project_reading; it returns the row unchanged"),
	"rule_project_last_deregistration":                 definer("server_processes' deletion trigger: it counts live copied-project writers and, when none remains, takes the gate exclusively and turns writing and reading off in the owner-only switch tables"),
	"dispatch_rule_project_reading":                    definer("the lookups and copy readers read the owner-only reading switch through it, which counts only while artifact_deletions' fill row holds the mark's current generation and its walk has ended or a later pass has taken it; it reads only rule_project_reading, rule_project_fill and rule_project_earlier_mark and returns only that boolean"),
	"dispatch_rule_project_writing":                    requestDefiner("the copy writers read the owner-only writing switch through it; it tries the gate shared and locks the mark for key share or for share, returns only that boolean and writes no table"),
	"dispatch_rule_project_lock_interval":              requestDefiner("scoped graph_nodes insertions lock hidden dependent block rows and upgrade existing incoming rows in (lower, upper] order under P13; it returns constant true, never a hidden key, count or existence bit, and writes no table"),
	"dispatch_viewer_project_keys":                     definer("it returns only the viewer's project keys and, for an open viewer, every public project's key, reading projects as owner to avoid policy recursion"),
	"dispatch_viewer_projects":                         definer("each copied-project policy reads it once per scan: it returns dispatch_viewer_project_keys while reading is on, and null otherwise"),
	"dispatch_rule_project_refuse":                     invoker,
	"dispatch_rule_project_columns":                    invoker,
	"dispatch_rule_project_of_artifact":                invoker,
	"dispatch_rule_project_of_ask":                     invoker,
	"dispatch_rule_project_of_block_node":              invoker,
	"dispatch_rule_project_of_check_result":            invoker,
	"dispatch_rule_project_of_comment":                 invoker,
	"dispatch_rule_project_of_document":                invoker,
	"dispatch_rule_project_of_document_by_ref_key":     invoker,
	"dispatch_rule_project_of_embedding_window":        invoker,
	"dispatch_rule_project_of_event":                   invoker,
	"dispatch_rule_project_of_event_row":               invoker,
	"dispatch_rule_project_of_going_request":           invoker,
	"dispatch_rule_project_of_issue":                   invoker,
	"dispatch_rule_project_of_issue_or_document":       invoker,
	"dispatch_rule_project_of_message":                 invoker,
	"dispatch_rule_project_of_node":                    invoker,
	"dispatch_rule_project_of_pull_request":            invoker,
	"dispatch_rule_project_of_ref_end":                 invoker,
	"dispatch_rule_project_of_workflow_node":           invoker,
	"dispatch_rule_project_of_workflow_tuple":          invoker,
	"dispatch_rule_project_of_message_source":          invoker,
	"dispatch_rule_project_of_message_party":           invoker,
	"dispatch_rule_project_of_node_check":              invoker,
	"dispatch_rule_project_of_node_source":             invoker,
	"dispatch_rule_project_of_ref_source":              invoker,
	"dispatch_rule_project_of_event_source_row":        invoker,
	"dispatch_rule_project_of_event_source":            invoker,
	"dispatch_rule_project_of_window_source":           invoker,
	"dispatch_rule_project_copy_plan":                  invoker,
	"dispatch_rule_project_row_key":                    invoker,
	"dispatch_rule_project_keys":                       invoker,
	"dispatch_rule_project_own_copy_update":            definer("base invoker trigger guards call it under dispatch_app to check whether the current transaction's owner-only fill or upkeep marker recorded a copy-only update for the given row; it is stable, reads only rule_project_fill and rule_project_own_updates, writes nothing, and returns only that boolean"),
	"dispatch_rule_project_edges":                      invoker,
	"dispatch_rule_project_cascade_plan":               invoker,
	"dispatch_rule_project_repair":                     invoker,
	"dispatch_rule_project_lock_source":                definer("the source's BEFORE UPDATE trigger upgrades only a changed followed row to FOR UPDATE, so another writer's locking lookup skips it rather than copying its old scope; it returns that same NEW row"),
	"dispatch_rule_project_refuse_isolation":           definer("source-write triggers read the owner-only copies switch and refuse source deletes, changes and truncates above READ COMMITTED while upkeep acts; they return no additional data"),
	"graph_nodes_refuse_project_move":                  definer("the node's bounded BEFORE trigger reads the owner-only switch and refuses removal or a change of the identity or an already set project while upkeep acts; it writes no row"),
	"graph_nodes_refuse_truncate":                      definer("the bounded statement trigger reads the owner-only switch and refuses graph-node truncation while upkeep acts; it writes no row"),
	"dispatch_rule_project_workflow":                   definer("workflow BEFORE triggers check the owner-only switch and trusted upkeep markers, serialize new nodes and part_of writes before their first lookup, and refuse ordinary workflow writes above READ COMMITTED; copy-only fill updates take no workflow advisory lock"),
	"pull_request_texts_rule_project_keep":             definer("the later BEFORE UPDATE trigger reads trusted upkeep markers and restores only the seven derived values of a marked copy-only update, preserving the unchanged attribution_reading identity; every ordinary write keeps the base behavior"),
	"dispatch_rule_project_source":                     definer("source AFTER triggers repair only dependent copied-project columns as owner, including rows hidden from the source writer, using source-row transition tables or the old and new followed keys; fill transactions are recognized through their owner-only filling_xact record"),
	"dispatch_viewer_has_a_party":                      invoker,
	"dispatch_message_party_visible":                   definer("copied-project policies and owner readers check conversation party visibility for a message carrying source_project without re-looking up the held project; stable, reads only messages and party rules, returns boolean"),
	"dispatch_node_source_visible":                     definer("copied-project policies resolve the exact message or parsed block owner only for an empty primary copy; stable, reads graph_nodes and party rules, uses the caller's cached viewer-project set and held message source fact, and falls back to the base source rule only when that fact is empty; returns boolean"),
	"dispatch_result_missing_visible":                  definer("copied-project policies fall back to the base result rule only for the missing project copy of a check_results row; stable, reads only check_results and issue rules, returns boolean"),
	"dispatch_event_session_visible":                   definer("copied-project policies check session content visibility for an ownerless message event carrying source_project without re-looking up the held project; stable, reads only events and session rules, returns boolean"),
	"dispatch_block_address_visible":                   definer("copied-project reference policies evaluate block-address matches against the statement-cached viewer projects set, falling back to party rules only for session documents; stable, reads only document_blocks and artifacts, returns boolean"),
	"dispatch_ref_from_visible":                        definer("copied-project reference gate evaluates only the from-end of a refs row whose from copy is empty; stable, returns boolean"),
	"dispatch_ref_to_visible":                          definer("copied-project reference gate evaluates only the to-end of a refs row whose to copy is empty, using the statement-cached viewer projects set; stable, returns boolean"),
	"dispatch_bm25_item_matches_for_projects":          definer("correlated BM25 item matcher taking the caller's statement-cached viewer projects set so one outer InitPlan serves every candidate row while falling back to base rules when copies are off or empty; stable, returns matching item key alone"),
	"artifact_deletions_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"artifact_retirements_rule_project_copy":           definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"artifact_reviews_rule_project_copy":               definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"artifact_versions_rule_project_copy":              definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"artifacts_rule_project_copy":                      definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"ask_block_refs_rule_project_copy":                 definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"ask_block_state_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"ask_block_texts_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"ask_blocks_rule_project_copy":                     definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"ask_followers_rule_project_copy":                  definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"ask_rewrites_rule_project_copy":                   definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"asks_rule_project_copy":                           definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"block_refs_rule_project_copy":                     definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"check_result_retractions_rule_project_copy":       definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"check_results_rule_project_copy":                  definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_block_refs_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_block_state_rule_project_copy":            definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_block_texts_rule_project_copy":            definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_blocks_rule_project_copy":                 definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_deliveries_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_fallback_copies_rule_project_copy":        definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_mentions_rule_project_copy":               definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_thread_follows_rule_project_copy":         definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comment_watermarks_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"comments_rule_project_copy":                       definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"decision_keeps_rule_project_copy":                 definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"definitions_rule_project_copy":                    definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"delivery_pull_requests_rule_project_copy":         definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"design_gates_rule_project_copy":                   definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"doc_ask_block_authors_rule_project_copy":          definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"doc_checkpoints_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"doc_closed_edit_sources_rule_project_copy":        definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"doc_conditional_edit_queue_rule_project_copy":     definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"doc_pending_authors_rule_project_copy":            definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"doc_retired_clients_rule_project_copy":            definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"doc_snapshots_rule_project_copy":                  definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"doc_updates_rule_project_copy":                    definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"document_block_texts_rule_project_copy":           definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"document_block_versions_rule_project_copy":        definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"document_blocks_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"document_edit_notices_rule_project_copy":          definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"document_indexed_versions_rule_project_copy":      definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"document_search_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"embedding_issue_sources_rule_project_copy":        definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"embedding_window_states_rule_project_copy":        definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"event_write_ids_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"events_rule_project_copy":                         definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"going_events_rule_project_copy":                   definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"going_request_posts_rule_project_copy":            definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"graph_nodes_rule_project_copy":                    definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"graph_tuples_rule_project_copy":                   definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"handoffs_rule_project_copy":                       definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"issue_components_rule_project_copy":               definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"issue_external_links_rule_project_copy":           definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"issue_links_rule_project_copy":                    definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"issue_role_holders_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"issue_role_session_holders_rule_project_copy":     definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"issue_sessions_rule_project_copy":                 definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"kept_delivery_expiries_rule_project_copy":         definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"message_block_refs_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"message_block_state_rule_project_copy":            definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"message_blocks_rule_project_copy":                 definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"message_deliveries_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"message_send_request_keys_rule_project_copy":      definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"messages_rule_project_copy":                       definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"outbox_role_copy_expiries_rule_project_copy":      definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"outbox_role_undelivered_notes_rule_project_copy":  definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"post_body_history_rule_project_copy":              definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"priority_tuples_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"project_access_changes_rule_project_copy":         definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"pull_request_attribution_moves_rule_project_copy": definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"pull_request_heads_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"pull_request_reads_owed_rule_project_copy":        definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"pull_request_texts_rule_project_copy":             definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"question_document_revisions_rule_project_copy":    definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"question_owner_revisions_rule_project_copy":       definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"question_version_revisions_rule_project_copy":     definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"reference_excerpt_freshness_rule_project_copy":    definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"reference_excerpt_owed_rule_project_copy":         definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"refs_rule_project_copy":                           definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"search_coverage_issues_rule_project_copy":         definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"search_term_queue_rule_project_copy":              definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"search_text_versions_spec_rule_project_copy":      definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"user_agent_thread_dismissed_rule_project_copy":    definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"user_ask_snooze_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"user_document_reads_rule_project_copy":            definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"user_issue_state_rule_project_copy":               definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"workflow_nodes_rule_project_copy":                 definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"workflow_tuples_rule_project_copy":                definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	"write_suggestions_rule_project_copy":              definer("the table's BEFORE INSERT/UPDATE trigger derives only its copied-project columns from canonical locking lookups as owner, including sources hidden from the writer; request-role copy-only writes retain OLD, and writing-off paths read no source and take no upkeep lock"),
	// The question map's kept revisions (20261203165018), whose four bumps and ten trigger
	// functions 20261206023403 replaces as security definer. A request's write fires the triggers,
	// and as their invoker each bump read, deleted and inserted the rows of its key under the
	// writer's row security, and the graph trigger functions read the rows that name the keys a write
	// moves under it too.
	"question_document_bump":                definer("the question map's trigger functions call it for each document a write names, a request's write among them, and as its invoker it read no row of a document the writer does not see, so it summed that key's rows as none and wrote a revision below the one it replaced, or its insert met the policy's WITH CHECK; it reads and writes only the rows of the document it is given, as the owner, at most 17 of each (20261206023403), and returns nothing"),
	"question_owner_bump":                   requestDefiner("the question map's trigger functions call it for each owner, an issue or a document no issue owns, a write names, a request's write among them, and as its invoker it read no row of an owner the writer does not see, so it summed that key's rows as none and wrote a revision below the one it replaced, or its insert met the policy's WITH CHECK; it reads and writes only the rows of the owner it is given, as the owner, at most 17 of each (20261206023403), and returns nothing"),
	"question_project_bump":                 definer("the triggers of projects and project_access call it for each project a write names, a request's write among them, and as its invoker it read no row of a project the writer does not see, such as one whose access list the write takes the writer off, so it summed that key's rows as none and wrote a revision below the one it replaced, or its insert met the policy's WITH CHECK; it reads and writes only the rows of the project it is given, as the owner, at most 17 of each (20261206023403), and returns nothing"),
	"question_version_bump":                 definer("the trigger of artifact_versions calls it for each version slot a write leaves or takes, a request's write among them, and as its invoker it read no row of a document the writer does not see, so it summed that key's rows as none and wrote a stamp below the one it replaced, or its insert met the policy's WITH CHECK; it reads and writes only the rows of the version it is given, as the owner, at most 17 of each (20261206023403), and returns nothing"),
	"artifact_versions_question_revisions":  definer("artifact_versions' two triggers (artifact_versions_question_revisions_written, artifact_versions_question_revisions_changed): it calls question_document_bump and question_version_bump with the old and new row's own artifact_id and number, a row the writer was allowed to write, and reads no table itself, so the bumps it calls write as the owner; it returns nothing"),
	"artifact_deletions_question_revisions": definer("the mark's two immediate row triggers pass only OLD and NEW artifact_id to question_document_bump, whose EXECUTE is withheld from dispatch_app; they run as owner with a pinned search_path, as the other question-revision triggers do, while the mark write itself meets its document policy"),
	"artifacts_question_revisions":          definer("artifacts' three triggers (artifacts_question_revisions_inserted, artifacts_question_revisions_changed, artifacts_question_revisions_deleted): it calls question_document_bump and question_owner_bump with the old and new row's own id and issue_key, a row the writer was allowed to write, and reads no table itself, so the bumps it calls write as the owner; it returns nothing"),
	"asks_question_revisions":               definer("asks' two triggers (asks_question_revisions_written, asks_question_revisions_changed): it calls question_document_bump and question_owner_bump with the old and new row's own documents (its block's, its anchor's, its owner's) and issue_key, a row the writer was allowed to write, and reads no table itself, so the bumps it calls write as the owner; it returns nothing"),
	"comments_question_revisions":           definer("comments' two triggers (comments_question_revisions_changed, comments_question_revisions_deleted): it calls question_owner_bump with the old and new row's own issue_key and artifact_id, a row the writer was allowed to write, and reads no table itself, so the bump it calls writes as the owner; it returns nothing"),
	"document_blocks_question_revisions":    definer("document_blocks' three triggers (document_blocks_question_revisions_inserted, document_blocks_question_revisions_changed, document_blocks_question_revisions_deleted): it calls question_document_bump with the old and new row's own artifact_id, a row the writer was allowed to write, and reads no table itself, so the bump it calls writes as the owner; it returns nothing"),
	"graph_nodes_question_revisions":        definer("graph_nodes' three triggers (graph_nodes_question_revisions_inserted, graph_nodes_question_revisions_changed, graph_nodes_question_revisions_deleted): for each side of the written node it reads, by a key at most one row holds (the node's kind and id, which the writer was allowed to write), the artifact, ask, comment or message the node stands for, which as its invoker it read under the writer's row security, and calls question_document_bump and question_owner_bump with that row's keys; it reads every such row as the owner and returns nothing"),
	"graph_tuples_question_revisions":       definer("graph_tuples' three triggers (graph_tuples_question_revisions_inserted, graph_tuples_question_revisions_changed, graph_tuples_question_revisions_deleted): it reads the document_blocks rows that hold the copy tuple's from node, the old and new row's own from_kind and from_id, which as its invoker it read under the writer's row security, so a document a raw rename left holding that address in a project the writer does not see kept its revision, and calls question_document_bump for each; it reads those rows as the owner and returns nothing"),
	"project_access_question_revisions":     definer("project_access' two triggers (project_access_question_revisions_written, project_access_question_revisions_changed): it calls question_project_bump with the old and new row's own project_key, a row the writer was allowed to write, and reads no table itself, so the bump it calls writes as the owner whatever the write leaves the writer seeing; it returns nothing"),
	"projects_question_revisions":           definer("projects' trigger (projects_question_revisions_changed), after a change of a project's owner or visibility: it calls question_project_bump with the old and new row's own key, a row the writer was allowed to write, and reads no table itself, so the bump it calls writes as the owner whatever the write leaves the writer seeing; it returns nothing"),
}

// heldFunction is one function of schema public as the catalog holds it.
type heldFunction struct {
	signature string
	definer   bool
	settings  []string
}

// TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole: every function of
// schema public a freshly migrated database holds (pg_proc, no extension's member) is on the
// reviewed list, runs as the list says (prosecdef), and, where it runs as its owner, pins
// search_path to pg_catalog, public (proconfig), so a caller's search_path cannot hand it another
// table; every name on the list is a function the database holds; and every trigger of a table of
// schema public runs a function of schema public the list reviews, or one of pg_catalog.
func TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	rows, err := store.Pool.Query(ctx, `
		select p.proname::text, p.oid::regprocedure::text, p.prosecdef, coalesce(p.proconfig, '{}')
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
			and not exists (select from pg_depend d
				where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		order by 2`)
	if err != nil {
		t.Fatalf("read the functions of schema public: %v", err)
	}
	held := map[string][]heldFunction{}
	for rows.Next() {
		var name string
		var function heldFunction
		if err := rows.Scan(&name, &function.signature, &function.definer, &function.settings); err != nil {
			t.Fatalf("read a function of schema public: %v", err)
		}
		held[name] = append(held[name], function)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the functions of schema public: %v", err)
	}
	if len(held) == 0 {
		t.Fatal("the migrated database holds no function of schema public, so this test compares nothing")
	}

	triggers := map[string][]string{}
	var foreignTriggers []string
	rows, err = store.Pool.Query(ctx, `
		select t.tgname::text, c.relname::text, n.nspname::text, p.proname::text
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_proc p on p.oid = t.tgfoid
		join pg_namespace n on n.oid = p.pronamespace
		where not t.tgisinternal and c.relnamespace = 'public'::regnamespace
		order by 2, 1`)
	if err != nil {
		t.Fatalf("read the triggers of schema public: %v", err)
	}
	for rows.Next() {
		var trigger, table, schema, function string
		if err := rows.Scan(&trigger, &table, &schema, &function); err != nil {
			t.Fatalf("read a trigger of schema public: %v", err)
		}
		switch schema {
		case "public":
			triggers[function] = append(triggers[function], trigger+" on "+table)
		case "pg_catalog":
		default:
			foreignTriggers = append(foreignTriggers, fmt.Sprintf("%s on %s runs %s.%s", trigger, table, schema, function))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the triggers of schema public: %v", err)
	}
	if len(foreignTriggers) > 0 {
		t.Errorf("triggers of schema public run a function of a schema the review does not read: %s", strings.Join(foreignTriggers, "; "))
	}
	runBy := func(name string) string {
		if on := triggers[name]; len(on) > 0 {
			return " (the trigger function of " + strings.Join(on, ", ") + ")"
		}
		return ""
	}

	var unreviewed, absent []string
	for _, name := range slices.Sorted(maps.Keys(held)) {
		reviewed, ok := reviewedFunctionSecurity[name]
		if !ok {
			unreviewed = append(unreviewed, held[name][0].signature+runBy(name))
			continue
		}
		for _, function := range held[name] {
			switch {
			case reviewed.definer && !function.definer:
				t.Errorf("%s%s runs as its invoker, and the review has it run as its owner (security definer): %s", function.signature, runBy(name), reviewed.reason)
			case !reviewed.definer && function.definer:
				t.Errorf("%s%s runs as its owner (security definer), and the review has it run as its invoker: a definer is reviewed with the reason it must see what its caller cannot", function.signature, runBy(name))
			}
			if reviewed.definer && function.definer && !slices.ContainsFunc(function.settings, func(setting string) bool {
				return strings.ReplaceAll(setting, " ", "") == "search_path=pg_catalog,public"
			}) {
				t.Errorf("%s runs as its owner and sets %q for its calls: it must pin search_path = pg_catalog, public, so a caller's search_path cannot hand it a table of another schema", function.signature, function.settings)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(reviewedFunctionSecurity)) {
		if _, ok := held[name]; !ok {
			absent = append(absent, name)
		}
	}
	if len(unreviewed) > 0 {
		t.Errorf("%d functions of schema public are not on the reviewed list (reviewedFunctionSecurity): review each as definer, with its reason, or invoker:\n  %s",
			len(unreviewed), strings.Join(unreviewed, "\n  "))
	}
	if len(absent) > 0 {
		t.Errorf("the reviewed list names %d functions the migrated database does not hold: %s", len(absent), strings.Join(absent, ", "))
	}
}

// readsOnly is the reason a function on reviewedPublicCalls keeps PUBLIC's EXECUTE: it writes no
// table, and it answers only what answers names, which the read login reads itself.
func readsOnly(answers string) string {
	return "it writes no table, and answers " + answers + ", which the read login reads itself"
}

// reviewedPublicCalls is each function of schema public that runs as its owner (security
// definer), is no trigger function and that PUBLIC may call (EXECUTE), by name, with its reason.
// Postgres gives PUBLIC EXECUTE on each function a migration makes, so
// every role may call such a function as its owner, the read login among them, which holds SELECT
// alone. Each function here keeps that grant for two reasons:
//   - It writes no table. It is not volatile (each is stable), which
//     TestTheRequestRoleHoldsExactlyTheGrantsOfEachClass holds, so Postgres runs its
//     statements read-only, and it calls no function that writes.
//   - It answers nothing the read login cannot read itself. A policy's first arm passes every role
//     but dispatch_app (dispatch_request_role, 20261128165628_row_security_functions;
//     dispatch_caller_reads_every_row, 20261129015910_search_candidates), so the read login reads
//     every row of each table these functions read, and every column but people.refresh_token and
//     agent_tokens.token_hash, which none of them reads. Default privileges give the read login
//     SELECT on every column of a new table as soon as its owner makes it, until grants maintenance
//     removes SELECT on any withheld columns.
//
// The rules that the policies call are here, since the read login runs every policy, and so are
// the owner's lookups that dispatch_app calls. A function that runs as its owner and writes a
// table loses PUBLIC's EXECUTE in 20261211150005_dispatch_app_role instead (ownerRunWriters in
// request_pool_test.go calls each), and dispatch_app is granted EXECUTE on it only where a
// function that runs as its invoker calls it under the request role.
var reviewedPublicCalls = map[string]string{
	"dispatch_delivery_frame_limits": readsOnly("whether any project is private and whether a private project or a limited member can require masking, or an explicit read failure; it reads only projects.visibility and people.member_kind"),

	// The rules of the policies: each answers one boolean.
	"session_clause_visible":             readsOnly("whether the viewer passes access.SessionClause for a session, from the session's pairs, its listener record and the private projects"),
	"session_content_visible":            readsOnly("whether the viewer passes access.SessionContentClause for a session, from the session's pairs, ties, reached projects and listener record"),
	"dispatch_sees_project":              readsOnly("whether the viewer sees a project, from that project's key and visibility"),
	"dispatch_going_request_visible":     readsOnly("whether the viewer passes going_requests' rule for a question about a project, from the projects' keys and the viewer's settings"),
	"dispatch_going_request_id_visible":  readsOnly("whether the viewer passes going_requests' rule for the request of an id"),
	"dispatch_repo_visible":              readsOnly("whether the viewer may read a repository, from the issues and projects that resolve to it"),
	"dispatch_session_visible":           readsOnly("whether the viewer passes a session's rule"),
	"dispatch_session_content_visible":   readsOnly("whether the viewer passes the rule of a session's content"),
	"dispatch_party_visible":             readsOnly("whether the viewer passes the rule of a conversation's parties"),
	"dispatch_role_visible":              readsOnly("whether the viewer passes a role's rule, from its held_by tuples and their holders"),
	"dispatch_node_visible":              readsOnly("whether the viewer passes a graph node's rule, from the node's item, a recorded result's own issue and check issue, a role's held_by tuples, a session's pairs and a person's member_kind"),
	"dispatch_tuple_end_visible":         readsOnly("whether the viewer passes the rule of the node an end of a tuple names"),
	"dispatch_broadcast_visible":         readsOnly("whether the viewer passes a broadcast's rule, from the broadcast and its copies"),
	"dispatch_workflow_node_visible":     readsOnly("whether the viewer passes a workflow node's rule, from its part_of tuple and its issue"),
	"dispatch_workflow_tuple_visible":    readsOnly("whether the viewer passes the rule of the workflow nodes a tuple joins"),
	"dispatch_message_visible":           readsOnly("whether the viewer is a party of the conversation of a message on no issue, from the message's node and its thread root"),
	"dispatch_message_row_visible":       readsOnly("whether the viewer passes a message's rule"),
	"dispatch_message_id_visible":        readsOnly("whether the viewer passes the rule of the message of an id"),
	"dispatch_message_source_visible":    readsOnly("whether the viewer sees the project whose text the message of an id carries, from that message's source_project"),
	"dispatch_issue_visible":             readsOnly("whether the viewer sees an issue, from its project"),
	"dispatch_artifact_row_visible":      readsOnly("whether the viewer passes a document's rule"),
	"dispatch_artifact_visible":          readsOnly("whether the viewer passes the rule of the document of an id"),
	"dispatch_issue_or_document_visible": readsOnly("whether the viewer passes the rule of the issue, else the document, a row belongs to"),
	"dispatch_issue_or_repo_visible":     readsOnly("whether the viewer passes a pull request's rule, by its issue or its repository"),
	"dispatch_pull_request_visible":      readsOnly("whether the viewer passes a pull request's rule, from its stored head row or its repository"),
	"dispatch_comment_visible":           readsOnly("whether the viewer passes the rule of the comment of an id"),
	"dispatch_ask_visible":               readsOnly("whether the viewer passes the rule of the ask of an id"),
	"dispatch_event_row_visible":         readsOnly("whether the viewer passes an event's rule, including an ownerless references.published through the document its payload names"),
	"dispatch_event_visible":             readsOnly("whether the viewer passes the rule of the event of an id"),
	"dispatch_check_result_visible":      readsOnly("whether the viewer passes the rule of the check result of an id"),
	"dispatch_priority_tuple_visible":    readsOnly("whether the viewer passes a priority tuple's rule, from both its ends"),
	"dispatch_ref_visible":               readsOnly("whether the viewer passes a reference's rule, from both its ends"),
	"dispatch_embedding_visible":         readsOnly("whether the viewer passes an embedding's rule, from its project or its item"),
	"dispatch_embedding_window_visible":  readsOnly("whether the viewer passes an embedding window state's rule, from its owner"),
	"dispatch_search_record_visible":     readsOnly("whether the viewer passes a search record's rule, from the projects its filters name and the projects of the deployment"),
	"dispatch_search_record_id_visible":  readsOnly("whether the viewer passes the rule of the search record of an id"),

	"dispatch_viewer_project_keys":  readsOnly("the keys of the projects the viewer sees, from its settings and projects' keys and visibility"),
	"dispatch_viewer_projects":      readsOnly("dispatch_viewer_project_keys while dispatch_rule_project_reading answers true, and null otherwise"),
	"dispatch_rule_project_reading": readsOnly("whether copied projects are read, from rule_project_reading's one row, artifact_deletions' row of rule_project_fill and rule_project_earlier_mark's generation"),
	// The candidate functions (form F3): each answers keys of rows its table's policy passes.
	"dispatch_bm25_candidates":   readsOnly("only list, kind, id, rank and written_at of the items passing their canonical policy and graph author reservation before every limit; written_at preserves main's cached document metadata and tie order, while cached text and name never leave the owner query"),
	"dispatch_bm25_matches":      readsOnly("only the kind/id keys of matching visible items, bounded by the typed total cap plus one, never text, name or written_at"),
	"dispatch_bm25_item_matches": readsOnly("only the kind/id of the visible item whose words meet the supplied conditions, never text, name or written_at"),

	"dispatch_issue_matches":          readsOnly("the keys of the issues whose words match a query, of the projects the viewer sees"),
	"dispatch_comment_matches":        readsOnly("the ids of the comments whose words match a query and that comments' policy passes"),
	"dispatch_ask_matches":            readsOnly("the ids of the asks whose words match a query and that asks' policy passes"),
	"dispatch_issue_message_matches":  readsOnly("the ids of the messages on an issue whose words match a query and that messages' policy passes"),
	"dispatch_document_matches":       readsOnly("the ids of the documents whose latest version matches a query and that artifacts' policy passes"),
	"dispatch_text_version_matches":   readsOnly("the keys of the versions of search_text_versions that match a query, begun by a cut, of the projects the viewer sees"),
	"dispatch_open_approval_asks":     readsOnly("the ids of the open approval requests that name a document and that asks' policy passes"),
	"dispatch_person_words_to":        readsOnly("the ids of a session's answers that events' policy passes"),
	"dispatch_person_words_to_at_cut": readsOnly("the ids of a session's answers at a cut that events' policy passes"),
	// The candidate reads of the failed receipts that main's command outcomes list (form F3,
	// 20261207104620).
	"dispatch_session_failed_deliveries":        readsOnly("the ids of the failed message deliveries a session reported since a time that events' policy passes"),
	"dispatch_session_failed_deliveries_at_cut": readsOnly("the ids of the failed message deliveries a session reported since a time and by a cut that events' policy passes"),

	// The owner lookups by visible keys (form F2): each answers keys of the rows that
	// belong to the keys it is given.
	"dispatch_ask_answered_events":        readsOnly("the ids of the ask.answered events of the asks it is given"),
	"dispatch_ask_edit_events":            readsOnly("the ids of the ask.edited events of an ask"),
	"dispatch_ask_opened_event_ids":       readsOnly("the id of the opening event of each ask it is given"),
	"dispatch_block_refs_by_source":       readsOnly("the primary key and kind of each block_refs row from a document to a target"),
	"dispatch_document_anchored_asks":     readsOnly("the ids of the asks anchored to a document"),
	"dispatch_document_anchored_comments": readsOnly("the ids of the comments anchored to a document"),

	"dispatch_document_anchor_target_asks": readsOnly("the ids of asks whose anchor targets a document, regardless of their block document"),

	"dispatch_pull_request_heads_in_repo":    readsOnly("primary keys of open heads of a repository, each passing its head's issue-or-repository rule"),
	"dispatch_merge_bot_queue_head_reads":    readsOnly("primary keys of queue-history rows containing a head, each passing the repository rule"),
	"dispatch_merge_bot_queue_unnamed_reads": readsOnly("primary keys of queue-history rows with unnamed entries, each passing the repository rule"),
	"dispatch_document_version_event":        readsOnly("the id of the event of a visible document version, with its document's policy checked"),
	"dispatch_post_created_event":            readsOnly("one creation-event id of a named post, only where the existing event policy passes it"),
	"dispatch_decision_actor_relations":      readsOnly("opaque actor relation ids of a visible source node, never a session's title or other detail"),
	// The lookups of main's reads through deploys_repository_deployed, events_issue_parent and
	// events_issue_blocked_by (20261206113007, 20261206113010).
	"dispatch_repository_first_deploy": readsOnly("the first deployed_at of a repository's deploys"),
	"dispatch_issues_naming_parent":    readsOnly("the keys of the issues whose whole-issue events at or before a cut name a parent, each event passing events' policy"),
	"dispatch_issues_naming_blocker":   readsOnly("the keys of the issues whose whole-issue events at or before a cut name a target in blocked_by, each event passing events' policy"),

	// The api readers' lookups.
	"dispatch_issue_backlog_move":     readsOnly("the time and actor of an issue's newest move into a parked status, from its events"),
	"dispatch_document_block_anchors": readsOnly("the kind and id of each comment and ask anchored to a document's blocks"),
	"dispatch_session_asks":           readsOnly("the ids of the asks of the sessions it is given that the viewer sees"),
	"dispatch_owner_windows":          readsOnly("the ids of the embedding windows of one kind of a document or an item"),
	"dispatch_session_last_event":     readsOnly("the id of a session's newest event that events' policy passes"),
	"dispatch_person_answer_events":   readsOnly("the ids of a person's ask.answered events that events' policy passes"),
	"dispatch_person_ask_replies":     readsOnly("the ids of a person's replies to asks that comments' policy passes"),
	"dispatch_person_direct_roots":    readsOnly("the ids of the roots of a person's direct conversations that messages' policy passes"),

	// The owner lookup of a session write's advice count.
	"dispatch_session_writes_since_person": readsOnly("the ids of up to 100 of a session's messages, comments and asks on an issue since the issue's newest event by a person"),

	// The results path's lookups.
	"dispatch_pull_request_heads_at_commit":   readsOnly("the repository and number of each stored head at a commit that pull_request_heads' policy passes"),
	"dispatch_pull_request_head_of":           readsOnly("the repository and number of a pull request's stored head where pull_request_heads' policy passes it"),
	"dispatch_pull_request_heads_merged_from": readsOnly("the repository and number of each merged head of a branch that pull_request_heads' policy passes"),
	"dispatch_issue_links_at_url":             readsOnly("the URLs of the external links at the spellings it is given that issue_external_links' policy passes"),

	// The reads at a past time: each answers what a row's own events say of that row at
	// a cut.
	"dispatch_issue_state_at":               readsOnly("the seq, time and payload of an issue's newest whole-issue event at a cut"),
	"dispatch_issue_claim_at":               readsOnly("the seq and claim of an issue's newest claim event at a cut"),
	"dispatch_issue_changed_at":             readsOnly("the latest time of an issue's events at a cut"),
	"dispatch_issue_activity_seq_at":        readsOnly("the newest seq of an issue's events at a cut"),
	"dispatch_project_issues_created_after": readsOnly("how many of a project's issues were created after a cut"),
	"dispatch_project_last_seq_at":          readsOnly("the newest seq of a project's own events at a cut"),
	"dispatch_project_default_assignee_at":  readsOnly("a project's newest default assignee at a cut, and whether a later one exists"),
	"dispatch_project_settings_at":          readsOnly("the payloads of a project's newest project.created or project.updated events at a cut, and whether a later one exists"),
	"dispatch_ask_state_at":                 readsOnly("the id and payload of an ask's newest state event at a cut"),
	"dispatch_ask_state_after":              readsOnly("the type and payload of an ask's first state event after a cut"),
	"dispatch_ask_handed_back_at":           readsOnly("the id of an ask's newest hand-back at a cut"),
	"dispatch_ask_opened_by_session_at":     readsOnly("the session that opened an ask, if a session did, with that event's id and time, at a cut"),
	"dispatch_ask_follows_at":               readsOnly("an ask's follows and unfollows at a cut"),
	"dispatch_ask_events_at":                readsOnly("the id, type, time, payload and actor of each of an ask's state events at a cut"),
	"dispatch_comment_created_at":           readsOnly("the id, time and payload of a comment's creating event at a cut"),
	"dispatch_comment_state_at":             readsOnly("the id and payload of a comment's newest state event at a cut"),
	"dispatch_comment_state_after":          readsOnly("the type and payload of a comment's first state event after a cut"),
	"dispatch_comment_rewrite_after":        readsOnly("the id and time of a comment's first edit or delete after a cut"),
	"dispatch_comment_rewrites_at":          readsOnly("how many of a comment's edits and deletes since a time are at a cut"),
	"dispatch_comment_unchanged_after":      readsOnly("whether every state event of a comment began at or before a cut"),
	"dispatch_message_state_at":             readsOnly("the id and payload of a message's newest state event at a cut"),
	"dispatch_message_rewrite_after":        readsOnly("the id and time of a message's first edit or delete after a cut"),
	"dispatch_message_rewrites_at":          readsOnly("how many of a message's edits and deletes since a time are at a cut"),
	"dispatch_text_version_later_at":        readsOnly("the event_seq of a later version of a version's item begun by a cut"),

	// Copied-project read-only helpers and correlated owner readers.
	"dispatch_rule_project_own_copy_update":   readsOnly("whether the current transaction recorded a copy-only fill or upkeep marker for the named table and row key, from rule_project_fill and rule_project_own_updates"),
	"dispatch_message_party_visible":          readsOnly("whether the viewer satisfies conversation party visibility for the named message"),
	"dispatch_node_source_visible":            readsOnly("whether the named message or exact parsed block owner passes its current ownership branch, using the caller's cached viewer-project set and conditional source fact"),
	"dispatch_result_missing_visible":         readsOnly("whether the viewer sees the missing check_results issue when one result copy is empty"),
	"dispatch_event_session_visible":          readsOnly("whether the viewer satisfies session content visibility for the named ownerless event"),
	"dispatch_block_address_visible":          readsOnly("whether the viewer sees any document holding the named block address, using the statement-cached viewer projects set"),
	"dispatch_ref_from_visible":               readsOnly("whether the viewer sees the from-end of a refs row whose from copy is empty"),
	"dispatch_ref_to_visible":                 readsOnly("whether the viewer sees the to-end of a refs row whose to copy is empty, using the statement-cached viewer projects set"),
	"dispatch_bm25_item_matches_for_projects": readsOnly("the kind and id of the matching search_items row that passes copied-project or base visibility using the caller's statement-cached viewer projects set"),
	"dispatch_comment_delivery_at":            readsOnly("the id and payload of a comment delivery attempt's newest receipt at a cut"),
	"dispatch_message_delivery_at":            readsOnly("the id and payload of a message delivery attempt's newest receipt at a cut"),
	"dispatch_artifact_renamed_after":         readsOnly("the name that a document's first rename after a cut replaced"),
	"dispatch_artifact_last_seq_at":           readsOnly("the newest seq of a document's own events at a cut"),
	"dispatch_artifact_first_retirement":      readsOnly("the role recorded by a document's first retirement event on its owner"),
	"dispatch_artifact_retirement_at":         readsOnly("the time and payload of a document's newest retirement event at a cut on its owner"),
	"dispatch_artifact_deletes_at":            readsOnly("the ids of one document's artifact.removed events at a cut"),
	"dispatch_artifact_deletion_at":           readsOnly("the type, time and actor of one document's newest delete/restore event at a cut"),
}

// TestTheConversationRulesFailClosedAndFoldTheStoredLogin: dispatch_party_visible
// answers false for a party list that holds a NULL party, as for any party the viewer does not
// see, with no viewer setting at all (every reader at its fail-closed default) and for an open
// viewer of a deployment that holds a private project; and dispatch_broadcast_visible folds the
// stored author's login (dispatch_canonical_login) before it compares it with the viewer's person,
// as the message rule does, so a limited member reads its own broadcast whose author was stored
// in another spelling. Each row runs as dispatch_app in a transaction it rolls back.
func TestTheConversationRulesFailClosedAndFoldTheStoredLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	answer := func(t *testing.T, settings map[string]string, setup, statement string, args ...any) bool {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if setup != "" {
			if _, err := tx.Exec(ctx, setup); err != nil {
				t.Fatalf("seed (%s): %v", setup, err)
			}
		}
		for name, value := range settings {
			if _, err := tx.Exec(ctx, `select set_config($1, $2, true)`, name, value); err != nil {
				t.Fatalf("set %s: %v", name, err)
			}
		}
		if _, err := tx.Exec(ctx, `select set_config('role', $1, true)`, requestRole); err != nil {
			t.Fatalf("set the role %s: %v", requestRole, err)
		}
		var got bool
		if err := tx.QueryRow(ctx, statement, args...).Scan(&got); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return got
	}
	openPrivate := map[string]string{"dispatch.viewer_person": "bob@example.com", "dispatch.viewer_open": "true", "dispatch.viewer_private": "true"}
	for _, row := range []struct {
		name     string
		settings map[string]string
		parties  string
		want     bool
	}{
		{"a_null_party_with_no_setting", nil, `array[null::text]`, false},
		{"a_null_party_beside_a_person_to_an_open_viewer_while_a_project_is_private", openPrivate, `array['person:dave@example.com', null::text]`, false},
		{"a_null_party_to_an_open_viewer_while_a_project_is_private", openPrivate, `array[null::text]`, false},
		{"a_person_party_to_an_open_viewer_while_a_project_is_private", openPrivate, `array['person:dave@example.com']`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := answer(t, row.settings, "", `select dispatch_party_visible(`+row.parties+`)`); got != row.want {
				t.Errorf("dispatch_party_visible(%s) = %t under %v, want %t: a NULL party is one the viewer does not see", row.parties, got, row.settings, row.want)
			}
		})
	}
	t.Run("a_limited_members_own_broadcast_stored_in_another_spelling", func(t *testing.T) {
		const broadcast = "00000000-0000-4000-8000-0000000000b1"
		const author = `{"kind": "user", "id": " Lena@Example.com "}`
		seed := `insert into broadcasts (id, author, body, delivery) values ('` + broadcast + `', '` + author + `', 'A note to every session.', 'btw')`
		const rule = `select dispatch_broadcast_visible($1::uuid, $2::jsonb)`
		limited := map[string]string{"dispatch.viewer_person": "lena@example.com", "dispatch.viewer_open": "false", "dispatch.viewer_private": "true"}
		if got := answer(t, limited, seed, rule, broadcast, author); !got {
			t.Errorf("lena, a limited member, does not read her own broadcast whose author is stored as %s: the rule compares the stored login unfolded", author)
		}
		if got := answer(t, limited, "", rule, broadcast, author); !got {
			t.Errorf("lena does not pass the insert of her own broadcast, whose author names her as %s: the rule compares the new row's login unfolded", author)
		}
		other := map[string]string{"dispatch.viewer_person": "liam@example.com", "dispatch.viewer_open": "false", "dispatch.viewer_private": "true"}
		if got := answer(t, other, seed, rule, broadcast, author); got {
			t.Errorf("liam, a limited member who did not send it, reads lena's broadcast")
		}
	})
}

// The reviewed candidate interface exposes no cached searchable columns. written_at is the
// cached document timestamp, not a live substitute; the catalog grant check keeps the renderer private.
func TestBM25CandidateInterfaceKeepsTheProjectionPrivate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	const inputs = "(text,text[],text,text,text,timestamptz,timestamptz,jsonb,text,text[],integer,integer,text[])"
	const candidate = "public.dispatch_bm25_candidates" + inputs
	var names []string
	var stable, definer bool
	if err := database.Pool.QueryRow(ctx, `
		select proargnames[pronargs + 1:array_length(proargnames, 1)], provolatile = 's', prosecdef
		from pg_proc where oid = $1::regprocedure`, candidate).Scan(&names, &stable, &definer); err != nil {
		t.Fatal(err)
	}
	if want := []string{"list", "kind", "id", "rank", "written_at"}; !slices.Equal(names, want) || !stable || !definer {
		t.Errorf("candidate outputs %v, stable=%t, definer=%t; want only %v from a stable owner read",
			names, stable, definer, want)
	}
}
