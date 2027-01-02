package store

import (
	"fmt"
	"slices"
	"strings"
)

// keyCountWrittenAt names the column that says when a row took its keys, for a table that can copy those of a file in an
// agent's conversation. It is created_at where nothing stands here, and nothing in doc_checkpoints says it.
var keyCountWrittenAt = map[string]string{"doc_checkpoints": "", "post_body_history": "edited_at"}

// keyCountSources is what the count asks about row t and the rows that it was made from, as SQL. The generator's own edges
// name those rows, so a copy is compared with each row that its stamp can take keys from.
//
//   - From is the lateral join that reads the first source, as now: given says that there is one.
//   - Astray says that the row stands in another project than that source, belongs to somebody else, or lets a person read
//     who may not read the source.
//   - Follows says that an older version of a conversation's file explains this. Such a file takes the project of whoever wrote
//     its newest version, and a row that was made from an older one keeps what the file had then. So a version counts from the
//     newest that the file had when the row was written, and a row of an older one than that is wrong.
//   - Open says that the row lacks a second project or a second owner of its sources, so more people read it than them. A
//     second project that the row stands in anyway is not missed, and neither is one that the source got only after the row
//     was written (asWritten). A row whose source is not there has to say so. In a table of the command bar it always has to,
//     and elsewhere only where it has kept no second project of that source. Nobody reads a row with NobodyTarget, so that
//     one lacks nothing.
//   - Strict says that it has one too many, or lacks a person who may read its source, so fewer people do.
//   - Unsure says that the row can be right or wrong, and nothing stored tells which: a search of an agent without a project
//     that has one now. The agent can have got it before the search or after.
//   - Baseless says that the row claims a source that it has not.
type keyCountSources struct {
	From, Astray, Follows, Open, Strict, Unsure, Baseless string
}

// keyCountItem names the columns that hold the item of a row whose writer gives it that item's project: an issue's key, and a
// document's id for a row that names no issue.
type keyCountItem struct{ issue, document string }

// keyCountItems is compared where the column is set and the item is there. The parent of an issue that was not made
// (near_copy_checks.parent_key) is not here, because it can stand in another project.
var keyCountItems = map[string]keyCountItem{
	"core_outage_items":       {issue: "dispatch_issue"},
	"issue_component_members": {issue: "issue_key"},
	"issue_facts":             {issue: "issue_key"},
	"issue_filings":           {issue: "issue_key"},
	"issue_folds":             {issue: "key"},
	"issue_last_event":        {issue: "key"},
	"legion_current":          {issue: "issue_key"},
	"legion_observations":     {issue: "issue_key"},
	"near_copy_checks":        {issue: "issue_key"},
	"related_checks":          {issue: "source_issue_key", document: "source_artifact_id"},
}

// projectSQL reads the project of the item that row names. A file in an agent's conversation is left out, because it follows
// its newest version.
func (item keyCountItem) projectSQL(row string) string {
	project := "(select p.project_key from public.issues p where p.key = " + row + "." + item.issue + ")"
	if item.document != "" {
		project = "coalesce(" + project + ", (select p.subject_project from public.artifacts p where p.id = " + row + "." + item.document + " and p.session_id is null))"
	}
	return project
}

// asWritten reads the second projects that row t had to take when it was written, where its source can have got one since:
// a receipt without an error holds no word of the agent whose error the attempt got later, and a run that its writer placed
// named no project that was there.
type asWritten struct {
	inPlace
	name string
}

func (read asWritten) projects(edge RowSecurityParent, project string) string {
	_, attempt := errorReceipts[edge.Table]
	switch {
	case read.name == "events" && attempt:
		edge.On = "t.payload ->> 'error' is not null and (" + edge.On + ")"
	case read.name == "going_runs" && edge.Table == "projects":
		edge.On = "t.writer_decides is distinct from true and (" + edge.On + ")"
	}
	return read.inPlace.projects(edge, project)
}

