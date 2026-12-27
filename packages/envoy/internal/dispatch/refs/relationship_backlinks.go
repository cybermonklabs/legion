package refs

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var keptSourceReaderTriggers = []store.StorageTrigger{
	{Table: "asks", Name: "dispatch_backlink_ask_source_reader_changed"},
	{Table: "comments", Name: "dispatch_backlink_comment_source_reader_changed"},
}

type keptSourceTriggerSpec struct {
	table  string
	events []string
}

var keptSourceTriggerSpecs = []keptSourceTriggerSpec{
	{table: "asks", events: []string{"update", "delete"}},
	{table: "comments", events: []string{"update", "delete"}},
	{table: "messages", events: []string{"update", "delete"}},
	{table: "ask_blocks", events: []string{"update"}},
	{table: "comment_blocks", events: []string{"update"}},
	{table: "message_blocks", events: []string{"update"}},
	{table: "graph_nodes", events: []string{"insert", "update", "delete"}},
	{table: "refs", events: []string{"update"}},
	{table: "graph_tuples", events: []string{"update"}},
	{table: "block_refs", events: []string{"update"}},
	{table: "ask_block_refs", events: []string{"update"}},
	{table: "comment_block_refs", events: []string{"update"}},
	{table: "message_block_refs", events: []string{"update"}},
}

var keptSourceTables = []string{"asks", "comments", "messages"}

var keptUntrackedSourceTables = []string{"check_results", "components", "handoffs", "issues", "project_privacy_preparations", "projects"}

var keptTrackedSourceKinds = []string{
	"artifact", "ask", "ask_block", "block", "comment", "comment_block",
	"interaction", "message", "message_block",
}

func keptStorageTriggers() []store.StorageTrigger {
	triggers := append(keptCountTriggers(), keptSourceReaderTriggers...)
	for _, spec := range keptSourceTriggerSpecs {
		for _, event := range spec.events {
			triggers = append(triggers, store.StorageTrigger{
				Table: spec.table,
				Name:  "dispatch_kept_source_" + spec.table + "_" + event,
			})
		}
	}
	return triggers
}

func keptSourceCalled() []string {
	return []string{
		"dispatch_graph_node_recorded(text, text)", "dispatch_privacy_active()", "dispatch_viewer_open()",
		"dispatch_viewer_parties()", "dispatch_viewer_person()", "dispatch_viewer_projects()",
		"dispatch_viewer_sees_every_project()",
	}
}

func keptRepresentedParties(kind, id string) string {
	author := graphstore.AuthorKeySQL("represented.made_by")
	return `coalesce((select case when (` + author + `)->>'kind' = 'person'
		then array['person:' || ((` + author + `)->>'id')] end
		from graph_nodes represented where represented.kind = ` + kind + ` and represented.id = ` + id + `
			and represented.visibility = 'author'), '{}'::text[])`
}

func keptSourcePolicy(table, alias, parties string) string {
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, table, alias, store.RowSecurityViewer{
		Projects: `array(select project.key from projects project)`,
		Open:     "true",
		Parties:  parties,
	})
	if err != nil {
		panic(err)
	}
	if store.RowSecurityClasses[table].HasTargets() {
		predicate = `(` + predicate + `) and not coalesce(` + alias + `.copied_owner_required, false)`
	}
	return `coalesce((` + predicate + `), false)`
}

func keptSourceVisibility(kind, id, parties string) string {
	visible := sourceVisibility(kind, id)
	for _, table := range slices.Concat(keptSourceTables, keptUntrackedSourceTables,
		[]string{"artifacts", "ask_blocks", "comment_blocks", "message_blocks"}) {
		for _, alias := range []string{"source_row", "source_parent"} {
			visible = strings.ReplaceAll(visible, rowSecurity(table, alias), keptSourcePolicy(table, alias, parties))
		}
	}
	// The flag is stored for every reader, so it reads neither the role nor the viewer of the transaction that writes it.
	visible = strings.ReplaceAll(visible, " or "+viewerSeesEveryProject, "")
	return strings.ReplaceAll(visible, "current_user <> 'dispatch_app'", "false")
}

var keptSourceRestrictedSQL = func() string {
	type linked struct {
		table, kind, id, join string
	}
	links := []linked{
		{"refs", `case r.from_kind when 'lens_block' then 'block' else r.from_kind end`,
			`case when r.from_kind = 'artifact' then (select a.ref_key from artifacts a where a.id::text = r.from_id) else r.from_id end`, ""},
		{"graph_tuples", "r.from_kind", "r.from_id", ` and r.to_kind <> 'value' and r.from_kind = 'block' collate "C"`},
		{"block_refs", `coalesce(r.node_kind, 'block')`, `coalesce(r.node_address, r.from_node)`, ""},
	}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		links = append(links, linked{tables.refs, "'" + item.BlockKind() + "'", "r.from_node", ""})
	}
	var sources []string
	for _, link := range links {
		sources = append(sources, `select `+link.kind+`, `+link.id+`, reader.parties,
			not (`+keptSourcePolicy(link.table, "r", "reader.parties")+`)
			from targets t join `+link.table+` r on r.to_kind = t.kind and r.to_id = t.id`+link.join+`
				and r.kind not in (`+store.QuoteLiterals(AskBacklinkExclusions)+`)
			cross join lateral (select `+keptRepresentedParties(link.kind, link.id)+` as parties) reader`)
	}
	return `with targets(kind, id) as (
		select 'ask', $1::text union all select 'ask_block', b.node_id from ask_blocks b where b.ask_id::text = $1
	), sources(kind, id, parties, restricted) as (` + strings.Join(sources, ` union all `) + `)
	select exists (select 1 from sources s where s.restricted
		or s.id is null
		or not (s.kind in (` + store.QuoteLiterals(keptTrackedSourceKinds) + `))
		or not (` + keptSourceVisibility("s.kind", "s.id", "s.parties") + `)
		or exists (select 1 from graph_nodes n where n.kind = s.kind and n.id = s.id
			and not (` + keptSourcePolicy("graph_nodes", "n", "s.parties") + `))
		or (not ` + projectionKind("s.kind") + ` and not exists (select 1 from graph_nodes n where n.kind = s.kind and n.id = s.id)))
		or exists (select 1 from ask_blocks target_part where target_part.ask_id::text = $1
			and not (` + keptSourcePolicy("ask_blocks", "target_part", "'{}'::text[]") + `))
		or exists (select 1 from targets t join graph_nodes target_node on target_node.kind = t.kind and target_node.id = t.id
			where target_node.visibility = '` + graphstore.VisibilityAuthor + `'
				or not (` + keptSourcePolicy("graph_nodes", "target_node", "'{}'::text[]") + `))`
}()
