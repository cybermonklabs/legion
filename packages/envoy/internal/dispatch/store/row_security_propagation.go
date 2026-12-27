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

// lookupHints let an index find the rows, t, that one changed row, p, names. Each follows from the condition that it is
// added to, so it leaves no row out. A block's id is its owner, '#' and the block, and an owner can hold more than one
// slash, so a range in byte order finds the blocks: '$' follows '#', and '0' follows '/'. A window's owner is always one
// item, so an equality finds it.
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
	// The indexes on the source of a tuple are two, one for the plain values and one for the rest.
	{regexp.MustCompile(`^p\.kind = t\.from_kind and p\.id = t\.from_id$`), `(t.to_kind <> 'value' or t.to_kind = 'value')`},
	{regexp.MustCompile(`^p\.kind = t\.to_kind and p\.id = t\.to_id$`), `t.to_kind <> 'value'`},
}

// lookupCondition puts the hints of an edge before its condition, because PostgreSQL can check conditions in the order in
// which they are written.
func lookupCondition(edges []RowSecurityParent) string {
	conditions := make([]string, len(edges))
	for index, edge := range edges {
		var terms []string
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

// lockBelow takes the rows of child that a change stamps again, in their order. Each row's own propagation takes it for
// update only after the whole statement has written it, which is too late to keep two writes in one order.
func (l RowSecurityList) lockBelow(changed, child, row, on string) (string, error) {
	order, err := l.propagationOrder(child, "t")
	return fmt.Sprintf("if %s then\n  perform 1 from public.%s t, (select (%s).*) p where %s order by %s for update of t;\nend if;\n", changed, child, row, on, order), err
}

// lockAbove is lockBelow for the rows of target that the changed row's Changes name.
func (l RowSecurityList) lockAbove(changed, target, row, on string) (string, error) {
	order, err := l.propagationOrder(target, "p")
	return fmt.Sprintf("if %s then\n  perform 1 from public.%s p, (select (%s).*) t where %s order by %s for update of p;\nend if;\n", changed, target, row, on, order), err
}

// lockUpper takes the rows of upper that the rows of child, which the changed row names, pass a change to. A change of
// such a row takes it first and the rows of child after it.
func (l RowSecurityList) lockUpper(changed, child, row, on, upper, changesOn string) (string, error) {
	order, err := l.propagationOrder(upper, "p")
	return fmt.Sprintf("if %s then\n  perform 1 from (select t.* from public.%s t, (select (%s).*) p where %s) t, public.%s p where %s order by %s for no key update of p;\nend if;\n", changed, child, row, on, upper, changesOn, order), err
}

var (
	conditionWord = regexp.MustCompile(`[()]|\b(?:case|end|and|or|between)\b`)
	columnsEqual  = regexp.MustCompile(`^([pt])\.(\w+) = ([pt])\.(\w+)$`)
	columnIsOneOf = regexp.MustCompile(`^t\.(\w+) (?:=|in) \(?('[^']*'(?:, '[^']*')*)\)?$`)
	// parentColumnIs is a condition on the changed row alone.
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

// propagationStep is one table whose rows a change of another row's keys stamps again.
type propagationStep struct {
	table, on string
	// edges are on without its lookup hints, whose text the column reader refuses.
	edges []RowSecurityParent
	// above says that the changed row's Changes name the rows, so they are p in on, and the changed row is t.
	above bool
	// inserted is on for the rows that the changed row's insert stamps too, and empty if it stamps none.
	inserted string
	// joins are the columns of the changed row that on reads.
	joins []string
	// changed are the columns of the changed row whose change reaches this step.
	changed []string
}

// passesTo are the edges by which a change of parent's keys reaches child in l.
func (l RowSecurityList) passesTo(parent, child string) []RowSecurityParent {
	current, found := l[child]
	if found && !slices.ContainsFunc(slices.Concat(current.Parents, current.Targets), func(edge RowSecurityParent) bool { return !edge.Copy }) {
		return nil
	}
	return l.liveEdges(parent, child)
}

// propagationSteps are in the order in which a propagation takes the tables: by LockOrder, then the rest by name. An edge
// that names the same rows as the parent's Changes is left to those, which reach the rows on an insert and before a fill too.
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

// propagationUpperStep is a table whose rows the rows of step pass a change to in turn, and that a write takes before them.
type propagationUpperStep struct {
	step      propagationStep
	table, on string
}

// propagationUppers leaves out the changed row's own table, because the change holds that row already, and a table that
// none of the rows of step can pass a change to.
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

// propagationWrite stamps the rows of one step again, for the changed row as row holds it. It takes rows that pass keys
// on themselves, or whose table sets OrdersRestamp, in their order first.
func (l RowSecurityList) propagationWrite(step propagationStep, changed, row string, installed []string) (string, error) {
	restamp := l.restampBelow(step.table, row, step.on)
	if step.above {
		restamp = l.restampAbove(step.table, row, step.on)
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
	return taken + restamp + "\n", err
}

// withoutUnfilled leaves the rows without keys out of on, a condition of step. A table's fill gives them theirs from the
// keys that this change leaves, because it is done only after a pass that gave no row any keys. Without this, a message
// would stamp a whole chain of answers in one transaction, and a session that the fill records would stamp each of its
// old events.
func (l RowSecurityList) withoutUnfilled(step propagationStep, on string) string {
	row := "t"
	if step.above {
		row = "p"
	}
	return "(" + on + ") and not (" + l.unfilledRow(step.table, row) + ")"
}

// keysRead are the key columns of parent whose change can change the rows of step. A row that takes its home alone from
// parent reads none of parent's targets.
func (l RowSecurityList) keysRead(parent string, step propagationStep) []string {
	columns := l.KeyColumns(parent)
	above, below := l[parent], l[step.table]
	takes := func(edge RowSecurityParent) bool { return edge.Table == parent && !edge.Copy }
	if step.above || above.TargetOnly || !above.HasTargets() || slices.ContainsFunc(below.Targets, takes) ||
		slices.ContainsFunc(below.Parents, func(edge RowSecurityParent) bool { return takes(edge) && edge.Second }) {
		return columns
	}
	return slices.DeleteFunc(columns, func(column string) bool {
		return slices.Contains([]string{above.TargetColumn(), "target_owner_required", "target_parties"}, column)
	})
}

// propagationGuard lets an update's statements for one step run only where they can find a row that has to change: for the
// former row, only if the change moved the rows that it names; for the new row, only if a key column or a join column of
// the step changed; and below it, only if the fill of the table has started.
func propagationGuard(step propagationStep, row, statements string, passed int) string {
	var guards []string
	if row == "old" {
		guards = append(guards, changedColumns(step.joins))
	} else if len(step.changed) < passed {
		guards = append(guards, changedColumns(step.changed))
	}
	if !step.above {
		guards = append(guards, "(started is null or '"+step.table+"' = any(started))")
	}
	if len(guards) == 0 {
		return statements
	}
	return "if " + strings.Join(guards, " and ") + " then\n" + statements + "end if;\n"
}

// insertGuard runs an insert's statements for one step only for a new row whose own columns can meet on.
func insertGuard(on, statements string) string {
	var guards []string
	for _, term := range conjuncts(on) {
		if fixed := parentColumnIs.FindStringSubmatch(term); fixed != nil {
			guards = append(guards, "new."+fixed[1]+" = "+fixed[2])
		}
	}
	if len(guards) == 0 {
		return statements
	}
	return "if " + strings.Join(guards, " and ") + " then\n" + statements + "end if;\n"
}

// firstKeys is whether an update gives a row of name the keys that it had none of.
func (l RowSecurityList) firstKeys(name string) string {
	key := l[name].KeyColumn()
	if l[name].TargetOnly {
		key = l[name].TargetColumn()
	} else if l.HoldsOwner(name) {
		return fmt.Sprintf("old.%[1]s is null and old.owner is null and (new.%[1]s is not null or new.owner is not null)", key)
	}
	return fmt.Sprintf("old.%[1]s is null and new.%[1]s is not null", key)
}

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
		for index, step := range steps {
			if step.table == "graph_tuples" {
				step.on = "(" + step.on + ") and not (p.kind = 'session' and exists (select from public.agent_sessions session_row where session_row.id = p.id))"
				steps[index] = step
			}
		}
	}
	changed := changedColumns(passed)
	var inserted, updated strings.Builder
	for _, upper := range l.propagationUppers(parent, steps) {
		if upper.step.inserted != "" {
			taken, err := l.lockUpper("tg_op = 'INSERT'", upper.step.table, "new", upper.step.inserted, upper.table, upper.on)
			if err != nil {
				return "", err
			}
			inserted.WriteString(taken)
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
			if parent == "agent_sessions" {
				onInsert.on = l.withoutUnfilled(step, step.inserted)
			}
			write, err := l.propagationWrite(onInsert, "tg_op = 'INSERT'", "new", installed)
			if err != nil {
				return "", err
			}
			inserted.WriteString(insertGuard(step.inserted, write))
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
	marks := ""
	if sessionTuples || slices.ContainsFunc(steps, func(step propagationStep) bool { return !step.above }) {
		marks = "  if " + l.firstKeys(parent) + " then\n    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);\n  end if;\n"
	}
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
	planCache := ""
	if l[parent].GenericPlanPropagation {
		planCache = " set plan_cache_mode = force_generic_plan"
	}
	if l[parent].FixedKeys != "" && !slices.ContainsFunc(steps, func(step propagationStep) bool { return step.above }) {
		return fmt.Sprintf(`create or replace function public.%s_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$
begin
if tg_op = 'INSERT' then
%send if;
return null;
end
$$;
revoke all on function public.%s_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert on public.%s for each row execute function public.%s_row_security_propagate();
`, parent, planCache, inserted.String(), parent, parent, parent), nil
	}
	return fmt.Sprintf(`create or replace function public.%s_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$
declare started text[];%s
begin
if tg_op = 'INSERT' then
%selse
  if not %s then return null; end if;
  perform 1 from public.%s held where held.ctid = new.ctid for update;
%s%send if;
return null;
end
$$;
revoke all on function public.%s_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.%s for each row execute function public.%s_row_security_propagate();
`, parent, planCache, declarations, inserted.String(), changedColumns(passed), parent, marks, updated.String(), parent, parent, parent), nil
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
  on conflict (session_id) do update set place = 'to', after_kind = null, after_at = null, after_seq = null, done = 0;
end if;
`
}

func sessionTuplesFinishSQL() string {
	return `if not exists (select from public.session_tuple_marks where session_id = new.id) then
  update public.graph_tuples set project_key = project_key
  where (to_kind = 'session' and to_id = new.id)
     or (from_kind = 'session' and from_id = new.id and to_kind <> 'value');
end if;
`
}
