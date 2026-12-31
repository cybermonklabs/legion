package store

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const keyFillTable = "dispatch.key_fill"

const keysPassed = "dispatch.keys_passed_"

const keysStrayed = "dispatch.keys_strayed_"

var lookupHints = []struct {
	on   *regexp.Regexp
	hint string
}{
	{regexp.MustCompile(`p\.kind = case t\.(\w+) when 'lens_block' then 'block' else t\.\w+ end`),
		`t.${1} <> 'value' and t.${1} = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)`},
	{regexp.MustCompile(`p\.ref_key = split_part\(t\.(\w+), '#', 1\)`),
		`split_part(t.${1}, '#', 1) collate "C" = p.ref_key and t.${1} collate "C" >= p.ref_key and t.${1} collate "C" < p.ref_key || '$$'`},
	{regexp.MustCompile(`t\.(\w+) like '(\w+)/%' and p\.id::text = split_part\(split_part\(`),
		`split_part(t.${1}, '#', 1) collate "C" >= '${2}/' || p.id::text and split_part(t.${1}, '#', 1) collate "C" < '${2}/' || p.id::text || '0'` +
			` and t.${1} collate "C" >= '${2}/' || p.id::text and t.${1} collate "C" < '${2}/' || p.id::text || '0'`},
	{regexp.MustCompile(`\(p\.ref_key = t\.(\w+) or p\.id::text = t\.\w+\)`), `t.${1} = any(array[p.ref_key, p.id::text])`},
	{regexp.MustCompile(`t\.kind = '(\w+)_(?:block|part)' and p\.id::text = split_part\(split_part\(t\.id,`), `split_part(t.id, '#', 1) = '${1}/' || p.id::text`},
	{regexp.MustCompile(`t\.kind = '(\w+)_(?:block|part)' and p\.id::text = split_part\(split_part\(t\.owner_key,`), `t.owner_key = '${1}/' || p.id::text`},
	{regexp.MustCompile(`t\.kind = 'document_block' and p\.id::text = split_part\(t\.owner_key,`), `t.owner_key = p.id::text`},
	{regexp.MustCompile(`^p\.kind = t\.from_kind and p\.id = t\.from_id$`), `(t.to_kind <> 'value' or t.to_kind = 'value')`},
	{regexp.MustCompile(`^p\.kind = t\.to_kind and p\.id = t\.to_id$`), `t.to_kind <> 'value'`},
}

func lookupCondition(edges []RowSecurityParent) string {
	conditions := make([]string, len(edges))
	for index, edge := range edges {
		var terms []string
		if edge.Lookup != "" {
			terms = append(terms, edge.Lookup)
		}
		for _, hint := range lookupHints {
			if found := hint.on.FindStringSubmatchIndex(edge.On); found != nil {
				terms = append(terms, string(hint.on.ExpandString(nil, hint.hint, edge.On, found)))
			}
		}
		conditions[index] = strings.Join(append(terms, edge.On), " and ")
	}
	if len(conditions) == 1 {
		return conditions[0]
	}
	return "(" + strings.Join(conditions, ") or (") + ")"
}

func (l RowSecurityList) restampBelow(child, row, on string) string {
	key := pgx.Identifier{l.KeyColumns(child)[0]}.Sanitize()
	return fmt.Sprintf("update public.%s t set %s = t.%s from (select (%s).*) p where %s;", child, key, key, row, on)
}

func (l RowSecurityList) restampAbove(target, row, on string) string {
	key := pgx.Identifier{l.KeyColumns(target)[0]}.Sanitize()
	return fmt.Sprintf("update public.%s p set %s = p.%s from (select (%s).*) t where %s;", target, key, key, row, on)
}

func (l RowSecurityList) propagationOrder(name, alias string) (string, error) {
	columns, err := l.rowOrder(name)
	for index, column := range columns {
		columns[index] = alias + "." + column
	}
	return strings.Join(columns, ", "), err
}

func (l RowSecurityList) lockBelow(changed, child, row, on string) (string, error) {
	order, err := l.propagationOrder(child, "t")
	return fmt.Sprintf("if %s then\n  perform 1 from public.%s t, (select (%s).*) p where %s order by %s for update of t;\nend if;\n", changed, child, row, on, order), err
}

func (l RowSecurityList) lockAbove(changed, target, row, on string) (string, error) {
	order, err := l.propagationOrder(target, "p")
	return fmt.Sprintf("if %s then\n  perform 1 from public.%s p, (select (%s).*) t where %s order by %s for update of p;\nend if;\n", changed, target, row, on, order), err
}

