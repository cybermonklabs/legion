package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

func (l RowSecurityList) batchStatement(name string) (string, error) {
	rows, err := l.fillRows(name)
	if err != nil {
		return "", err
	}
	aliases, strayed := l.comparedRow(name)
	return l.keyStatementAnswering(name, rows, "returning "+aliases+strayed+" as strayed",
		"(select count(*) from stale), (select count(*) from changed), (select count(*) from changed where strayed)")
}

func (l RowSecurityList) fillRows(name string) (string, error) {
	compared := "(" + l.unfilledRow(name, "t") + ")"
	for _, parent := range edgesThatCopy(l[name].Parents, false) {
		read, err := columnsRead(parent.On, "p")
		if err != nil {
			return "", err
		}
		readsKey := slices.ContainsFunc(l.KeyColumns(parent.Table), func(key string) bool { return slices.Contains(read, key) })
		if readsKey && l[parent.Table].Placed == "" && l.HoldsOwner(name) {
			compared += " or t." + l[name].KeyColumn() + " is null"
		}
	}
	if markers := l.reachableMarkers()[name]; len(markers) != 0 {
		compared += " or (" + l[name].holdsMarker("t."+l[name].TargetColumn(), markers) + ")"
	}
	if l.missingSource(l[name].Parents, inPlace{}) != "" && !l[name].TargetOnly {
		compared += " or t." + l[name].KeyColumn() + " = '" + NobodyTarget + "'"
	}
	for _, marker := range l[name].ownMarkers() {
		compared += " or (" + l[name].markerWhen(marker) + ")"
	}
	_, follows := l.ownSources(name)
	for _, on := range follows {
		compared += " or exists (select from public." + name + " p where " + on + ")"
	}
	if lacks := l.lacksCopiedMark(name); lacks != "" {
		compared += " or (" + lacks + ")"
	}
	return `select t.ctid as row_place, t.* from public.` + name + ` t where (` + compared + `) and ` + plannedAsFewRows("t"), nil
}

func plannedAsFewRows(t string) string {
	return strings.ReplaceAll("coalesce(t.ctid, t.ctid) = t.ctid and coalesce(t.ctid, t.ctid, t.ctid) = t.ctid", "t.ctid", t+".ctid")
}

func (l RowSecurityList) ownSources(name string) (waits, follows []string) {
	for _, edge := range l[name].edges() {
		if edge.Table == name && !slices.Contains(waits, edge.On) {
			waits = append(waits, edge.On)
		}
	}
	for _, changed := range l[name].Changes {
		if changed.Table == name {
			follows = append(follows, turned(changed.On))
		}
	}
	return waits, follows
}

var rowAlias = regexp.MustCompile(`\b[pt]\.`)

// turned is a condition of an edge of Changes read from the other row: t is the row that takes the keys.
func turned(condition string) string {
	return rowAlias.ReplaceAllStringFunc(condition, func(alias string) string {
		return map[string]string{"p.": "t.", "t.": "p."}[alias]
	})
}

type followerStatements struct {
	walk, fill string
	next       string
}

func (l RowSecurityList) followers(name string) (statements followerStatements, found bool, err error) {
	if name == "events" {
		return followerStatements{}, false, nil
	}
	waits, follows := l.ownSources(name)
	conditions := slices.Clone(follows)
	for _, on := range waits {
		conditions = append(conditions, "("+on+") and ("+l.unfilledRow(name, "t")+")")
	}
	if len(conditions) == 0 {
		return followerStatements{}, false, nil
	}
	aliases, strayed := l.comparedRow(name)
	returning := "returning " + aliases + "held.id::text, " + strayed + " as strayed"
	const answer = "(select count(*) from stale), array(select id from changed), (select count(*) from changed where strayed)"
	rows, err := l.fillRows(name)
	if err != nil {
		return followerStatements{}, false, err
	}
	if statements.walk, err = l.keyStatementAnswering(name, rows, returning, answer); err != nil {
		return followerStatements{}, false, err
	}
	rows = "select t.ctid as row_place, t.* from public." + name + " t where t.id = any($3::uuid[])"
	if statements.fill, err = l.keyStatementAnswering(name, rows, returning, answer); err != nil {
		return followerStatements{}, false, err
	}
	for index, on := range conditions {
		conditions[index] = "select t.id from public." + name + " p join public." + name + " t on " + on +
			" where p.id = any($1::uuid[]) and t.ctid < $2::tid and t.id > $3::uuid"
	}
	statements.next = "select array(select id::text from (" + strings.Join(conditions, " union ") + ") following order by following.id limit $4)"
	return statements, true, nil
}

