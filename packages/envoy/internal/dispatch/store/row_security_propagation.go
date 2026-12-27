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

func lookupCondition(edges []RowSecurityParent) string {
	conditions := make([]string, len(edges))
	for index, edge := range edges {
		conditions[index] = edge.On
		for _, hint := range lookupHints {
			if found := hint.on.FindStringSubmatchIndex(edge.On); found != nil {
				conditions[index] += " and " + string(hint.on.ExpandString(nil, hint.hint, edge.On, found))
			}
		}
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

// propagationStep is one table whose rows a change of another row's keys stamps again.
type propagationStep struct {
	table, on string
	// edges is on without its lookup hints, whose text the column reader refuses.
	edges string
	// above says that the changed row's Changes name the rows, so they are p in on, and the changed row is t.
	above bool
	// inserted says that the changed row's insert stamps them too.
	inserted bool
	// joins are the columns of the changed row that on reads.
	joins []string
}

// passesTo are the edges by which a change of parent's keys reaches child. A migration renders an earlier list, and a
// table that follows no row in the current one has a later stamp that keeps what it copied.
func (l RowSecurityList) passesTo(parent, child string) []RowSecurityParent {
	current, found := RowSecurityClasses[child]
	if found && !slices.ContainsFunc(slices.Concat(current.Parents, current.Targets), func(edge RowSecurityParent) bool { return !edge.Copy }) {
		return nil
	}
	return l.liveEdges(parent, child)
}

// propagationSteps are in the order in which a propagation takes the tables: by LockOrder, then the rest by name.
func (l RowSecurityList) propagationSteps(parent string, installed []string) []propagationStep {
	var steps []propagationStep
	for _, child := range slices.Sorted(maps.Keys(l)) {
		if !slices.Contains(installed, child) {
			continue
		}
		edges := l.passesTo(parent, child)
		if len(edges) == 0 {
			continue
		}
		step := propagationStep{table: child, on: lookupCondition(edges),
			inserted: parent == "agent_sessions" || parent == "artifact_versions" && child == "artifacts"}
		for _, edge := range edges {
			step.edges += " " + edge.On
		}
		steps = append(steps, step)
	}
	if slices.Contains(installed, parent) {
		for _, changed := range l[parent].Changes {
			if target, found := l[changed.Table]; found && target.installed() {
				steps = append(steps, propagationStep{table: changed.Table, on: changed.On, edges: changed.On, above: true, inserted: true})
			}
		}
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

// propagationUppers leaves out the changed row's own table, because the change holds that row already.
func (l RowSecurityList) propagationUppers(parent string, steps []propagationStep) []propagationUpperStep {
	var uppers []propagationUpperStep
	for _, step := range steps {
		for _, change := range l[step.table].Changes {
			if upper := l[change.Table]; change.Table != parent && upper.installed() && upper.place() < l[step.table].place() {
				uppers = append(uppers, propagationUpperStep{step: step, table: change.Table, on: change.On})
			}
		}
	}
	slices.SortStableFunc(uppers, func(a, b propagationUpperStep) int { return cmp.Compare(l[a.table].place(), l[b.table].place()) })
	return uppers
}

// propagationWrite stamps the rows of one step again, for the changed row as row holds it. It takes rows that pass keys
// on themselves in their order first.
func (l RowSecurityList) propagationWrite(step propagationStep, changed, row string, installed []string) (string, error) {
	restamp := l.restampBelow
	if step.above {
		restamp = l.restampAbove
	}
	var taken string
	var err error
	if slices.ContainsFunc(installed, func(child string) bool { return len(l.passesTo(step.table, child)) != 0 }) {
		if step.above {
			taken, err = l.lockAbove(changed, step.table, row, step.on)
		} else {
			taken, err = l.lockBelow(changed, step.table, row, step.on)
		}
	}
	return taken + restamp(step.table, row, step.on) + "\n", err
}

// propagationGuard lets an update's statements for one step run only where they can find a row that has to change: for the
// former row, only if the change moved the rows that it names, and below it, only if the fill of the table has started.
func propagationGuard(step propagationStep, row, statements string) string {
	var guards []string
	if row == "old" {
		guards = append(guards, changedColumns(step.joins))
	}
	if !step.above {
		guards = append(guards, "(started is null or '"+step.table+"' = any(started))")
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
	passed := slices.Clone(l.KeyColumns(parent))
	for index, step := range steps {
		alias := "p"
		if step.above {
			alias = "t"
		}
		joins, err := columnsRead(step.edges, alias)
		if err != nil {
			return "", err
		}
		for _, column := range joins {
			if !slices.Contains(passed, column) {
				passed = append(passed, column)
			}
		}
		steps[index].joins = joins
	}
	changed := changedColumns(passed)
	var inserted, updated strings.Builder
	for _, upper := range l.propagationUppers(parent, steps) {
		if upper.step.inserted {
			taken, err := l.lockUpper("tg_op = 'INSERT'", upper.step.table, "new", upper.step.on, upper.table, upper.on)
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
			updated.WriteString(propagationGuard(upper.step, row, taken))
		}
	}
	for _, step := range steps {
		if step.inserted {
			write, err := l.propagationWrite(step, "tg_op = 'INSERT'", "new", installed)
			if err != nil {
				return "", err
			}
			inserted.WriteString(write)
		}
		for _, row := range []string{"new", "old"} {
			write, err := l.propagationWrite(step, changed, row, installed)
			if err != nil {
				return "", err
			}
			updated.WriteString(propagationGuard(step, row, write))
		}
	}
	marks := ""
	if slices.ContainsFunc(steps, func(step propagationStep) bool { return !step.above }) {
		marks = "  if " + l.firstKeys(parent) + " then\n    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);\n  end if;\n"
	}
	planCache := ""
	if parent == "comments" || slices.Contains(graphRowSecurityRelations, parent) {
		planCache = " set plan_cache_mode = force_generic_plan"
	}
	// The fill of a table that has not started gives its rows their keys, so a row's first keys pass that table over. The
	// marks are read after the row's own lock, which waits for each open insert that read the row without keys.
	return fmt.Sprintf(`create or replace function public.%s_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$
declare started text[];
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
`, parent, planCache, inserted.String(), changedColumns(passed), parent, marks, updated.String(), parent, parent, parent), nil
}
