package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	joinedRetentionSuffix    = "_joined_retained"
	joinedSourceRepairSuffix = "_joined_sources"
)

var joinedGains map[string][]RowSecurityParent

// joinedSourceGains are the edges that a table has in the joined registry and not at the stage that first installed its
// stamp. A row written in between holds complete keys without them, so FillKeys does not select it. They leave out the
// live undelivered sources, which undeliveredLineage reaches, and the repository targets, which the item claim fills
// restamp through propagation.
func joinedSourceGains(classes RowSecurityList) map[string][]RowSecurityParent {
	content := contentSQLRegistry()
	graph, _ := graphStageRegistry()
	gains := map[string][]RowSecurityParent{}
	for name, table := range classes {
		if !repairsJoinedSources(name, table) {
			continue
		}
		first := content
		if !content[name].installed() {
			first = graph
		}
		if !first[name].installed() {
			continue
		}
		for _, edge := range table.edges() {
			if !classes.gives(edge) || slices.Contains(liveRowSecurityChanges[name].addedTargets, edge) {
				continue
			}
			held := first.gives(edge) && slices.ContainsFunc(first[name].edges(), func(prior RowSecurityParent) bool {
				return prior.Table == edge.Table && prior.On == edge.On && prior.Second == edge.Second && prior.Copy == edge.Copy && prior.Column == edge.Column
			})
			if !held {
				gains[name] = append(gains[name], edge)
			}
		}
	}
	return gains
}

func repairsJoinedSources(name string, table RowSecurityTable) bool {
	return table.installed() && !table.TargetOnly && (table.HasTargets() || table.Reader) && len(table.CustomKeyColumns) == 0 &&
		!table.RetainedComment && name != "search_term_queue" && !slices.Contains(retainedDocumentRevisionTables, name)
}

func reachesJoinedSource(name string) bool {
	return slices.Contains(liveRowSecurityReached, name) || len(joinedGains[name]) != 0 ||
		slices.ContainsFunc(RowSecurityClasses[name].edges(), func(edge RowSecurityParent) bool {
			return len(joinedGains[edge.Table]) != 0 && RowSecurityClasses.gives(edge)
		})
}

// joinedRowSecurityKeyFills are, each under a progress of its own, the fills of the filled rows of each table that can
// hold a source its stamp gained. repair adds the restrictions that a row lacks, after the fills of its sources. A row
// that gains one stamps again the rows that follow it, and a stamp drops a restriction whose source is gone. So retain,
// which runs before every fill that widens a source, copies those restrictions, a row before the rows that it follows.
func joinedRowSecurityKeyFills(existing []keyFill) (retain, repair []keyFill) {
	order := []string{"outbox_role_undelivered_notes", "messages", "events"}
	for _, fill := range existing {
		if !slices.Contains(order, fill.table) {
			order = append(order, fill.table)
		}
	}
	order = slices.DeleteFunc(order, func(name string) bool {
		return !repairsJoinedSources(name, RowSecurityClasses[name]) || !reachesJoinedSource(name)
	})
	seen := map[string]bool{}
	var add func(string)
	add = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		follows := false
		for _, other := range order {
			if len(RowSecurityClasses.passesTo(name, other)) != 0 {
				add(other)
			}
			follows = follows || len(RowSecurityClasses.passesTo(other, name)) != 0
		}
		if follows {
			retain = append(retain, keyFill{table: name, progress: name + joinedRetentionSuffix, run: fillJoinedSources(name, true)})
		}
	}
	for _, name := range order {
		add(name)
		repair = append(repair, keyFill{table: name, progress: name + joinedSourceRepairSuffix, run: fillJoinedSources(name, false)})
	}
	return retain, repair
}

func fillJoinedSources(name string, retaining bool) func(context.Context, pgx.Tx, string, string) (int64, error) {
	return func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
		copies, lacking, losing, err := RowSecurityClasses.joinedRepair(name)
		if err != nil {
			return 0, err
		}
		stale := lacking
		if retaining {
			stale = losing
		}
		where := "t.ctid >= $1::tid and t.ctid < $2::tid and case when " + joinedSourceLineage(name, "t", nil) + " then " + stale + " else false end"
		return refreshRowSecurityWithOwners(ctx, tx, func(table string, ids []string) error {
			return lockCopiedItemOwners(ctx, tx, table, ids)
		}, name, where, copies, first, past)
	}
}

