package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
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
// wrapper over the columns the list names while its viewer policy is not live (a live viewer
// predicate, its class's flip slice's or that of a table of RowSecurityLiveTables, is the one
// TestEachTableHoldsItsSlicesPolicy holds); other_roles,
// permissive, for all commands, to public, using and checking not dispatch_request_role(); and
// limited_reader, restrictive, for select, to LimitedReaderRole, using the table's limited wrapper
// over the same columns. Each table of class N has row security off and no policy. An entry with
// no reason, or one whose reason starts with UNREVIEWED, fails until a review gives it one.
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
	live := RowSecurityLive(by)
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
		if live && want.name == "viewer" {
			// A live viewer predicate is its slice's, which TestEachTableHoldsItsSlicesPolicy
			// holds to store.RowSecurityLivePolicies.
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
// TestEachTableHoldsItsSlicesPolicy compares a live class's policy with the predicate the registry
// records, to taking away only what pg_get_expr may print or leave out: a dispatch_ function's
// schema, enclosing parentheses, keyword case and white space. Any other public. qualification
// stays, since it can name a function other than its unqualified name does.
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
// makes. A table whose viewer policy is not live (RowSecurityLive: its class is not live, nor is it
// one of RowSecurityLiveTables) calls slice 1a's wrapper of its class or table (RowSecurityRuleOf)
// in its viewer policy, using and with check, and its limited wrapper in its limited_reader policy;
// a table whose viewer policy is live holds, in it, the predicate RowSecurityLivePolicies records
// for it, compared as normalizedPredicate prints both.
// Every wrapper the catalog holds is one plain SQL function (language sql, not security definer,
// stable, parallel safe) whose body is `select true`, of a class or table the registry names, named
// in RowSecurityWrapperDrops with a slice that exists (slice 11 for every limited wrapper), and
// called by some policy: the slice that removes a wrapper's last caller drops it in the same change.
// Every name RowSecurityWrapperDrops holds is a wrapper the catalog holds, and no policy calls a
// wrapper the catalog does not hold.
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
		if !ok || entry.Class == RowSecurityNone {
			// TestEveryTableIsClassedForRowSecurity names a table no class holds, and holds class N's.
			continue
		}
		label := fmt.Sprintf("%s (class %s)", table, entry.Class)
		if by != table {
			label = fmt.Sprintf("%s (class %s, its parent %s's)", table, entry.Class, by)
		}
		if RowSecurityLive(by) {
			want, listed := RowSecurityLivePolicies[by]
			viewer, hasViewer := held.policies["viewer"]
			switch {
			case !listed:
				t.Errorf("%s: its viewer policy is live (store.RowSecurityLive), but store.RowSecurityLivePolicies holds no predicate for %s", label, by)
			case !hasViewer:
				t.Errorf("%s: it holds no policy named viewer", label)
			default:
				if normalizedPredicate(viewer.using) != normalizedPredicate(want) {
					t.Errorf("%s: policy viewer's predicate is %q, want %q (store.RowSecurityLivePolicies)", label, viewer.using, want)
				}
				if viewer.check != "" && normalizedPredicate(viewer.check) != normalizedPredicate(want) {
					t.Errorf("%s: policy viewer's with check expression is %q, want %q (store.RowSecurityLivePolicies)", label, viewer.check, want)
				}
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
				t.Errorf("%s: its viewer policy is not live (store.RowSecurityLive), but policy %s's %s expression is %q; until its flip slice it calls slice 1a's wrapper %s", label, want.policy, want.clause, expression, want.wrapper)
			}
		}
	}
	for _, table := range slices.Sorted(maps.Keys(RowSecurityLivePolicies)) {
		if _, ok := RowSecurityClasses[table]; !ok || !RowSecurityLive(table) {
			t.Errorf("store.RowSecurityLivePolicies holds a predicate for %s, whose viewer policy is not live (store.RowSecurityLive)", table)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(RowSecurityLiveTables)) {
		if entry, ok := RowSecurityClasses[table]; !ok || RowSecurityClassLive[entry.Class] {
			t.Errorf("store.RowSecurityLiveTables names %s, which store.RowSecurityClasses does not class or whose class is live already: the flip slice that makes a class live removes its tables from RowSecurityLiveTables", table)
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

// rlsOneTableMigration is the name of a one-table row-security migration, its group 1 the name
// after row_security_: <UTC>_row_security_<table>.up.sql, or a flip slice's
// <UTC>_row_security_<table>_keys.up.sql and slice 11's <UTC>_row_security_<table>_limited.up.sql
// (rlsMigrationTable reads which).
var rlsOneTableMigration = regexp.MustCompile(`^[0-9]{14}_row_security_([a-z0-9_]+)\.up\.sql$`)

// rlsKeyMigration is the name of a key migration, its group 1 the table it names:
// <UTC>_rls_key_<table>.up.sql.
var rlsKeyMigration = regexp.MustCompile(`^[0-9]{14}_rls_key_([a-z0-9_]+)\.up\.sql$`)

// rlsFlipStatements are the statement forms a flip slice's one-table row-security migration may
// hold beside rowSecurityStatements' ("How every slice runs", item 15): a foreign key or a check
// added not valid, the validation of a constraint, and `alter column … set not null`, each on the
// table its name names. Group 1 is the table's schema, empty where the statement names none, and
// group 2 the table.
var rlsFlipStatements = []*regexp.Regexp{
	keyForeignKey,
	regexp.MustCompile(`(?is)^alter\s+table\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s+add\s+constraint\s+` +
		rowSecurityIdentifier + `\s+check\s*\(.*\)\s+not\s+valid$`),
	regexp.MustCompile(`(?is)^alter\s+table\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s+validate\s+constraint\s+` +
		rowSecurityIdentifier + `$`),
	regexp.MustCompile(`(?is)^alter\s+table\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s+alter\s+column\s+` +
		rowSecurityIdentifier + `\s+set\s+not\s+null$`),
}

// rlsMigrationTable reads the name after row_security_ of a one-table row-security migration: the
// table it names, and whether it is the table's first such migration (its row security and three
// policies) rather than a flip slice's (_keys) or slice 11's (_limited). A name that is itself a
// classed table is that table's first migration, so request_keys is a table, not request's flip.
func rlsMigrationTable(name string) (table string, first bool) {
	if _, classed := RowSecurityClasses[name]; classed {
		return name, true
	}
	for _, suffix := range []string{"_keys", "_limited"} {
		if base, cut := strings.CutSuffix(name, suffix); cut {
			if _, classed := RowSecurityClasses[base]; classed {
				return base, false
			}
		}
	}
	return name, true
}

// TestEveryOneTableMigrationIsItsShape: the slice line count ("How every slice runs", item 1)
// leaves out every migration named *_row_security_*.sql or *_rls_key_*.sql, so a file of either
// name holds no code. Each embedded migration named *_row_security_*.sql is
// <UTC>_row_security_<table>.up.sql, or <table>_keys or <table>_limited for a flip slice's and slice
// 11's, and holds only the statements rowSecurityStatements reads (`alter table … enable row level
// security`, `create policy … on …` and `alter policy … on …`), and in a flip slice's or slice
// 11's those rlsFlipStatements reads (constraints added not valid, their validation, `set not
// null`), each on the table its name names, in schema public (meaning_vectors's on
// meaning_vectors_default too); there is one first such file for each table of RowSecurityClasses
// not in class N, meaning_vectors and meaning_vectors_default sharing one. Each embedded migration
// named *_rls_key_*.sql is <UTC>_rls_key_<table>.up.sql and holds only the key statements
// keyStatementOf reads (`alter table … add column … text`, the table's key trigger, and foreign keys
// added not valid to a key column main holds), each on the table its name names, a table classed
// in a class with policies; one that adds a column names a table of keyFills, whose fill keys the
// rows stored before it.
func TestEveryOneTableMigrationIsItsShape(t *testing.T) {
	t.Parallel()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	named := map[string]string{}
	var files, keyFiles int
	for _, entry := range entries {
		name := entry.Name()
		if key, _ := path.Match("*_rls_key_*.sql", name); key {
			keyFiles++
			checkKeyMigrationShape(t, name)
			continue
		}
		if oneTable, _ := path.Match("*_row_security_*.sql", name); !oneTable {
			continue
		}
		match := rlsOneTableMigration.FindStringSubmatch(name)
		if match == nil {
			t.Errorf("%s matches *_row_security_*.sql, which the slice line count leaves out, but is not named <UTC>_row_security_<table>.up.sql", name)
			continue
		}
		table, first := rlsMigrationTable(match[1])
		if first {
			files++
			if other, ok := named[table]; ok {
				t.Errorf("%s and %s both name the table %s", other, name, table)
			}
			named[table] = name
		}
		if classed, ok := RowSecurityClasses[table]; !ok || classed.Class == RowSecurityNone {
			t.Errorf("%s names the table %s, which store.RowSecurityClasses does not put in a class with policies", name, table)
		}
		tables := []string{table}
		if table == "meaning_vectors" {
			tables = append(tables, "meaning_vectors_default")
		}
		forms := rowSecurityStatements
		if !first {
			forms = append(slices.Clone(rowSecurityStatements), rlsFlipStatements...)
		}
		sql, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		statements := pgmigrate.Statements(string(sql))
		if len(statements) == 0 {
			t.Errorf("%s holds no statement", name)
		}
		for _, statement := range statements {
			var groups []string
			for _, form := range forms {
				if groups = form.FindStringSubmatch(statement); groups != nil {
					break
				}
			}
			switch {
			case groups == nil && first:
				t.Errorf("%s holds %q, which is none of `alter table … enable row level security`, `create policy … on …` and `alter policy … on …`", name, statement)
			case groups == nil:
				t.Errorf("%s holds %q, which is no row-security statement, constraint added not valid, validation or `set not null`", name, statement)
			case groups[1] != "" && foldedIdentifier(groups[1]) != "public":
				t.Errorf("%s holds %q, on a table of schema %s, not public", name, statement, foldedIdentifier(groups[1]))
			case !slices.Contains(tables, foldedIdentifier(groups[2])):
				t.Errorf("%s holds %q, on the table %s, where its name names %s", name, statement, foldedIdentifier(groups[2]), strings.Join(tables, " and "))
			}
		}
	}
	if files == 0 {
		t.Fatal("the embedded migrations hold no file named *_row_security_*.sql, so this test checks nothing")
	}
	if keyFiles == 0 {
		t.Fatal("the embedded migrations hold no file named *_rls_key_*.sql, so this test checks no key migration")
	}
	var policied int
	var unmigrated []string
	for _, table := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if RowSecurityClasses[table].Class == RowSecurityNone {
			continue
		}
		policied++
		if _, ok := named[table]; !ok && table != "meaning_vectors_default" {
			unmigrated = append(unmigrated, table)
		}
	}
	if want := policied - 1; files != want {
		t.Errorf("the embedded migrations hold %d first files named *_row_security_*.sql, want %d: one for each of the %d tables store.RowSecurityClasses puts in a class with policies, meaning_vectors and meaning_vectors_default sharing one; tables with no file: %s",
			files, want, policied, strings.Join(unmigrated, ", "))
	}
}

// checkKeyMigrationShape holds the embedded key migration name to its shape
// (TestEveryOneTableMigrationIsItsShape), naming the file in each error.
func checkKeyMigrationShape(t *testing.T, name string) {
	t.Helper()
	match := rlsKeyMigration.FindStringSubmatch(name)
	if match == nil {
		t.Errorf("%s matches *_rls_key_*.sql, which the slice line count leaves out, but is not named <UTC>_rls_key_<table>.up.sql", name)
		return
	}
	table := match[1]
	if classed, ok := RowSecurityClasses[table]; !ok || classed.Class == RowSecurityNone {
		t.Errorf("%s names the table %s, which store.RowSecurityClasses does not put in a class with policies", name, table)
	}
	sql, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	statements := pgmigrate.Statements(string(sql))
	if len(statements) == 0 {
		t.Errorf("%s holds no statement", name)
	}
	addsColumn := false
	for _, statement := range statements {
		on, adds, problem := keyStatementOf(statement)
		switch {
		case problem != "":
			t.Errorf("%s holds %q: %s", name, statement, problem)
		case on != table:
			t.Errorf("%s holds %q, on the table %s, where its name names %s", name, statement, on, table)
		}
		addsColumn = addsColumn || adds
	}
	if addsColumn && !slices.Contains(KeyFillTables(), table) {
		t.Errorf("%s adds a key column to %s, which no fill of store's keyFills keys, so its rows stored before it would stay unkeyed", name, table)
	}
}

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
