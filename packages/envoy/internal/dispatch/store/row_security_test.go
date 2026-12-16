package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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
// no policy) and exactly the three policies slice 1a's migrations make, read from
// pg_policy: viewer, permissive, for all commands, to dispatch_app alone, using and checking the
// table's rule wrapper over the columns the list names; other_roles, permissive, for all commands,
// to public, using and checking not dispatch_request_role(); and limited_reader, restrictive, for
// select, to LimitedReaderRole, using the table's limited wrapper over the same columns. Each table
// of class N has row security off and no policy. An entry with no reason, or one whose reason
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

	// classOf answers the entry a table is classed by and the name the list holds it under: its
	// own, or, for a partition the list does not name, its parent's.
	classOf := func(name string) (RowSecurityTable, string, bool) {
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

	var unreviewed, missing []string
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		entry := RowSecurityClasses[name]
		if entry.Class != RowSecurityNone && RowSecurityClassLetters[entry.Class] == "" {
			t.Errorf("store.RowSecurityClasses puts %s in class %q, which is neither RowSecurityNone nor a class store.RowSecurityClassLetters names", name, entry.Class)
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

// rowSecurityPolicyProblems says how a table of a class other than N differs from what slice 1a's
// migrations make of it, by the entry the list classes it by, held under the name by.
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

// rlsLiveWrapperBodies is the body each wrapper of a live class holds, by the wrapper's name, as
// normalizedRuleBody writes it. No class is live in slice 1a, so it is empty. The slice that writes
// a class's rule sets the class true in store.RowSecurityClassLive and adds here a row for each
// wrapper of the class: the class's pair (dispatch_rule_<letter> and dispatch_limited_rule_<letter>)
// and the pair of each table of the class whose Rule names a wrapper of its own.
var rlsLiveWrapperBodies = map[string]string{}

// normalizedRuleBody is a function body (pg_proc.prosrc) in lower case, its runs of white space
// made one space, without a trailing semicolon.
func normalizedRuleBody(body string) string {
	return strings.TrimSuffix(strings.Join(strings.Fields(strings.ToLower(body)), " "), ";")
}

// TestTheRuleOfEachClassIsItsSlicesBody: each wrapper a policy calls, the pair of each class of
// RowSecurityClassLetters (dispatch_rule_<letter>, dispatch_limited_rule_<letter>) and the pair of
// each table whose Rule names its own, is one plain SQL function (pg_proc: language sql, not
// security definer, stable, parallel safe), so the planner inlines it into the policy. A wrapper of
// a class RowSecurityClassLive does not mark live has the body `select true`, so every policy of
// that class admits every row; a wrapper of a live class has the body its slice adds to
// rlsLiveWrapperBodies. A wrapper the catalog holds that no class and no table names fails too.
func TestTheRuleOfEachClassIsItsSlicesBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)

	type heldWrapper struct {
		body, language, volatility, parallel string
		definer                              bool
		overloads                            int
	}
	held := map[string]heldWrapper{}
	func() {
		rows, err := database.Pool.Query(ctx, `
			select p.proname::text, p.prosrc, l.lanname::text, p.prosecdef, p.provolatile::text, p.proparallel::text
			from pg_catalog.pg_proc p
			join pg_catalog.pg_language l on l.oid = p.prolang
			where p.pronamespace = 'public'::regnamespace and p.proname ~ '^dispatch_(limited_)?rule_'`)
		if err != nil {
			t.Fatalf("read the rule wrappers of schema public: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var wrapper heldWrapper
			if err := rows.Scan(&name, &wrapper.body, &wrapper.language, &wrapper.definer, &wrapper.volatility, &wrapper.parallel); err != nil {
				t.Fatalf("read a rule wrapper of schema public: %v", err)
			}
			wrapper.overloads = held[name].overloads + 1
			held[name] = wrapper
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the rule wrappers of schema public: %v", err)
		}
	}()
	if len(held) == 0 {
		t.Fatal("schema public holds no function named dispatch_rule_* or dispatch_limited_rule_*, so this test compares nothing")
	}

	// wanted is each wrapper the registry names, with the class whose wrapper it is.
	wanted := map[string]RowSecurityClass{}
	for class, letter := range RowSecurityClassLetters {
		wanted["dispatch_rule_"+letter] = class
		wanted["dispatch_limited_rule_"+letter] = class
	}
	for _, table := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		entry := RowSecurityClasses[table]
		if entry.Rule == "" || entry.Class == RowSecurityNone {
			continue
		}
		wanted["dispatch_rule_"+entry.Rule] = entry.Class
		wanted["dispatch_limited_rule_"+entry.Rule] = entry.Class
	}

	for _, name := range slices.Sorted(maps.Keys(wanted)) {
		class := wanted[name]
		wrapper, ok := held[name]
		if !ok {
			t.Errorf("schema public holds no function %s, a wrapper of class %s that store.RowSecurityClassLetters or store.RowSecurityClasses names", name, class)
			continue
		}
		if wrapper.overloads != 1 {
			t.Errorf("schema public holds %d functions named %s (class %s): each policy calls its wrapper by one name", wrapper.overloads, name, class)
		}
		if wrapper.language != "sql" || wrapper.definer || wrapper.volatility != "s" || wrapper.parallel != "s" {
			t.Errorf("%s (class %s) is language %s, security definer %t, volatility %s, parallel %s; want a wrapper the planner inlines: language sql, not security definer, stable (s), parallel safe (s)",
				name, class, wrapper.language, wrapper.definer, wrapper.volatility, wrapper.parallel)
		}
		body := normalizedRuleBody(wrapper.body)
		if RowSecurityClassLive[class] {
			want, listed := rlsLiveWrapperBodies[name]
			if !listed {
				t.Errorf("class %s is live (store.RowSecurityClassLive) but rlsLiveWrapperBodies holds no body for its wrapper %s: add the body its slice writes", class, name)
				continue
			}
			if body != normalizedRuleBody(want) {
				t.Errorf("%s, a wrapper of live class %s, holds the body %q, want %q (rlsLiveWrapperBodies)", name, class, body, normalizedRuleBody(want))
			}
			continue
		}
		if body != "select true" {
			t.Errorf("%s, a wrapper of class %s, holds the body %q, but class %s is not live (store.RowSecurityClassLive): until its slice lands every wrapper of the class is `select true`, so every policy of the class admits every row", name, class, body, class)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(held)) {
		if _, ok := wanted[name]; !ok {
			t.Errorf("schema public holds the wrapper %s, which no class of store.RowSecurityClassLetters and no Rule of store.RowSecurityClasses names", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rlsLiveWrapperBodies)) {
		if class, ok := wanted[name]; !ok || !RowSecurityClassLive[class] {
			t.Errorf("rlsLiveWrapperBodies holds a body for %s, which is no wrapper of a live class", name)
		}
	}
}

// rlsWorldViewer is a viewer TestEveryRuleFunctionRunsOnMainsSchema calls every rule function
// under: the dispatch.viewer_* settings it sets in the transaction, none where settings is nil.
type rlsWorldViewer struct {
	name     string
	settings map[string]string
}

// rlsViewerSettings is a viewer that sees no project (dispatch.viewer_sees empty), with a person,
// a session and a caller, open or not, in a deployment that holds a private project or not.
func rlsViewerSettings(open, private string) map[string]string {
	return map[string]string{
		"dispatch.viewer_sees":       "",
		"dispatch.viewer_open":       open,
		"dispatch.viewer_private":    private,
		"dispatch.viewer_person":     "carol@example.com",
		"dispatch.viewer_session":    "ses_rule_viewer",
		"dispatch.viewer_credential": `{"kind":"user","id":"carol@example.com"}`,
	}
}

// rlsWorldViewers are the viewers that see no project. Each arm of a rule sits behind a different
// one: the fail-closed defaults of no setting at all; a closed viewer, which every arm after the
// fast path reaches; an open viewer while a project is private, which the open arms reach (a
// public project, a repository no issue resolves to, a reference's far end); and the fast path,
// an open viewer while no project is private, where each rule answers at its first arm.
var rlsWorldViewers = []rlsWorldViewer{
	{"with_no_setting", nil},
	{"closed", rlsViewerSettings("false", "true")},
	{"open_while_a_project_is_private", rlsViewerSettings("true", "true")},
	{"open_while_no_project_is_private", rlsViewerSettings("true", "false")},
}

// rlsWorldIDs is each seeded row of TestEveryRuleFunctionRunsOnMainsSchema's world that a uuid
// names, by the placeholder rlsWorldSeed and rlsWorldArms write for it.
var rlsWorldIDs = map[string]string{
	"{issue_document}":   "00000000-0000-4000-8000-00000000d001",
	"{project_document}": "00000000-0000-4000-8000-00000000d002",
	"{session_document}": "00000000-0000-4000-8000-00000000d003",
	"{issue_comment}":    "00000000-0000-4000-8000-00000000c001",
	"{document_comment}": "00000000-0000-4000-8000-00000000c002",
	"{issue_ask}":        "00000000-0000-4000-8000-00000000a001",
	"{document_ask}":     "00000000-0000-4000-8000-00000000a002",
	"{issue_message}":    "00000000-0000-4000-8000-00000000e001",
	"{user_root}":        "00000000-0000-4000-8000-00000000e002",
	"{user_reply}":       "00000000-0000-4000-8000-00000000e003",
	"{session_root}":     "00000000-0000-4000-8000-00000000e004",
	"{session_reply}":    "00000000-0000-4000-8000-00000000e005",
	"{owner_root}":       "00000000-0000-4000-8000-00000000e006",
	"{owner_reply}":      "00000000-0000-4000-8000-00000000e007",
	"{broadcast_copy}":   "00000000-0000-4000-8000-00000000e008",
	"{broadcast}":        "00000000-0000-4000-8000-00000000b001",
	"{check_result}":     "00000000-0000-4000-8000-00000000f001",
	"{project_question}": "00000000-0000-4000-8000-000000009001",
	"{every_question}":   "00000000-0000-4000-8000-000000009002",
	"{search_record}":    "00000000-0000-4000-8000-000000005001",
	"{missing}":          "00000000-0000-4000-8000-000000000000",
}

// rlsWorldSeed is the world each rule reads, written as the owner: a public project RULEP whose
// default repository is rule-org/rule-repo and a private project RULEX whose default repository is
// rule-org/private-repo, each with an issue and its child of no repository of its own, and an
// issue of RULEP of its own repository; a document of an issue, of a project and of a session; a
// comment and an ask of an issue and of a document; a message on an issue, three conversations
// whose roots a person, a session and a credential with an owner wrote, each with a reply, and a
// broadcast with its copy; a graph node of every kind with a project, with parties or with
// neither, the owners of an item's block among them; roles held by sessions, one of them retracted
// later; workflow nodes with an issue attribute, with a part_of tuple, and with neither; a
// recorded result; a document's block; going requests of one project and of every project; pull
// requests with and without an issue; a search record; and the sessions' pairs, ties and the
// listener's record. rlsWorldEvents writes the events.
const rlsWorldSeed = `
insert into public.people (email, member_kind) values
	('olga@example.com', 'full'), ('carol@example.com', 'full'), ('rex@other.example', 'restricted');
insert into public.projects (key, name, default_assignee, visibility, default_repo) values
	('RULEP', 'Rules', 'olga@example.com', 'public', 'rule-org/rule-repo'),
	('RULEX', 'Private rules', 'olga@example.com', 'private', 'rule-org/private-repo');
insert into public.access_groups (name, owner) values ('rule-crew', 'olga@example.com');
insert into public.access_group_members (group_name, person) values ('rule-crew', 'carol@example.com');
insert into public.project_access (project_key, principal_kind, principal, added_by) values
	('RULEX', 'person', 'rex@other.example', '{"kind":"user","id":"olga@example.com"}'),
	('RULEX', 'group', 'rule-crew', '{"kind":"user","id":"olga@example.com"}');
insert into public.issues (key, project_key, number, title, created_by, rank, repo) values
	('RULEP-1', 'RULEP', 1, 'The rule issue', '{"kind":"user","id":"olga@example.com"}', 'U', null),
	('RULEP-3', 'RULEP', 3, 'An issue of its own repository', '{"kind":"user","id":"olga@example.com"}', 'W', 'rule-org/issue-repo'),
	('RULEX-1', 'RULEX', 1, 'A private issue', '{"kind":"user","id":"olga@example.com"}', 'U', null);
insert into public.issues (key, project_key, number, title, parent_key, created_by, rank) values
	('RULEP-2', 'RULEP', 2, 'A child of the rule issue', 'RULEP-1', '{"kind":"user","id":"olga@example.com"}', 'V'),
	('RULEX-2', 'RULEX', 2, 'A child of the private issue', 'RULEX-1', '{"kind":"user","id":"olga@example.com"}', 'V');
insert into public.artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
	('{issue_document}', 'RULEP-1', 'RULEP', 'rule-issue-doc', 'An issue document', 'doc', '{"kind":"user","id":"olga@example.com"}'),
	('{project_document}', null, 'RULEP', 'rule-project-doc', 'A project document', 'doc', '{"kind":"user","id":"olga@example.com"}');
insert into public.artifacts (id, session_id, slug, name, kind, created_by) values
	('{session_document}', 'ses_rule_a', 'rule-session-doc', 'A session document', 'doc', '{"kind":"session","id":"ses_rule_a"}');
insert into public.comments (id, issue_key, author, body) values
	('{issue_comment}', 'RULEP-1', '{"kind":"user","id":"olga@example.com"}', 'A comment on the issue.');
insert into public.comments (id, artifact_id, author, body) values
	('{document_comment}', '{project_document}', '{"kind":"user","id":"olga@example.com"}', 'A comment on the document.');
insert into public.asks (id, issue_key, author, question) values
	('{issue_ask}', 'RULEP-1', '{"kind":"user","id":"olga@example.com"}', 'A question on the issue?');
insert into public.asks (id, artifact_id, author, question) values
	('{document_ask}', '{project_document}', '{"kind":"user","id":"olga@example.com"}', 'A question on the document?');
insert into public.broadcasts (id, author, body, delivery) values
	('{broadcast}', '{"kind":"user","id":" Carol@Example.com "}', 'A note to every session.', 'btw');
insert into public.messages (id, issue_key, author, body) values
	('{issue_message}', 'RULEP-1', '{"kind":"user","id":"olga@example.com"}', 'A message on the issue.');
insert into public.messages (id, author, body, target) values
	('{user_root}', '{"kind":"user","id":"carol@example.com"}', 'A person starts a conversation.', 'session:ses_rule_a'),
	('{session_root}', '{"kind":"session","id":"ses_rule_b"}', 'A session starts a conversation.', 'session:ses_rule_a'),
	('{owner_root}', '{"kind":"service","owner":"carol@example.com"}', 'A credential with an owner starts a conversation.', 'session:ses_rule_a');
insert into public.messages (id, author, body, target, in_reply_to) values
	('{user_reply}', '{"kind":"session","id":"ses_rule_a"}', 'The session answers the person.', 'session:ses_rule_a', '{user_root}'),
	('{session_reply}', '{"kind":"session","id":"ses_rule_a"}', 'The session answers the session.', 'session:ses_rule_b', '{session_root}'),
	('{owner_reply}', '{"kind":"session","id":"ses_rule_a"}', 'The session answers the credential.', 'session:ses_rule_a', '{owner_root}');
insert into public.messages (id, author, body, target, broadcast_id) values
	('{broadcast_copy}', '{"kind":"user","id":" Carol@Example.com "}', 'A note to every session.', 'session:ses_rule_a', '{broadcast}');
insert into public.graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, parties) values
	('issue', 'RULEP-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, 'RULEP', null::text[]),
	('comment', '{issue_comment}', 'comment', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, 'RULEP', null::text[]),
	('message', '{user_root}', 'message', 'project', 'live', now(), '{"kind":"user","id":"carol@example.com"}', 0, null, array['person:carol@example.com', 'session:ses_rule_a']),
	('ask', '{document_ask}', 'ask', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, null, null::text[]),
	('session', 'ses_rule_a', 'session', 'project', 'live', now(), '{"kind":"session","id":"ses_rule_a"}', 0, null, null::text[]),
	('role', 'legion-rulex-worker', 'role', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, null, null::text[]),
	('component', 'RULEP/rule-component', 'component', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, 'RULEP', null::text[]),
	('person', 'carol@example.com', 'person', 'project', 'live', now(), '{"kind":"user","id":"carol@example.com"}', 0, null, null::text[]),
	('supertag', 'rule-supertag', 'supertag', 'project', 'live', now(), '{"kind":"system","id":"rule-seed"}', 0, null, null::text[]),
	('lens', 'rule-lens', 'lens', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, 'RULEP', null::text[]),
	('risk', 'rule-risk', 'risk', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, null, array['session:ses_rule_a']),
	('interaction', 'rule-interaction', 'interaction', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, null, array['session:ses_rule_a']),
	('constraint', 'rule-constraint', 'constraint', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, null, null::text[]);
insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
	('role', 'legion-rulex-worker', 'held_by', 'session', 'ses_rule_b', now(), '{}', 0, true),
	('role', 'rule-architect', 'held_by', 'session', 'ses_rule_a', now() - interval '1 hour', '{}', 0, true),
	('role', 'rule-architect', 'held_by', 'session', 'ses_rule_a', now(), '{}', 0, false),
	('role', 'rule-architect', 'held_by', 'session', 'ses_rule_b', now(), '{}', 0, true);
insert into public.workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
	('plan', 'rule-plan-issue', 'plan', 'project', 'live', '{"issue":"RULEP-1"}', now(), '{"kind":"user","id":"olga@example.com"}', 0),
	('plan', 'rule-plan-part-of', 'plan', 'project', 'live', '{}', now(), '{"kind":"user","id":"olga@example.com"}', 0),
	('plan', 'rule-plan-session', 'plan', 'project', 'live', '{}', now(), '{"kind":"session","id":"ses_rule_viewer"}', 0),
	('plan', 'rule-plan-person', 'plan', 'project', 'live', '{}', now(), '{"kind":"user","id":" Carol@Example.com "}', 0),
	('plan', 'rule-plan-owner', 'plan', 'project', 'live', '{}', now(), '{"kind":"session","id":"ses_rule_b","owner":"carol@example.com"}', 0);
insert into public.workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
	('plan', 'rule-plan-part-of', 'part_of', 'issue', 'RULEP-1', now(), '{"kind":"user","id":"olga@example.com"}', 0, true);
insert into public.check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
	check_sha256, role, commit_sha, verdict, actor) values
	('{check_result}', 'RULEP-1', 'RULEP-3', '{issue_document}', 'c-rule', 1, repeat('0', 64), 'implementer', repeat('a', 40), 'pass',
	 '{"kind":"user","id":"olga@example.com"}');
insert into public.document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values
	('{project_document}', 'b-rule', 'RULEP/rule-project-doc#b-rule', 'paragraph', repeat('0', 64), 'A block.', 1, now());
insert into public.going_requests (id, author, project, words, ends_at) values
	('{project_question}', '{"kind":"user","id":"carol@example.com"}', 'RULEP', 'What happened to the rules?', now() + interval '1 minute'),
	('{every_question}', '{"kind":"user","id":" Carol@Example.com "}', '', 'What happened everywhere?', now() + interval '1 minute');
insert into public.pull_request_heads (repo, number, head_sha, state, issue_key) values
	('rule-org/rule-repo', 1, repeat('b', 40), 'open', 'RULEP-1'),
	('rule-org/rule-repo', 2, repeat('c', 40), 'open', null);
insert into public.search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters,
	keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version) values
	('{search_record}', now(), '/api/v1/search', 'user', 'carol@example.com', 'rule-test', 'rules', false,
	 '{"projects":["RULEP"],"project_count":1}', false, 20, 0, false, '', '{}', '{}', '[]', 0, 'ok', 'rule-test');
insert into public.session_projects_filled default values;
insert into public.session_projects (session_id, project_key) values ('ses_rule_a', 'RULEP'), ('ses_rule_b', 'RULEX');
insert into public.session_owners (session_id, login) values ('ses_rule_a', 'carol@example.com'), ('ses_rule_b', 'olga@example.com');
insert into public.route_roster (answered, sessions, sent_at, expires_at) values
	(true, '[{"session_id":"ses_rule_c","projects":["RULEP"]},{"session_id":"ses_rule_b","projects":["RULEX"]}]', now(), now() + interval '1 hour');
`

// rlsWorldEvents writes an event of each owner the event rule knows: a project, an issue and a
// document, and, with no owner, the two types an open viewer reads, one whose payload names its
// session as the target, and one whose payload names it by session_id. It answers each event's
// type and id.
const rlsWorldEvents = `
insert into public.events (project_key, issue_key, artifact_id, seq, type, actor, payload, notify) values
	('RULEP', null, null, 1, 'rule.project', '{"kind":"user","id":"olga@example.com"}', '{}', false),
	(null, 'RULEP-1', null, 1, 'rule.issue', '{"kind":"user","id":"olga@example.com"}', '{}', false),
	(null, null, '{project_document}', 1, 'rule.document', '{"kind":"user","id":"olga@example.com"}', '{}', false),
	(null, null, null, 1, 'priority.updated', '{"kind":"user","id":"olga@example.com"}', '{}', false),
	(null, null, null, 2, 'access_group.changed', '{"kind":"user","id":"olga@example.com"}', '{}', false),
	(null, null, null, 3, 'rule.agent_target', '{"kind":"user","id":"olga@example.com"}', '{"target":"session:ses_rule_a"}', false),
	(null, null, null, 4, 'rule.agent_session', '{"kind":"user","id":"olga@example.com"}', '{"session_id":"ses_rule_a"}', false)
returning type, id`

// rlsWorldEventPlaceholders is the placeholder rlsWorldArms writes for each event rlsWorldEvents
// writes, by its type.
var rlsWorldEventPlaceholders = map[string]string{
	"rule.project":         "{event:project}",
	"rule.issue":           "{event:issue}",
	"rule.document":        "{event:document}",
	"priority.updated":     "{event:priority}",
	"access_group.changed": "{event:access_group}",
	"rule.agent_target":    "{event:target}",
	"rule.agent_session":   "{event:session}",
}

// rlsWorldPlaceholder matches a placeholder of rlsWorldIDs or rlsWorldEventPlaceholders that a
// statement still holds once the world's replacer ran: one the world does not seed.
var rlsWorldPlaceholder = regexp.MustCompile(`\{[a-z_]+(:[a-z_]+)?\}`)

// rlsRuleArm is one call of TestEveryRuleFunctionRunsOnMainsSchema: a rule function, the arm of
// its body the call reaches over the seeded world, and the call, whose placeholders the world
// replaces.
type rlsRuleArm struct {
	function string
	arm      string
	call     string
}

// rlsWorldArms is each call of TestEveryRuleFunctionRunsOnMainsSchema, at least one for each arm
// of each rule function's body. A slice that makes a function of schema public named dispatch_*
// (a wrapper aside), or gives one a body with an arm none of these reaches, adds its calls here.
var rlsWorldArms = []rlsRuleArm{
	// The readers of the viewer, the request role, and the helpers of no table.
	{"dispatch_viewer_sees", "its setting", `public.dispatch_viewer_sees()`},
	{"dispatch_viewer_open", "its setting", `public.dispatch_viewer_open()`},
	{"dispatch_viewer_person", "its setting", `public.dispatch_viewer_person()`},
	{"dispatch_viewer_session", "its setting", `public.dispatch_viewer_session()`},
	{"dispatch_viewer_private", "its setting", `public.dispatch_viewer_private()`},
	{"dispatch_viewer_credential", "its setting", `public.dispatch_viewer_credential()`},
	{"dispatch_request_role", "the role", `public.dispatch_request_role()`},
	{"dispatch_viewer", "the five readers", `public.dispatch_viewer()`},
	{"dispatch_caller_reads_every_row", "the role setting and the fast path", `public.dispatch_caller_reads_every_row()`},
	{"dispatch_canonical_login", "a login with white space and capitals", `public.dispatch_canonical_login(' Carol@Example.com ')`},
	{"dispatch_canonical_login", "no login", `public.dispatch_canonical_login(null)`},
	{"dispatch_uuid_of", "a uuid", `public.dispatch_uuid_of('{issue_document}')`},
	{"dispatch_uuid_of", "a text that is no uuid", `public.dispatch_uuid_of('RULEP-1')`},

	// The project rule.
	{"dispatch_sees_project", "a public project", `public.dispatch_sees_project('RULEP')`},
	{"dispatch_sees_project", "a private project", `public.dispatch_sees_project('RULEX')`},
	{"dispatch_sees_project", "a key no project holds", `public.dispatch_sees_project('NOPE')`},
	{"dispatch_sees_project", "no key", `public.dispatch_sees_project(null)`},

	// The going requests.
	{"dispatch_going_request_visible", "a question about one project", `public.dispatch_going_request_visible('RULEP', '{"kind":"user","id":"carol@example.com"}')`},
	{"dispatch_going_request_visible", "a question about every project by a person, in another spelling", `public.dispatch_going_request_visible('', '{"kind":"user","id":" Carol@Example.com "}')`},
	{"dispatch_going_request_visible", "a question about every project by a session with an owner", `public.dispatch_going_request_visible('', '{"kind":"session","id":"ses_rule_a","owner":"carol@example.com"}')`},
	{"dispatch_going_request_visible", "a question about every project by a workload", `public.dispatch_going_request_visible('', '{"kind":"workload","service":"rule-service"}')`},
	{"dispatch_going_request_visible", "a question about every project whose author names no credential", `public.dispatch_going_request_visible('', '{"kind":"user"}')`},
	{"dispatch_going_request_id_visible", "a stored question about one project", `public.dispatch_going_request_id_visible('{project_question}')`},
	{"dispatch_going_request_id_visible", "a stored question about every project", `public.dispatch_going_request_id_visible('{every_question}')`},
	{"dispatch_going_request_id_visible", "an id no question holds", `public.dispatch_going_request_id_visible('{missing}')`},

	// The repository rule.
	{"dispatch_repo_visible", "no repository", `public.dispatch_repo_visible(null)`},
	{"dispatch_repo_visible", "a public project's default repository, in capitals", `public.dispatch_repo_visible('Rule-Org/Rule-Repo')`},
	{"dispatch_repo_visible", "an issue's own repository", `public.dispatch_repo_visible('rule-org/issue-repo')`},
	{"dispatch_repo_visible", "a private project's default repository, walked up its issues' parents", `public.dispatch_repo_visible('rule-org/private-repo')`},
	{"dispatch_repo_visible", "a repository nothing resolves to", `public.dispatch_repo_visible('rule-org/nowhere')`},

	// The issue rule, and the rules over it.
	{"dispatch_issue_visible", "an issue of a public project", `public.dispatch_issue_visible('RULEP-1')`},
	{"dispatch_issue_visible", "an issue of a private project", `public.dispatch_issue_visible('RULEX-1')`},
	{"dispatch_issue_visible", "a key no issue holds", `public.dispatch_issue_visible('NOPE-1')`},
	{"dispatch_issue_or_repo_visible", "a pull request with an issue", `public.dispatch_issue_or_repo_visible('RULEP-1', null)`},
	{"dispatch_issue_or_repo_visible", "a pull request with none", `public.dispatch_issue_or_repo_visible(null, 'rule-org/rule-repo')`},
	{"dispatch_check_result_visible", "a recorded result", `public.dispatch_check_result_visible('{check_result}')`},
	{"dispatch_check_result_visible", "an id no result holds", `public.dispatch_check_result_visible('{missing}')`},

	// The session, party and role rules.
	{"dispatch_session_visible", "a session that acted in a public project", `public.dispatch_session_visible('ses_rule_a')`},
	{"dispatch_session_visible", "a session that acted in a private project", `public.dispatch_session_visible('ses_rule_b')`},
	{"dispatch_session_visible", "a session only the listener's record names", `public.dispatch_session_visible('ses_rule_c')`},
	{"dispatch_session_visible", "the viewer's own session", `public.dispatch_session_visible('ses_rule_viewer')`},
	{"dispatch_session_visible", "no session", `public.dispatch_session_visible(null)`},
	{"dispatch_session_content_visible", "a session that acted in a public project", `public.dispatch_session_content_visible('ses_rule_a')`},
	{"dispatch_session_content_visible", "a session that acted in a private project", `public.dispatch_session_content_visible('ses_rule_b')`},
	{"dispatch_session_content_visible", "a session only the listener's record names", `public.dispatch_session_content_visible('ses_rule_c')`},
	{"dispatch_session_content_visible", "the viewer's own session", `public.dispatch_session_content_visible('ses_rule_viewer')`},
	{"dispatch_session_content_visible", "no session", `public.dispatch_session_content_visible(null)`},
	{"dispatch_party_visible", "a person", `public.dispatch_party_visible(array['person:carol@example.com'])`},
	{"dispatch_party_visible", "a session party", `public.dispatch_party_visible(array['session:ses_rule_a'])`},
	{"dispatch_party_visible", "a session party beside a person", `public.dispatch_party_visible(array['session:ses_rule_b', 'person:dave@example.com'])`},
	{"dispatch_party_visible", "a null party", `public.dispatch_party_visible(array[null::text])`},
	{"dispatch_party_visible", "no party", `public.dispatch_party_visible('{}'::text[])`},
	{"dispatch_party_visible", "no list", `public.dispatch_party_visible(null::text[])`},
	{"dispatch_role_visible", "a role that names a private project", `public.dispatch_role_visible('legion-rulex-worker')`},
	{"dispatch_role_visible", "a role held by two sessions, once retracted", `public.dispatch_role_visible('rule-architect')`},
	{"dispatch_role_visible", "a role nothing holds", `public.dispatch_role_visible('rule-nobody')`},

	// The document rules, and the rules of the rows of an issue or a document.
	{"dispatch_artifact_row_visible", "a document of an issue", `public.dispatch_artifact_row_visible('RULEP-1', 'RULEP', null)`},
	{"dispatch_artifact_row_visible", "a document of a project", `public.dispatch_artifact_row_visible(null, 'RULEP', null)`},
	{"dispatch_artifact_row_visible", "a document of a session", `public.dispatch_artifact_row_visible(null, null, 'ses_rule_a')`},
	{"dispatch_artifact_visible", "a stored document of an issue", `public.dispatch_artifact_visible('{issue_document}')`},
	{"dispatch_artifact_visible", "a stored document of a project", `public.dispatch_artifact_visible('{project_document}')`},
	{"dispatch_artifact_visible", "a stored document of a session", `public.dispatch_artifact_visible('{session_document}')`},
	{"dispatch_artifact_visible", "an id no document holds", `public.dispatch_artifact_visible('{missing}')`},
	{"dispatch_issue_or_document_visible", "a row of an issue", `public.dispatch_issue_or_document_visible('RULEP-1', null)`},
	{"dispatch_issue_or_document_visible", "a row of a document", `public.dispatch_issue_or_document_visible(null, '{project_document}')`},
	{"dispatch_comment_visible", "a comment on an issue", `public.dispatch_comment_visible('{issue_comment}')`},
	{"dispatch_comment_visible", "a comment on a document", `public.dispatch_comment_visible('{document_comment}')`},
	{"dispatch_comment_visible", "an id no comment holds", `public.dispatch_comment_visible('{missing}')`},
	{"dispatch_ask_visible", "an ask on an issue", `public.dispatch_ask_visible('{issue_ask}')`},
	{"dispatch_ask_visible", "an ask on a document", `public.dispatch_ask_visible('{document_ask}')`},
	{"dispatch_ask_visible", "an id no ask holds", `public.dispatch_ask_visible('{missing}')`},

	// The event rules.
	{"dispatch_event_row_visible", "an event of a project", `public.dispatch_event_row_visible('RULEP', null, null, 'rule.project', '{}')`},
	{"dispatch_event_row_visible", "an event of an issue", `public.dispatch_event_row_visible(null, 'RULEP-1', null, 'rule.issue', '{}')`},
	{"dispatch_event_row_visible", "an event of a document", `public.dispatch_event_row_visible(null, null, '{project_document}', 'rule.document', '{}')`},
	{"dispatch_event_row_visible", "a priority event of no owner", `public.dispatch_event_row_visible(null, null, null, 'priority.updated', '{}')`},
	{"dispatch_event_row_visible", "an access group event of no owner", `public.dispatch_event_row_visible(null, null, null, 'access_group.changed', '{}')`},
	{"dispatch_event_row_visible", "an event of no owner whose payload targets a session", `public.dispatch_event_row_visible(null, null, null, 'rule.agent_target', '{"target":"session:ses_rule_a"}')`},
	{"dispatch_event_row_visible", "an event of no owner whose payload names a session_id", `public.dispatch_event_row_visible(null, null, null, 'rule.agent_session', '{"session_id":"ses_rule_a"}')`},
	{"dispatch_event_row_visible", "an event of no owner that names no session", `public.dispatch_event_row_visible(null, null, null, 'rule.nothing', '{}')`},
	{"dispatch_event_visible", "a stored event of a project", `public.dispatch_event_visible({event:project})`},
	{"dispatch_event_visible", "a stored event of an issue", `public.dispatch_event_visible({event:issue})`},
	{"dispatch_event_visible", "a stored event of a document", `public.dispatch_event_visible({event:document})`},
	{"dispatch_event_visible", "a stored priority event", `public.dispatch_event_visible({event:priority})`},
	{"dispatch_event_visible", "a stored access group event", `public.dispatch_event_visible({event:access_group})`},
	{"dispatch_event_visible", "a stored event whose payload targets a session", `public.dispatch_event_visible({event:target})`},
	{"dispatch_event_visible", "a stored event whose payload names a session_id", `public.dispatch_event_visible({event:session})`},
	{"dispatch_event_visible", "an id no event holds", `public.dispatch_event_visible(0)`},

	// The priority rule: each kind of one end beside a value, which passes, at the other.
	{"dispatch_priority_tuple_visible", "from a priority", `public.dispatch_priority_tuple_visible('priority', 'rule-priority', 'value', 'high')`},
	{"dispatch_priority_tuple_visible", "from an issue", `public.dispatch_priority_tuple_visible('issue', 'RULEP-1', 'value', 'high')`},
	{"dispatch_priority_tuple_visible", "from a value", `public.dispatch_priority_tuple_visible('value', 'high', 'value', 'low')`},
	{"dispatch_priority_tuple_visible", "from another kind", `public.dispatch_priority_tuple_visible('rule', 'other', 'value', 'high')`},
	{"dispatch_priority_tuple_visible", "to a priority", `public.dispatch_priority_tuple_visible('value', 'high', 'priority', 'rule-priority')`},
	{"dispatch_priority_tuple_visible", "to an issue", `public.dispatch_priority_tuple_visible('value', 'high', 'issue', 'RULEP-1')`},
	{"dispatch_priority_tuple_visible", "to another kind", `public.dispatch_priority_tuple_visible('value', 'high', 'rule', 'other')`},

	// The graph rules: each kind the node rule knows, and a kind it does not.
	{"dispatch_node_visible", "an issue by its project", `public.dispatch_node_visible('issue', 'RULEP-1', 'RULEP', null)`},
	{"dispatch_node_visible", "a document by its project", `public.dispatch_node_visible('artifact', '{project_document}', 'RULEP', null)`},
	{"dispatch_node_visible", "an ask by its project", `public.dispatch_node_visible('ask', '{issue_ask}', 'RULEP', null)`},
	{"dispatch_node_visible", "a comment by its parties", `public.dispatch_node_visible('comment', '{issue_comment}', null, array['session:ses_rule_a'])`},
	{"dispatch_node_visible", "a message by its parties", `public.dispatch_node_visible('message', '{user_root}', null, array['person:carol@example.com', 'session:ses_rule_a'])`},
	{"dispatch_node_visible", "a document's block with neither", `public.dispatch_node_visible('block', 'RULEP/rule-project-doc#b-rule', null, null)`},
	{"dispatch_node_visible", "a recorded result", `public.dispatch_node_visible('result', '{check_result}', null, null)`},
	{"dispatch_node_visible", "a result whose id is no uuid", `public.dispatch_node_visible('result', 'rule-result', null, null)`},
	{"dispatch_node_visible", "a comment's block by its comment's project", `public.dispatch_node_visible('comment_block', 'comment/{issue_comment}#b1', null, null)`},
	{"dispatch_node_visible", "a message's block by its message's parties", `public.dispatch_node_visible('message_block', 'message/{user_root}#b1', null, null)`},
	{"dispatch_node_visible", "an ask's block whose ask holds neither", `public.dispatch_node_visible('ask_block', 'ask/{document_ask}#b1', null, null)`},
	{"dispatch_node_visible", "a block of an item with no node", `public.dispatch_node_visible('ask_block', 'ask/{issue_ask}#b1', null, null)`},
	{"dispatch_node_visible", "a component", `public.dispatch_node_visible('component', 'RULEP/rule-component', null, null)`},
	{"dispatch_node_visible", "a person", `public.dispatch_node_visible('person', 'carol@example.com', null, null)`},
	{"dispatch_node_visible", "a session", `public.dispatch_node_visible('session', 'ses_rule_a', null, null)`},
	{"dispatch_node_visible", "a role", `public.dispatch_node_visible('role', 'legion-rulex-worker', null, null)`},
	{"dispatch_node_visible", "a session's page", `public.dispatch_node_visible('page', 'session/ses_rule_a', null, null)`},
	{"dispatch_node_visible", "a role's page", `public.dispatch_node_visible('page', 'role/rule-architect', null, null)`},
	{"dispatch_node_visible", "a page of another kind", `public.dispatch_node_visible('page', 'rule/other', null, null)`},
	{"dispatch_node_visible", "a supertag", `public.dispatch_node_visible('supertag', 'rule-supertag', null, null)`},
	{"dispatch_node_visible", "an attribute", `public.dispatch_node_visible('attribute', 'rule-supertag/rule-attribute', null, null)`},
	{"dispatch_node_visible", "a lens kind", `public.dispatch_node_visible('lens_kind', 'rule-lens-kind', null, null)`},
	{"dispatch_node_visible", "a lens by its project", `public.dispatch_node_visible('lens', 'rule-lens', 'RULEP', null)`},
	{"dispatch_node_visible", "a risk by its parties", `public.dispatch_node_visible('risk', 'rule-risk', null, array['session:ses_rule_a'])`},
	{"dispatch_node_visible", "an interaction with parties, to every viewer that is set", `public.dispatch_node_visible('interaction', 'rule-interaction', null, array['session:ses_rule_a'])`},
	{"dispatch_node_visible", "a constraint with neither", `public.dispatch_node_visible('constraint', 'rule-constraint', null, null)`},
	{"dispatch_node_visible", "a lens with neither", `public.dispatch_node_visible('lens', 'rule-lens', null, null)`},
	{"dispatch_node_visible", "a kind it does not know", `public.dispatch_node_visible('telepathy', 'rule-thought', null, null)`},
	{"dispatch_tuple_end_visible", "an issue's node", `public.dispatch_tuple_end_visible('issue', 'RULEP-1')`},
	{"dispatch_tuple_end_visible", "a message's node", `public.dispatch_tuple_end_visible('message', '{user_root}')`},
	{"dispatch_tuple_end_visible", "a comment's node", `public.dispatch_tuple_end_visible('comment', '{issue_comment}')`},
	{"dispatch_tuple_end_visible", "an ask's node with neither", `public.dispatch_tuple_end_visible('ask', '{document_ask}')`},
	{"dispatch_tuple_end_visible", "a comment's block", `public.dispatch_tuple_end_visible('comment_block', 'comment/{issue_comment}#b1')`},
	{"dispatch_tuple_end_visible", "a session's node", `public.dispatch_tuple_end_visible('session', 'ses_rule_a')`},
	{"dispatch_tuple_end_visible", "a role's node", `public.dispatch_tuple_end_visible('role', 'legion-rulex-worker')`},
	{"dispatch_tuple_end_visible", "a component's node", `public.dispatch_tuple_end_visible('component', 'RULEP/rule-component')`},
	{"dispatch_tuple_end_visible", "a person's node", `public.dispatch_tuple_end_visible('person', 'carol@example.com')`},
	{"dispatch_tuple_end_visible", "a supertag's node", `public.dispatch_tuple_end_visible('supertag', 'rule-supertag')`},
	{"dispatch_tuple_end_visible", "a lens's node", `public.dispatch_tuple_end_visible('lens', 'rule-lens')`},
	{"dispatch_tuple_end_visible", "a risk's node", `public.dispatch_tuple_end_visible('risk', 'rule-risk')`},
	{"dispatch_tuple_end_visible", "an interaction's node", `public.dispatch_tuple_end_visible('interaction', 'rule-interaction')`},
	{"dispatch_tuple_end_visible", "a constraint's node", `public.dispatch_tuple_end_visible('constraint', 'rule-constraint')`},
	{"dispatch_tuple_end_visible", "an end no node holds", `public.dispatch_tuple_end_visible('issue', 'NOPE-9')`},

	// The broadcast rule.
	{"dispatch_broadcast_visible", "a stored broadcast with its copy", `public.dispatch_broadcast_visible('{broadcast}', '{"kind":"user","id":" Carol@Example.com "}')`},
	{"dispatch_broadcast_visible", "a broadcast its own insert writes, by a person", `public.dispatch_broadcast_visible('{missing}', '{"kind":"user","id":"Carol@Example.com"}')`},
	{"dispatch_broadcast_visible", "a broadcast its own insert writes, by a session", `public.dispatch_broadcast_visible('{missing}', '{"kind":"session","id":"ses_rule_a"}')`},

	// The workflow rules.
	{"dispatch_workflow_node_visible", "a node with an issue attribute", `public.dispatch_workflow_node_visible('plan', 'rule-plan-issue', '{"issue":"RULEP-1"}', '{"kind":"user","id":"olga@example.com"}')`},
	{"dispatch_workflow_node_visible", "a node part of an issue by its tuple", `public.dispatch_workflow_node_visible('plan', 'rule-plan-part-of', '{}', '{"kind":"user","id":"olga@example.com"}')`},
	{"dispatch_workflow_node_visible", "a node of no issue a session made", `public.dispatch_workflow_node_visible('plan', 'rule-plan-session', '{}', '{"kind":"session","id":"ses_rule_viewer"}')`},
	{"dispatch_workflow_node_visible", "a node of no issue a person made", `public.dispatch_workflow_node_visible('plan', 'rule-plan-person', '{}', '{"kind":"user","id":" Carol@Example.com "}')`},
	{"dispatch_workflow_node_visible", "a node of no issue a credential with an owner made", `public.dispatch_workflow_node_visible('plan', 'rule-plan-owner', '{}', '{"kind":"session","id":"ses_rule_b","owner":"carol@example.com"}')`},
	{"dispatch_workflow_tuple_visible", "a stored node with an issue attribute", `public.dispatch_workflow_tuple_visible('plan', 'rule-plan-issue')`},
	{"dispatch_workflow_tuple_visible", "a stored node part of an issue", `public.dispatch_workflow_tuple_visible('plan', 'rule-plan-part-of')`},
	{"dispatch_workflow_tuple_visible", "a stored node a session made", `public.dispatch_workflow_tuple_visible('plan', 'rule-plan-session')`},
	{"dispatch_workflow_tuple_visible", "a stored node a person made", `public.dispatch_workflow_tuple_visible('plan', 'rule-plan-person')`},
	{"dispatch_workflow_tuple_visible", "a stored node a credential with an owner made", `public.dispatch_workflow_tuple_visible('plan', 'rule-plan-owner')`},
	{"dispatch_workflow_tuple_visible", "a node no row holds", `public.dispatch_workflow_tuple_visible('plan', 'rule-plan-none')`},

	// The message rules.
	{"dispatch_message_visible", "a message whose node states its parties", `public.dispatch_message_visible('{user_root}', '{"kind":"user","id":"carol@example.com"}', 'session:ses_rule_a', null)`},
	{"dispatch_message_visible", "a reply in a conversation a person started", `public.dispatch_message_visible('{user_reply}', '{"kind":"session","id":"ses_rule_a"}', 'session:ses_rule_a', '{user_root}')`},
	{"dispatch_message_visible", "a reply in a conversation a session started", `public.dispatch_message_visible('{session_reply}', '{"kind":"session","id":"ses_rule_a"}', 'session:ses_rule_b', '{session_root}')`},
	{"dispatch_message_visible", "a reply in a conversation a credential with an owner started", `public.dispatch_message_visible('{owner_reply}', '{"kind":"session","id":"ses_rule_a"}', 'session:ses_rule_a', '{owner_root}')`},
	{"dispatch_message_visible", "a new message of a person", `public.dispatch_message_visible('{missing}', '{"kind":"user","id":"Carol@Example.com"}', 'session:ses_rule_a', null)`},
	{"dispatch_message_visible", "a new message of a session", `public.dispatch_message_visible('{missing}', '{"kind":"session","id":"ses_rule_a"}', 'session:ses_rule_b', null)`},
	{"dispatch_message_visible", "a new message of a credential with an owner, to no target", `public.dispatch_message_visible('{missing}', '{"kind":"service","owner":"carol@example.com"}', '', null)`},
	{"dispatch_message_row_visible", "a message on an issue", `public.dispatch_message_row_visible('{issue_message}', 'RULEP-1', '{"kind":"user","id":"olga@example.com"}', null, null)`},
	{"dispatch_message_row_visible", "a message on no issue", `public.dispatch_message_row_visible('{user_reply}', null, '{"kind":"session","id":"ses_rule_a"}', 'session:ses_rule_a', '{user_root}')`},
	{"dispatch_message_id_visible", "a stored message on an issue", `public.dispatch_message_id_visible('{issue_message}')`},
	{"dispatch_message_id_visible", "a stored root a person wrote", `public.dispatch_message_id_visible('{user_root}')`},
	{"dispatch_message_id_visible", "a stored reply to a person", `public.dispatch_message_id_visible('{user_reply}')`},
	{"dispatch_message_id_visible", "a stored reply to a session", `public.dispatch_message_id_visible('{session_reply}')`},
	{"dispatch_message_id_visible", "a stored reply to a credential with an owner", `public.dispatch_message_id_visible('{owner_reply}')`},
	{"dispatch_message_id_visible", "a stored copy of a broadcast", `public.dispatch_message_id_visible('{broadcast_copy}')`},
	{"dispatch_message_id_visible", "an id no message holds", `public.dispatch_message_id_visible('{missing}')`},

	// The reference rule: each kind of its near end, and, from a kind an open viewer passes, each
	// kind of its far end.
	{"dispatch_ref_visible", "from a comment", `public.dispatch_ref_visible('comment', '{issue_comment}', 'issue', 'RULEP-1')`},
	{"dispatch_ref_visible", "from an ask", `public.dispatch_ref_visible('ask', '{issue_ask}', 'issue', 'RULEP-1')`},
	{"dispatch_ref_visible", "from a message", `public.dispatch_ref_visible('message', '{issue_message}', 'issue', 'RULEP-1')`},
	{"dispatch_ref_visible", "from a document", `public.dispatch_ref_visible('artifact', '{project_document}', 'issue', 'RULEP-1')`},
	{"dispatch_ref_visible", "from another kind, to an issue", `public.dispatch_ref_visible('issue', 'RULEP-1', 'issue', 'RULEP-1')`},
	{"dispatch_ref_visible", "to a document of an issue", `public.dispatch_ref_visible('issue', 'RULEP-1', 'artifact', 'RULEP-1/rule-issue-doc')`},
	{"dispatch_ref_visible", "to a document of a project", `public.dispatch_ref_visible('issue', 'RULEP-1', 'artifact', 'RULEP/rule-project-doc')`},
	{"dispatch_ref_visible", "to a document of a session", `public.dispatch_ref_visible('issue', 'RULEP-1', 'artifact', 'agent/ses_rule_a/rule-session-doc')`},
	{"dispatch_ref_visible", "to an ask", `public.dispatch_ref_visible('issue', 'RULEP-1', 'ask', '{document_ask}')`},
	{"dispatch_ref_visible", "to a comment", `public.dispatch_ref_visible('issue', 'RULEP-1', 'comment', '{document_comment}')`},
	{"dispatch_ref_visible", "to a message", `public.dispatch_ref_visible('issue', 'RULEP-1', 'message', '{user_reply}')`},
	{"dispatch_ref_visible", "to a document's block", `public.dispatch_ref_visible('issue', 'RULEP-1', 'block', 'RULEP/rule-project-doc#b-rule')`},
	{"dispatch_ref_visible", "to a component", `public.dispatch_ref_visible('issue', 'RULEP-1', 'component', 'RULEP/rule-component')`},
	{"dispatch_ref_visible", "to a comment's block", `public.dispatch_ref_visible('issue', 'RULEP-1', 'comment_block', 'comment/{issue_comment}#b1')`},
	{"dispatch_ref_visible", "to an ask's block", `public.dispatch_ref_visible('issue', 'RULEP-1', 'ask_block', 'ask/{issue_ask}#b1')`},
	{"dispatch_ref_visible", "to a message's block", `public.dispatch_ref_visible('issue', 'RULEP-1', 'message_block', 'message/{issue_message}#b1')`},
	{"dispatch_ref_visible", "to a recorded result", `public.dispatch_ref_visible('issue', 'RULEP-1', 'result', '{check_result}')`},
	{"dispatch_ref_visible", "to another kind", `public.dispatch_ref_visible('issue', 'RULEP-1', 'rule', 'other')`},

	// The embedding rules: an embedding of a project, and one of no project of each kind.
	{"dispatch_embedding_visible", "an embedding of a project", `public.dispatch_embedding_visible('RULEP', 'issue', 'RULEP-1')`},
	{"dispatch_embedding_visible", "an issue's", `public.dispatch_embedding_visible(null, 'issue', 'RULEP-1')`},
	{"dispatch_embedding_visible", "a document's", `public.dispatch_embedding_visible(null, 'document', '{project_document}')`},
	{"dispatch_embedding_visible", "a comment's", `public.dispatch_embedding_visible(null, 'comment', '{issue_comment}')`},
	{"dispatch_embedding_visible", "an ask's", `public.dispatch_embedding_visible(null, 'ask', '{issue_ask}')`},
	{"dispatch_embedding_visible", "a message's", `public.dispatch_embedding_visible(null, 'message', '{issue_message}')`},
	{"dispatch_embedding_visible", "a document block's", `public.dispatch_embedding_visible(null, 'document_block', '{project_document}#b-rule')`},
	{"dispatch_embedding_visible", "a comment block's", `public.dispatch_embedding_visible(null, 'comment_block', 'comment/{issue_comment}#b1')`},
	{"dispatch_embedding_visible", "a message block's", `public.dispatch_embedding_visible(null, 'message_block', 'message/{user_root}#b1')`},
	{"dispatch_embedding_visible", "an ask part's", `public.dispatch_embedding_visible(null, 'ask_part', 'ask/{issue_ask}#q1')`},
	{"dispatch_embedding_visible", "a kind it does not know", `public.dispatch_embedding_visible(null, 'rule', 'other')`},
	{"dispatch_embedding_window_visible", "a document block window", `public.dispatch_embedding_window_visible('document_block', '{project_document}')`},
	{"dispatch_embedding_window_visible", "a comment block window", `public.dispatch_embedding_window_visible('comment_block', 'comment/{issue_comment}')`},
	{"dispatch_embedding_window_visible", "a message block window", `public.dispatch_embedding_window_visible('message_block', 'message/{user_root}')`},
	{"dispatch_embedding_window_visible", "an ask part window", `public.dispatch_embedding_window_visible('ask_part', 'ask/{issue_ask}')`},
	{"dispatch_embedding_window_visible", "a kind it does not know", `public.dispatch_embedding_window_visible('rule', 'other')`},

	// The pull request rule.
	{"dispatch_pull_request_visible", "a stored head with an issue", `public.dispatch_pull_request_visible('rule-org/rule-repo', 1)`},
	{"dispatch_pull_request_visible", "a stored head with none", `public.dispatch_pull_request_visible('rule-org/rule-repo', 2)`},
	{"dispatch_pull_request_visible", "no stored head", `public.dispatch_pull_request_visible('rule-org/rule-repo', 99)`},

	// The search-record rules.
	{"dispatch_search_record_maker_is_viewer", "a session's search", `public.dispatch_search_record_maker_is_viewer('session', 'ses_rule_viewer')`},
	{"dispatch_search_record_maker_is_viewer", "a person's search, in another spelling", `public.dispatch_search_record_maker_is_viewer('user', ' Carol@Example.com ')`},
	{"dispatch_search_record_maker_is_viewer", "a personal token's search", `public.dispatch_search_record_maker_is_viewer('token', 'carol@example.com')`},
	{"dispatch_search_record_maker_is_viewer", "a broker token's search for a service", `public.dispatch_search_record_maker_is_viewer('broker-token', 'service:rule')`},
	{"dispatch_search_record_maker_is_viewer", "a broker token's search for a person", `public.dispatch_search_record_maker_is_viewer('broker-token', 'carol@example.com')`},
	{"dispatch_search_record_maker_is_viewer", "another caller's search", `public.dispatch_search_record_maker_is_viewer('rule', 'other')`},
	{"dispatch_search_record_made_by_viewer", "a session's search", `public.dispatch_search_record_made_by_viewer('session', 'ses_rule_viewer')`},
	{"dispatch_search_record_made_by_viewer", "a person's search", `public.dispatch_search_record_made_by_viewer('user', 'carol@example.com')`},
	{"dispatch_search_record_made_by_viewer", "a personal token's search", `public.dispatch_search_record_made_by_viewer('token', 'dave@example.com')`},
	{"dispatch_search_record_made_by_viewer", "a broker token's search for a service", `public.dispatch_search_record_made_by_viewer('broker-token', 'ci-results:rule')`},
	{"dispatch_search_record_made_by_viewer", "a broker token's search for a person", `public.dispatch_search_record_made_by_viewer('broker-token', 'dave@example.com')`},
	{"dispatch_search_record_made_by_viewer", "another caller's search", `public.dispatch_search_record_made_by_viewer('rule', 'other')`},
	{"dispatch_search_record_visible", "a search naming its projects", `public.dispatch_search_record_visible('{"projects":["RULEP"],"project_count":1}', 'user', 'carol@example.com')`},
	{"dispatch_search_record_visible", "a search naming a number's project", `public.dispatch_search_record_visible('{"number_project":"RULEX"}', 'session', 'ses_rule_viewer')`},
	{"dispatch_search_record_visible", "a search naming no project", `public.dispatch_search_record_visible('{}', 'user', 'carol@example.com')`},
	{"dispatch_search_record_visible", "a search naming more projects than it kept", `public.dispatch_search_record_visible('{"projects":["RULEP"],"project_count":3}', 'broker-token', 'service:rule')`},
	{"dispatch_search_record_visible", "another caller's search naming a private project", `public.dispatch_search_record_visible('{"projects":["RULEX"]}', 'rule', 'other')`},
	{"dispatch_search_record_id_visible", "a stored search", `public.dispatch_search_record_id_visible('{search_record}')`},
	{"dispatch_search_record_id_visible", "an id no search holds", `public.dispatch_search_record_id_visible('{missing}')`},
}

// TestEveryRuleFunctionRunsOnMainsSchema: as dispatch_app, under each viewer of rlsWorldViewers
// (each sees no project), every call of rlsWorldArms runs without an error over a seeded world,
// and so does every wrapper a policy calls, with every argument null. Postgres checks a plpgsql
// body for its syntax alone when the function is made, and an SQL body's casts and lookups of a
// row's columns only when an arm reaches them, so a body that names a column main lacks, or a cast
// that fails on main's data, passes its migration and errs only when a policy first calls it. Each
// function of schema public named dispatch_* but a wrapper must have a call in rlsWorldArms, and
// each call names a function the catalog holds.
func TestEveryRuleFunctionRunsOnMainsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	world := seedRowSecurityWorld(t, database)

	rules := map[string]bool{}
	func() {
		rows, err := database.Pool.Query(ctx, `
			select distinct p.proname::text
			from pg_catalog.pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proname like 'dispatch\_%'
				and p.proname !~ '^dispatch_(limited_)?rule_'
				and not exists (select from pg_catalog.pg_depend d
					where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')`)
		if err != nil {
			t.Fatalf("read the rule functions of schema public: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("read a rule function of schema public: %v", err)
			}
			rules[name] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the rule functions of schema public: %v", err)
		}
	}()
	if len(rules) == 0 {
		t.Fatal("schema public holds no function named dispatch_* but the wrappers, so this test calls no rule")
	}
	armed := map[string]bool{}
	for _, arm := range rlsWorldArms {
		armed[arm.function] = true
	}
	var unarmed, unknown []string
	for _, name := range slices.Sorted(maps.Keys(rules)) {
		if !armed[name] {
			unarmed = append(unarmed, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(armed)) {
		if !rules[name] {
			unknown = append(unknown, name)
		}
	}
	if len(unarmed) > 0 {
		t.Errorf("%d rule functions of schema public have no call in rlsWorldArms, so no test runs their bodies: %s; add a call for each arm of each body", len(unarmed), strings.Join(unarmed, ", "))
	}
	if len(unknown) > 0 {
		t.Errorf("rlsWorldArms calls %d functions that schema public does not hold: %s", len(unknown), strings.Join(unknown, ", "))
	}

	type wrapperCall struct{ name, call string }
	var wrappers []wrapperCall
	func() {
		rows, err := database.Pool.Query(ctx, `
			select p.proname::text,
				array(select pg_catalog.format_type(a.argtype, null)
					from unnest(p.proargtypes::oid[]) with ordinality as a (argtype, place) order by a.place)
			from pg_catalog.pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proname ~ '^dispatch_(limited_)?rule_'
			order by 1`)
		if err != nil {
			t.Fatalf("read the rule wrappers of schema public: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var types []string
			if err := rows.Scan(&name, &types); err != nil {
				t.Fatalf("read a rule wrapper of schema public: %v", err)
			}
			args := make([]string, len(types))
			for i, argType := range types {
				args[i] = "null::" + argType
			}
			wrappers = append(wrappers, wrapperCall{name, "public." + name + "(" + strings.Join(args, ", ") + ")"})
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the rule wrappers of schema public: %v", err)
		}
	}()
	if len(wrappers) == 0 {
		t.Fatal("schema public holds no function named dispatch_rule_* or dispatch_limited_rule_*, so this test calls no wrapper")
	}

	for _, viewer := range rlsWorldViewers {
		t.Run(viewer.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for _, setting := range slices.Sorted(maps.Keys(viewer.settings)) {
				if _, err := tx.Exec(ctx, `select set_config($1, $2, true)`, setting, viewer.settings[setting]); err != nil {
					t.Fatalf("set %s: %v", setting, err)
				}
			}
			if _, err := tx.Exec(ctx, `select set_config('role', $1, true)`, RequestRole); err != nil {
				t.Fatalf("set the role %s: %v", RequestRole, err)
			}
			var role string
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
				t.Fatalf("read the role: %v", err)
			}
			if role != RequestRole {
				t.Fatalf("the transaction runs as %s, not %s, so this test would call no rule as the request role", role, RequestRole)
			}
			call := func(function, arm, statement string) {
				t.Helper()
				savepoint, err := tx.Begin(ctx)
				if err != nil {
					t.Fatalf("open a savepoint to call %s: %v", function, err)
				}
				if _, err := savepoint.Exec(ctx, "select "+statement); err != nil {
					t.Errorf("%s errs on %s, called as %s under the viewer %s: %s: %v", function, arm, RequestRole, viewer.name, statement, err)
				}
				if err := savepoint.Rollback(ctx); err != nil {
					t.Fatalf("roll back the savepoint of %s: %v", function, err)
				}
			}
			for _, arm := range rlsWorldArms {
				statement := world.Replace(arm.call)
				if left := rlsWorldPlaceholder.FindString(statement); left != "" {
					t.Errorf("rlsWorldArms calls %s on %s with the placeholder %s, which the world does not seed", arm.function, arm.arm, left)
					continue
				}
				call(arm.function, arm.arm, statement)
			}
			for _, wrapper := range wrappers {
				call(wrapper.name, "its body, every argument null", wrapper.call)
			}
		})
	}
}

// seedRowSecurityWorld writes rlsWorldSeed and rlsWorldEvents as the owner and answers the
// replacer that turns each placeholder of rlsWorldArms into the row it names.
func seedRowSecurityWorld(t *testing.T, database *Store) *strings.Replacer {
	t.Helper()
	ctx := context.Background()
	pairs := make([]string, 0, 2*(len(rlsWorldIDs)+len(rlsWorldEventPlaceholders)))
	for _, placeholder := range slices.Sorted(maps.Keys(rlsWorldIDs)) {
		pairs = append(pairs, placeholder, rlsWorldIDs[placeholder])
	}
	ids := strings.NewReplacer(pairs...)
	if _, err := database.Pool.Exec(ctx, ids.Replace(rlsWorldSeed)); err != nil {
		t.Fatalf("seed the world the rule functions read: %v", err)
	}
	events := map[string]int64{}
	func() {
		rows, err := database.Pool.Query(ctx, ids.Replace(rlsWorldEvents))
		if err != nil {
			t.Fatalf("seed the events the event rules read: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var eventType string
			var id int64
			if err := rows.Scan(&eventType, &id); err != nil {
				t.Fatalf("read a seeded event: %v", err)
			}
			events[eventType] = id
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("seed the events the event rules read: %v", err)
		}
	}()
	for _, eventType := range slices.Sorted(maps.Keys(rlsWorldEventPlaceholders)) {
		id, ok := events[eventType]
		if !ok {
			t.Fatalf("the seed wrote no event of type %s", eventType)
		}
		pairs = append(pairs, rlsWorldEventPlaceholders[eventType], fmt.Sprint(id))
	}
	return strings.NewReplacer(pairs...)
}

// TestNoOwnerRunFunctionIsOpenToTheReadLogin: no function of schema public that runs as its owner
// (prosecdef) and that no extension owns keeps PUBLIC's EXECUTE, but the ones
// store.ReadLoginHelpers lists. Postgres gives PUBLIC EXECUTE on every function a migration makes,
// so the read login, which holds SELECT alone, would run such a function as its owner, past every
// policy; each migration that makes one revokes EXECUTE from PUBLIC and grants it to dispatch_app
// (plan v192, "How every slice runs", item 8). Each function ReadLoginHelpers lists is an owner-run
// function PUBLIC may run.
func TestNoOwnerRunFunctionIsOpenToTheReadLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	rows, err := database.Pool.Query(ctx, `
		select p.oid::regprocedure::text, p.proname::text, has_function_privilege('public'::name, p.oid, 'EXECUTE')
		from pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prosecdef
			and not exists (select from pg_catalog.pg_depend d
				where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		order by 1`)
	if err != nil {
		t.Fatalf("read the owner-run functions of schema public: %v", err)
	}
	defer rows.Close()
	helpers := map[string]bool{}
	for _, helper := range ReadLoginHelpers {
		helpers[helper] = true
	}
	found := map[string]bool{}
	closedHelpers := map[string]bool{}
	var owners int
	var open []string
	for rows.Next() {
		var signature, name string
		var public bool
		if err := rows.Scan(&signature, &name, &public); err != nil {
			t.Fatalf("read an owner-run function of schema public: %v", err)
		}
		owners++
		if helpers[name] {
			found[name] = true
			if !public {
				closedHelpers[name] = true
			}
			continue
		}
		if public {
			open = append(open, signature)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the owner-run functions of schema public: %v", err)
	}
	if owners == 0 {
		t.Fatal("the migrated database holds no owner-run (security definer) function of schema public, so this test checks nothing: slice 1a's rule functions are owner-run")
	}
	if len(open) > 0 {
		t.Errorf("%d owner-run functions of schema public keep PUBLIC's EXECUTE, so the read login runs each as its owner, past every policy: %s; follow each with `revoke execute on function … from public; grant execute on function … to dispatch_app;`, or list it in store.ReadLoginHelpers",
			len(open), strings.Join(open, ", "))
	}
	for _, helper := range ReadLoginHelpers {
		switch {
		case !found[helper]:
			t.Errorf("store.ReadLoginHelpers lists %s, which is no owner-run function of schema public", helper)
		case closedHelpers[helper]:
			t.Errorf("store.ReadLoginHelpers lists %s, which PUBLIC may not run, so each limited_reader policy that calls it fails for the read login", helper)
		}
	}
}

// TestThePolicyRoleHoldsNothing: after every migration, pg_shdepend holds no row of deptype a (a
// privilege, in an ACL that is not its owner's) or o (an object it owns) whose refobjid is the
// role LimitedReaderRole. The read login inherits each privilege of that role, its rights as an
// owner included, so the role exists only to be named by limited_reader policies, and a policy
// that names it is no such row. The query is the read-back of theorem-labs/agent-infra's grants
// job, legion/dispatch-read.sh:1561-1570 at 17dcfd98 (theorem-labs/agent-infra#12793), which
// refuses to finish while it prints a row; its :'policy_role' and :policy_oid are
// LimitedReaderRole and its oid here. A role is shared by every database of the cluster, so, as in
// that job, a row of another database is named by its database.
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