// joinedRepair renders the copied protection that a repaired row t holds: what its sources give, and each restriction
// that the row holds and its next stamp would drop. lacking is whether t lacks a restriction that its sources give, and
// losing whether its next stamp would drop one. Neither holds of a row that has the copies, so a walk over the table ends.
func (l RowSecurityList) joinedRepair(name string) (copies []accumulatedCopy, lacking, losing string, err error) {
	table := l[name]
	copies, err = l.accumulatedCopies(name)
	if err != nil {
		return nil, "", "", err
	}
	keys, err := l.keysOfRow(name, true)
	if err != nil {
		return nil, "", "", err
	}
	filled := "not (" + l.unfilledRow(name, "t") + ")"
	var lacks, loses []string
	for _, column := range copies {
		lacks = append(lacks, "t."+column.name+" is distinct from "+column.accumulated)
	}
	fromExpected := func(expression string) string { return "(select " + expression + " from (" + keys + ") expected)" }
	if table.HasTargets() {
		key, target := table.KeyColumn(), table.TargetColumn()
		// A null target opens the row to every full member, so a source that has no keys yet leaves the row as it is.
		filled += " and expected.key_" + target + " is not null and array_position(" + copies[0].accumulated + ", null) is null"
		projects := "select t." + target + " as project where t." + target + " is distinct from expected.key_" + target
		wider := "expected.key_" + target + " <> '' and t." + target + " is distinct from expected.key_" + target
		if table.EachTarget {
			projects = "select held.project from unnest(t." + target + ") held(project) where not (held.project = any(expected.key_" + target + "))"
			wider = "not (expected.key_" + target + " <@ t." + target + ")"
		}
		projects = "select project from (" + projects + " union all select t." + key + " where t." + key + " is distinct from expected.key_" + key +
			") dropped where project not in ('', '" + EveryProjectTarget + "')"
		owners := "select t.target_parties as parties where t.target_owner_required and not (expected.key_target_owner_required and expected.key_target_parties <@ t.target_parties)"
		if l.HoldsOwner(name) {
			owners += " union all select t." + table.PartiesColumn() + " where t." + key + " is null and t.owner is distinct from expected.key_owner"
		}
		lacks = append(lacks, wider, "expected.key_target_owner_required and not (t.target_owner_required and t.target_parties <@ expected.key_target_parties)")
		loses = append(loses,
			"exists (select from ("+projects+") kept where not (kept.project = any(coalesce(t.copied_project_keys, '{}'))))",
			"exists (select from ("+owners+") kept where not (coalesce(t.copied_owner_required, false) and t.copied_parties <@ kept.parties))")
		required := owners + " union all select " + copies[2].accumulated + " where " + copies[1].accumulated
		copies[0].accumulated = fromExpected("array(select distinct project from (select unnest(" + copies[0].accumulated + ") as project union all " + projects + ") kept order by project)")
		copies[1].accumulated = fromExpected("exists (select from (" + required + ") required)")
		copies[2].accumulated = fromExpected(ownerIntersection(required))
	}
	if table.Reader {
		readers := len(copies) - 1
		copies[readers].accumulated = fromExpected("array(select distinct person from (select unnest(" + copies[readers].accumulated + ") as person union all " +
			"select t.reader_person where t.reader_person is distinct from expected.key_reader_person) kept where person is not null order by person)")
		lacks = append(lacks, "expected.key_reader_person is not null and t.reader_person is distinct from expected.key_reader_person and t.reader_person is distinct from ''")
		loses = append(loses, "t.reader_person is not null and t.reader_person is distinct from expected.key_reader_person and not (t.reader_person = any(coalesce(t.copied_reader_people, '{}')))")
	}
	when := func(conditions []string) string {
		return "exists (select from (" + keys + ") expected where " + filled + " and ((" + strings.Join(conditions, ") or (") + ")))"
	}
	return copies, when(lacks), when(loses), nil
}

// joinedSourceLineage is whether the row of name under alias can hold a source its stamp gained.
func joinedSourceLineage(name, alias string, path []string) string {
	if slices.Contains(path, name) {
		return "false"
	}
	path = append(slices.Clone(path), name)
	conditions := []string{"false"}
	if slices.Contains(liveRowSecurityReached, name) {
		conditions = append(conditions, undeliveredLineage(name, alias, nil))
	}
	for index, edge := range RowSecurityClasses[name].edges() {
		above := fmt.Sprintf("gained_%d_%d", len(path), index)
		below := "true"
		if !slices.Contains(joinedGains[name], edge) {
			if len(joinedGains[edge.Table]) == 0 || !RowSecurityClasses.gives(edge) {
				continue
			}
			below = joinedSourceLineage(edge.Table, above, path)
		}
		on := rowAlias.ReplaceAllStringFunc(edge.On, func(held string) string {
			if held == "t." {
				return alias + "."
			}
			return above + "."
		})
		conditions = append(conditions, "exists (select from "+pgx.Identifier{"public", edge.Table}.Sanitize()+" "+above+" where ("+on+") and "+below+")")
	}
	return "(" + strings.Join(conditions, " or ") + ")"
}