func (l RowSecurityList) lockUpper(changed, child, row, on, upper, changesOn string) (string, error) {
	order, err := l.propagationOrder(upper, "p")
	return fmt.Sprintf("if %s then\n  perform 1 from (select t.* from public.%s t, (select (%s).*) p where %s) t, public.%s p where %s order by %s for no key update of p;\nend if;\n", changed, child, row, on, upper, changesOn, order), err
}

var (
	conditionWord  = regexp.MustCompile(`[()]|\b(?:case|end|and|or|between)\b`)
	columnsEqual   = regexp.MustCompile(`^([pt])\.(\w+) = ([pt])\.(\w+)$`)
	namedColumn    = regexp.MustCompile(`^p\.id = t\.(\w+)$`)
	columnIsOneOf  = regexp.MustCompile(`^t\.(\w+) (?:=|in) \(?('[^']*'(?:, '[^']*')*)\)?$`)
	parentColumnIs = regexp.MustCompile(`^p\.(\w+) = ('[^']*')$`)
)

func conjuncts(on string) []string {
	unquoted := sqlString.ReplaceAllStringFunc(on, func(literal string) string { return strings.Repeat("_", len(literal)) })
	var terms []string
	start, depth := 0, 0
	for _, at := range conditionWord.FindAllStringIndex(unquoted, -1) {
		switch unquoted[at[0]:at[1]] {
		case "(", "case":
			depth++
		case ")", "end":
			depth--
		case "and":
			if depth == 0 {
				terms = append(terms, strings.TrimSpace(on[start:at[0]]))
				start = at[1]
			}
		default:
			if depth == 0 {
				return []string{on}
			}
		}
	}
	return append(terms, strings.TrimSpace(on[start:]))
}

func joinedColumns(on, row string) []string {
	var pairs []string
	for _, term := range conjuncts(on) {
		sides := columnsEqual.FindStringSubmatch(term)
		switch {
		case sides == nil || sides[1] == sides[3]:
			return nil
		case sides[1] == row:
			pairs = append(pairs, sides[2]+" "+sides[4])
		default:
			pairs = append(pairs, sides[4]+" "+sides[2])
		}
	}
	slices.Sort(pairs)
	return slices.Compact(pairs)
}

func contradicts(one, other string) bool {
	allowed := func(on string) map[string][]string {
		values := map[string][]string{}
		for _, term := range conjuncts(on) {
			if found := columnIsOneOf.FindStringSubmatch(term); found != nil {
				values[found[1]] = sqlString.FindAllString(found[2], -1)
			}
		}
		return values
	}
	held := allowed(one)
	for column, values := range allowed(other) {
		if among, found := held[column]; found && !slices.ContainsFunc(values, func(value string) bool { return slices.Contains(among, value) }) {
			return true
		}
	}
	return false
}

type propagationStep struct {
	table, on string
	edges     []RowSecurityParent
	above     bool
	inserted  string
	joins     []string
	changed   []string
}

func (l RowSecurityList) passesTo(parent, child string) []RowSecurityParent {
	current, found := l[child]
	if found && !slices.ContainsFunc(slices.Concat(current.Parents, current.Targets), func(edge RowSecurityParent) bool { return !edge.Copy }) {
		return nil
	}
	return l.liveEdges(parent, child)
}

func (l RowSecurityList) propagationSteps(parent string, installed []string) []propagationStep {
	var changes []RowSecurityParent
	if slices.Contains(installed, parent) {
		changes = slices.DeleteFunc(slices.Clone(l[parent].Changes), func(changed RowSecurityParent) bool { return !l[changed.Table].installed() })
	}
	var steps []propagationStep
	for _, child := range slices.Sorted(maps.Keys(l)) {
		if !slices.Contains(installed, child) {
			continue
		}
		edges := slices.DeleteFunc(l.passesTo(parent, child), func(edge RowSecurityParent) bool {
			joined := joinedColumns(edge.On, "t")
			return len(joined) != 0 && slices.ContainsFunc(changes, func(changed RowSecurityParent) bool {
				return changed.Table == child && slices.Equal(joined, joinedColumns(changed.On, "p"))
			})
		})
		if len(edges) == 0 {
			continue
		}
		step := propagationStep{table: child, on: lookupCondition(edges), edges: edges}
		if late := slices.DeleteFunc(slices.Clone(edges), func(edge RowSecurityParent) bool {
			return !edge.Late && parent != "agent_sessions"
		}); len(late) != 0 {
			for index, edge := range late {
				if edge.LateWhen != "" {
					late[index].On += " and " + edge.LateWhen
				}
			}
			step.inserted = lookupCondition(late)
		}
		steps = append(steps, step)
	}
	for _, changed := range changes {
		steps = append(steps, propagationStep{table: changed.Table, on: changed.On, edges: from{changed}, above: true, inserted: changed.On})
	}
	slices.SortStableFunc(steps, func(a, b propagationStep) int { return cmp.Compare(l[a.table].place(), l[b.table].place()) })
	return steps
}

