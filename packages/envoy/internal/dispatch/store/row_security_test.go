package store

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// rlsCatalogTable is what the catalog holds of one table of schema public: whether row security is
// on and whether it is forced, the table it is a partition of ("" for none), and its policies by
// name.
type rlsCatalogTable struct {
	rowSecurity, forced bool
	parent              string
	policies            map[string]rlsCatalogPolicy
}

// rlsCatalogPolicy is one policy as pg_policy holds it: its command (polcmd: * for all commands, r
// for select), whether it is permissive, the roles it names (public for PUBLIC), and its using and
// with check expressions as pg_get_expr prints them ("" for none).
type rlsCatalogPolicy struct {
	command    string
	permissive bool
	roles      []string
	using      string
	check      string
}

// rlsPolicyCall is a policy expression read as one call: the function of schema public it calls,
// the columns it passes, and whether it negates the call.
type rlsPolicyCall struct {
	negated  bool
	function string
	args     []string
}

func (c rlsPolicyCall) String() string {
	call := "public." + c.function + "(" + strings.Join(c.args, ", ") + ")"
	if c.negated {
		return "not " + call
	}
	return call
}

func (c rlsPolicyCall) equal(other rlsPolicyCall) bool {
	return c.negated == other.negated && c.function == other.function && slices.Equal(c.args, other.args)
}

// TestEveryTableIsClassedForRowSecurity: every table of schema public in a freshly migrated
// database, with a project made and EnsureMeaningVectorPartitions run so that a per-project
// partition of meaning_vectors exists, is in exactly one class of RowSecurityClasses, and every
// name there is such a table; a partition the list does not name takes its parent's class, and one
// it names is in its parent's class. Each table whose class is not N, partitions included, has row
// security on and not forced (the table's owner, which the release before this one runs as, meets
// no policy) and exactly the three policies slice 1a's migrations make, read from pg_policy:
// viewer, permissive, for all commands, to dispatch_app alone, using and checking the table's rule
// wrapper over the columns the list names while its entry's Live is nil, and the predicate Live
// records, compared as normalizedPredicate prints both, once its flip slice sets Live; other_roles,
// permissive, for all commands, to public, using and checking not dispatch_request_role(); and
// limited_reader, restrictive, for select, to LimitedReaderRole, using the table's limited wrapper
// over the same columns. Each table of class N has row security off, no policy and no Live. Each
// Live names one of the policy forms (rlsLiveForms). An entry with no reason, or one whose reason
// starts with UNREVIEWED, fails until a review gives it one.
func TestEveryTableIsClassedForRowSecurity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)

	// A project's partition of meaning_vectors, made as the server makes one: the project, then the
	// maintenance pass that attaches its partition. The pass logs a failed attach and returns nil,
	// so the partition's presence is read back before anything is compared.
	const partitionProject = "RLSPART"
	if _, err := database.Pool.Exec(ctx, `insert into public.projects (key, name, default_assignee) values ($1, 'Row security partition', 'alice@example.test')`, partitionProject); err != nil {
		t.Fatalf("make project %s: %v", partitionProject, err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("attach project %s's partition of meaning_vectors: %v", partitionProject, err)
	}
	var partition string
	var attached bool
	if err := database.Pool.QueryRow(ctx, `
		select public.meaning_vectors_partition_name($1::text), exists (
			select from pg_catalog.pg_inherits h join pg_catalog.pg_class c on c.oid = h.inhrelid
			where h.inhparent = 'public.meaning_vectors'::regclass and c.relnamespace = 'public'::regnamespace
				and c.relname = public.meaning_vectors_partition_name($1::text))`, partitionProject).Scan(&partition, &attached); err != nil {
		t.Fatalf("read project %s's partition of meaning_vectors: %v", partitionProject, err)
	}
	if !attached {
		t.Fatalf("EnsureMeaningVectorPartitions attached no partition %s for project %s (it logs a failed attach and returns nil), so this test would check no per-project partition", partition, partitionProject)
	}

	catalog := readRowSecurityCatalog(t, database)
	if _, ok := catalog[partition]; !ok {
		t.Fatalf("the catalog read holds no table %s, the partition EnsureMeaningVectorPartitions attached", partition)
	}
	classOf := func(name string) (RowSecurityTable, string, bool) { return rlsClassOf(catalog, name) }

	var unreviewed, missing []string
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		entry := RowSecurityClasses[name]
		if entry.Class != RowSecurityNone && entry.Class != RowSecurityOwnerOnly && RowSecurityClassLetters[entry.Class] == "" {
			t.Errorf("store.RowSecurityClasses puts %s in unknown class %q", name, entry.Class)
		}
		if live := entry.Live; live != nil {
			switch {
			case entry.Class == RowSecurityNone || entry.Class == RowSecurityOwnerOnly:
				t.Errorf("store.RowSecurityClasses gives %s, of class %s, a Live policy, where the class has no policy", name, entry.Class)
			case !rlsLiveForms[live.Form]:
				t.Errorf("store.RowSecurityClasses gives %s the Live form %q, which is none of %s", name, live.Form, strings.Join(slices.Sorted(maps.Keys(rlsLiveForms)), ", "))
			}
		}
		switch reason := strings.TrimSpace(entry.Reason); {
		case reason == "":
			t.Errorf("store.RowSecurityClasses puts %s in class %s with no reason", name, entry.Class)
		case strings.HasPrefix(reason, "UNREVIEWED"):
			unreviewed = append(unreviewed, fmt.Sprintf("%s (class %s)", name, entry.Class))
		}
		if _, ok := catalog[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(unreviewed) > 0 {
		t.Errorf("store.RowSecurityClasses holds %d entries whose reason is still UNREVIEWED; review each and write its reason: %s", len(unreviewed), strings.Join(unreviewed, ", "))
	}
	if len(missing) > 0 {
		t.Errorf("store.RowSecurityClasses classes %d names that are no table of schema public after every migration: %s", len(missing), strings.Join(missing, ", "))
	}

	var unclassed []string
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		held := catalog[name]
		entry, by, ok := classOf(name)
		if !ok {
			unclassed = append(unclassed, name)
			continue
		}
		label := fmt.Sprintf("%s (class %s)", name, entry.Class)
		if by != name {
			label = fmt.Sprintf("%s (class %s, its parent %s's)", name, entry.Class, by)
		}
		var problems []string
		if held.parent != "" {
			if parent, parentBy, parentOK := classOf(held.parent); parentOK && parent.Class != entry.Class {
				problems = append(problems, fmt.Sprintf("it is a partition of %s, which store.RowSecurityClasses puts in class %s (as %s): a partition takes its parent's class", held.parent, parent.Class, parentBy))
			}
		}
		if entry.Class == RowSecurityNone {
			if held.rowSecurity {
				problems = append(problems, "row security is on (relrowsecurity), where class N keeps it off")
			}
			if len(held.policies) > 0 {
				problems = append(problems, "it holds the policies "+strings.Join(slices.Sorted(maps.Keys(held.policies)), ", ")+", where class N has none")
			}
		} else if entry.Class == RowSecurityOwnerOnly {
			if !held.rowSecurity || held.forced || len(held.policies) != 0 {
				problems = append(problems, "owner-only table must have non-forced row security with no policies")
			}
		} else {
			problems = append(problems, rowSecurityPolicyProblems(held, entry, by)...)
		}
		if len(problems) > 0 {
			t.Errorf("%s: %s", label, strings.Join(problems, "; "))
		}
	}
	if len(unclassed) > 0 {
		t.Errorf("schema public holds %d tables that store.RowSecurityClasses does not class; give each its class and its reason in row_security_classes.go: %s", len(unclassed), strings.Join(unclassed, ", "))
	}
}

