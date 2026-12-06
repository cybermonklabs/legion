package evals

import (
	"fmt"
	"strings"
)

// staged_figures.go holds the one rule by which a staged figure (eval_rebuild_range_figures,
// eval_rebuild_day_figures) applies to the stored figures (eval_range_figures, eval_day_figures):
//
//   - a figure to make (op 'u', not held) writes only where no stored row holds its key;
//   - a figure to update (op 'u', held) writes only where the stored row still stands as the figure
//     was staged against (was_*) and the staged figure moves its fold key, figures or stamp
//     (is distinct from), so a row another build folded to the same figures keeps its built_by;
//   - a figure to delete (op 'd') writes only where the stored row still stands as it was staged
//     against (was_*).
//
// The merge of a commit's staged first paints (paintMergeStatements), a batch of a batched flip's
// apply (stagedRangeApplies, stagedDayApplies), the batch's check for staged figures it left for a
// moved day (stagedSkipped), and a read's overlay of either layer (commitStaging, flipStaging)
// each build their SQL from the parts below, so a read lays a staged figure over a stored one
// everywhere the writer that moves it into the stored figures writes it, and nowhere else. The
// read of a flip's staged day rows tests a moved day in a form equivalent to movedDays.folds,
// built from the same parts (movedDays.windowDays, movedDays.unmovedInWindow): a lookup of each
// staged row in the moved days of the read's window, which its statement reads once and Postgres
// hashes where the planner estimates they fit in hash_mem, in place of a probe of each key its
// project reads.

// stagedKind is one of the two kinds of staged figures (range figures and day figures): its names
// in batch logs and errors, its stored and staged tables, the columns of its key past project_key
// and repo, the columns of its stored value (each having a was_<col> column on the staged table),
// and the span of days each staged figure folds (from, to exclusive, in terms of s).
type stagedKind struct {
	what, stored, staged string
	key, figures         []string
	fromDay, toDay       string
}

var (
	stagedRanges = stagedKind{
		what:    "range figures",
		stored:  "eval_range_figures",
		staged:  "eval_rebuild_range_figures",
		key:     []string{"days", "end_day", "eval_id", "deploy_repo"},
		figures: []string{"fold_key", "figures", "oldest_updated_at"},
		fromDay: "s.end_day - s.days",
		toDay:   "s.end_day",
	}
	stagedDays = stagedKind{
		what:    "day figures",
		stored:  "eval_day_figures",
		staged:  "eval_rebuild_day_figures",
		key:     []string{"day", "eval_id", "deploy_repo"},
		figures: []string{"fold_key", "figures", "rows_stamp"},
		fromDay: "s.day",
		toDay:   "s.day + 1",
	}
)

// keyColumns is every column of k's primary key, in key order.
func (k stagedKind) keyColumns() []string {
	return append([]string{"project_key", "repo"}, k.key...)
}

// keyOrder is k's columns past project_key and repo in the byte order of their keys (`collate "C"`
// on text columns, as every writer of the stored figures orders its inserts).
func (k stagedKind) keyOrder() string {
	parts := make([]string, len(k.key))
	for index, column := range k.key {
		parts[index] = "s." + column
		if column == "eval_id" || column == "deploy_repo" {
			parts[index] += ` collate "C"`
		}
	}
	return strings.Join(parts, ", ")
}

// qualified joins columns prefixed with prefix, comma-separated.
func qualified(prefix string, columns []string) string {
	parts := make([]string, len(columns))
	for index, column := range columns {
		parts[index] = prefix + column
	}
	return strings.Join(parts, ", ")
}

// keyMatch is the condition that stored row f holds staged row s's key.
func (k stagedKind) keyMatch() string {
	parts := make([]string, 0, 2+len(k.key))
	for _, column := range k.keyColumns() {
		parts = append(parts, fmt.Sprintf("f.%s = s.%s", column, column))
	}
	return strings.Join(parts, " and ")
}

// standsAsStaged is the condition that stored row f still holds the columns s was staged against
// (was_*).
func (k stagedKind) standsAsStaged() string {
	return fmt.Sprintf("(%s) = (%s)", qualified("f.", k.figures), qualified("s.was_", k.figures))
}

// movesStored is the condition that staged row s moves stored row f's fold key, figures or stamp.
func (k stagedKind) movesStored() string {
	return fmt.Sprintf("(%s) is distinct from (%s)", qualified("f.", k.figures), qualified("s.", k.figures))
}

