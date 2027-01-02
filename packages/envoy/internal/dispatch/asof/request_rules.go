package asof

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const presentPrefix = "present_"

const (
	pastValues     = "a row that its own rule lets through takes its past values from it"
	holdsNoItem    = "it holds nothing of an item"
	emptyAtACut    = "it holds no row at any past time"
	countsMoves    = "it holds only how often the place of an issue changed, and is asked for issues that the reader reads under their rule"
	untilItsPolicy = "its policy comes with the keys of the graph, and the server's own check holds it until then"
)

var readWithoutARule = map[string]string{
	"delivery_rank_issue_revisions": countsMoves,
	"events":                        pastValues,
	"post_body_history":             pastValues,
	"schema_migrations":             holdsNoItem,
	"workflow_task_slots":           emptyAtACut,
	"workflow_task_pull_requests":   emptyAtACut,
	"graph_nodes":                   untilItsPolicy,
	"graph_tuples":                  untilItsPolicy,
	"merge_window_repositories":     untilItsPolicy,
	"priority_tuples":               untilItsPolicy,
	"pull_request_heads":            untilItsPolicy,
	"refs":                          untilItsPolicy,
	"workflow_nodes":                untilItsPolicy,
	"workflow_tuples":               untilItsPolicy,
}

const (
	computes       = "it reads no table, and computes its answer from its arguments"
	readsTheViewer = "it answers what the reader of the statement may see, and no row"
	findsTexts     = "only the id of a text, what it covers and its distance leave it, and the statement that calls it holds each text to its reader"
	givesTheText   = "the statement gives it the document and the number of a version that it reads under its rule, and it answers that version's text"
	namesNoBlocker = "its argument names the blockers with work or an open pull request alone, and no past time has either"
)

var callableFunctions = map[string]string{
	"artifact_version_search":                computes,
	"artifact_version_text":                  givesTheText,
	"ask_search_suffix":                      computes,
	"dispatch_issue_rank_revision":           countsMoves,
	"dispatch_issue_rank_revisions":          countsMoves,
	"dispatch_may_hide":                      readsTheViewer,
	"dispatch_meaning_owners_queued":         findsTexts,
	"dispatch_privacy_active":                readsTheViewer,
	"dispatch_projects_cover_all":            readsTheViewer,
	"dispatch_projects_unseen":               readsTheViewer,
	"dispatch_request_role":                  readsTheViewer,
	"dispatch_search_sees_every_project":     readsTheViewer,
	"dispatch_session_hidden":                readsTheViewer,
	"dispatch_viewer_open":                   readsTheViewer,
	"dispatch_viewer_parties":                readsTheViewer,
	"dispatch_viewer_person":                 readsTheViewer,
	"dispatch_viewer_projects":               readsTheViewer,
	"document_version_words":                 computes,
	"issue_blocker_deliveries":               namesNoBlocker,
	"issue_planned_blocker_delivery_enabled": computes,
	"issue_unmet_blockers":                   computes,
	"meaning_vectors_kind_filled":            findsTexts,
	"search_text":                            computes,
	"search_texts_copied":                    findsTexts,
	"search_texts_nearest":                   findsTexts,
	"search_vector":                          computes,
	"session_addressed_visible":              readsTheViewer,
	"session_clause_visible":                 readsTheViewer,
	"session_content_visible":                readsTheViewer,
	"user_threads_login":                     computes,
}

var refusedFunctions = []string{
	"cursor_to_xml", "database_to_xml", "database_to_xml_and_xmlschema", "pg_ls_dir", "pg_read_binary_file", "pg_read_file",
	"query_to_xml", "query_to_xml_and_xmlschema", "schema_to_xml", "schema_to_xml_and_xmlschema", "table_to_xml",
	"table_to_xml_and_xmlschema", "to_bm25query", "ts_stat",
}

var requestRules = func() map[string]string {
	rules := make(map[string]string, len(store.RowSecurityClasses))
	for table := range store.RowSecurityClasses {
		if rule, found := store.RequestRule(table); found {
			rules[table] = store.EveryRowSQL + " or " + rule
		}
	}
	rules["document_block_history"] = "exists (select from public.artifacts document where document.id = document_block_history.artifact_id and (" + rules["artifacts"] + "))"
	return rules
}()

func (s shadow) underItsRule() shadow {
	rule, found := requestRules[s.Table]
	if !found {
		return s
	}
	return shadow{Table: s.Table, Definition: func(cut string) string {
		return "select * from (" + s.Definition(cut) + ") " + s.Table + " where " + rule
	}}
}

type judge struct {
	sql       string
	previous  pgmigrate.Token
	current   pgmigrate.Token
	start     int
	qualifier string
	placed    bool
	compares  bool
	levels    []clause
	own       []string
	named     []string
	members   []string
	renamed   []renaming
	refusal   string
}

type renaming struct {
	start, end int
	name       string
}

type clause struct{ from, with, arguments bool }

func (j *judge) see(next pgmigrate.Token) {
	if j.levels == nil {
		j.levels = make([]clause, 1, 8)
	} else {
		j.read(next)
	}
	j.previous, j.current = j.current, next
}

