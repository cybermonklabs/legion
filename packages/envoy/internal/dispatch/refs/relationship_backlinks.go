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

var keptUntrackedSourceTables = []string{"check_results", "components", "handoffs", "issues", "projects"}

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
		"dispatch_graph_node_recorded(text, text)", "dispatch_viewer_open()",
		"dispatch_viewer_parties()", "dispatch_viewer_person()", "dispatch_viewer_projects()",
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
	return strings.ReplaceAll(visible, "current_user <> 'dispatch_app'", "false")
}

// Author and credential deltas are counted apart, so neither holds a link whose source needs one and
// whose target needs the other: an ask or a part reserved for its author is counted live.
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

func keptSourceInvalidationSQL() string {
	var sql strings.Builder
	sql.WriteString(`create or replace function public.dispatch_kept_count_source_changed() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $source$
begin
  if tg_table_name in ('refs', 'graph_tuples', 'block_refs', 'ask_block_refs', 'comment_block_refs', 'message_block_refs') then
    if tg_op <> 'INSERT' and old.to_kind in ('ask', 'ask_block') and old.kind not in ('part_of', 'replies_to', 'in_document') then
      perform public.backlink_mark_links(array[old.to_kind], array[old.to_id]);
    end if;
    if tg_op <> 'DELETE' and new.to_kind in ('ask', 'ask_block') and new.kind not in ('part_of', 'replies_to', 'in_document') then
      perform public.backlink_mark_links(array[new.to_kind], array[new.to_id]);
    end if;
  elsif tg_table_name = 'asks' then
    if tg_op <> 'INSERT' then
      perform public.backlink_mark_pending('graph_node', array['ask:' || old.id::text]);
    end if;
    if tg_op <> 'DELETE' then
      perform public.backlink_mark_pending('graph_node', array['ask:' || new.id::text]);
    end if;
  elsif tg_table_name = 'comments' then
    if tg_op <> 'INSERT' then
      perform public.backlink_mark_pending('graph_node', array['comment:' || old.id::text]);
    end if;
    if tg_op <> 'DELETE' then
      perform public.backlink_mark_pending('graph_node', array['comment:' || new.id::text]);
    end if;
  elsif tg_table_name = 'messages' then
    if tg_op <> 'INSERT' then
      perform public.backlink_mark_pending('graph_node', array['message:' || old.id::text]);
    end if;
    if tg_op <> 'DELETE' then
      perform public.backlink_mark_pending('graph_node', array['message:' || new.id::text]);
    end if;
  elsif tg_table_name in ('ask_blocks', 'comment_blocks', 'message_blocks') then
    perform public.backlink_mark_pending('graph_node', array[
      case tg_table_name when 'ask_blocks' then 'ask_block' when 'comment_blocks' then 'comment_block' else 'message_block' end || ':' || old.node_id,
      case tg_table_name when 'ask_blocks' then 'ask_block' when 'comment_blocks' then 'comment_block' else 'message_block' end || ':' || new.node_id
    ]);
    if tg_table_name = 'ask_blocks' then
      perform public.backlink_mark_links(array['ask_block', 'ask_block'], array[old.node_id, new.node_id]);
    end if;
  elsif tg_table_name = 'graph_nodes' then
    if tg_op <> 'INSERT' then
      perform public.backlink_mark_pending('graph_node', array[old.kind || ':' || old.id]);
      if old.kind in ('ask', 'ask_block') then
        perform public.backlink_mark_links(array[old.kind], array[old.id]);
      end if;
    end if;
    if tg_op <> 'DELETE' then
      perform public.backlink_mark_pending('graph_node', array[new.kind || ':' || new.id]);
      if new.kind in ('ask', 'ask_block') then
        perform public.backlink_mark_links(array[new.kind], array[new.id]);
      end if;
    end if;
  end if;
  return null;
end
$source$;
revoke all on function public.dispatch_kept_count_source_changed() from public, dispatch_app, dispatch_row_limited;
`)
	trackedKinds := store.QuoteLiterals(keptTrackedSourceKinds)
	for _, spec := range keptSourceTriggerSpecs {
		table := store.RowSecurityClasses[spec.table]
		for _, event := range spec.events {
			name := "dispatch_kept_source_" + spec.table + "_" + event
			sql.WriteString("create trigger " + name + " after " + event + " on public." + spec.table + "\n  for each row")
			if when := keptSourceTriggerWhen(spec.table, event, table, trackedKinds); when != "" {
				sql.WriteString(" when (" + when + ")")
			}
			sql.WriteString(" execute function public.dispatch_kept_count_source_changed();\n")
			sql.WriteString("alter table public." + spec.table + " enable always trigger " + name + ";\n")
		}
	}
	return sql.String()
}

func keptSourceTriggerWhen(name, event string, table store.RowSecurityTable, trackedKinds string) string {
	if name == "graph_nodes" {
		return keptNodeTriggerWhen(event, trackedKinds)
	}
	if event != "update" {
		return ""
	}
	var changes []string
	if table.Reader {
		changes = append(changes, "old.reader_person is distinct from new.reader_person")
	}
	if table.HasTargets() {
		changes = append(changes, "old.copied_owner_required is distinct from new.copied_owner_required")
	}
	if name == "refs" || name == "graph_tuples" || name == "block_refs" ||
		name == "ask_block_refs" || name == "comment_block_refs" || name == "message_block_refs" {
		return "(old.to_kind in ('ask', 'ask_block') or new.to_kind in ('ask', 'ask_block')) and (" + strings.Join(changes, " or ") + ")"
	}
	return strings.Join(changes, " or ")
}

// The fill of a node's empty protection columns changes no count, so only a protected row marks one.
func keptNodeTriggerWhen(event, trackedKinds string) string {
	protected := func(row string) string {
		return "(" + row + ".kind in (" + trackedKinds + ") and (" + row + ".reader_person is not null" +
			" or coalesce(" + row + ".copied_owner_required, false)" +
			" or coalesce(cardinality(" + row + ".target_project_keys), 0) > 0" +
			" or (" + row + ".kind in ('ask', 'ask_block') and " + row + ".visibility = '" + graphstore.VisibilityAuthor + "')))"
	}
	switch event {
	case "insert":
		return protected("new")
	case "delete":
		return protected("old")
	}
	return "(old.kind in (" + trackedKinds + ") or new.kind in (" + trackedKinds + ")) and (" +
		"old.reader_person is distinct from new.reader_person" +
		" or coalesce(old.copied_owner_required, false) is distinct from coalesce(new.copied_owner_required, false)" +
		" or coalesce(old.target_project_keys, '{}') is distinct from coalesce(new.target_project_keys, '{}')" +
		" or ((old.kind is distinct from new.kind or old.id is distinct from new.id) and (" +
		protected("old") + " or " + protected("new") + "))" +
		" or ((old.kind in ('ask', 'ask_block') or new.kind in ('ask', 'ask_block'))" +
		" and (old.visibility = '" + graphstore.VisibilityAuthor + "' or new.visibility = '" + graphstore.VisibilityAuthor + "')" +
		" and (old.visibility is distinct from new.visibility or old.made_by is distinct from new.made_by)))"
}