// TestEveryPublicViewHasItsSecurityInvokerSetting tracks whether each view reads as
// its owner or its caller. An owner-rights view can read past its tables' row security.
func TestEveryPublicViewHasItsSecurityInvokerSetting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)

	expected := map[string]struct {
		securityInvoker bool
		extension       string
	}{
		"public.graph_edges":                     {securityInvoker: false},
		"public.merge_window_current_file_lists": {securityInvoker: false},
		"public.pg_stat_statements":              {securityInvoker: false, extension: "pg_stat_statements"},
		"public.pg_stat_statements_info":         {securityInvoker: false, extension: "pg_stat_statements"},
	}
	var statsInPublic bool
	if err := db.Pool.QueryRow(ctx, `
		select exists (select from pg_catalog.pg_extension
			where extname = 'pg_stat_statements' and extnamespace = 'public'::regnamespace)`).Scan(&statsInPublic); err != nil {
		t.Fatalf("check whether pg_stat_statements is installed in public: %v", err)
	}

	rows, err := db.Pool.Query(ctx, `
		select pg_catalog.format('%I.%I', 'public', c.relname),
			coalesce((select option_value::boolean from pg_catalog.pg_options_to_table(c.reloptions)
				where option_name = 'security_invoker'), false),
			coalesce((select e.extname::text from pg_catalog.pg_depend d
				join pg_catalog.pg_extension e on e.oid = d.refobjid
				where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid
					and d.objsubid = 0 and d.refclassid = 'pg_catalog.pg_extension'::regclass
					and d.deptype = 'e'), '')
		from pg_catalog.pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'v'
		order by c.relname`)
	if err != nil {
		t.Fatalf("read public views: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, extension string
		var securityInvoker bool
		if err := rows.Scan(&name, &securityInvoker, &extension); err != nil {
			t.Fatalf("scan a public view: %v", err)
		}
		want, ok := expected[name]
		if !ok {
			t.Errorf("%s: public view is not listed with a security_invoker setting", name)
			continue
		}
		if extension != want.extension {
			t.Errorf("%s: extension = %q, want %q", name, extension, want.extension)
		}
		if securityInvoker != want.securityInvoker {
			t.Errorf("%s: security_invoker = %t, want %t", name, securityInvoker, want.securityInvoker)
		}
		delete(expected, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read public views: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(expected)) {
		if expected[name].extension == "" || statsInPublic {
			t.Errorf("%s: expected public view is missing", name)
		}
	}
}

// A fresh database and an already partitioned deployment both need the three W policies on the
// parent and on tables a reader can name directly. A retired legacy table is not recreated.
func TestTextTreeRowSecurityAgreesInBothMigrationOrders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("fresh", func(t *testing.T) {
		t.Parallel()
		db := openTestStore(t)
		requireTextTreeRowSecurity(t, db, "text_trees", "")
		requireTextTreeRowSecurity(t, db, "text_trees_legacy", "text_trees")
	})
	t.Run("fresh-with-baseline", func(t *testing.T) {
		t.Parallel()
		db := openEmptyTestStore(t)
		if err := db.Migrate(ctx); err != nil {
			t.Fatalf("migrate an empty database with the full set: %v", err)
		}
		requireTextTreeRowSecurity(t, db, "text_trees", "")
		requireTextTreeRowSecurity(t, db, "text_trees_legacy", "text_trees")
	})
	for _, tc := range []struct {
		name         string
		retireLegacy bool
		migrate      func(*Store, context.Context) error
	}{
		{"deployed/legacy-retired=false", false, (*Store).Migrate},
		{"deployed/legacy-retired=true", true, (*Store).Migrate},
		{"deployed/serving", false, (*Store).MigrateForServing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := openEmptyTestStore(t)
			base, _ := changeBaseMigrations(t)
			if err := db.MigrateSet(ctx, base); err != nil {
				t.Fatalf("migrate deployed main: %v", err)
			}
			if tc.retireLegacy {
				insertTextTrees(t, db, 0, 1, "retired")
				dropped, skipped, err := DropTextTreePartitionsBelow(ctx, db.Pool, 1)
				if err != nil || !slices.Equal(dropped, []string{"text_trees_legacy"}) || len(skipped) != 0 {
					t.Fatalf("retire legacy: dropped %v skipped %v error %v", dropped, skipped, err)
				}
			} else {
				insertTextTrees(t, db, 0, 1, "kept")
			}
			// Use the preceding release's DDL, not this binary's ensure: the deployed
			// partition exists without policies when 1a arrives.
			if _, err := db.Pool.Exec(ctx, `
				create table public.text_trees_v12 (like public.text_trees including all);
				alter table public.text_trees attach partition public.text_trees_v12 for values from (12) to (13)`); err != nil {
				t.Fatalf("create the preceding release's partition: %v", err)
			}
			insertTextTrees(t, db, 12, 1, "deployed")
			before := readRowSecurityCatalog(t, db)["text_trees_v12"]
			if before.parent != "text_trees" || before.rowSecurity || len(before.policies) != 0 {
				t.Fatalf("control: deployed partition was not attached without row security: %+v", before)
			}
			if err := tc.migrate(db, ctx); err != nil {
				t.Fatalf("upgrade the deployed schema: %v", err)
			}
			requireTextTreeRowSecurity(t, db, "text_trees", "")
			if tc.retireLegacy {
				if _, exists := readRowSecurityCatalog(t, db)["text_trees_legacy"]; exists {
					t.Error("the upgrade recreated the retired legacy partition")
				}
			} else {
				requireTextTreeRowSecurity(t, db, "text_trees_legacy", "text_trees")
				if got := countAtVersion(t, db, 0); got != 1 {
					t.Errorf("legacy version has %d rows after upgrade, want 1", got)
				}
			}
			requireTextTreeRowSecurity(t, db, "text_trees_v12", "text_trees")
			// A child can appear after Migrate. The boot/fill ensure finds it from the
			// catalog even when its name and range differ from the version it ensures.
			if _, err := db.Pool.Exec(ctx, `
				create table public.text_tree_roll_child (like public.text_trees including all);
				alter table public.text_trees attach partition public.text_tree_roll_child for values from (13) to (14)`); err != nil {
				t.Fatalf("attach a child during the roll: %v", err)
			}
			ensure(t, db, 12)
			requireTextTreeRowSecurity(t, db, "text_tree_roll_child", "text_trees")
			if got := countAtVersion(t, db, 12); got != 1 {
				t.Errorf("deployed version has %d rows after upgrade, want 1", got)
			}
		})
	}
}

