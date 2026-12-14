package asof_test

import "strings"

// The frozen oracle of TestAVersionBeforeTheHistoryAnswersAtItsCut: each picked entity's payload
// shadow as the tree held it at eb5d2a84, before it read its history, kept beside the shadow that
// reads it, as pmdoc's frozen_test.go keeps base code. Each entity's file
// history_oracle_<entity>_test.go holds its shadow as oldShadow<Entity> and the helpers that shadow
// alone calls; this file holds the helpers of asof/shadows.go that the twelve payload shadows
// share, so that no two entities' files declare one. Each is copied verbatim, its name included:
// asof_test cannot call asof's own, and a frozen copy must not follow a later change of them.

func sqlList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

func jsonArray(expr string) string {
	return "(case jsonb_typeof(" + expr + ") when 'array' then " + expr + " else '[]'::jsonb end)"
}

func textArray(expr string) string {
	return "array(select jsonb_array_elements_text(" + jsonArray(expr) + "))"
}

func jsonValue(expr string) string {
	return "nullif(" + expr + ", 'null'::jsonb)"
}

func ownedBy(event, row string) string {
	return "(" + event + ".issue_key = " + row + ".issue_key or " + event + ".artifact_id = " + row + ".artifact_id)"
}

const postHistoryMigration = "20261110224508"

const postHistoryBegan = `(select m.applied_at from public.schema_migrations m where m.version = ` + postHistoryMigration + `)`

func historyEventsCount(post, states, rewrites, cut string) string {
	return `(select count(*) from (` + postEvents(post+".id", states) + `) r
		where r.type in ` + rewrites + ` and r.created_at >= ` + postHistoryBegan + ` and r.created_at <= ` + cut + `)`
}

func ownEvents(key, id, types string, dated bool) string {
	proof := ""
	if dated {
		proof = " and e.created_at > '-infinity'"
	}
	return `select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'` + key + `' = ` + id + `::text and e.type in ` + types + proof + `
			offset 0`
}

func postEvents(id, types string) string { return ownEvents("id", id, types, false) }

func rewriteAfterCut(post, states, rewrites, cut string) string {
	return `select r.id, r.created_at from (` + postEvents(post+".id", states) + `) r
		where r.type in ` + rewrites + ` and r.created_at > ` + cut + `
		order by r.id limit 1`
}

func postBodyAtCut(post, column, newest, later, states, rewrites, cut string) string {
	return `case
			when ` + post + `.deleted_at is not null then ''
			when ` + later + `.id is null then ` + post + `.body
			when ` + later + `.created_at >= ` + postHistoryBegan + ` then coalesce((
				select h.body from public.post_body_history h
				where h.` + column + ` = ` + post + `.id
				order by h.edited_at, h.id
				offset ` + historyEventsCount(post, states, rewrites, cut) + ` limit 1), '')
			when coalesce((` + newest + `.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(` + newest + `.payload->>'body', '')
		end`
}
