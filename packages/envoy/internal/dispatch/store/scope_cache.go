package store

import (
	"strconv"
	"strings"
)

const ScopeCacheChannel = "dispatch_scope_cache"

const ScopeCacheReadLimit = 256

var ScopeCacheTriggers = func() []StorageTrigger {
	triggers := make([]StorageTrigger, 0, 48)
	for _, table := range []string{"scope_cache_pending", "scope_cache_state", "scope_cache_sources", "scope_cache_reach", "scope_cache_sessions", "scope_cache_retired"} {
		triggers = append(triggers, StorageTrigger{Table: table, Name: table + "_guard"}, StorageTrigger{Table: table, Name: table + "_guard_truncate"})
	}
	for _, table := range []string{"access_group_members", "artifacts", "asks", "comments", "issues", "messages", "people", "project_access", "projects", "route_roster_session_projects", "session_owners", "session_projects", "session_projects_filled", "session_reached_projects"} {
		triggers = append(triggers, StorageTrigger{Table: table, Name: "scope_cache_" + table}, StorageTrigger{Table: table, Name: "scope_cache_" + table + "_truncate"})
		if table == "artifacts" || table == "asks" || table == "comments" || table == "issues" || table == "messages" || table == "people" || table == "projects" {
			triggers = append(triggers, StorageTrigger{Table: table, Name: "scope_cache_" + table + "_update"})
		}
	}
	return triggers
}()

var scopeCacheFunctions = []string{
	"scope_cache_uuid(text)", "scope_cache_note(jsonb)", "scope_cache_guard()", "scope_cache_source_written()", "scope_cache_access_written()",
	"scope_cache_truncated()", "scope_cache_dependencies(text,text)", "scope_cache_children(text,text,text,text,integer)",
	"scope_cache_process(bigint,bigint,integer)", "scope_cache_mark(text[])",
	"session_clause_visible(text,jsonb,boolean)", "session_content_visible(text,jsonb)",
	"comment_list_mark(text,uuid,uuid)", "question_owner_bump(text,uuid)", "question_document_bump(uuid)",
}

var scopeCacheIndexes = []string{
	"scope_cache_pending_pkey", "scope_cache_pending_node", "scope_cache_pending_fill", "scope_cache_state_pkey",
	"scope_cache_sources_pkey", "scope_cache_reach_pkey", "scope_cache_reach_dependency", "scope_cache_reach_owner", "scope_cache_reach_generation", "scope_cache_reach_work",
	"scope_cache_reach_publication", "scope_cache_sessions_publication", "scope_cache_retired_pkey",
	"scope_cache_sessions_pkey", "scope_cache_sessions_owner", "scope_cache_sessions_generation", "scope_cache_members_person_group",
}

const ScopeCacheManifest = "fd927c4595c3ad2f993843aabde7bf24"

var ScopeCacheManifestSQL = func() string {
	var triggers []string
	for _, trigger := range ScopeCacheTriggers {
		triggers = append(triggers, `(`+QuoteLiterals([]string{trigger.Table, trigger.Name})+`)`)
	}
	named := `(t.tgrelid,t.tgname) in (select to_regclass(kept.rel)::oid,kept.name::name from (values ` + strings.Join(triggers, ",") + `) kept(rel,name))`
	return `select coalesce(md5(string_agg(definition,E'\n' order by definition)),'') from (
		select pg_get_triggerdef(t.oid) as definition from pg_trigger t where ` + named + `
		union all
		select pg_get_functiondef(p.oid) from pg_proc p
		where p.oid in (select t.tgfoid from pg_trigger t where ` + named + `)
			or p.oid in (select to_regprocedure(kept.signature) from unnest(array[` + QuoteLiterals(scopeCacheFunctions) + `]) kept(signature))
		union all
		select pg_get_indexdef(to_regclass(kept.name)) from unnest(array[` + QuoteLiterals(scopeCacheIndexes) + `]) kept(name)
	) manifest`
}()

