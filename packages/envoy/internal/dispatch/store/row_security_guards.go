package store

import (
	"fmt"
	"slices"
	"strings"
)

func (l RowSecurityList) ownerGuardRowsFrom(name string, copied bool, read stampReader) (string, error) {
	table := l[name]
	var rows []string
	for _, parent := range table.Targets {
		if parent.Copy != copied {
			continue
		}
		above, found := l[parent.Table]
		if !found {
			return "", fmt.Errorf("%s has unknown target %s", name, parent.Table)
		}
		if !l.gives(parent) {
			continue
		}
		if !table.sessionTuplesBefore && parent.Table == "agent_sessions" && !parent.Second && !parent.Copy {
			named, _, err := namedSession(parent)
			if err != nil {
				return "", err
			}
			rows = append(rows, "select '{}'::text[] as parties where ("+named+") and not "+read.exists(parent, ""))
		}
		if parent.Second {
			if above.HasTargets() {
				rows = append(rows, read.parties(parent, "p.target_parties", "p.target_owner_required"))
			}
		} else if l.HoldsOwner(parent.Table) {
			rows = append(rows, read.parties(parent, "p."+above.PartiesColumn(), "p."+above.KeyColumn()+" is null and p."+above.OwnerColumn()+" is not null"))
		}
	}
	if len(rows) == 0 {
		return "select null::text[] as parties where false", nil
	}
	return strings.Join(rows, " union all "), nil
}

func ownerIntersection(rows string) string {
	return `array(select person from (select distinct unnest(parties) as person from (` + rows + `) source) candidates
		where not exists (select from (` + rows + `) required where not coalesce(candidates.person = any(required.parties), false)) order by person)`
}

func (l RowSecurityList) ownerGuard(name string, read keyReader) (required, parties string, err error) {
	live, err := l.ownerGuardRowsFrom(name, false, read)
	if err != nil {
		return "", "", err
	}
	sources, err := read.unfilledCopies(func() (string, error) {
		rows, err := l.ownerGuardRowsFrom(name, true, read)
		return " union all select parties from (" + rows + ") source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null", err
	})
	if err != nil {
		return "", "", err
	}
	rows := live + " union all select t.copied_parties as parties where t.copied_owner_required" + sources
	return "exists(select from (" + rows + ") required)", ownerIntersection(rows), nil
}

func (l RowSecurityList) copiedSourcesReady(name string) string {
	return l.copiedSourcesReadyFrom(name, inPlace{})
}

func (l RowSecurityList) copiedSourcesReadyFrom(name string, read stampReader) string {
	ready := l.sourcesReady(l[name].edges(), true, read)
	if missing := l.missingSource(edgesThatCopy(l[name].edges(), true), read); missing != "" {
		ready += " and not (" + missing + ")"
	}
	if name == "going_request_sources" || name == "going_events" || name == "going_request_posts" {
		ready = "(" + ready + ") and (" + goingEvidenceSourcePresent(l, name, read) + ")"
	}
	if slices.Contains(goingRunRecords, name) {
		ready = "(" + ready + ") and " + l.runNotesSources(name, read)
	}
	return ready
}

func (l RowSecurityList) liveTargetsReady(name string, read stampReader) string {
	return l.sourcesReady(l[name].Targets, false, read)
}

func (l RowSecurityList) holdsNobody(edge RowSecurityParent) string {
	above := l[edge.Table]
	switch {
	case edge.Second && slices.Contains(l.reachableMarkers()[edge.Table], NobodyTarget):
		return above.holdsMarker("p."+above.TargetColumn(), []string{NobodyTarget})
	case !edge.Second && !above.TargetOnly && l.missingSource(above.Parents, inPlace{}) != "":
		return "p." + above.KeyColumn() + " = '" + NobodyTarget + "'"
	}
	return ""
}

func edgesThatCopy(edges []RowSecurityParent, copy bool) []RowSecurityParent {
	return slices.DeleteFunc(slices.Clone(edges), func(edge RowSecurityParent) bool { return edge.Copy != copy })
}

func (l RowSecurityList) missingSource(edges []RowSecurityParent, read stampReader) string {
	var missing []string
	for _, edge := range edges {
		if edge.Required == "" || !l.gives(edge) {
			continue
		}
		if one := "(" + edge.Required + ") and not " + read.present(edge); !slices.Contains(missing, one) {
			missing = append(missing, one)
		}
	}
	return strings.Join(missing, " or ")
}

func (l RowSecurityList) missingCopy(name string, read stampReader) string {
	switch {
	case name == "going_request_sources" || name == "going_events":
		return "not (" + goingEvidenceSourcePresent(l, name, read) + ")"
	case l[name].ClosedUnplaced && slices.Contains(goingRunRecords, name):
		return "not " + l.runNotesSources(name, read)
	}
	return l.missingSource(edgesThatCopy(l[name].edges(), true), read)
}

func (l RowSecurityList) missesSource(name string) bool {
	return l.missingSource(edgesThatCopy(l[name].edges(), false), inPlace{}) != "" || l.missingCopy(name, inPlace{}) != ""
}

func (l RowSecurityList) missingTarget(name string, read stampReader) string {
	missing := l.missingSource(edgesThatCopy(l[name].edges(), false), read)
	copied := l.missingCopy(name, read)
	if l[name].ClosedUnplaced {
		if closed := l.closedCopies(name, read); copied != "" && closed != "" {
			copied += " or " + closed
		} else {
			copied += closed
		}
	}
	if copied == "" {
		return missing
	}
	if missing != "" {
		missing += " or "
	}
	return missing + "(t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (" + copied + ")"
}

func (l RowSecurityList) sourcesReady(parents []RowSecurityParent, copied bool, read stampReader) string {
	var ready []string
	for _, parent := range parents {
		above := l[parent.Table]
		if parent.Copy != copied || !l.gives(parent) || !above.Keyed() || len(above.CustomKeyColumns) != 0 {
			continue
		}
		unready := l.unfilledKeys(parent.Table, "p")
		if held := l.holdsNobody(parent); copied && held != "" {
			unready = "(" + unready + ") or " + held
		}
		ready = append(ready, "not "+read.unready(parent, unready))
	}
	if len(ready) == 0 {
		return "true"
	}
	return strings.Join(ready, " and ")
}

func (l RowSecurityList) protectionColumns(name string) []string {
	table := l[name]
	var columns []string
	for _, column := range RowSecurityColumns(l, name) {
		columns = append(columns, column.Name)
	}
	if table.HasTargets() {
		columns = append(columns, "copied_project_keys", "copied_owner_required", "copied_parties")
	}
	if table.Writer {
		columns = append(columns, "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project")
	}
	if table.Recipient != "" {
		for _, column := range recipientDecisionColumns {
			columns = append(columns, column.Name)
		}
	}
	return columns
}