// storedRow is a subquery reading the stored row of staged row s's key, with any extra condition
// on f appended.
func (k stagedKind) storedRow(extra string) string {
	return "select 1 from " + k.stored + " f where " + k.keyMatch() + extra
}

// stands is the condition that k's stored table still stands untouched as staged row s was staged
// against: no stored row for a figure to make (op 'u', not held), and a stored row matching was_*
// for a figure to update or delete. stagedLeft uses this condition rather than applies: when a
// day s folds was moved after staging and the stored row still stands untouched, the stored row
// may be stale relative to the moved day rows even when s's staged update equals it, so the batch
// must fall back and fold its span from the rows.
func (k stagedKind) stands() string {
	return fmt.Sprintf(`case when s.op = 'u' and not s.held
				then not exists (%s)
				else exists (%s) end`,
		k.storedRow(""),
		k.storedRow("\n\t\t\t\t\tand "+k.standsAsStaged()))
}

// applies is the condition that a write of staged row s (stagedWrites) would write into k's stored
// table now: no stored row for a figure to make, a stored row standing as s was staged against
// that s moves for a figure to update, and a stored row standing as s was staged against for a
// figure to delete. stagedLaid uses this condition so a read lays a staged row over the stored
// table everywhere the merge or the apply writes it, and nowhere else.
func (k stagedKind) applies() string {
	return fmt.Sprintf(`case when s.op = 'u' and not s.held
				then not exists (%s)
				when s.op = 'u'
				then exists (%s)
				else exists (%s) end`,
		k.storedRow(""),
		k.storedRow("\n\t\t\t\t\tand "+k.standsAsStaged()+"\n\t\t\t\t\tand "+k.movesStored()),
		k.storedRow("\n\t\t\t\t\tand "+k.standsAsStaged()))
}

// movedDays is the lookup of days a statement moved since a staged figure's rebuild began building
// (eval_rebuild_moved, migration 20261120072042), under any key its project reads (owners, a
// materialized CTE of eval_project_owners): rebuild is the rebuild id expression ($1 for an apply
// batch, s.rebuild_id for a read over several stagings), and ownerWhere is the condition on owners
// (empty where owners already holds one project's keys, " where o.project_key = s.project_key"
// where it holds several).
type movedDays struct {
	rebuild    string
	ownerWhere string
}

// probe is an exists condition over owners with a lateral subquery that stops at its first row
// (limit 1) in eval_rebuild_moved matching rebuild, o.owner and extra. Postgres plans a lateral
// limit-1 subquery on its own and never joins it into the outer query, so each probe is one range
// of eval_rebuild_moved's primary key (rebuild_id, project_key, eval_id, day) bounded by every
// column it names: one index lookup a key. Written as a join of owners and eval_rebuild_moved, the
// planner, which takes owners for hundreds of keys (eval_project_owners' estimate) where a project
// reads a few, merged the two and probed the index by the rebuild and the days alone, reading
// every eval's moved days of the staged figure's span.
func (m movedDays) probe(extra string) string {
	return fmt.Sprintf(`exists (select 1 from owners o cross join lateral (
				select 1 from eval_rebuild_moved m where m.rebuild_id = %s and m.project_key = o.owner%s
				limit 1) moved%s)`, m.rebuild, extra, m.ownerWhere)
}

// folds is the condition that a day staged figure s of kind k folds holds a day row a statement
// moved since the rebuild began building, under any key its project reads and that key's own
// spelling of s's eval id (evalIDAs). A read of a flip's staged day rows tests the same condition
// in an equivalent form of its own (unmovedInWindow, over windowDays).
func (m movedDays) folds(k stagedKind) string {
	return m.probe(fmt.Sprintf("\n\t\t\t\t\tand m.eval_id = %s and m.day >= %s and m.day < %s", evalIDAs("o.owner", "s.eval_id", "s.project_key"), k.fromDay, k.toDay))
}

// unmoved is the `and not <folds>` condition that leaves out staged figures folding a moved day,
// or empty where m is nil (a commit's staging, whose rows have no moved-day table).
func (m *movedDays) unmoved(k stagedKind) string {
	if m == nil {
		return ""
	}
	return "\n\t\t\tand not " + m.folds(k)
}

