package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// plainStampSource is one source row of a stamp under every condition on the written row by which an edge names it.
type plainStampSource struct {
	table, join string
	whens       []string
	locked      bool
	// absent, where it is set, is the condition on the written row under which this source need not be there.
	absent string
}

// artifactByID is a join that takes an artifact by its id as well as by its address, with the column that holds either.
var artifactByID = regexp.MustCompile(`^\(\(p\.ref_key = t\.(\w+) or p\.id::text = t\.\w+\)\)$`)

// anyOf is whether one of conditions holds, and is true where one of them always does.
func anyOf(conditions []string) string {
	if slices.Contains(conditions, "true") {
		return "true"
	}
	terms := make([]string, len(conditions))
	for index, condition := range conditions {
		terms[index] = "(" + condition + ")"
	}
	return strings.Join(terms, " or ")
}

// hasPlainStamp says whether the stamp of name has a short way (plainStampSQL). It needs a link that takes its keys from
// its sources alone: no writer, no source rule, no lock on a value, no copy of a target's project, and no marker of its
// own but one for a source that is not found. A link of rows that are always the deployment's has none either, since
// those hold no project.
func (l RowSecurityList) hasPlainStamp(name string) bool {
	table := l[name]
	return table.GenericPlanStamp && table.Class == RowSecurityLink && table.EachTarget && !table.Writer && !table.TargetOnly &&
		!table.SourceRule && table.SourceRuleFor == "" && !l.stampGuardsParent(name) &&
		!slices.ContainsFunc(table.ownMarkers(), func(marker string) bool { return !table.marksMissingSource(marker) }) &&
		!slices.ContainsFunc(table.Parents, func(edge RowSecurityParent) bool { return edge.Second }) &&
		!slices.ContainsFunc(table.Targets, func(edge RowSecurityParent) bool { return edge.Copy && !edge.Second }) &&
		!slices.ContainsFunc(table.edges(), func(edge RowSecurityParent) bool {
			above := l[edge.Table]
			return edge.Value != "" || above.TargetOnly || above.Owner == deploymentOwned && len(above.Parents) == 0 && !above.Writer
		})
}

// marksMissingSource is whether marker is only for a row t whose source is not found: none of its parents, or one that
// every row names. A row that found its sources never takes such a marker.
func (t RowSecurityTable) marksMissingSource(marker string) bool {
	when := " and " + t.markerWhen(marker)
	return strings.HasSuffix(when, " and "+noneOf(t.Parents)) || slices.ContainsFunc(t.edges(), func(edge RowSecurityParent) bool {
		named, _, err := splitStampSource(edge.On)
		return err == nil && named == "true" && strings.HasSuffix(when, " and "+noneOf(from{edge}))
	})
}

