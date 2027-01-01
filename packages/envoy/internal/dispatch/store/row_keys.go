package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CopyKeys updates the live parent and target keys of rows below one row of parent, and the rows
// below each row it changes, in q's transaction. RowSecurityClasses defines those relationships.
// Copied words retain the keys stored with them. row names each identifying column and its value as text.
// Where parent holds no such row, as for a repository that no project owns, the rows below take
// what they hold without it. The caller writes the parent's own key first.
//
// A trigger that copies a key at an insert must lock the parent's row for share, so that the insert
// commits before the parent's key changes, or reads the new key. Stored keys are kept current only
// for writers at read committed: a writer with a fixed snapshot can keep a key its parent has left.
func CopyKeys(ctx context.Context, q Queryer, parent string, row map[string]string) error {
	return RowSecurityClasses.copyKeys(ctx, q, parent, row)
}

func (l RowSecurityList) copyKeys(ctx context.Context, q Queryer, parent string, row map[string]string) error {
	if err := l.validateCopyKeys(parent, row); err != nil {
		return err
	}
	if tx, ok := q.(pgx.Tx); ok {
		return l.copyKeysInTx(ctx, tx, parent, row)
	}
	pool, ok := q.(*Pool)
	if !ok {
		return fmt.Errorf("copy keys: %T is neither a transaction nor a pool", q)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := l.copyKeysInTx(ctx, tx, parent, row); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func copyStaleKeys(ctx context.Context, tx pgx.Tx, statement string, identity []byte) (bool, error) {
	changed := false
	for {
		var stale int64
		if err := tx.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)", identity).Scan(&stale); err != nil {
			return false, err
		}
		if stale == 0 {
			return changed, nil
		}
		changed = true
	}
}

func (l RowSecurityList) validateCopyKeys(parent string, row map[string]string) error {
	table, found := l[parent]
	if !found || !table.Keyed() || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 || !l.givesKeys(parent) {
		return fmt.Errorf("copy keys: %q is not a keyed parent table", parent)
	}
	if len(row) == 0 {
		return fmt.Errorf("copy keys: name the row of %s whose key moved", parent)
	}
	return nil
}

func (l RowSecurityList) givesKeys(parent string) bool {
	live := func(from RowSecurityParent) bool { return from.Table == parent && !from.Copy }
	for _, table := range l {
		if slices.ContainsFunc(table.edges(), live) {
			return true
		}
	}
	return false
}