func (t RowSecurityTable) place() int { return cmp.Or(t.LockOrder, math.MaxInt) }

type propagationUpperStep struct {
	step      propagationStep
	table, on string
}

func (l RowSecurityList) propagationUppers(parent string, steps []propagationStep) []propagationUpperStep {
	var uppers []propagationUpperStep
	for _, step := range steps {
		for _, change := range l[step.table].Changes {
			upper := l[change.Table]
			if change.Table != parent && upper.installed() && upper.place() < l[step.table].place() &&
				slices.ContainsFunc(step.edges, func(edge RowSecurityParent) bool { return !contradicts(edge.On, change.On) }) {
				uppers = append(uppers, propagationUpperStep{step: step, table: change.Table, on: change.On})
			}
		}
	}
	slices.SortStableFunc(uppers, func(a, b propagationUpperStep) int { return cmp.Compare(l[a.table].place(), l[b.table].place()) })
	return uppers
}

func (l RowSecurityList) propagationWrite(step propagationStep, changed, row string, installed []string) (string, error) {
	restamp, alias := l.restampBelow, "t"
	if step.above {
		restamp, alias = l.restampAbove, "p"
	}
	var taken string
	var err error
	if l[step.table].OrdersRestamp || slices.ContainsFunc(installed, func(child string) bool { return len(l.passesTo(step.table, child)) != 0 }) {
		if step.above {
			taken, err = l.lockAbove(changed, step.table, row, step.on)
		} else {
			taken, err = l.lockBelow(changed, step.table, row, step.on)
		}
	}
	if err != nil {
		return "", err
	}
	write, err := l.countedRestamp(step.table, alias, restamp(step.table, row, step.on))
	return taken + write, err
}

func (l RowSecurityList) countedRestamp(table, alias, update string) (string, error) {
	if len(l[table].JudgedTriggers) == 0 {
		return update + "\n" + countPassed(table, ""), nil
	}
	identity := storedRow[table]
	if len(identity) == 0 {
		identity = l[table].KeyOrder
	}
	if len(identity) == 0 {
		return "", fmt.Errorf("row security: %s has no KeyOrder", table)
	}
	columns := "'{" + strings.Join(append(slices.Clone(l.KeyColumns(table)), "copied_project_keys", "copied_owner_required", "copied_parties"), ",") + "}'::text[]"
	same, order := make([]string, len(identity)), make([]string, len(identity))
	for index, column := range identity {
		same[index], order[index] = "stored."+column+" = "+alias+"."+column, alias+"."+column
	}
	update = strings.TrimSuffix(update, ";")
	_, rows, _ := strings.Cut(update, " from ")
	return fmt.Sprintf(`if current_setting('%[3]s', true) <> '' then
  perform 1 from public.%[4]s %[8]s, %[6]s order by %[7]s for no key update of %[8]s;
end if;
with given as (
  %[1]s
  returning case when current_setting('%[3]s', true) <> '' then
    to_jsonb(%[8]s) - %[2]s is distinct from (select to_jsonb(stored) - %[2]s from public.%[4]s stored where %[5]s)
  else false end as other
) select count(*), count(*) filter (where given.other) into passed, strayed from given;
`, update, columns, keyFillTable, table, strings.Join(same, " and "), rows, strings.Join(order, ", "), alias) + countPassed(table, "strayed"), nil
}

var storedRow = map[string][]string{
	"comment_list_marks": {"artifact_id", "comment_id"},
	"comment_watermarks": {"artifact_id"},
}