func (j *judge) read(next pgmigrate.Token) {
	level := &j.levels[len(j.levels)-1]
	switch j.current.Kind {
	case pgmigrate.TokenOpen:
		j.levels = append(j.levels, clause{
			from:      j.takesARelation(*level),
			arguments: j.previous.IsWord(j.sql, "extract", "overlay", "position", "substring", "trim"),
		})
		return
	case pgmigrate.TokenClose:
		if len(j.levels) > 1 {
			j.levels = j.levels[:len(j.levels)-1]
		}
		return
	}
	name, identifier := j.current.Name(j.sql)
	if !identifier {
		return
	}
	first := !j.isDot(j.previous)
	if first {
		j.start, j.qualifier, j.placed = j.current.Start, "", j.takesARelation(*level)
	}
	qualifier := j.qualifier
	j.qualifier = name
	switch {
	case j.isDot(next) && qualifier != "public":
	case first && j.current.Kind == pgmigrate.TokenWord && j.keyword(name, level, next):
	case first && level.with && (j.previous.Kind == pgmigrate.TokenComma || j.previous.IsWord(j.sql, "with", "recursive")):
		j.names(name)
	case next.Kind == pgmigrate.TokenOpen:
		j.calls(name)
	case first:
		j.reads(name)
	case qualifier == "public":
		j.readsOfSchema(name, next)
	case j.placed:
		j.refuse("it reads " + qualifier + "." + name + ", which no list names")
	}
}

func (j *judge) isDot(t pgmigrate.Token) bool {
	return t.Kind == pgmigrate.TokenOther && j.sql[t.Start:t.End] == "."
}

func (j *judge) takesARelation(level clause) bool {
	if j.previous.IsWord(j.sql, "table") {
		return true
	}
	return level.from && (j.previous.Kind == pgmigrate.TokenComma || j.previous.Kind == pgmigrate.TokenOpen ||
		j.previous.IsWord(j.sql, "join", "lateral", "only") || !j.compares && j.previous.IsWord(j.sql, "from"))
}

func (j *judge) keyword(word string, level *clause, next pgmigrate.Token) bool {
	switch word {
	case "from":
		j.compares = j.previous.IsWord(j.sql, "distinct")
		level.from = level.from || !level.arguments && !j.compares
	case "join":
		level.from = true
	case "with":
		level.with = level.with || !next.IsWord(j.sql, "ordinality", "ties", "time")
	case "group", "order":
		if next.IsWord(j.sql, "by") {
			level.from, level.with = false, false
		}
	case "except", "fetch", "for", "having", "intersect", "limit", "offset", "select", "table", "union", "values", "where", "window":
		level.from, level.with = false, false
	case "lateral", "only", "recursive", "rows":
	default:
		return false
	}
	return true
}

func (j *judge) names(member string) {
	if _, table := store.RowSecurityClasses[member]; table {
		j.refuse("its WITH list gives a member the name of the table " + member)
		return
	}
	j.own = append(j.own, member)
}

func (j *judge) calls(function string) {
	_, callable := callableFunctions[function]
	ours := strings.HasPrefix(function, "dispatch_") || schemaFunctions[function]
	if ours && !callable || slices.Contains(refusedFunctions, function) {
		j.refuse("it calls " + function + ", and no list says why that shows nothing")
	}
}

func (j *judge) reads(name string) {
	if _, found := requestRules[name]; found {
		if shadowNamed(name, true) < 0 {
			j.member(name, name)
		}
		return
	}
	if j.placed && !withoutARule(name) && !slices.Contains(j.own, name) {
		j.refuse("it reads " + name + ", which no rule holds to its reader")
	}
}

func (j *judge) readsOfSchema(name string, next pgmigrate.Token) {
	_, known := store.RowSecurityClasses[name]
	_, ruled := requestRules[name]
	switch {
	case withoutARule(name) && readWithoutARule[name] != emptyAtACut, !known && !j.placed:
	case ruled && j.isDot(next):
		j.rename(name)
	case ruled && j.placed:
		j.member(presentPrefix+name, name)
		if j.isAnAlias(next) {
			j.rename(presentPrefix + name)
		} else {
			j.rename(presentPrefix + name + " " + name)
		}
	default:
		j.refuse("it reads public." + name + ", which no rule holds to its reader")
	}
}

func (j *judge) rename(name string) {
	j.renamed = append(j.renamed, renaming{start: j.start, end: j.current.End, name: name})
}

func (j *judge) isAnAlias(t pgmigrate.Token) bool {
	_, identifier := t.Name(j.sql)
	return identifier && !t.IsWord(j.sql, "cross", "except", "fetch", "for", "full", "group", "having", "inner", "intersect", "join", "left",
		"limit", "natural", "offset", "on", "order", "right", "tablesample", "union", "using", "where", "window")
}

func (j *judge) rewritten(from int) string {
	var text strings.Builder
	for _, renamed := range j.renamed {
		text.WriteString(j.sql[from:renamed.start])
		text.WriteString(renamed.name)
		from = renamed.end
	}
	text.WriteString(j.sql[from:])
	return text.String()
}

func withoutARule(name string) bool {
	_, listed := readWithoutARule[name]
	class, known := store.RowSecurityClasses[name]
	return listed || known && class.Class == store.RowSecurityNone
}

func (j *judge) member(name, table string) {
	if !slices.Contains(j.named, name) {
		j.named = append(j.named, name)
		j.members = append(j.members, name+" as not materialized (select * from public."+table+" "+table+" where "+requestRules[table]+")")
	}
}

func (j *judge) refuse(reason string) {
	if j.refusal == "" {
		j.refusal = reason
	}
}