func TestTextTreeRowSecurityIsInstalledOnCreateAndReattach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	const version, child = 1201, "text_trees_v1201"
	// Use the request path, not the off-request repair pass.
	if err := InsertTextTrees(ctx, db.Pool, version, func(ctx context.Context) error {
		_, err := db.Pool.Exec(ctx, `insert into public.text_trees (sum, mode, version, tree)
			values (sha256('future'), 0, $1, '\x7b7d')`, version)
		return err
	}); err != nil {
		t.Fatalf("make and write the future partition: %v", err)
	}
	requireTextTreeRowSecurity(t, db, child, "text_trees")

	// A partition left pending by the preceding release may have no policies at all. Remove
	// one policy to also prove that a reattach can complete a partial set without duplicating it.
	if _, err := db.Pool.Exec(ctx, `drop policy limited_reader on public.text_trees_v1201`); err != nil {
		t.Fatalf("remove the policy the reattach must install: %v", err)
	}
	leaveDetachPending(t, db, child)
	pending := partitionNamed(t, db, child)
	if err := attachPendingTextTreePartitionAgain(ctx, db.Pool, pending); err != nil {
		t.Fatalf("reattach the pending partition: %v", err)
	}
	requireTextTreeRowSecurity(t, db, child, "text_trees")
	if got := countAtVersion(t, db, version); got != 1 {
		t.Errorf("reattached version has %d rows, want 1", got)
	}
}