func countPassed(table, strayed string) string {
	counted, told := "get diagnostics passed = row_count;\n", ""
	if strayed != "" {
		counted = ""
		told = fmt.Sprintf("  if %[1]s > 0 then perform set_config('%[2]s', %[1]s::text, true); end if;\n", strayed, keysStrayed+table)
	}
	return counted + fmt.Sprintf(`if current_setting('%[1]s', true) <> '' then
  perform set_config('%[2]s', (coalesce(nullif(current_setting('%[2]s', true), ''), '0')::bigint + passed)::text, true);
%[3]send if;
`, keyFillTable, keysPassed+table, told)
}

func (l RowSecurityList) withoutUnfilled(step propagationStep, on string) string {
	row := "t"
	if step.above {
		row = "p"
	}
	return "(" + on + ") and not (" + l.unfilledRow(step.table, row) + ")"
}

func (l RowSecurityList) holdsOtherKeys(name, expected string) string {
	columns := l.KeyColumns(name)
	stored, given := make([]string, len(columns)), make([]string, len(columns))
	for index, column := range columns {
		stored[index], given[index] = "t."+pgx.Identifier{column}.Sanitize(), "expected."+pgx.Identifier{"key_" + column}.Sanitize()
	}
	return "row(" + strings.Join(stored, ", ") + ") is distinct from (select row(" + strings.Join(given, ", ") + ") from (" + expected + ") expected)"
}

func (l RowSecurityList) readsNoKeys(parent string, step propagationStep) bool {
	return step.above && !slices.ContainsFunc(l[step.table].edges(), func(edge RowSecurityParent) bool { return edge.Table == parent })
}

func (l RowSecurityList) keysRead(parent string, step propagationStep) []string {
	if l.readsNoKeys(parent, step) {
		return nil
	}
	columns := l.KeyColumns(parent)
	above, below := l[parent], l[step.table]
	takes := func(edge RowSecurityParent) bool { return edge.Table == parent && !edge.Copy }
	if step.above || above.TargetOnly || !above.HasTargets() || slices.ContainsFunc(below.Targets, takes) ||
		slices.ContainsFunc(below.Parents, func(edge RowSecurityParent) bool { return takes(edge) && edge.Second }) {
		return columns
	}
	return slices.DeleteFunc(columns, func(column string) bool {
		return slices.Contains([]string{above.TargetColumn(), "target_owner_required", "target_parties", "source_rule_required", "words_unread"}, column)
	})
}

func propagationGuard(step propagationStep, row, statements string, passed int) string {
	var guards []string
	if row == "old" {
		guards = append(guards, changedColumns(step.joins))
	} else if len(step.changed) < passed {
		guards = append(guards, changedColumns(step.changed))
	}
	guards = append(guards, "(started is null or '"+step.table+"' = any(started))")
	return "if " + strings.Join(guards, " and ") + " then\n" + statements + "end if;\n"
}

func (l RowSecurityList) insertGuard(parent string, step propagationStep, statements string) string {
	var guards []string
	for _, term := range conjuncts(step.inserted) {
		if fixed := parentColumnIs.FindStringSubmatch(term); fixed != nil {
			guards = append(guards, "new."+fixed[1]+" = "+fixed[2])
		}
		if named := namedColumn.FindStringSubmatch(term); named != nil && step.above && l[parent].preparedPassOn {
			guards = append(guards, "new."+named[1]+" is not null")
		}
	}
	if len(guards) == 0 {
		return statements
	}
	return "if " + strings.Join(guards, " and ") + " then\n" + statements + "end if;\n"
}

func (l RowSecurityList) firstKeys(name string, passed []string) string {
	table := l[name]
	key := table.KeyColumn()
	if table.TargetOnly {
		key = table.TargetColumn()
	}
	first := fmt.Sprintf("old.%[1]s is null and new.%[1]s is not null", key)
	if !table.TargetOnly && l.HoldsOwner(name) {
		first = fmt.Sprintf("old.%[1]s is null and old.%[2]s is null and (new.%[1]s is not null or new.%[2]s is not null)", key, table.OwnerColumn())
	}
	if table.TargetOnly || !table.HasTargets() {
		return first
	}
	target := table.TargetColumn()
	completed := []string{fmt.Sprintf("old.%[1]s is null and new.%[1]s is not null", target)}
	for _, column := range passed {
		if column != target && column != "target_owner_required" && column != "target_parties" {
			completed = append(completed, fmt.Sprintf("new.%[1]s is not distinct from old.%[1]s", column))
		}
	}
	return "(" + first + ") or (" + strings.Join(completed, " and ") + ")"
}