var ScopeCacheStorageSQL = StorageIdentity{
	Tables: []string{"scope_cache_pending", "scope_cache_state", "scope_cache_sources", "scope_cache_reach", "scope_cache_sessions", "scope_cache_retired",
		"comments", "asks", "messages", "artifacts", "issues", "graph_nodes", "session_projects", "session_reached_projects", "session_owners",
		"session_projects_filled", "people", "projects", "project_access", "access_group_members", "route_roster", "route_roster_session_projects"},
	Triggers:  ScopeCacheTriggers,
	Functions: scopeCacheFunctions,
	Parts:     []string{scopeCacheIndexesSQL()},
}.SQL()

func scopeCacheIndexesSQL() string {
	names := scopeCacheIndexes
	return `select case when count(*) = ` + strconv.Itoa(len(names)) + ` and bool_and(i.indisvalid and i.indisready and i.indislive)
		then md5(string_agg(concat_ws(' ', c.oid, c.xmin, i.xmin), ',' order by c.oid)) end
		from unnest(array[` + QuoteLiterals(names) + `]) kept(name)
		join pg_class c on c.oid=to_regclass(kept.name) join pg_index i on i.indexrelid=c.oid`
}

// ScopeCacheReadCTE shares catalog and pending checks across every source in one statement.
var ScopeCacheReadCTE = `scope_pending as materialized (
	select p.kind,p.key,p.owner_kind,p.owner_key from public.scope_cache_pending p order by p.id limit ` + strconv.Itoa(ScopeCacheReadLimit+1) + `
), scope_trust as materialized (
	select s.generation, s.complete and s.storage <> '' and s.storage = ` + ScopeCacheStorageSQL + `
		and (select count(*) from scope_pending) <= ` + strconv.Itoa(ScopeCacheReadLimit) + `
		and not exists(select from scope_pending p where p.kind='everything')
		and '` + ScopeCacheManifest + `' <> '' and s.definition = '` + ScopeCacheManifest + `' as ready
	from public.scope_cache_state s where s.id=true
)`

var ScopeCacheReadySQL = `coalesce((select ready from scope_trust),false)`

// ScopeCacheSourceDirtySQL includes topology facts, even before their new access edges exist.
func ScopeCacheSourceDirtySQL(kind, key string) string {
	return `(exists(select from scope_pending scope_fact where scope_fact.kind=` + kind + ` and scope_fact.key=(` + key + `)::text)
		or exists(select from public.scope_cache_reach scope_edge join public.scope_cache_sources scope_published
			on (scope_published.source_kind,scope_published.source_key,scope_published.publication)=(scope_edge.source_kind,scope_edge.source_key,scope_edge.publication)
			where scope_edge.source_kind=` + kind + ` and scope_edge.source_key=(` + key + `)::text
			and scope_edge.generation=(select generation from scope_trust)
			and exists(select from scope_pending scope_fact where scope_fact.kind=scope_edge.dependency_kind and scope_fact.key=scope_edge.dependency_key)))`
}

func ScopeCacheOwnerAffectedSQL(kind, key string) string {
	return `select p.key from scope_pending p where p.kind='comment' and p.owner_kind=` + kind + ` and p.owner_key=(` + key + `)::text
		union select r.source_key from scope_pending p join public.scope_cache_reach r
			on r.dependency_kind=p.kind and r.dependency_key=p.key
			join public.scope_cache_sources s on (s.source_kind,s.source_key,s.publication)=(r.source_kind,r.source_key,r.publication)
			where r.owner_kind=` + kind + ` and r.owner_key=(` + key + `)::text and r.source_kind='comment'
			and r.generation=(select generation from scope_trust)`
}

var ScopeCacheIdentitySQL = `(select concat_ws(':',storage,generation) from public.scope_cache_state where id=true)`

func ScopeCacheWith(statement string) string {
	return "with " + ScopeCacheReadCTE + " " + strings.TrimSpace(statement)
}