func (l RowSecurityList) keyStatement(name, rows string) (string, error) {
	return l.keyStatementAnswering(name, rows, "", "count(*) from stale")
}

func (l RowSecurityList) keyStatementAnswering(name, rows, returning, answer string) (string, error) {
	keys, stale, err := l.staleKeys(name)
	if err != nil {
		return "", err
	}
	return l.keyStatementOf(name, rows, keys, stale, l.lacksCopiedMark(name), returning, answer), nil
}

// keyStatementOf writes the keys into each stale row. lacks says of a row that it also takes the mark that its source got after
// the copy, and is empty where no row does.
func (l RowSecurityList) keyStatementOf(name, rows, keys, stale, lacks, returning, answer string) string {
	columns := l.KeyColumns(name)
	assignments := make([]string, len(columns))
	for index, column := range columns {
		assignments[index] = column + ` = stale.key_` + column
	}
	lacksMark := ""
	if lacks != "" {
		lacksMark = ", (" + lacks + ") as lacks_mark"
		assignments = append(assignments, `copied_project_keys = case when stale.lacks_mark
				then array(select distinct project from unnest(held.copied_project_keys || '`+EveryProjectTarget+`'::text) project order by project) else held.copied_project_keys end`)
	}
	return `
		with stale as materialized (
			select t.row_place, k.*` + lacksMark + `
			from (` + rows + `) t
			cross join lateral (` + keys + `) k
			where t.row_place >= $1::tid and t.row_place < $2::tid
				and ` + stale + `
		), changed as (
			update public.` + name + ` held set ` + strings.Join(assignments, ", ") + `
			from stale
			where held.ctid = stale.row_place
			` + returning + `
		)
		select ` + answer
}

func (l RowSecurityList) staleKeys(name string) (keys, stale string, err error) {
	if keys, err = l.keysOfRowFrom(name, inPlace{}); err != nil {
		return "", "", err
	}
	stale = l.storesOtherKeys(name)
	if pending := l.markedCopyPending(name, "t"); pending != "" {
		stale = "((" + stale + ") or ((" + pending + ") and (" + l.copiedSourcesReady(name) + ")))"
	}
	if lacks := l.lacksCopiedMark(name); lacks != "" {
		stale = "((" + stale + ") or (" + lacks + "))"
	}
	return keys, stale, nil
}

func (l RowSecurityList) storesOtherKeys(name string) string {
	columns := l.KeyColumns(name)
	return "(t." + strings.Join(columns, ", t.") + ") is distinct from (k.key_" + strings.Join(columns, ", k.key_") + ")"
}

func (t RowSecurityTable) holdsMarker(target string, markers []string) string {
	held := make([]string, len(markers))
	for index, marker := range markers {
		if t.EachTarget {
			held[index] = "'" + marker + "' = any(" + target + ")"
		} else {
			held[index] = target + " = '" + marker + "'"
		}
	}
	return strings.Join(held, " or ")
}

func (l RowSecurityList) markedCopyPending(name, row string) string {
	markers := l.reachableMarkers()[name]
	if len(markers) == 0 || !slices.ContainsFunc(l[name].edges(), func(parent RowSecurityParent) bool {
		return parent.Copy && l.gives(parent)
	}) {
		return ""
	}
	return "(" + l[name].holdsMarker(row+"."+l[name].TargetColumn(), markers) + ") and (" + row + ".copied_project_keys is null or array_position(" + row + ".copied_project_keys, null) is not null)"
}

// rowHome is a place that a row can take its keys from: the SQL of the keys, and the rows that hold them.
type rowHome struct{ project, owner, parties, rows, decides, origin string }