func (l RowSecurityList) countedSources(name string) (keyCountSources, error) {
	table := l[name]
	asks := keyCountSources{Astray: "false", Follows: "false", Open: "false", Strict: "false", Unsure: "false", Baseless: "false"}
	if item, known := keyCountItems[name]; known {
		asks.Astray = item.projectSQL("t") + " <> t." + table.KeyColumn()
	} else if table.Placed == issuesProject {
		return asks, fmt.Errorf("%s takes the project of an issue, and keyCountItems does not say which column names that", name)
	}
	switch name {
	case "issues":
		asks.Astray = "split_part(t.key, '-', 1) <> t.project_key"
	case "search_records":
		asks.Unsure = "t.caller_kind = 'session' and t.maker_project_key is null and exists (select from public.agent_sessions s where s.id = t.caller_id and s.project_key is not null)"
	}
	if table.TargetOnly || table.sourceRuled() || len(table.CustomKeyColumns) != 0 {
		return asks, nil
	}
	copies := func(edges []RowSecurityParent) bool {
		return slices.ContainsFunc(edges, func(edge RowSecurityParent) bool { return edge.Copy && l.gives(edge) })
	}
	if copies(table.Parents) || table.Writer {
		home, err := l.homeOfSources(name)
		if err != nil {
			return asks, err
		}
		asks.From = "\nleft join lateral (" + home + ") now on true"
	}
	if table.Writer {
		asks.Baseless = "t.writer_decides is false and (t.writer_origin is distinct from 'parent' or now.given is not true)"
		if table.WriterWhen != "" {
			asks.Baseless = "(" + table.WriterWhen + ") and " + asks.Baseless
		}
	}
	if copies(table.Parents) {
		key := "t." + table.KeyColumn()
		differs, fewer := key+" is distinct from now.project", "false"
		if l.HoldsOwner(name) {
			owner, parties := "t."+table.OwnerColumn(), "t."+table.PartiesColumn()
			differs = "(" + key + ", " + owner + ") is distinct from (now.project, now.owner) or now.project is null and not coalesce(" + parties + ", '{}') <@ coalesce(now.parties, '{}')"
			fewer = key + " is null and " + owner + " = now.owner and not coalesce(now.parties, '{}') <@ coalesce(" + parties + ", '{}')"
		}
		asks.Astray = "now.given and (now.project is not null or now.owner is not null) and (" + differs + ")"
		asks.Follows = l.followsOlderVersion(name)
		asks.Strict = fewer
	}
	if !table.EachTarget {
		return asks, nil
	}
	var projects, guards [2]string
	var err error
	for index, copied := range []bool{false, true} {
		if projects[index], err = l.targetRowsFrom(name, copied, inPlace{}); err != nil {
			return asks, err
		}
		if guards[index], err = l.ownerGuardRowsFrom(name, copied, inPlace{}); err != nil {
			return asks, err
		}
	}
	had, err := l.targetRowsFrom(name, true, asWritten{name: name})
	if err != nil {
		return asks, err
	}
	targets, key := "t."+table.TargetColumn(), "t."+table.KeyColumn()
	guarded := "t.target_owner_required and t.target_parties <@ required.parties"
	if l.HoldsOwner(name) {
		guarded = "(" + guarded + ") or " + key + " is null and t." + table.PartiesColumn() + " <@ required.parties"
	}
	var open []string
	if copies(table.Targets) {
		open = append(open, `exists (select from (`+had+`) source where source.project <> '' and source.project is distinct from `+key+` and not source.project = any(`+targets+`))`,
			`exists (select from (`+guards[1]+`) required where (`+guarded+`) is not true)`)
		if missing := l.missingCopy(name, inPlace{}); missing != "" && !table.ClosedUnplaced {
			open = append(open, `cardinality(`+targets+`) = 0 and t.target_owner_required is not true and (`+missing+`)`)
		}
	}
	if table.ClosedUnplaced {
		open = append(open, slices.DeleteFunc([]string{l.missingCopy(name, inPlace{}), l.closedCopies(name, inPlace{})}, func(missing string) bool { return missing == "" })...)
	}
	if len(open) != 0 {
		asks.Open = `'` + NobodyTarget + `' <> all(` + targets + `) and ((` + strings.Join(open, `)
		or (`) + `))`
	}
	asks.Strict += ` or exists (select from unnest(` + targets + `) held where not exists (select from (` + strings.Join(projects[:], " union all ") + `) source where source.project = held))
		or t.target_owner_required and not exists (select from (` + strings.Join(guards[:], " union all ") + `) required)`
	return asks, nil
}