// windowDays is the CTE (moved_days) of the days a statement moved since a batched flip's rebuild
// began building that a statement of the flip's staged day rows reads once, of the stagings and
// the window its own expressions name: of each project (projects, a text[] expression) with its
// staging (stagings, a bigint[] expression in the order of projects), under each key the project
// reads (owners, flipOwners), each eval and day of the window (from, to exclusive, date
// expressions) that eval_rebuild_moved holds of the staging's rebuild and that key, of an eval id
// that starts with the key, as the project's key, the rest of the eval id past the key (suffix,
// evalIDSuffix) and the day. A lateral subquery reads each owner's rows by the leading columns of
// eval_rebuild_moved's primary key (rebuild_id, project_key), so each owner's moved days are one
// range of it. unmovedInWindow tests a staged row against it. The receiver is the probe form the
// two stand in for (flipMoved, whose rebuild and owners are each staged row's own); they read the
// rebuild and the owners from the statement's stagings instead, and none of its fields.
func (movedDays) windowDays(projects, stagings, from, to string) string {
	return fmt.Sprintf(`moved_days as materialized (select o.project_key, %s as suffix, m.day
			from unnest(%s::text[], %s::bigint[]) as staging(project, id)
			join owners o on o.project_key = staging.project
			cross join lateral (select m.eval_id, m.day from eval_rebuild_moved m
				where m.rebuild_id = staging.id and m.project_key = o.owner and m.day >= %s::date and m.day < %s::date) m
			where starts_with(m.eval_id, o.owner))`, evalIDSuffix("m.eval_id", "o.owner"), projects, stagings, from, to)
}

// unmovedInWindow is the condition that leaves out of a statement's staged rows of kind k each
// staged figure s that folds a moved day, tested as a lookup of s's project key, the rest of its
// eval id past that key (evalIDSuffix) and its day (k.fromDay) in moved_days (windowDays): the
// condition the receiver's unmoved(k) states (flipMoved, whose rebuild and owners are each staged
// row's own). The two are equivalent where the statement joins each staged row s to its
// project's staging (s.rebuild_id = staging.id and s.project_key = staging.project, over the
// projects and stagings windowDays reads) and reads s's day in windowDays' window.
// ReadStoredFiguresIn names each project once, so a staged row s of project P is joined to P's
// staging id alone, s.rebuild_id, the one moved_days reads under P's owners. On dates,
// `m.day >= k.fromDay and m.day < k.toDay` (movedDays.folds) is `m.day = k.fromDay` where k's span
// is the one day k.fromDay, as stagedDays' is (s.day, s.day + 1), and that day lies in the window,
// as s.day does; unmovedInWindow panics on a kind of any other span, which an equality lookup does
// not test. The match of the eval id (evalIDAs), `m.eval_id = o.owner || substr(s.eval_id,
// length(s.project_key) + 1)`, holds exactly where m.eval_id starts with o.owner and the rest of
// it equals the rest of s.eval_id past its project key. Every column on both sides is not null
// (primary-key columns, and keys owners filters to the projects read), so the `not in` meets no
// null and holds exactly where no row of moved_days equals s's. Where the planner estimates
// moved_days fits in hash_mem, Postgres hashes the uncorrelated `not in` (a hashed SubPlan): one
// hash probe a staged row, where movedDays.probe reads each owner of s's project for each row;
// where it estimates moved_days does not fit, it reads moved_days again for each staged row. The
// read of a flip's staged day rows takes this form where the writers keep movedDays.folds: it
// lays thousands of day rows at once, and in the probe form the probe of each owner for each row
// is most of its database time. Its range rows keep the probe (flipMoved, rangesLaid), since a
// range folds a span of days, which an equality lookup does not test.
func (movedDays) unmovedInWindow(k stagedKind) string {
	if k.toDay != k.fromDay+" + 1" {
		panic("evals: a lookup in the moved days of a window tests one day of a staged figure, and the " +
			k.what + " fold the days from " + k.fromDay + " to " + k.toDay)
	}
	return fmt.Sprintf("\n\t\t\tand (s.project_key, %s, %s) not in (select project_key, suffix, day from moved_days)",
		evalIDSuffix("s.eval_id", "s.project_key"), k.fromDay)
}