func (l RowSecurityList) storedHome(name string) rowHome {
	table := l[name]
	home := rowHome{project: "t." + table.KeyColumn(), owner: "null::text", parties: "null::text[]", decides: "t.writer_decides", origin: "t.writer_origin"}
	if l.HoldsOwner(name) {
		home.owner, home.parties = "t."+table.OwnerColumn(), "t."+table.PartiesColumn()
	}
	return home
}

// placedByWriter selects the rows that their writer places, and of them those that also meet condition.
func (t RowSecurityTable) placedByWriter(condition string) string {
	conditions := slices.DeleteFunc([]string{condition, t.WriterWhen}, func(one string) bool { return one == "" })
	if len(conditions) == 0 {
		return ""
	}
	return "where " + strings.Join(conditions, " and ")
}

func (l RowSecurityList) writtenHome(name string, read stampReader) rowHome {
	rows := strings.TrimRight("from "+read.writerKeys(l, name)+" writer "+l[name].placedByWriter(""), " ")
	return rowHome{"writer.project_key", "writer.owner", "writer.parties", rows, "true", "writer.writer_origin"}
}

func (l RowSecurityList) sourceHomes(name string, parent RowSecurityParent, read stampReader) ([]rowHome, error) {
	above, found := l[parent.Table]
	if !found {
		return nil, fmt.Errorf("%s takes its project from unknown parent %s", name, parent.Table)
	}
	if above.Unkeyed {
		return nil, nil
	}
	project := "p." + above.KeyColumn()
	if parent.Second {
		if above.EachTarget {
			project = "(p." + above.TargetColumn() + ")[1]"
		} else {
			project = "nullif(p." + above.TargetColumn() + ", '')"
		}
	}
	owner, parties := "null::text", "null::text[]"
	if l.HoldsOwner(parent.Table) {
		owner, parties = "p."+above.OwnerColumn(), "p."+above.PartiesColumn()
	}
	predicate := ""
	if name == "going_requests" && parent.Table == "projects" || name == "going_runs" && (parent.Table == "issues" || parent.Table == "projects") {
		predicate = "t.writer_decides is distinct from true"
	}
	project, owner, parties, rows := read.home(parent, project, owner, parties, predicate)
	unplaced := "case when " + project + " is null and " + owner + " is null then "
	return []rowHome{{project, owner, parties, rows, unplaced + "null::boolean else false end", unplaced + "'unknown' else 'parent' end"}}, nil
}