func requireTextTreeRowSecurity(t *testing.T, db *Store, name, parent string) {
	t.Helper()
	held, ok := readRowSecurityCatalog(t, db)[name]
	if !ok || held.parent != parent {
		t.Fatalf("%s: exists %t, parent %q, want present with parent %q", name, ok, held.parent, parent)
	}
	if problems := rowSecurityPolicyProblems(held, RowSecurityTable{Class: RowSecurityWithheld}, "text_trees"); len(problems) > 0 {
		t.Fatalf("%s: %s", name, strings.Join(problems, "; "))
	}
}

// rowSecurityPolicyProblems says how a table of a class other than N differs from what slice 1a's
// migrations make of it, or, where its entry's Live is set, from the viewer policy Live records, by
// the entry the list classes it by, held under the name by.
func rowSecurityPolicyProblems(held rlsCatalogTable, entry RowSecurityTable, by string) []string {
	rule, limited, ok := RowSecurityRuleOf(by)
	if !ok {
		return []string{fmt.Sprintf("store.RowSecurityRuleOf(%q) names no wrapper for its class %s", by, entry.Class)}
	}
	var problems []string
	if !held.rowSecurity {
		problems = append(problems, "row security is off (relrowsecurity false), so no policy holds dispatch_app or the read login")
	}
	if held.forced {
		problems = append(problems, "row security is forced (relforcerowsecurity true), so the table's owner, which the release before this one runs as, meets its policies")
	}
	for _, name := range slices.Sorted(maps.Keys(held.policies)) {
		if name != "viewer" && name != "other_roles" && name != "limited_reader" {
			problems = append(problems, "it holds a policy named "+name+", which is none of viewer, other_roles and limited_reader")
		}
	}
	args := rlsRegistryArgs(entry.Args)
	viewerCall := rlsPolicyCall{function: rule, args: args}
	otherCall := rlsPolicyCall{negated: true, function: "dispatch_request_role"}
	limitedCall := rlsPolicyCall{function: limited, args: args}
	for _, want := range []struct {
		name       string
		command    string
		permissive bool
		role       string
		using      rlsPolicyCall
		check      *rlsPolicyCall
	}{
		{"viewer", "*", true, RequestRole, viewerCall, &viewerCall},
		{"other_roles", "*", true, "public", otherCall, &otherCall},
		{"limited_reader", "r", false, LimitedReaderRole, limitedCall, nil},
	} {
		policy, ok := held.policies[want.name]
		if !ok {
			problems = append(problems, "it holds no policy named "+want.name)
			continue
		}
		if policy.command != want.command {
			problems = append(problems, fmt.Sprintf("policy %s is for %s (polcmd %q), want %s", want.name, rlsCommand(policy.command), policy.command, rlsCommand(want.command)))
		}
		if policy.permissive != want.permissive {
			problems = append(problems, fmt.Sprintf("policy %s is %s, want %s", want.name, rlsPolicyKind(policy.permissive), rlsPolicyKind(want.permissive)))
		}
		if !slices.Equal(policy.roles, []string{want.role}) {
			problems = append(problems, fmt.Sprintf("policy %s names the roles %v, want %s alone", want.name, policy.roles, want.role))
		}
		if want.name == "viewer" && entry.Live != nil {
			// A table its flip slice has given its policy uses and checks the predicate Live records.
			for _, clause := range []struct{ name, expression string }{{"using", policy.using}, {"with check", policy.check}} {
				if normalizedPredicate(clause.expression) != normalizedPredicate(entry.Live.Predicate) {
					problems = append(problems, fmt.Sprintf("policy viewer's %s expression is %q, want %q (the Live field of store.RowSecurityClasses' entry %s)", clause.name, clause.expression, entry.Live.Predicate, by))
				}
			}
			continue
		}
		problems = append(problems, rlsExpressionProblems(want.name, "using", policy.using, &want.using)...)
		problems = append(problems, rlsExpressionProblems(want.name, "with check", policy.check, want.check)...)
	}
	return problems
}

// rlsExpressionProblems compares a policy's using or with check expression, as pg_get_expr prints
// it, with the call it should be, or with none where want is nil.
func rlsExpressionProblems(policy, clause, expression string, want *rlsPolicyCall) []string {
	if want == nil {
		if expression != "" {
			return []string{fmt.Sprintf("policy %s has the %s expression %s, want none", policy, clause, expression)}
		}
		return nil
	}
	got, ok := readPolicyCall(expression)
	if !ok {
		return []string{fmt.Sprintf("policy %s's %s expression is %q, want %s", policy, clause, expression, want)}
	}
	if !got.equal(*want) {
		return []string{fmt.Sprintf("policy %s's %s expression is %q, which calls %s, want %s (the wrapper and the columns store.RowSecurityClasses names)", policy, clause, expression, got, want)}
	}
	return nil
}

func rlsCommand(command string) string {
	switch command {
	case "*":
		return "all commands"
	case "r":
		return "select"
	case "a":
		return "insert"
	case "w":
		return "update"
	case "d":
		return "delete"
	}
	return "command " + command
}

func rlsPolicyKind(permissive bool) string {
	if permissive {
		return "permissive"
	}
	return "restrictive"
}

// rlsRegistryArgs is the column list of a RowSecurityTable's Args, nil where it names none.
func rlsRegistryArgs(args string) []string {
	var columns []string
	for column := range strings.SplitSeq(args, ",") {
		if column = strings.TrimSpace(column); column != "" {
			columns = append(columns, column)
		}
	}
	return columns
}