// homeOfSources reads the first source of row t, as its stamp does. A row of a table that no writer places takes NobodyTarget
// where a source that it has to have is missing.
func (l RowSecurityList) homeOfSources(name string) (string, error) {
	table := l[name]
	homes := []string{"select null::int as place, null::text as project, null::text as owner, null::text[] as parties where false"}
	home := func(project, owner, parties, rows string) {
		homes = append(homes, fmt.Sprintf("select %d, (%s)::text, (%s)::text, (%s)::text[] %s", len(homes), project, owner, parties, rows))
	}
	for _, parent := range table.Parents {
		sources, err := l.sourceHomes(name, parent, inPlace{})
		if err != nil {
			return "", err
		}
		for _, source := range sources {
			home(source.project, source.owner, source.parties, source.rows)
		}
	}
	if missing := l.missingSource(table.Parents, inPlace{}); missing != "" && !table.Writer {
		home("'"+NobodyTarget+"'", "null", "null", "where "+missing)
	}
	return "select true as given, project, case when project is null then owner end as owner, case when project is null then parties end as parties from (" +
		strings.Join(homes, " union all ") + ") homes order by place, project limit 1", nil
}

// followsOlderVersion excuses a row only where the file is its first source: one that names a version has the keys of that one.
func (l RowSecurityList) followsOlderVersion(name string) string {
	var files []string
	first := ""
	for _, parent := range l[name].Parents {
		switch {
		case !parent.Copy || parent.Second:
		case parent.Table == "artifacts":
			files = append(files, "select p.id from public.artifacts p where ("+parent.On+") and p.session_id is not null"+first)
		case parent.Table == "comments":
			files = append(files, "select file.id from public.comments p join public.artifacts file on file.id = p.artifact_id and file.session_id is not null where ("+parent.On+")"+first)
		}
		if l.gives(parent) {
			first += " and not " + inPlace{}.present(parent)
		}
	}
	if len(files) == 0 {
		return "false"
	}
	column, known := keyCountWrittenAt[name]
	if !known {
		column = "created_at"
	}
	since := ""
	if column != "" {
		since = " and version.number >= coalesce((select max(newest.number) from public.artifact_versions newest where newest.artifact_id = file.id and newest.created_at <= t." + column + "), 0)"
	}
	version, table := l["artifact_versions"], l[name]
	return fmt.Sprintf(`exists (select from (%s) file join public.artifact_versions version on version.artifact_id = file.id
			where (version.%s, case when version.%[2]s is null then version.%[3]s end) is not distinct from (t.%[5]s, t.%[6]s) and coalesce(t.%[7]s, '{}') <@ coalesce(version.%[4]s, '{}')%[8]s)`,
		strings.Join(files, " union all "), version.KeyColumn(), version.OwnerColumn(), version.PartiesColumn(), table.KeyColumn(), table.OwnerColumn(), table.PartiesColumn(), since)
}

// ownerOfWriter says that row t, which its writer places and which stands in no project, belongs to somebody else than its
// writer, or has a reader who is neither the writer nor the recipient, and may not read what it answers.
func (l RowSecurityList) ownerOfWriter(name string) string {
	table := l[name]
	if !table.Writer || !l.HoldsOwner(name) {
		return "false"
	}
	actor, fallback := "("+table.writerActor()+")", cmpOrDeployment(table.Owner)
	owner := "case when " + actor + " ->> 'kind' in ('session', 'user') then " + ownerNamed(actor) + " else " + fallback + " end"
	people := []string{"t.writer_person", "case when " + actor + " ->> 'kind' = 'user' then " + actor + " ->> 'id' when " + actor + " ->> 'kind' = 'session' and coalesce(" + actor + " ->> 'id', '') = '' then " + actor + " ->> 'owner' end"}
	if table.Recipient != "" {
		people = append(people, table.decidedRecipient("t.recipient_person"))
	}
	readers := "select 'person:' || person from unnest(array[" + strings.Join(people, ", ") + "]) person"
	if answered := table.Answered; answered.Table != "" {
		readers += " union all select unnest(p.parties) from public." + answered.Table + " p where " + answered.On + " and p.project_key is null"
	}
	readers += table.unseenRecipientReaders()
	return "t." + table.OwnerColumn() + " is distinct from " + owner + " or exists (select from unnest(t." + table.PartiesColumn() + ") party where not exists (select from (" + readers + ") may (reader) where may.reader = party))"
}

func cmpOrDeployment(owner string) string {
	if owner == "" {
		return "'deployment'"
	}
	return "coalesce((" + owner + ")::text, 'deployment')"
}