// keysOfRowFrom answers the keys that row t should hold.
func (l RowSecurityList) keysOfRowFrom(name string, read keyReader) (string, error) {
	table := l[name]
	reachable := l.reachableMarkers()
	targets, err := l.targetKeysOfRow(name, reachable[name], read)
	if err != nil {
		return "", err
	}
	if table.TargetOnly {
		return "select " + strings.Join(targets, ", ") + " from (values (0)) one", nil
	}
	key := table.KeyColumn()
	holdsOwner := l.HoldsOwner(name)
	var homes []rowHome
	home := func(project, owner, parties, rows, decides, origin string) {
		homes = append(homes, rowHome{project, owner, parties, rows, decides, origin})
	}
	if name == "agent_sessions" {
		home("t.project_key", "'session:' || t.id", "array_remove(array['person:' || public.dispatch_session_reader_person(t.person, t.first_at, t.seen_before)], null)", "", "false", "'owner'")
	}
	for _, parent := range table.Parents {
		if markers := reachable[parent.Table]; parent.Second && len(markers) != 0 && l[parent.Table].EveryProjectStops == "" {
			return "", fmt.Errorf("row security: %s takes its home project from %s, whose target can be a marker (%s)", name, parent.Table, strings.Join(markers, " "))
		}
		var above []rowHome
		if parent.Copy {
			above, err = read.copiedHomes(l, name, parent)
		} else {
			above, err = l.sourceHomes(name, parent, read)
		}
		if err != nil {
			return "", err
		}
		homes = append(homes, above...)
	}
	if table.Writer {
		homes = append(homes, read.writerHomes(l, name)...)
	}
	if missing := l.missingSource(table.Parents, read); missing != "" {
		home("'"+NobodyTarget+"'", "null::text", "null::text[]", "where "+missing, "false", "'parent'")
	}
	if table.Owner != "" {
		owner := read.ownerValue(table.Owner)
		home("null::text", owner, "array(select distinct person from unnest(array[("+owner+")::text]) person where person like 'person:%')", table.placedByWriter(""), "false", "'owner'")
	}
	if len(homes) == 0 {
		home("t."+key, "null::text", "null::text[]", "", "false", "'parent'")
	}
	places := make([]string, len(homes))
	for index, home := range homes {
		placement := ""
		if table.Writer {
			placement = ", (" + home.decides + ")::boolean as writer_decides, (" + home.origin + ")::text as writer_origin"
		}
		places[index] = fmt.Sprintf(`select %d as place, (%s)::text as project, (%s)::text as owner, (%s)::text[] as parties%s %s`,
			index, home.project, home.owner, home.parties, placement, home.rows)
	}
	selected := []string{"home.project as key_" + key}
	if holdsOwner {
		parties := "home.parties"
		if table.Answered.Table != "" {
			parties = "array(select distinct person from (select unnest(home.parties) as person union all " + read.answeredPeople(table.Answered) + table.unseenRecipientReaders() + ") thread where " + table.threadReader("person") + " order by person)"
			if table.WriterWhen != "" {
				parties = "case when " + table.WriterWhen + " then " + parties + " else home.parties end"
			}
		}
		selected = append(selected, "case when home.project is null then home.owner end as key_"+table.OwnerColumn(), "case when home.project is null then "+parties+" end as key_"+table.PartiesColumn())
	}
	selected = append(selected, targets...)
	if table.Writer {
		selected = append(selected, "home.writer_decides as key_writer_decides", "home.writer_origin as key_writer_origin")
	}
	return "select " + strings.Join(selected, ", ") + ` from (values (0)) one left join lateral (
		select * from (` + strings.Join(places, " union all ") + `) homes
		order by homes.place, homes.project limit 1) home on true`, nil
}

var reservedTargets = []string{NobodyTarget, EveryProjectTarget}

func (t RowSecurityTable) markerWhen(marker string) string {
	if marker == NobodyTarget {
		return t.NobodyWhen
	}
	return t.EveryProjectWhen
}

func (t RowSecurityTable) ownMarkers() []string {
	return slices.DeleteFunc(slices.Clone(reservedTargets), func(marker string) bool { return t.markerWhen(marker) == "" })
}

func (t RowSecurityTable) keepsOwnMarker() string {
	var kept []string
	for _, marker := range t.ownMarkers() {
		kept = append(kept, "("+t.holdsMarker("t."+t.TargetColumn(), []string{marker})+") and ("+t.markerWhen(marker)+")")
	}
	return "(" + strings.Join(kept, ") or (") + ")"
}

func (l RowSecurityList) reachableMarkers() map[string][]string {
	reachable := map[string][]string{}
	for _, marker := range reservedTargets {
		holds := map[string]bool{}
		for name, table := range l {
			if table.markerWhen(marker) != "" || marker == NobodyTarget && table.HasTargets() && l.missesSource(name) {
				holds[name] = true
			}
		}
		for changed := len(holds) != 0; changed; {
			changed = false
			for name, table := range l {
				if !holds[name] && slices.ContainsFunc(table.Targets, func(edge RowSecurityParent) bool {
					return edge.Second && l.gives(edge) && holds[edge.Table] && (marker != EveryProjectTarget || l[edge.Table].EveryProjectStops == "")
				}) {
					holds[name], changed = true, true
				}
			}
		}
		for name := range holds {
			reachable[name] = append(reachable[name], marker)
		}
	}
	return reachable
}

func (l RowSecurityList) targetKeysOfRow(name string, markers []string, read keyReader) ([]string, error) {
	table := l[name]
	var selected []string
	keep := func(column, expression string) { selected = append(selected, expression+" as key_"+column) }
	if outlives := read.outlives(l, name); outlives != "" {
		keep = func(column, expression string) {
			selected = append(selected, "case when "+outlives+" then t."+column+" else "+expression+" end as key_"+column)
		}
	}
	if table.HasTargets() {
		target, err := l.targetOfRow(name, markers, read)
		if err != nil {
			return nil, err
		}
		required, parties, err := l.ownerGuard(name, read)
		if err != nil {
			return nil, err
		}
		keep(table.TargetColumn(), target)
		keep("target_owner_required", required)
		keep("target_parties", parties)
	}
	if table.SourceRule {
		required, unread := l.sourceRuleOfRow(name, read)
		keep("source_rule_required", required)
		keep("words_unread", unread)
	}
	return selected, nil
}