func (l RowSecurityList) copyKeysInTx(ctx context.Context, tx pgx.Tx, parent string, row map[string]string) error {
	identity, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("name the row of %s whose key moved: %w", parent, err)
	}
	matches := make([]string, 0, len(row))
	for _, column := range slices.Sorted(maps.Keys(row)) {
		name := pgx.Identifier{column}.Sanitize()
		matches = append(matches, `standing.`+name+` = (named.given).`+name)
	}
	rows := `select (coalesce(standing, named.given)).*
		from (select jsonb_populate_record(null::public.` + parent + `, $3::jsonb) as given) named
		left join public.` + parent + ` standing on ` + strings.Join(matches, " and ")

	var below func(parent, rows string, path []string) error
	below = func(parent, rows string, path []string) error {
		path = append(slices.Clone(path), parent)
		for _, child := range slices.Sorted(maps.Keys(l)) {
			table := l[child]
			seen := 0
			for _, passed := range path {
				if passed == child {
					seen++
				}
			}
			if !table.installed() || len(table.CustomKeyColumns) != 0 || seen > 1 {
				continue
			}
			for _, from := range table.edges() {
				if from.Table != parent || from.Copy || l[parent].TargetOnly && !from.Second {
					continue
				}
				on := from.On
				if from.Lookup != "" {
					on = from.Lookup + " and (" + on + ")"
				}
				children := `select t.ctid as row_place, t.* from (` + rows + `) p join public.` + child + ` t on ` + on
				statement, err := l.keyStatement(child, children, true)
				if err != nil {
					return err
				}
				changed, err := copyStaleKeys(ctx, tx, statement, identity)
				if err != nil {
					return fmt.Errorf("copy the key of a row of %s to %s: %w", parent, child, err)
				}
				if changed {
					if err := below(child, children, path); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	return below(parent, rows, nil)
}

func (l RowSecurityList) batchStatement(name string) (string, error) {
	aliases, strayed := l.comparedRow(name)
	return l.keyStatementAnswering(name, l.fillRows(name), false, "returning "+aliases+strayed+" as strayed",
		"(select count(*) from stale), (select count(*) from changed), (select count(*) from changed where strayed)")
}

func (l RowSecurityList) fillRows(name string) string {
	compared := "(" + l.unfilledRow(name, "t") + ")"
	if markers := l.reachableMarkers()[name]; len(markers) != 0 {
		compared += " or (" + l[name].holdsMarker("t."+l[name].TargetColumn(), markers) + ")"
	}
	if l.missingSource(l[name].Parents, nil) != "" && !l[name].TargetOnly {
		compared += " or t." + l[name].KeyColumn() + " = '" + NobodyTarget + "'"
	}
	for _, marker := range l[name].ownMarkers() {
		compared += " or (" + l[name].markerWhen(marker) + ")"
	}
	_, follows := l.ownSources(name)
	for _, on := range follows {
		compared += " or exists (select from public." + name + " p where " + on + ")"
	}
	waits := ""
	if waiting := waitingRows(name); waiting != "" {
		waits = " and not (" + waiting + ")"
	}
	return `select t.ctid as row_place, t.* from public.` + name + ` t where (` + compared + `)` + waits +
		` and ` + plannedAsFewRows("t")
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
	if statements.walk, err = l.keyStatementAnswering(name, l.fillRows(name), false, returning, answer); err != nil {
		return followerStatements{}, false, err
	}
	rows := "select t.ctid as row_place, t.* from public." + name + " t where t.id = any($3::uuid[])"
	if statements.fill, err = l.keyStatementAnswering(name, rows, false, returning, answer); err != nil {
		return followerStatements{}, false, err
	}
	for index, on := range conditions {
		conditions[index] = "select t.id from public." + name + " p join public." + name + " t on " + on +
			" where p.id = any($1::uuid[]) and t.ctid < $2::tid and t.id > $3::uuid"
	}
	statements.next = "select array(select id::text from (" + strings.Join(conditions, " union ") + ") following order by following.id limit $4)"
	return statements, true, nil
}

func (l RowSecurityList) keyStatement(name, rows string, copying bool) (string, error) {
	return l.keyStatementAnswering(name, rows, copying, "", "count(*) from stale")
}

func (l RowSecurityList) keyStatementAnswering(name, rows string, copying bool, returning, answer string) (string, error) {
	keys, stale, err := l.staleKeys(name, copying)
	if err != nil {
		return "", err
	}
	columns := l.KeyColumns(name)
	assignments := make([]string, len(columns))
	for index, column := range columns {
		assignments[index] = column + ` = stale.key_` + column
	}
	return `
		with stale as materialized (
			select t.row_place, k.*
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
		select ` + answer, nil
}

func (l RowSecurityList) staleKeys(name string, copying bool) (keys, stale string, err error) {
	if keys, err = l.keysOfRowFrom(name, copying, copying, true, !copying, nil); err != nil {
		return "", "", err
	}
	columns := l.KeyColumns(name)
	stale = "(t." + strings.Join(columns, ", t.") + ") is distinct from (k.key_" + strings.Join(columns, ", k.key_") + ")"
	if !copying {
		if pending := l.markedCopyPending(name, "t"); pending != "" {
			stale = "((" + stale + ") or ((" + pending + ") and (" + l.copiedSourcesReady(name) + ")))"
		}
	}
	return keys, stale, nil
}

// KeysOwedSQL is the condition on a row t of the table under which the key fill, comparing every row, would write other
// keys into it. It reads and locks nothing. A table without keys of this list, and one whose keys its own columns state
// (CustomKeyColumns), gives an error.
//
// A row that keeps a key on purpose is not owed, so a count of 0 says nothing of these:
//   - A row that its writer places keeps the placement that it stored: what an agent wrote before its session had a
//     project stays the agent's own, though the session has one now.
//   - Copied text keeps the projects of the text at the time of the copy, and of the agent that wrote it.
//   - A row whose source is missing keeps its mark.
//   - A row that still has no keys because nothing says what it was made from, such as the steps of a run that noted no
//     sources, has none to be owed. RowSecurityMetadata.Complete is not true for it, so a count has to name it apart.
func (l RowSecurityList) KeysOwedSQL(name string) (string, error) {
	table, found := l[name]
	if !found || !table.installed() || len(table.CustomKeyColumns) != 0 {
		return "", fmt.Errorf("row security: %s has no keys that the list gives", name)
	}
	keys, stale, err := l.staleKeys(name, false)
	if err != nil {
		return "", err
	}
	owed := "exists (select from (" + keys + ") k where " + stale + ")"
	if waits := waitingRows(name); waits != "" {
		owed += " and not (" + waits + ")"
	}
	return owed, nil
}

func waitingRows(name string) string {
	if name == "going_request_sources" {
		return unnamedHolderWaits
	}
	return ""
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

func (l RowSecurityList) keysOfRow(name string, copying bool) (string, error) {
	return l.keysOfRowFrom(name, copying, copying, true, false, nil)
}

// keysOfRowFrom answers the keys that row t should hold. keepsPlacement answers the placement by its writer that a row with
// keys stores, as its trigger does, and not the one that the writer's session would give it today.
func (l RowSecurityList) keysOfRowFrom(name string, copying, copiesFilled, retainCopies, keepsPlacement bool, read *stampSourceCache) (string, error) {
	table := l[name]
	reachable := l.reachableMarkers()
	targets, err := l.targetKeysOfRow(name, copiesFilled, copying || retainCopies, reachable[name], read)
	if err != nil {
		return "", err
	}
	if table.TargetOnly {
		return "select " + strings.Join(targets, ", ") + " from (values (0)) one", nil
	}
	key := table.KeyColumn()
	holdsOwner := l.HoldsOwner(name)
	byWriter := func(condition string) string {
		conditions := slices.DeleteFunc([]string{condition, table.WriterWhen}, func(one string) bool { return one == "" })
		if len(conditions) == 0 {
			return ""
		}
		return " where " + strings.Join(conditions, " and ")
	}
	var homes []string
	home := func(project, owner, parties, rows, decides, origin string) {
		placement := ""
		if table.Writer {
			placement = ", (" + decides + ")::boolean as writer_decides, (" + origin + ")::text as writer_origin"
		}
		homes = append(homes, fmt.Sprintf(`select %d as place, (%s)::text as project, (%s)::text as owner, (%s)::text[] as parties%s %s`,
			len(homes), project, owner, parties, placement, rows))
	}
	if name == "agent_sessions" {
		home("t.project_key", "'session:' || t.id", "array_remove(array['person:' || public.dispatch_session_reader_person(t.person, t.first_at, t.seen_before)], null)", "", "false", "'owner'")
	}
	for _, parent := range table.Parents {
		if markers := reachable[parent.Table]; parent.Second && len(markers) != 0 && l[parent.Table].EveryProjectStops == "" {
			return "", fmt.Errorf("row security: %s takes its home project from %s, whose target can be a marker (%s)", name, parent.Table, strings.Join(markers, " "))
		}
		if !copying && retainCopies && parent.Copy {
			owner, parties := "null::text", "null::text[]"
			filled := "t." + key + " is not null"
			if holdsOwner {
				owner, parties = "t."+table.OwnerColumn(), "t."+table.PartiesColumn()
				filled += " or t." + table.OwnerColumn() + " is not null"
			}
			home("t."+key, owner, parties, "where "+filled, "t.writer_decides", "t.writer_origin")
		}
		if copying && parent.Copy {
			owner, parties := "null::text", "null::text[]"
			if holdsOwner {
				owner, parties = "t."+table.OwnerColumn(), "t."+table.PartiesColumn()
			}
			home("t."+key, owner, parties, "", "t.writer_decides", "t.writer_origin")
			continue
		}
		above, found := l[parent.Table]
		if !found {
			return "", fmt.Errorf("%s takes its project from unknown parent %s", name, parent.Table)
		}
		if above.Unkeyed {
			continue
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
		if retainCopies && (name == "going_requests" && parent.Table == "projects" || name == "going_runs" && (parent.Table == "issues" || parent.Table == "projects")) {
			predicate = "t.writer_decides is distinct from true"
		}
		rows := "from public." + parent.Table + " p where " + parent.On
		if predicate != "" {
			rows += " and " + predicate
		}
		if read != nil {
			project, owner, parties, rows = read.home(parent, project, owner, parties, predicate)
		}
		home(project, owner, parties, rows, "case when "+project+" is null and "+owner+" is null then null::boolean else false end", "case when "+project+" is null and "+owner+" is null then 'unknown' else 'parent' end")
	}
	if table.Writer {
		if copying {
			home("t."+key, "t."+table.OwnerColumn(), "t."+table.PartiesColumn(), strings.TrimPrefix(byWriter(""), " "), "t.writer_decides", "t.writer_origin")
		} else {
			if keepsPlacement {
				home("t."+key, "t."+table.OwnerColumn(), "t."+table.PartiesColumn(), strings.TrimPrefix(byWriter("not ("+l.unfilledRow(name, "t")+")"), " "), "t.writer_decides", "t.writer_origin")
			}
			writer := l.writerKeys(name)
			if read != nil {
				writer = "(select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin)"
			}
			home("writer.project_key", "writer.owner", "writer.parties", "from "+writer+" writer"+byWriter(""), "true", "writer.writer_origin")
		}
	}
	if missing := l.missingSource(table.Parents, read); missing != "" {
		home("'"+NobodyTarget+"'", "null::text", "null::text[]", "where "+missing, "false", "'parent'")
	}
	if table.Owner != "" {
		owner := table.Owner
		if read != nil {
			owner = read.ownerValue(owner)
		}
		home("null::text", owner, "array(select distinct person from unnest(array[("+owner+")::text]) person where person like 'person:%')", strings.TrimPrefix(byWriter(""), " "), "false", "'owner'")
	}
	if len(homes) == 0 {
		home("t."+key, "null::text", "null::text[]", "", "false", "'parent'")
	}
	selected := []string{"home.project as key_" + key}
	if holdsOwner {
		parties := "home.parties"
		if answered := table.Answered; answered.Table != "" {
			thread := "select unnest(p.parties) as person from public." + answered.Table + " p where " + answered.On + " and p.project_key is null"
			if read != nil {
				thread = read.rows(answered, "unnest(p.parties)", "person", "p.project_key is null", stampPeople)
			}
			parties = "array(select distinct person from (select unnest(home.parties) as person union all " + thread + table.unseenRecipientReaders() + ") thread where " + table.threadReader("person") + " order by person)"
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
		select * from (` + strings.Join(homes, " union all ") + `) homes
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
			if table.markerWhen(marker) != "" || marker == NobodyTarget && table.HasTargets() && l.missingTarget(name, nil) != "" {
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

func (l RowSecurityList) targetKeysOfRow(name string, copying, retain bool, markers []string, read *stampSourceCache) ([]string, error) {
	table := l[name]
	var selected []string
	keep := func(column, expression string) { selected = append(selected, expression+" as key_"+column) }
	if table.SourceRuleFor != "" && retain {
		outlives := l.outlivesSource(name, read)
		keep = func(column, expression string) {
			selected = append(selected, "case when "+outlives+" then t."+column+" else "+expression+" end as key_"+column)
		}
	}
	if table.HasTargets() {
		target, err := l.targetOfRow(name, copying, markers, read)
		if err != nil {
			return nil, err
		}
		required, parties, err := l.ownerGuard(name, copying, read)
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

func (l RowSecurityList) targetRowsFrom(name string, copied bool, read *stampSourceCache) (string, error) {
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
		rows := "select " + column + " as project from public." + parent.Table + " p where " + parent.On
		if read != nil {
			rows = read.rows(parent, column, "project", "", stampProjects)
		}
		targets = append(targets, rows)
	}
	if !copied {
		for _, marker := range table.ownMarkers() {
			when := table.markerWhen(marker)
			if read != nil {
				when = markerVariables[marker]
			}
			targets = append(targets, "select '"+marker+"'::text as project where ("+when+")")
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

func (l RowSecurityList) targetOfRow(name string, copying bool, markers []string, read *stampSourceCache) (string, error) {
	table := l[name]
	live, err := l.targetRowsFrom(name, false, read)
	if err != nil {
		return "", err
	}
	copied := "select unnest(t.copied_project_keys) as project"
	if !copying {
		sources, err := l.targetRowsFrom(name, true, read)
		if err != nil {
			return "", err
		}
		copied += " union all select project from (" + sources + ") source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null"
	}
	targets := "(" + live + " union all " + copied + ") targets where targets.project is not null and targets.project <> ''"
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
