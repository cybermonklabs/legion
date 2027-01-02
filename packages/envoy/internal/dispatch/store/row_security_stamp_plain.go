//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"
)

type plainStampSource struct {
	table, join string
	whens       []string
	locked      bool
	absent      string
	into        string
	gives       string
}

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

func (l RowSecurityList) hasPlainStamp(name string) bool {
	table := l[name]
	return table.PlainStamp && table.Class == RowSecurityLink && table.EachTarget && !table.Writer && !table.TargetOnly &&
		!table.SourceRule && table.SourceRuleFor == "" && !l.stampGuardsParent(name) &&
		!slices.ContainsFunc(table.ownMarkers(), func(marker string) bool { return !table.marksMissingSource(marker) }) &&
		!slices.ContainsFunc(table.Parents, func(edge RowSecurityParent) bool { return edge.Second }) &&
		!slices.ContainsFunc(table.Targets, func(edge RowSecurityParent) bool { return edge.Copy && !edge.Second }) &&
		!slices.ContainsFunc(table.edges(), func(edge RowSecurityParent) bool {
			above := l[edge.Table]
			_, named := parentsNamedInText[edge.Table]
			return edge.Value != "" && !named || above.TargetOnly || above.Owner == deploymentOwned && len(above.Parents) == 0 && !above.Writer
		})
}

func (t RowSecurityTable) marksMissingSource(marker string) bool {
	when := " and " + t.markerWhen(marker)
	return strings.HasSuffix(when, " and "+noneOf(t.Parents)) || slices.ContainsFunc(t.edges(), func(edge RowSecurityParent) bool {
		named, _, err := splitStampSource(edge.On)
		return err == nil && named == "true" && strings.HasSuffix(when, " and "+noneOf(from{edge}))
	})
}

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
		column := artifactNamedBy(artifact.join)
		if column == "" {
			continue
		}
		for index := range sources {
			if sources[index].table == "graph_nodes" && slices.Contains(conjuncts(sources[index].join), "(p.id = t."+column+")") {
				sources[index].absent = anyOf(artifact.whens)
			}
		}
	}
	for index := range sources {
		if err := l.placePlainSource(name, &sources[index]); err != nil {
			return "", err
		}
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
	sql.WriteString("<<plain>>\ndeclare\n  own_project text;\n  target_project text;\n  source_project text;\n  source_plain boolean;\nbegin\n" +
		"  exit plain when tg_op <> 'INSERT' or new.copied_project_keys is not null or new.copied_owner_required is not null or new.copied_parties is not null;\n  t := new;\n")
	if len(bySession) != 0 {
		fmt.Fprintf(&sql, "  exit plain when %s;\n", anyOf(bySession))
	}
	for _, source := range sources {
		read, err := l.plainSourceSQL(name, source)
		if err != nil {
			return "", err
		}
		sql.WriteString(read)
	}
	sql.WriteString("  exit plain when own_project is null;\n")
	table := l[name]
	for _, column := range append(slices.Clone(l.KeyColumns(name)), "copied_project_keys", "copied_owner_required", "copied_parties") {
		var value string
		switch column {
		case table.KeyColumn():
			value = "own_project"
		case table.OwnerColumn(), table.PartiesColumn():
			value = "null"
		case table.TargetColumn():
			value = "case when target_project is null then '{}'::text[] else array[target_project] end"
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

func (l RowSecurityList) placePlainSource(name string, source *plainStampSource) error {
	whens := func(edges []RowSecurityParent) ([]string, error) {
		var found []string
		for _, edge := range edges {
			if edge.Second || edge.Table != source.table || !l.gives(edge) {
				continue
			}
			when, join, err := splitStampSource(edge.On)
			if err != nil {
				return nil, err
			}
			if join == source.join {
				found = append(found, when)
			}
		}
		return found, nil
	}
	own, err := whens(l[name].Parents)
	if err != nil {
		return err
	}
	named, err := whens(l[name].Targets)
	if err != nil {
		return err
	}
	switch {
	case len(own) != 0 && len(named) != 0:
		return fmt.Errorf("row security: the short way of the stamp of %s cannot tell whether %s where %s is the row's own item", name, source.table, source.join)
	case len(own) != 0:
		source.into = "own_project"
	case len(named) != 0:
		source.into = "target_project"
	}
	given := slices.Concat(own, named)
	if source.into != "" && !slices.Contains(given, "true") && slices.ContainsFunc(source.whens, func(when string) bool { return !slices.Contains(given, when) }) {
		source.gives = anyOf(given)
	}
	return nil
}

func (l RowSecurityList) plainSourceSQL(name string, source plainStampSource) (string, error) {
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
		plain = append(plain, "p."+above.OwnerColumn()+" is null")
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
		sql.WriteString(l.eachSearch(name, source.join, func(join string) string {
			return fmt.Sprintf("  perform 1 from public.%s p where %s order by %s for key share;\n", source.table, join, strings.Join(order, ", "))
		}))
	}
	sql.WriteString(l.eachSearch(name, source.join, func(join string) string {
		return fmt.Sprintf("  select p.%s, %s into source_project, source_plain from public.%s p where %s;\n",
			above.KeyColumn(), strings.Join(plain, " and "), source.table, join)
	}))
	if source.locked {
		sql.WriteString(l.withoutKeysSQL(name))
	}
	judged := "  exit plain when source_plain is not true;\n"
	switch {
	case source.gives != "":
		judged += fmt.Sprintf("  if %[2]s then\n  exit plain when source_project <> coalesce(%[1]s, source_project);\n  %[1]s := source_project;\n  end if;\n", source.into, source.gives)
	case source.into != "":
		judged = fmt.Sprintf("  exit plain when source_plain is not true or source_project <> coalesce(%[1]s, source_project);\n  %[1]s := source_project;\n", source.into)
	}
	if source.absent != "" {
		judged = "  if found or (" + source.absent + ") is not true then\n" + judged + "  end if;\n"
	}
	sql.WriteString(judged)
	if condition != "true" {
		sql.WriteString("  end if;\n")
	}
	return sql.String(), nil
}

func (l RowSecurityList) withoutKeysSQL(name string) string {
	var none strings.Builder
	for _, column := range l.KeyColumns(name) {
		fmt.Fprintf(&none, "      new.%s := null;\n", column)
	}
	return "  if found and source_project is null and source_plain is null then\n" +
		"    if not exists (select from public.key_fills fill where fill.table_name = '" + name + "' and fill.started_at is not null) then\n" +
		none.String() + "      return new;\n    end if;\n  end if;\n"
}

func namesOneRow(join string, order []string) bool {
	terms := conjuncts(join)
	return !slices.ContainsFunc(order, func(column string) bool {
		return !slices.ContainsFunc(terms, func(term string) bool { return strings.HasPrefix(term, "(p."+column+" = ") })
	})
}