// rlsLiveForms is each form a RowSecurityPolicy's Form may name.
var rlsLiveForms = map[string]bool{
	"keyed": true, "keyed link": true, "owner": true, "owner link": true, "search records": true, "repository": true,
}

// readRowSecurityCatalog reads each table of schema public (relkind r or p, partitions included),
// with its row security, the table it is a partition of, and its policies.
func readRowSecurityCatalog(t *testing.T, database *Store) map[string]rlsCatalogTable {
	t.Helper()
	ctx := context.Background()
	catalog := map[string]rlsCatalogTable{}
	func() {
		rows, err := database.Pool.Query(ctx, `
			select c.relname::text, c.relrowsecurity, c.relforcerowsecurity,
				coalesce((select parent.relname::text from pg_catalog.pg_inherits i
					join pg_catalog.pg_class parent on parent.oid = i.inhparent
					where i.inhrelid = c.oid and c.relispartition), '')
			from pg_catalog.pg_class c
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`)
		if err != nil {
			t.Fatalf("read the tables of schema public: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			table := rlsCatalogTable{policies: map[string]rlsCatalogPolicy{}}
			if err := rows.Scan(&name, &table.rowSecurity, &table.forced, &table.parent); err != nil {
				t.Fatalf("read a table of schema public: %v", err)
			}
			catalog[name] = table
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the tables of schema public: %v", err)
		}
	}()
	if len(catalog) == 0 {
		t.Fatal("the migrated database holds no table of schema public, so this test compares nothing")
	}
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text, p.polname::text, p.polcmd::text, p.polpermissive,
			array(select case when r.grantee = 0 then 'public' else r.grantee::regrole::text end
				from unnest(p.polroles) as r (grantee) order by 1),
			coalesce(pg_catalog.pg_get_expr(p.polqual, p.polrelid), ''),
			coalesce(pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid), '')
		from pg_catalog.pg_policy p
		join pg_catalog.pg_class c on c.oid = p.polrelid
		where c.relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read the policies of schema public: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, name string
		var policy rlsCatalogPolicy
		if err := rows.Scan(&table, &name, &policy.command, &policy.permissive, &policy.roles, &policy.using, &policy.check); err != nil {
			t.Fatalf("read a policy of schema public: %v", err)
		}
		held, ok := catalog[table]
		if !ok {
			t.Errorf("policy %s is on %s, which is no table of schema public (relkind r or p)", name, table)
			continue
		}
		held.policies[name] = policy
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the policies of schema public: %v", err)
	}
	return catalog
}

// rlsClassOf answers the entry the registry classes a table of catalog by, and the name it holds
// that entry under: the table's own, or, for a partition the registry does not name, its nearest
// ancestor's (a partition takes its parent's class).
func rlsClassOf(catalog map[string]rlsCatalogTable, name string) (RowSecurityTable, string, bool) {
	for range len(catalog) + 1 {
		if entry, ok := RowSecurityClasses[name]; ok {
			return entry, name, true
		}
		held, ok := catalog[name]
		if !ok || held.parent == "" {
			return RowSecurityTable{}, "", false
		}
		name = held.parent
	}
	return RowSecurityTable{}, "", false
}

// readPolicyCall reads expression, as pg_get_expr prints a policy's using or with check
// expression, as one call of a function of schema public, negated or not, whose arguments are
// columns. It removes what Postgres adds when it prints an expression back: enclosing parentheses,
// the schema of a function that is not on the search_path, the implicit cast of a column to its
// parameter's type, and an identifier's quotes. ok is false for any other shape.
func readPolicyCall(expression string) (rlsPolicyCall, bool) {
	var call rlsPolicyCall
	text := withoutEnclosingParens(strings.TrimSpace(expression))
	if len(text) > 4 && strings.EqualFold(text[:4], "not ") {
		call.negated = true
		text = withoutEnclosingParens(strings.TrimSpace(text[4:]))
	}
	open := strings.IndexByte(text, '(')
	if open <= 0 || closingParen(text, open) != len(text)-1 {
		return rlsPolicyCall{}, false
	}
	call.function = strings.TrimPrefix(strings.TrimSpace(text[:open]), "public.")
	if call.function == "" || strings.ContainsAny(call.function, ` ,."`) {
		return rlsPolicyCall{}, false
	}
	if inner := strings.TrimSpace(text[open+1 : len(text)-1]); inner != "" {
		for _, arg := range splitTopLevel(inner) {
			call.args = append(call.args, bareColumn(arg))
		}
	}
	return call, true
}

