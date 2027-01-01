//go:build testhooks

package store

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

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

func lockGroupsFromTheFront(changed, group, other, row, on string) string {
	reached := fmt.Sprintf("(select %[1]s.repo, %[1]s.head_sha from public.merge_window_merge_groups %[1]s, (select (%[2]s).*) %[3]s where %[4]s)", group, row, other, on)
	return fmt.Sprintf("if %s then\n  perform 1 from %s c join public.merge_window_merge_groups %[3]s using (repo, head_sha) order by c.place, %[3]s.repo, %[3]s.head_sha for update of %[3]s;\nend if;\n",
		changed, MergeGroupsFromTheFront(reached), group)
}

func (l RowSecurityList) lockUpper(changed, child, row, on, upper, changesOn string) (string, error) {
	order, err := l.propagationOrder(upper, "p")
	return fmt.Sprintf("if %s then\n  perform 1 from (select t.* from public.%s t, (select (%s).*) p where %s) t, public.%s p where %s order by %s for no key update of p;\nend if;\n", changed, child, row, on, upper, changesOn, order), err
}

var (
	columnIsOneOf  = regexp.MustCompile(`^t\.(\w+) (?:=|in) \(?('[^']*'(?:, '[^']*')*)\)?$`)
	parentColumnIs = regexp.MustCompile(`^p\.(\w+) = ('[^']*')$`)
)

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
		switch groups := step.table == "merge_window_merge_groups"; {
		case groups && step.above:
			taken = lockGroupsFromTheFront(changed, "p", "t", row, step.on)
		case groups && step.edges[0].Table != step.table:
			taken = lockGroupsFromTheFront(changed, "t", "p", row, step.on)
		case step.above:
			taken, err = l.lockAbove(changed, step.table, row, step.on)
		default:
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

func (l RowSecurityList) propagationGuard(parent string, step propagationStep, row, statements string, passed int) (string, error) {
	joins, err := step.joins()
	if err != nil {
		return "", err
	}
	var guards []string
	if changed := union(l.keysRead(parent, step), joins); row == "old" {
		guards = append(guards, changedColumns(joins))
	} else if len(changed) < passed {
		guards = append(guards, changedColumns(changed))
	}
	guards = append(guards, "(started is null or '"+step.table+"' = any(started))")
	return "if " + strings.Join(guards, " and ") + " then\n" + statements + "end if;\n", nil
}

func (s propagationStep) joins() ([]string, error) {
	alias := "p"
	if s.above {
		alias = "t"
	}
	edges := make([]string, len(s.edges))
	for at, edge := range s.edges {
		edges[at] = edge.On
	}
	return columnsRead(strings.Join(edges, " "), alias)
}

func union(columns, more []string) []string {
	for _, column := range more {
		if !slices.Contains(columns, column) {
			columns = append(columns, column)
		}
	}
	return columns
}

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

func (l RowSecurityList) propagateSQL(parent string, installed []string) (string, error) {
	steps := l.propagationSteps(parent, installed)
	if !l[parent].passesKeys() || len(steps) == 0 {
		return "", nil
	}
	keyColumns := l.KeyColumns(parent)
	passed := slices.Clone(keyColumns)
	for _, step := range steps {
		joins, err := step.joins()
		if err != nil {
			return "", err
		}
		passed = union(passed, joins)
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
			guarded, err := l.propagationGuard(parent, upper.step, row, taken, len(passed))
			if err != nil {
				return "", err
			}
			updated.WriteString(guarded)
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
			inserted.WriteString(insertGuard(step.inserted, write))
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
			guarded, err := l.propagationGuard(parent, step, row, write, len(passed))
			if err != nil {
				return "", err
			}
			updated.WriteString(guarded)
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
	if l[parent].GenericPlanPropagation {
		planCache = " set plan_cache_mode = force_generic_plan"
	}
	if !slices.ContainsFunc(steps, passesUpdates) {
		return fmt.Sprintf(`create or replace function public.%s_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$
declare passed bigint;%s
begin
if tg_op = 'INSERT' then
%send if;
return null;
end
$$;
revoke all on function public.%s_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert on public.%s for each row execute function public.%s_row_security_propagate();
`, parent, planCache, declarations, inserted.String(), parent, parent, parent), nil
	}
	writes, insertTrigger := "insert or update", ""
	onInsert, end := "if tg_op = 'INSERT' then\n"+inserted.String()+"else\n", "end if;\n"
	if l[parent].NarrowInsert {
		writes, insertTrigger = "update", insertTriggerSQL(parent, steps)
		if insertTrigger == "" {
			onInsert, end = "", ""
		}
	}
	return fmt.Sprintf(`create or replace function public.%s_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$
declare started text[]; passed bigint;%s
begin
%s  if not %s then return null; end if;
%s%s%sreturn null;
end
$$;
revoke all on function public.%s_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after %s on public.%s for each row execute function public.%s_row_security_propagate();
%s`, parent, planCache, declarations, onInsert, changedColumns(passed), held, updated.String(), end, parent, writes, parent, parent, insertTrigger), nil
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