// plainStampSQL is the short way of the stamp of name, and empty for a stamp that has none. It gives a new row its keys
// where every source that the row names is there once, is filled, and holds one project, the same as every other source,
// with no owner, no second project and no marker. At the first doubt it leaves, and the full way judges the row from the
// start.
//
// The keys that the full way puts together in one statement of many subqueries are then plain: the row's project, and
// that project again as its target where it names one. The short way takes the locks of the full way in the full way's
// order, so what it leaves to the full way finds those locks held. It reads each source in the statement after its lock:
// a project is no key column, so a statement with for key share waits for its change and still answers with the row from
// before it.
//
// The node of an artifact has the artifact's address, so a row that names a document by its id finds no node. The full way
// takes the keys from the artifact alone there, and so does the short way, which has to find that artifact.
func (c *stampSourceCache) plainStampSQL() (string, error) {
	l, name := c.classes, c.name
	if !l.hasPlainStamp(name) {
		return "", nil
	}
	var sources []plainStampSource
	for _, source := range c.sources {
		when, join, err := splitStampSource(source.On)
		if err != nil {
			return "", err
		}
		at := slices.IndexFunc(sources, func(held plainStampSource) bool { return held.table == source.Table && held.join == join })
		if at < 0 {
			sources = append(sources, plainStampSource{table: source.Table, join: join})
			at = len(sources) - 1
		}
		if !slices.Contains(sources[at].whens, when) {
			sources[at].whens = append(sources[at].whens, when)
		}
		sources[at].locked = sources[at].locked || l.sourceLock(source.stampSource, false).held()
	}
	for _, artifact := range sources {
		column := artifactByID.FindStringSubmatch(artifact.join)
		if artifact.table != "artifacts" || column == nil {
			continue
		}
		for index := range sources {
			if sources[index].table == "graph_nodes" && slices.Contains(conjuncts(sources[index].join), "(p.id = t."+column[1]+")") {
				sources[index].absent = anyOf(artifact.whens)
			}
		}
	}
	named := func(edges []RowSecurityParent) (string, error) {
		var whens []string
		for _, edge := range edges {
			if edge.Second || !l.gives(edge) {
				continue
			}
			when, _, err := splitStampSource(edge.On)
			if err != nil {
				return "", err
			}
			if !slices.Contains(whens, when) {
				whens = append(whens, when)
			}
		}
		if len(whens) == 0 {
			return "false", nil
		}
		return anyOf(whens), nil
	}
	homed, err := named(l[name].Parents)
	if err != nil {
		return "", err
	}
	targeted, err := named(l[name].Targets)
	if err != nil {
		return "", err
	}
	sessions, err := l.stampSessionPlan(name)
	if err != nil {
		return "", err
	}
	var bySession []string
	for _, session := range sessions {
		when, _, err := splitStampSource(session.Named)
		if err != nil {
			return "", err
		}
		if !slices.Contains(bySession, when) {
			bySession = append(bySession, when)
		}
	}
	var sql strings.Builder
	sql.WriteString("<<plain>>\ndeclare\n  plain_project text;\n  source_project text;\n  source_plain boolean;\nbegin\n" +
		"  exit plain when tg_op <> 'INSERT' or new.copied_project_keys is not null or new.copied_owner_required is not null or new.copied_parties is not null;\n  t := new;\n")
	if len(bySession) != 0 {
		fmt.Fprintf(&sql, "  exit plain when %s;\n", anyOf(bySession))
	}
	for _, source := range sources {
		read, err := l.plainSourceSQL(source)
		if err != nil {
			return "", err
		}
		sql.WriteString(read)
	}
	fmt.Fprintf(&sql, "  exit plain when plain_project is null or (%s) is not true;\n", homed)
	table := l[name]
	for _, column := range append(slices.Clone(l.KeyColumns(name)), "copied_project_keys", "copied_owner_required", "copied_parties") {
		var value string
		switch column {
		case table.KeyColumn():
			value = "plain_project"
		case "owner", table.PartiesColumn():
			value = "null"
		case table.TargetColumn():
			value = "case when " + targeted + " then array[plain_project] else '{}'::text[] end"
		case "target_owner_required", "copied_owner_required":
			value = "false"
		case "target_parties", "copied_project_keys", "copied_parties":
			value = "'{}'::text[]"
		default:
			return "", fmt.Errorf("row security: the short way of the stamp of %s gives no value to %s", name, column)
		}
		fmt.Fprintf(&sql, "  new.%s := %s;\n", column, value)
	}
	sql.WriteString("  return new;\nend plain;\n")
	return sql.String(), nil
}

// plainSourceSQL locks and reads one source row, and leaves the short way unless the row is plain.
func (l RowSecurityList) plainSourceSQL(source plainStampSource) (string, error) {
	above := l[source.table]
	order, err := l.rowOrder(source.table)
	if err != nil {
		return "", err
	}
	plain := []string{"p." + above.KeyColumn() + " <> ''"}
	if !namesOneRow(source.join, order) {
		plain = append(plain, "count(*) over () = 1")
	}
	if l.HoldsOwner(source.table) {
		plain = append(plain, "p.owner is null")
	}
	if above.HasTargets() {
		empty := "''"
		if above.EachTarget {
			empty = "'{}'"
		}
		plain = append(plain, "p."+above.TargetColumn()+" = "+empty, "not p.target_owner_required")
	}
	if above.PlainWhen != "" {
		plain = append(plain, above.PlainWhen)
	}
	var sql strings.Builder
	condition := anyOf(source.whens)
	if condition != "true" {
		fmt.Fprintf(&sql, "  if %s then\n", condition)
	}
	if source.locked {
		for index, column := range order {
			order[index] = "p." + column
		}
		fmt.Fprintf(&sql, "  perform 1 from public.%s p where %s order by %s for key share;\n", source.table, source.join, strings.Join(order, ", "))
	}
	fmt.Fprintf(&sql, "  select p.%s, %s into source_project, source_plain from public.%s p where %s;\n",
		above.KeyColumn(), strings.Join(plain, " and "), source.table, source.join)
	judged := "  exit plain when source_plain is not true or source_project <> coalesce(plain_project, source_project);\n  plain_project := source_project;\n"
	if source.absent != "" {
		// A node that is there without keys reads like one that is not, but it is a doubt. Only found tells them apart.
		judged = "  if found or (" + source.absent + ") is not true then\n" + judged + "  end if;\n"
	}
	sql.WriteString(judged)
	if condition != "true" {
		sql.WriteString("  end if;\n")
	}
	return sql.String(), nil
}

// namesOneRow is whether join holds every column of a table's key order to a value of the written row, so that at most
// one row meets it.
func namesOneRow(join string, order []string) bool {
	terms := conjuncts(join)
	return !slices.ContainsFunc(order, func(column string) bool {
		return !slices.ContainsFunc(terms, func(term string) bool { return strings.HasPrefix(term, "(p."+column+" = ") })
	})
}