// closingParen is the index of the parenthesis that closes the one text opens at open, or -1. It
// skips quoted literals and identifiers.
func closingParen(text string, open int) int {
	depth := 0
	var quote byte
	for i := open; i < len(text); i++ {
		switch c := text[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// withoutEnclosingParens is text without each pair of parentheses that encloses all of it.
func withoutEnclosingParens(text string) string {
	for strings.HasPrefix(text, "(") && closingParen(text, 0) == len(text)-1 {
		text = strings.TrimSpace(text[1 : len(text)-1])
	}
	return text
}

// splitTopLevel splits text at each comma outside parentheses and quotes.
func splitTopLevel(text string) []string {
	var parts []string
	depth, start := 0, 0
	var quote byte
	for i := range len(text) {
		switch c := text[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ',' && depth == 0:
			parts = append(parts, text[start:i])
			start = i + 1
		}
	}
	return append(parts, text[start:])
}

// bareColumn is a printed argument without its enclosing parentheses, its casts and its quotes:
// (key)::text is key.
func bareColumn(arg string) string {
	for {
		arg = withoutEnclosingParens(strings.TrimSpace(arg))
		cast := -1
		depth := 0
		var quote byte
		for i := 0; i+1 < len(arg); i++ {
			switch c := arg[i]; {
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '\'' || c == '"':
				quote = c
			case c == '(':
				depth++
			case c == ')':
				depth--
			case c == ':' && arg[i+1] == ':' && depth == 0:
				cast = i
				i++
			}
		}
		if cast < 0 {
			break
		}
		arg = arg[:cast]
	}
	if len(arg) >= 2 && arg[0] == '"' && arg[len(arg)-1] == '"' {
		arg = strings.ReplaceAll(arg[1:len(arg)-1], `""`, `"`)
	}
	return arg
}

// normalizedRuleBody is a function body (pg_proc.prosrc) in lower case, its runs of white space
// made one space, without a trailing semicolon.
func normalizedRuleBody(body string) string {
	return strings.TrimSuffix(strings.Join(strings.Fields(strings.ToLower(body)), " "), ";")
}

// rlsWrapperCall finds each wrapper a policy expression calls, by its name, with or without the
// schema pg_get_expr may print before it.
var rlsWrapperCall = regexp.MustCompile(`\b(dispatch_(?:limited_)?rule_[a-z0-9_]+)\s*\(`)

// rlsDropSlices is each slice store.RowSecurityWrapperDrops may name: a flip slice, 2 to 10; a
// removal slice, rm1 to rm3; slice 11; or "" for a wrapper no slice drops.
var rlsDropSlices = map[string]bool{
	"": true, "2": true, "3": true, "4": true, "5": true, "6": true, "7": true, "8": true, "9": true, "10": true,
	"rm1": true, "rm2": true, "rm3": true, "11": true,
}

// rlsHeldWrapper is one wrapper as pg_proc holds it: its body, its language, its volatility and
// parallel marking (pg_proc's letters), whether it runs as its owner, and how many functions of
// schema public carry its name.
type rlsHeldWrapper struct {
	body, language, volatility, parallel string
	definer                              bool
	overloads                            int
}

// readRuleWrappers reads each function of schema public named dispatch_rule_* or
// dispatch_limited_rule_*, by name. A read that finds none fails t, so no caller compares nothing.
func readRuleWrappers(t *testing.T, database *Store) map[string]rlsHeldWrapper {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select p.proname::text, p.prosrc, l.lanname::text, p.prosecdef, p.provolatile::text, p.proparallel::text
		from pg_catalog.pg_proc p
		join pg_catalog.pg_language l on l.oid = p.prolang
		where p.pronamespace = 'public'::regnamespace and p.proname ~ '^dispatch_(limited_)?rule_'`)
	if err != nil {
		t.Fatalf("read the rule wrappers of schema public: %v", err)
	}
	defer rows.Close()
	held := map[string]rlsHeldWrapper{}
	for rows.Next() {
		var name string
		var wrapper rlsHeldWrapper
		if err := rows.Scan(&name, &wrapper.body, &wrapper.language, &wrapper.definer, &wrapper.volatility, &wrapper.parallel); err != nil {
			t.Fatalf("read a rule wrapper of schema public: %v", err)
		}
		wrapper.overloads = held[name].overloads + 1
		held[name] = wrapper
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rule wrappers of schema public: %v", err)
	}
	if len(held) == 0 {
		t.Fatal("schema public holds no function named dispatch_rule_* or dispatch_limited_rule_*, so this test compares nothing")
	}
	return held
}

// rlsWrapperClasses is the class whose wrapper each name is: the pair of each class of
// RowSecurityClassLetters (dispatch_rule_<letter>, dispatch_limited_rule_<letter>), and the pair of
// each table whose Rule names a pair of its own.
func rlsWrapperClasses() map[string]RowSecurityClass {
	classes := map[string]RowSecurityClass{}
	for class, letter := range RowSecurityClassLetters {
		classes["dispatch_rule_"+letter] = class
		classes["dispatch_limited_rule_"+letter] = class
	}
	for _, table := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		entry := RowSecurityClasses[table]
		if entry.Rule == "" || entry.Class == RowSecurityNone {
			continue
		}
		classes["dispatch_rule_"+entry.Rule] = entry.Class
		classes["dispatch_limited_rule_"+entry.Rule] = entry.Class
	}
	return classes
}

// normalizedPredicate is a policy predicate without what pg_get_expr adds when it prints one back:
// the schema public before a name, the parentheses that enclose all of it, the case of its keywords
// and unquoted names, and white space but one space between two words or operators. Quoted literals
// and identifiers stay as they are.
func normalizedPredicate(expression string) string {
	var out []byte
	var quote byte
	space := false
	for i := 0; i < len(expression); i++ {
		c := expression[i]
		if quote != 0 {
			out = append(out, c)
			if c == quote {
				quote = 0
			}
			continue
		}
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			space = true
			continue
		case strings.EqualFold(expression[i:min(i+len("public.dispatch_"), len(expression))], "public.dispatch_") && (i == 0 || !rlsNameByte(expression[i-1])):
			// Only the schema of a function slice 1a or a later slice makes (dispatch_…), which pg_get_expr
			// prints or leaves out as the search path decides; any other public. qualification can name
			// a different function from its unqualified name (public.cardinality against the built-in),
			// so it stays.
			i += len("public.") - 1
			continue
		}
		if space && len(out) > 0 && !strings.ContainsRune("(,", rune(out[len(out)-1])) && !strings.ContainsRune("),", rune(c)) {
			out = append(out, ' ')
		}
		space = false
		switch {
		case c == '\'' || c == '"':
			quote = c
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
		}
		out = append(out, c)
	}
	return withoutEnclosingParens(string(out))
}

// rlsNameByte says whether c can be part of an unquoted SQL name.
func rlsNameByte(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// TestTheLivePredicateKeepsEveryOtherSchema holds normalizedPredicate, by which
// TestEveryTableIsClassedForRowSecurity and TestEachTableHoldsItsSlicesPolicy compare a table's
// viewer policy with the predicate its registry entry's Live records, and
// TestEachAttachedPartitionGetsRowSecurityAndItsParentsPolicies compares a partition's policies
// with its parent's, to taking away only what pg_get_expr may print or leave out: a dispatch_
// function's schema, enclosing parentheses, keyword case and white space. Any other public.
// qualification stays, since it can name a function other than its unqualified name does.
//
// Negative control: normalizedPredicate's prefix test widened to every public. fails the row
// "a built-in and a public function of its name".
func TestTheLivePredicateKeepsEveryOtherSchema(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, a, b string
		same       bool
	}{
		{"a dispatch_ function with and without its schema", "project_key = ANY ((SELECT public.dispatch_viewer_projects()))", "(project_key = any ((select dispatch_viewer_projects())))", true},
		{"a built-in and a public function of its name", "cardinality(target_project_keys) = 0", "public.cardinality(target_project_keys) = 0", false},
		{"a table of schema public kept", "exists (select 1 from public.issues)", "exists (select 1 from issues)", false},
		{"a different operator", "project_key = any(v)", "project_key <> any(v)", false},
	} {
		if got := normalizedPredicate(row.a) == normalizedPredicate(row.b); got != row.same {
			t.Errorf("%s: normalizedPredicate(%q) == normalizedPredicate(%q) is %t, want %t (they normalize to %q and %q)",
				row.name, row.a, row.b, got, row.same, normalizedPredicate(row.a), normalizedPredicate(row.b))
		}
	}
}

// TestEachTableHoldsItsSlicesPolicy: every policy of a table of schema public is the one its slice
// makes. A table whose registry entry has no Live policy (store.RowSecurityClasses' Live field, its
// parent's for a partition the registry does not name) calls slice 1a's wrapper of its class or
// table (RowSecurityRuleOf) in its viewer policy, using and with check, and its limited wrapper in
// its limited_reader policy; a table whose entry has one holds, in its viewer policy, the predicate
// Live records, compared as normalizedPredicate prints both. Every wrapper the catalog holds is one
// plain SQL function (language sql, not security definer, stable, parallel safe) whose body is
// `select true`, of a class or table the registry names, named in RowSecurityWrapperDrops with a
// slice that exists (slice 11 for every limited wrapper), and called by some policy: the slice that
// removes a wrapper's last caller drops it in the same change. Every name RowSecurityWrapperDrops
// holds is a wrapper the catalog holds, and no policy calls a wrapper the catalog does not hold.
func TestEachTableHoldsItsSlicesPolicy(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)
	catalog := readRowSecurityCatalog(t, database)
	wrappers := readRuleWrappers(t, database)
	classes := rlsWrapperClasses()
	classOf := func(wrapper string) string {
		if class, ok := classes[wrapper]; ok {
			return "class " + string(class)
		}
		return "no class"
	}

	for _, name := range slices.Sorted(maps.Keys(RowSecurityWrapperDrops)) {
		slice := RowSecurityWrapperDrops[name]
		if _, ok := wrappers[name]; !ok {
			t.Errorf("store.RowSecurityWrapperDrops names the wrapper %s (%s), which schema public does not hold: the slice that drops a wrapper removes its entry", name, classOf(name))
		}
		if !rlsDropSlices[slice] {
			t.Errorf("store.RowSecurityWrapperDrops says slice %q drops the wrapper %s (%s), which is no slice: a flip slice 2 to 10, rm1 to rm3, 11, or \"\" for none", slice, name, classOf(name))
		}
		if strings.HasPrefix(name, "dispatch_limited_rule_") && slice != rlsLimitedDropSlice(name) {
			t.Errorf("store.RowSecurityWrapperDrops says slice %q drops the limited wrapper %s (%s), want slice %s: slice 11 drops every limited wrapper whose last caller it removes, and a removal slice (store.RowSecurityTableDrops) drops one whose every caller is a table it drops",
				slice, name, classOf(name), rlsLimitedDropSlice(name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wrappers)) {
		wrapper := wrappers[name]
		class := classOf(name)
		if _, ok := RowSecurityWrapperDrops[name]; !ok {
			t.Errorf("schema public holds the wrapper %s (%s), which store.RowSecurityWrapperDrops does not name: record the slice that drops it", name, class)
		}
		if _, ok := classes[name]; !ok {
			t.Errorf("schema public holds the wrapper %s, which no class of store.RowSecurityClassLetters and no Rule of store.RowSecurityClasses names", name)
		}
		if wrapper.overloads != 1 {
			t.Errorf("schema public holds %d functions named %s (%s): each policy calls its wrapper by one name", wrapper.overloads, name, class)
		}
		if wrapper.language != "sql" || wrapper.definer || wrapper.volatility != "s" || wrapper.parallel != "s" {
			t.Errorf("%s (%s) is language %s, security definer %t, volatility %s, parallel %s; want a wrapper the planner inlines: language sql, not security definer, stable (s), parallel safe (s)",
				name, class, wrapper.language, wrapper.definer, wrapper.volatility, wrapper.parallel)
		}
		if body := normalizedRuleBody(wrapper.body); body != "select true" {
			t.Errorf("%s, a wrapper of %s, holds the body %q, want `select true`: a wrapper admits every row until its tables' flip slice replaces their policies, and no slice gives one another body", name, class, body)
		}
	}

	called := map[string]bool{}
	var policies int
	for _, table := range slices.Sorted(maps.Keys(catalog)) {
		held := catalog[table]
		for _, name := range slices.Sorted(maps.Keys(held.policies)) {
			policies++
			policy := held.policies[name]
			calls := map[string]bool{}
			for _, match := range rlsWrapperCall.FindAllStringSubmatch(policy.using+"\n"+policy.check, -1) {
				calls[match[1]] = true
			}
			for _, wrapper := range slices.Sorted(maps.Keys(calls)) {
				called[wrapper] = true
				if _, ok := wrappers[wrapper]; !ok {
					t.Errorf("%s: policy %s calls the wrapper %s, which schema public does not hold", table, name, wrapper)
				}
			}
		}
	}
	if policies == 0 {
		t.Fatal("schema public holds no policy, so this test compares nothing")
	}

	for _, table := range slices.Sorted(maps.Keys(catalog)) {
		held := catalog[table]
		entry, by, ok := rlsClassOf(catalog, table)
		if !ok || entry.Class == RowSecurityNone || entry.Class == RowSecurityOwnerOnly {
			// TestEveryTableIsClassedForRowSecurity checks the policy-free classes.
			continue
		}
		label := fmt.Sprintf("%s (class %s)", table, entry.Class)
		if by != table {
			label = fmt.Sprintf("%s (class %s, its parent %s's)", table, entry.Class, by)
		}
		if live := entry.Live; live != nil {
			viewer, hasViewer := held.policies["viewer"]
			if !hasViewer {
				t.Errorf("%s: it holds no policy named viewer", label)
				continue
			}
			if normalizedPredicate(viewer.using) != normalizedPredicate(live.Predicate) {
				t.Errorf("%s: policy viewer's predicate is %q, want %q (the Live field of store.RowSecurityClasses' entry %s)", label, viewer.using, live.Predicate, by)
			}
			if viewer.check != "" && normalizedPredicate(viewer.check) != normalizedPredicate(live.Predicate) {
				t.Errorf("%s: policy viewer's with check expression is %q, want %q (the Live field of store.RowSecurityClasses' entry %s)", label, viewer.check, live.Predicate, by)
			}
			continue
		}
		rule, limited, ok := RowSecurityRuleOf(by)
		if !ok {
			t.Errorf("%s: store.RowSecurityRuleOf(%q) names no wrapper", label, by)
			continue
		}
		for _, want := range []struct{ policy, clause, wrapper string }{
			{"viewer", "using", rule},
			{"viewer", "with check", rule},
			{"limited_reader", "using", limited},
		} {
			policy, ok := held.policies[want.policy]
			if !ok {
				t.Errorf("%s: it holds no policy named %s", label, want.policy)
				continue
			}
			expression := policy.using
			if want.clause == "with check" {
				expression = policy.check
			}
			if call, ok := readPolicyCall(expression); !ok || call.negated || call.function != want.wrapper {
				t.Errorf("%s: its entry has no Live policy (store.RowSecurityClasses' Live field), but policy %s's %s expression is %q; until its flip slice it calls slice 1a's wrapper %s", label, want.policy, want.clause, expression, want.wrapper)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wrappers)) {
		if !called[name] {
			t.Errorf("no policy of any table calls the wrapper %s (%s): the slice that removes a wrapper's last caller drops it in the same change", name, classOf(name))
		}
	}
}

// rlsLimitedDropSlice is the slice that drops the limited wrapper name: the removal slice of
// store.RowSecurityTableDrops where every table whose limited_reader policy calls it is a table that
// one slice drops, since no policy calls the wrapper once those tables are gone, and slice 11
// otherwise, which replaces the limited_reader policies of every table that stays.
func rlsLimitedDropSlice(name string) string {
	drop := ""
	for _, table := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		_, limited, ok := RowSecurityRuleOf(table)
		if !ok || limited != name {
			continue
		}
		slice, dropped := RowSecurityTableDrops[table]
		if !dropped || (drop != "" && slice != drop) {
			return "11"
		}
		drop = slice
	}
	if drop == "" {
		return "11"
	}
	return drop
}