func (l RowSecurityList) holdChanged(parent, readStarted string, passed, written []string) string {
	return "  if " + l.firstKeys(parent, passed) + " then\n    " + readStarted +
		"    if not (started && array['" + strings.Join(written, "', '") + "']) then return null; end if;\n  end if;\n" +
		"  perform 1 from public." + parent + " held where held.ctid = new.ctid for update;\n"
}

type passOnFunction struct{ name, takes, types, answers, called string }

const calledPassOn = `create or replace function public.%[1]s_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
perform public.%[1]s_row_security_passed(new, old, tg_op);
return null;
end
$$;
revoke all on function public.%[1]s_row_security_propagate() from public;
`

func (l RowSecurityList) propagateSQL(parent string, installed []string) (string, error) {
	steps := l.propagationSteps(parent, installed)
	if !l[parent].passesKeys() || len(steps) == 0 {
		return "", nil
	}
	keyColumns := l.KeyColumns(parent)
	passed := slices.Clone(keyColumns)
	for index, step := range steps {
		alias := "p"
		if step.above {
			alias = "t"
		}
		edges := make([]string, len(step.edges))
		for at, edge := range step.edges {
			edges[at] = edge.On
		}
		joins, err := columnsRead(strings.Join(edges, " "), alias)
		if err != nil {
			return "", err
		}
		stepChanged := l.keysRead(parent, step)
		for _, column := range joins {
			if !slices.Contains(passed, column) {
				passed = append(passed, column)
			}
			if !slices.Contains(stepChanged, column) {
				stepChanged = append(stepChanged, column)
			}
		}
		step.joins, step.changed = joins, stepChanged
		steps[index] = step
	}
	sessionTuples := !l[parent].sessionTuplesBefore && parent == "agent_sessions" && slices.Contains(installed, "graph_tuples")
	if sessionTuples {
		steps = slices.DeleteFunc(steps, func(step propagationStep) bool { return step.table == "graph_tuples" })
	}
	if !l[parent].sessionTuplesBefore && parent == "graph_nodes" {
		for index := range steps {
			if steps[index].table == "graph_tuples" {
				steps[index].on = "(" + steps[index].on + ") and not (p.kind = 'session' and exists (select from public.agent_sessions session_row where session_row.id = p.id))"
			}
		}
	}
	readStarted := "started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null" + l.betweenWalks(parent, steps) + ");\n"
	changed := changedColumns(passed)
	passesUpdates := func(step propagationStep) bool { return step.above || l[parent].FixedKeys == "" }
	var inserted, updated strings.Builder
	if l[parent].ConversationFileLock {
		inserted.WriteString(conversationFileLockSQL())
	}
	if l[parent].LeavesUnfilled {
		inserted.WriteString("  " + readStarted)
	}
	for _, upper := range l.propagationUppers(parent, steps) {
		if upper.step.inserted != "" {
			taken, err := l.lockUpper("tg_op = 'INSERT'", upper.step.table, "new", upper.step.inserted, upper.table, upper.on)
			if err != nil {
				return "", err
			}
			inserted.WriteString(taken)
		}
		if !passesUpdates(upper.step) {
			continue
		}
		for _, row := range []string{"new", "old"} {
			taken, err := l.lockUpper(changed, upper.step.table, row, upper.step.on, upper.table, upper.on)
			if err != nil {
				return "", err
			}
			updated.WriteString(propagationGuard(upper.step, row, taken, len(passed)))
		}
	}
	for _, step := range steps {
		if step.inserted != "" {
			onInsert := step
			onInsert.on = step.inserted
			switch {
			case parent == "agent_sessions":
				onInsert.on = l.withoutUnfilled(step, step.inserted)
			case l[parent].StoredAgain:
				expected, err := l.keysOfRow(step.table, false)
				if err != nil {
					return "", err
				}
				onInsert.on = "(" + step.inserted + ") and " + l.holdsOtherKeys(step.table, expected)
			case l[parent].LeavesUnfilled && !step.above:
				onInsert.on = "(" + step.inserted + ") and ('" + step.table + "' = any(started) or not (" + l.unfilledRow(step.table, "t") + "))"
			}
			write, err := l.propagationWrite(onInsert, "tg_op = 'INSERT'", "new", installed)
			if err != nil {
				return "", err
			}
			inserted.WriteString(l.insertGuard(parent, step, write))
		}
		if !passesUpdates(step) {
			continue
		}
		if step.table == parent {
			step.on = l.withoutUnfilled(step, step.on)
		}
		for _, row := range []string{"new", "old"} {
			write, err := l.propagationWrite(step, changed, row, installed)
			if err != nil {
				return "", err
			}
			if step.table == parent {
				write = "if current_setting('" + keyFillTable + "', true) is distinct from '" + parent + "' then\n" + write + "end if;\n"
			}
			updated.WriteString(propagationGuard(step, row, write, len(passed)))
		}
	}
	var written []string
	for _, step := range steps {
		if passesUpdates(step) && !slices.Contains(written, step.table) {
			written = append(written, step.table)
		}
	}
	if sessionTuples {
		written = append(written, "graph_tuples")
	}
	held := l.holdChanged(parent, readStarted, passed, written)
	declarations := ""
	if sessionTuples {
		insertedText, updatedText := inserted.String(), updated.String()
		inserted.Reset()
		updated.Reset()
		inserted.WriteString(sessionTuplesPrepareSQL())
		inserted.WriteString(insertedText)
		inserted.WriteString(sessionTuplesFinishSQL())
		eligible := "(started is null or 'graph_tuples' = any(started))"
		updated.WriteString("if " + eligible + " then\n" + sessionTuplesPrepareSQL() + "end if;\n")
		updated.WriteString(updatedText)
		updated.WriteString("if " + eligible + " then\n" + sessionTuplesFinishSQL() + "end if;\n")
		declarations = " tuple_count bigint;"
	}
	if slices.ContainsFunc(steps, func(step propagationStep) bool { return len(l[step.table].JudgedTriggers) != 0 }) {
		declarations += " strayed bigint;"
	}
	planCache := ""
	if l[parent].GenericPlanPropagation || l[parent].preparedPassOn {
		planCache = " set plan_cache_mode = force_generic_plan"
	}
	function := passOnFunction{name: parent + "_row_security_propagate", answers: "trigger"}
	if l[parent].preparedPassOn {
		function = passOnFunction{name: parent + "_row_security_passed", takes: fmt.Sprintf("new public.%[1]s, old public.%[1]s, tg_op text", parent),
			types: fmt.Sprintf("public.%[1]s, public.%[1]s, text", parent), answers: "public." + parent, called: fmt.Sprintf(calledPassOn, parent)}
	}
	if !slices.ContainsFunc(steps, passesUpdates) {
		return fmt.Sprintf(`create or replace function public.%s(%s) returns %s
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$
declare passed bigint;%s
begin
if tg_op = 'INSERT' then
%send if;
return null;
end
$$;
revoke all on function public.%s(%s) from public;
%screate or replace trigger zz_row_security_propagate after insert on public.%s for each row execute function public.%s_row_security_propagate();
`, function.name, function.takes, function.answers, planCache, declarations, inserted.String(), function.name, function.types, function.called, parent, parent), nil
	}
	return fmt.Sprintf(`create or replace function public.%s(%s) returns %s
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$
declare started text[]; passed bigint;%s
begin
if tg_op = 'INSERT' then
%selse
  if not %s then return null; end if;
%s%send if;
return null;
end
$$;
revoke all on function public.%s(%s) from public;
%screate or replace trigger zz_row_security_propagate after insert or update on public.%s for each row execute function public.%s_row_security_propagate();
`, function.name, function.takes, function.answers, planCache, declarations, inserted.String(), changedColumns(passed), held, updated.String(),
		function.name, function.types, function.called, parent, parent), nil
}

func sessionTuplesPrepareSQL() string {
	return `select count(*) into tuple_count from (
  select seq from public.graph_tuples where to_kind = 'session' and to_id = new.id
  union all
  select seq from public.graph_tuples where from_kind = 'session' and from_id = new.id and to_kind <> 'value'
    and not (to_kind = 'session' and to_id = new.id)
  limit 201
) named_tuples;
if tuple_count > 200 or exists (select from public.session_tuple_marks where session_id = new.id) then
  insert into public.session_tuple_marks (session_id) values (new.id)
  on conflict (session_id) do update set place = 'to', after_kind = null, after_at = null, after_seq = null, done = 0,
    made_at = least(session_tuple_marks.made_at, excluded.made_at);
end if;
`
}

func sessionTuplesFinishSQL() string {
	return `if not exists (select from public.session_tuple_marks where session_id = new.id) then
  update public.graph_tuples set project_key = project_key
  where (to_kind = 'session' and to_id = new.id)
     or (from_kind = 'session' and from_id = new.id and to_kind <> 'value');
` + countPassed("graph_tuples", "") + `end if;
`
}