func (t RowSecurityTable) writerActor() string {
	if t.WriterActor == "" {
		return "to_jsonb(t) -> 'author'"
	}
	return t.WriterActor
}

func (l RowSecurityList) writerKeys(name string) string {
	table := l[name]
	recipient := "null::text"
	if table.Recipient != "" {
		recipient = table.Recipient
	}
	owner := "null::text"
	if table.Owner != "" {
		owner = table.Owner
	}
	function := "dispatch_writer_keys"
	if name == "session_titles" {
		function = "dispatch_title_writer_keys"
	}
	keys := "public." + function + "((" + table.writerActor() + ")::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (" + owner + ")::text, (" + recipient + ")::text"
	if table.Recipient != "" {
		keys += ", t.recipient_decided is not null, " + table.decidedRecipient("t.recipient_project") + ", " + table.decidedRecipient("t.recipient_person")
	}
	keys += ", t.writer_origin"
	return keys + ")"
}

func (l RowSecurityList) targetRowsFrom(name string, copied bool, read stampReader) (string, error) {
	table := l[name]
	var targets []string
	for _, parent := range table.Targets {
		if parent.Copy != copied {
			continue
		}
		above, found := l[parent.Table]
		if !found {
			return "", fmt.Errorf("%s takes its second project from unknown parent %s", name, parent.Table)
		}
		if !l.gives(parent) {
			continue
		}
		column := "p." + above.KeyColumn()
		if parent.Second {
			if !above.HasTargets() {
				continue
			}
			column = "p." + above.TargetColumn()
			if above.EachTarget {
				column = "unnest(" + column + ")"
			}
		}
		targets = append(targets, read.projects(parent, column))
	}
	if !copied {
		for _, marker := range table.ownMarkers() {
			targets = append(targets, "select '"+marker+"'::text as project where ("+read.marker(table, marker)+")")
		}
		if missing := l.missingTarget(name, read); missing != "" {
			targets = append(targets, "select '"+NobodyTarget+"'::text as project where "+missing)
		}
	}
	if len(targets) == 0 {
		return "select null::text as project where false", nil
	}
	return strings.Join(targets, " union all "), nil
}

func (l RowSecurityList) targetOfRow(name string, markers []string, read keyReader) (string, error) {
	table := l[name]
	live, err := l.targetRowsFrom(name, false, read)
	if err != nil {
		return "", err
	}
	sources, err := read.unfilledCopies(func() (string, error) {
		rows, err := l.targetRowsFrom(name, true, read)
		return " union all select project from (" + rows + ") source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null", err
	})
	if err != nil {
		return "", err
	}
	targets := "(" + live + " union all select unnest(t.copied_project_keys) as project" + sources + ") targets where targets.project is not null and targets.project <> ''"
	pending := "not (" + l.liveTargetsReady(name, read) + ") or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (" + l.copiedSourcesReadyFrom(name, read) + "))"
	reaches := func(marker string) string {
		return "exists (select from " + targets + " and targets.project = '" + marker + "')"
	}
	if table.EachTarget {
		if len(markers) != 0 {
			marked := make([]string, len(markers))
			for index, marker := range markers {
				marked[index] = reaches(marker)
			}
			pending = "(" + pending + ") and not (" + strings.Join(marked, " or ") + ")"
		}
		return "case when " + pending + " then null::text[] else array(select distinct targets.project from " + targets + " order by targets.project) end", nil
	}
	first := ""
	for _, marker := range markers {
		first += "when " + reaches(marker) + " then '" + marker + "'::text "
	}
	return "case " + first + "when " + pending + " then null::text else coalesce((select targets.project from " + targets + " order by targets.project limit 1), '') end", nil
}
