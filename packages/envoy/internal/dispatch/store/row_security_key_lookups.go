//go:build testhooks

package store

import (
	"fmt"
	"strings"
)

type keyLookup struct {
	table, function, parameters, arguments string
	keys                                   []RowSecurityColumn
	condition                              string
}

var keyLookups = []keyLookup{
	{"messages", "dispatch_direct_message_keys", "login text", "text", []RowSecurityColumn{{"id", "uuid"}}, `t.issue_key is null
     and t.in_reply_to is null
     and t.target like 'session:%'
     and t.author->>'kind' = 'user'
     and lower(t.author->>'id') = login`},
	{"asks", "dispatch_session_ask_keys", "session_ids text[]", "text[]", []RowSecurityColumn{{"id", "uuid"}}, `t.author->>'kind' = 'session'
     and t.author->>'id' = any(session_ids)
     and ` + ownerNamesAgentSQL("t.author", "(t.author->>'id')")},
	{"asks", "dispatch_ask_block_keys", "document_ids uuid[], block_ids text[]", "uuid[], text[]", []RowSecurityColumn{{"id", "uuid"}}, `t.block_id is not null
     and t.block_artifact_id = any(document_ids)
     and public.block_id_key(t.block_id) = any(array(select public.block_id_key(named.id) from unnest(block_ids) named(id)))
     and t.block_id = any(block_ids)`},
	{"asks", "dispatch_ask_anchor_keys", "document_ids uuid[]", "uuid[]", []RowSecurityColumn{{"id", "uuid"}},
		`coalesce(t.block_artifact_id, (t.anchor->>'artifact_id')::uuid) = any(document_ids)`},
	{"comments", "dispatch_comment_anchor_keys", "document_ids uuid[]", "uuid[]", []RowSecurityColumn{{"id", "uuid"}},
		`(t.anchor->>'artifact_id')::uuid = any(document_ids)`},
	{"embeddings", "dispatch_embedding_window_keys", "window_kind text, owner_keys text[]", "text, text[]", []RowSecurityColumn{{"id", "text"}}, `t.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
     and t.kind = window_kind
     and split_part(t.id, '#', 1) = any(owner_keys)`},
	{"issue_external_links", "dispatch_external_link_keys", "spellings text[]", "text[]", []RowSecurityColumn{{"url", "text"}},
		`lower(t.url) = any(spellings)`},
	{"components", "dispatch_component_child_keys", "parents text[]", "text[]", []RowSecurityColumn{{"project_key", "text"}, {"id", "text"}}, `t.parent is not null
     and t.project_key || '/' || t.parent = any(parents)`},
	{"component_depends", "dispatch_component_dependent_keys", "targets text[]", "text[]", []RowSecurityColumn{{"project_key", "text"}, {"from_id", "text"}, {"to_id", "text"}},
		`t.project_key || '/' || t.to_id = any(targets)`},
	{"issue_component_members", "dispatch_component_member_keys", "components text[]", "text[]", []RowSecurityColumn{{"issue_key", "text"}, {"component_id", "text"}},
		`t.project_key || '/' || t.component_id = any(components)`},
}

// A search by meaning calls this function once for each item that it shows, and PostgreSQL 18 plans the statement in a
// function anew for each call unless the function keeps one plan.
const keyLookupOfEachItem = "dispatch_embedding_window_keys"

const keyLookupHeader = `-- Each function here serves one index over an expression whose functions are not leakproof, so a policy keeps a
-- request's condition on that expression out of the index. It searches the index as the owner and gives only the keys
-- of the rows that the caller's policy admits. The owner's own work, which no policy holds, gets every key, as it does
-- from the table.
`

// RowSecurityKeyLookupSQL renders the owner-run functions that find a request's rows by an indexed expression over
// functions that are not leakproof. A function that serves a partial index writes out that index's predicate, which the
// planner cannot prove from a parameter.
func RowSecurityKeyLookupSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	sql.WriteString(keyLookupHeader)
	postsAlone := classes["comments"].FactsKeptWhen != ""
	for _, lookup := range keyLookups {
		postsToo := lookup.function == "dispatch_direct_message_keys" && classes.holdDirectPosts()
		if postsToo && postsAlone {
			lookup.table, lookup.condition = "comments", directRootOfPerson
		}
		predicate, err := RowSecurityPredicate(classes, lookup.table, "t", requestRowViewer.forFewRows())
		if err != nil {
			return "", err
		}
		columns, returned := make([]string, len(lookup.keys)), make([]string, len(lookup.keys))
		for i, key := range lookup.keys {
			columns[i], returned[i] = "t."+key.Name, key.Name+" "+key.Type
		}
		search := func(table, condition, predicate string) string {
			return fmt.Sprintf(`  select %s
    from public.%s t
   where %s
     and (not (select public.dispatch_request_role()) or (%s))`, strings.Join(columns, ", "), table, condition, predicate)
		}
		body := search(lookup.table, lookup.condition, predicate)
		if postsToo && !postsAlone {
			posts, err := RowSecurityPredicate(classes, "comments", "t", requestRowViewer.forFewRows())
			if err != nil {
				return "", err
			}
			body += "\n  union\n" + search("comments", directRootOfPerson, posts)
		}
		settings := ""
		if lookup.function == keyLookupOfEachItem {
			settings = "\nset plan_cache_mode = force_generic_plan"
		}
		sql.WriteString(requestReadSQL(lookup.function, lookup.parameters, lookup.arguments,
			"table ("+strings.Join(returned, ", ")+")", settings, body))
	}
	return sql.String(), nil
}

// RowSecurityKeyLookupDownSQL drops what RowSecurityKeyLookupSQL creates.
func RowSecurityKeyLookupDownSQL() string {
	var sql strings.Builder
	for _, lookup := range keyLookups {
		fmt.Fprintf(&sql, "drop function public.%s(%s);\n", lookup.function, lookup.arguments)
	}
	return sql.String()
}