// stagedLaid is a read's condition that staged row s of kind k lies over the stored figure of its
// key: where a write of s would write it now (stagedKind.applies) and, where moved is non-nil,
// where no day s folds was moved since its rebuild began building (movedDays.unmoved). It names
// the stored rows in subqueries of its own alone, so the read's other conditions, which name s's
// columns unqualified, read no other table's. A read of a flip's staged day rows joins
// stagedKind.applies with the moved-day test of its own form instead (movedDays.unmovedInWindow).
func stagedLaid(k stagedKind, moved *movedDays) string {
	return "\n\t\t\tand " + k.applies() + moved.unmoved(k)
}

// stagedStatement is one set-based statement that moves staged figures into the stored figures,
// paired with the label its log line and errors name it by.
type stagedStatement struct {
	what, sql string
}

// stagedRows is how a writer selects the staged rows (s) of one stagedKind: an optional leading
// CTE (with), the from/using clause naming s (with %s for k.staged), the cut and span filter
// (where, empty where the join already bounds the rows), any leading columns before k.keyOrder()
// in the insert's order by (orderPrefix), and the moved-day lookup that leaves out rows folding a
// moved day (moved, nil where no moved-day table applies).
type stagedRows struct {
	with        string
	from        string
	where       string
	orderPrefix string
	moved       *movedDays
}

// whereAnd joins r.where (when non-empty) and cond with ` and `.
func (r stagedRows) whereAnd(cond string) string {
	if r.where == "" {
		return cond
	}
	return r.where + "\n\t\t\tand " + cond
}

// stagedWrites builds the three set-based statements (update, insert, delete) that move rows'
// staged figures of kind k into k's stored table under the shared rule: update where the stored
// row stands as it was staged against (was_*) and s moves it; insert where no stored row stood
// and none stands (on conflict do nothing), in the byte order of their keys, leaving rows of a
// project deleted since (join projects p); delete where the stored row stands as it was staged
// against; and each leaves rows folding a moved day where rows.moved is non-nil.
func stagedWrites(k stagedKind, rows stagedRows) []stagedStatement {
	from := fmt.Sprintf(rows.from, k.staged)
	allCols := append(k.keyColumns(), k.figures...)
	insertCols := strings.Join(append(append([]string(nil), allCols...), "built_by"), ", ")
	selectCols := qualified("s.", allCols) + ", b.built_by"
	sets := make([]string, 0, len(k.figures)+1)
	for _, column := range k.figures {
		sets = append(sets, fmt.Sprintf("%s = s.%s", column, column))
	}
	sets = append(sets, "built_by = b.built_by")
	unmoved := rows.moved.unmoved(k)
	order := rows.orderPrefix + k.keyOrder()
	return []stagedStatement{
		{
			what: k.what + " written",
			sql: rows.with + fmt.Sprintf(`
		update %s f
		set %s
		from %s
		join eval_rebuilds b on b.id = s.rebuild_id
		where %s
			and %s
			and %s%s`,
				k.stored, strings.Join(sets, ", "), from,
				rows.whereAnd("s.op = 'u' and s.held and "+k.keyMatch()),
				k.standsAsStaged(), k.movesStored(), unmoved),
		},
		{
			what: k.what + " made",
			sql: rows.with + fmt.Sprintf(`
		insert into %s (%s)
		select %s
		from %s
		join eval_rebuilds b on b.id = s.rebuild_id
		join projects p on p.key = s.project_key
		where %s%s
		order by %s
		on conflict (%s) do nothing`,
				k.stored, insertCols, selectCols, from,
				rows.whereAnd("s.op = 'u' and not s.held"), unmoved,
				order, strings.Join(k.keyColumns(), ", ")),
		},
		{
			what: k.what + " deleted",
			sql: rows.with + fmt.Sprintf(`
		delete from %s f
		using %s
		where %s
			and %s%s`,
				k.stored, from,
				rows.whereAnd("s.op = 'd' and "+k.keyMatch()),
				k.standsAsStaged(), unmoved),
		},
	}
}

// stagedLeft is the exists check that a batch's statements left a staged figure of kind k among
// rows whose stored row still stands untouched as it was staged against (stagedKind.stands) and
// whose span holds a day a statement moved since the rebuild began building, under rows' own
// moved-day lookup (rows.moved, which must be set; movedDays.folds).
func stagedLeft(k stagedKind, rows stagedRows) string {
	return fmt.Sprintf(`exists (
				select 1 from %s
				where %s
					and %s
			)`,
		fmt.Sprintf(rows.from, k.staged),
		rows.whereAnd(k.stands()),
		rows.moved.folds(k))
}
