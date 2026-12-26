package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

const retainedCommentMarkKeys = `select s.project_key as key_project_key, s.owner as key_owner, s.parties as key_parties,
    s.target_project_keys as key_target_project_keys, s.target_owner_required as key_target_owner_required,
    s.target_parties as key_target_parties, s.reader_person as key_reader_person
  from public.comment_list_mark_sources s where s.comment_id = t.comment_id
    and (s.issue_key = t.issue_key or s.artifact_id = t.artifact_id)`

const retainedCommentWatermarkKeys = `select project_key as key_project_key, owner as key_owner, parties as key_parties from (
    select 0 as priority, i.project_key, null::text as owner, null::text[] as parties
      from public.issues i where i.key = t.issue_key
    union all
    select 0, a.subject_project, a.owner, a.parties from public.artifacts a where a.id = t.artifact_id
    union all
    select 1, s.project_key, s.owner, s.parties from public.comment_list_mark_scopes s
      where (s.issue_key = t.issue_key or s.artifact_id = t.artifact_id)
        and not exists (select from public.issues i where i.key = t.issue_key)
        and not exists (select from public.artifacts a where a.id = t.artifact_id)
  ) scopes order by priority limit 1`

// RowSecurityRetainedCommentKeys derives mark and watermark keys from authoritative retained source facts.
func RowSecurityRetainedCommentKeys(name string) (string, bool) {
	switch name {
	case "comment_list_marks":
		return retainedCommentMarkKeys, true
	case "comment_watermarks":
		return retainedCommentWatermarkKeys, true
	default:
		return "", false
	}
}

// RowSecurityRetainedCommentComplete adds independent source readiness to diagnostic completeness, not a CHECK constraint.
func RowSecurityRetainedCommentComplete(name string) (string, bool) {
	keys, ok := RowSecurityRetainedCommentKeys(name)
	if !ok {
		return "", false
	}
	shape := `num_nonnulls(project_key, owner) = 1
		and (project_key is null or (project_key <> '' and parties is null))
		and (owner is null or (owner <> '' and parties is not null))`
	ready := `num_nonnulls(expected.key_project_key, expected.key_owner) = 1
		and (expected.key_project_key is null or (expected.key_project_key <> '' and expected.key_parties is null))
		and (expected.key_owner is null or (expected.key_owner <> '' and expected.key_parties is not null))`
	identity := "issue_key, artifact_id"
	if name == "comment_list_marks" {
		identity += ", comment_id"
		shape += ` and target_project_keys is not null and array_position(target_project_keys, null) is null
			and not ('' = any(target_project_keys)) and target_owner_required is not null and target_parties is not null`
		ready += ` and expected.key_target_project_keys is not null and array_position(expected.key_target_project_keys, null) is null
			and not ('' = any(expected.key_target_project_keys))
			and expected.key_target_owner_required is not null and expected.key_target_parties is not null`
	}
	return "(" + shape + ") and exists (select from (select " + identity + ") t cross join lateral (" + keys + ") expected where " + ready + ")", true
}

// RowSecurityRetainedCommentStampSQL returns the family stamper installed after the retained source relations exist.
func RowSecurityRetainedCommentStampSQL(name string) (string, bool, error) {
	if _, ok := RowSecurityRetainedCommentKeys(name); !ok {
		return "", false, nil
	}
	migration, err := migrationFiles.ReadFile("migrations/20261226000501_retained_comment_marks.up.sql")
	if err != nil {
		return "", true, err
	}
	sql := string(migration)
	signature := "public." + name + "_row_security_stamp()"
	start := strings.Index(sql, "create or replace function "+signature)
	endMarker := "revoke all on function " + signature + " from public;\n"
	if start < 0 {
		return "", true, fmt.Errorf("retained comment migration lacks %s", signature)
	}
	end := strings.Index(sql[start:], endMarker)
	if end < 0 {
		return "", true, fmt.Errorf("retained comment migration lacks the privilege boundary for %s", signature)
	}
	return sql[start:start+end+len(endMarker)] + "create or replace trigger zz_row_security_stamp before insert or update on public." + name + "\n  for each row execute function " + signature + ";\n", true, nil
}

func fillRetainedCommentSources(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
	rows, err := tx.Query(ctx, `select c.id::text from public.comments c
		where c.ctid >= $1::tid and c.ctid < $2::tid
			and not exists (select from public.comment_list_mark_sources s
				where s.comment_id = c.id and (s.issue_key = c.issue_key or s.artifact_id = c.artifact_id))`, first, past)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if err := lockCopiedItemOwners(ctx, tx, "comments", ids); err != nil {
		return 0, err
	}
	var changed int64
	err = tx.QueryRow(ctx, `with captured as (
		update public.comments c set project_key = c.project_key
		where c.id = any($1::uuid[])
			and not exists (select from public.comment_list_mark_sources s
				where s.comment_id = c.id and (s.issue_key = c.issue_key or s.artifact_id = c.artifact_id))
		returning 1
	) select count(*) from captured`, ids).Scan(&changed)
	return changed, err
}

// RowSecurityRetainedCommentStorage lists the retained-source dependencies of a kept comment list.
func RowSecurityRetainedCommentStorage() StorageIdentity {
	return StorageIdentity{
		Tables: []string{"comment_list_mark_sources", "comment_list_mark_scopes"},
		Triggers: []StorageTrigger{
			{Table: "comments", Name: "comment_list_mark_source_before"},
			{Table: "comments", Name: "zzz_comment_list_mark_source_after"},
			{Table: "issues", Name: "comment_list_mark_scope_before"},
			{Table: "artifacts", Name: "comment_list_mark_scope_before"},
		},
		Functions: []string{
			"comment_list_mark_source_save(comments)",
			"comment_list_mark_source_capture()",
			"comment_list_mark_scope_capture()",
			"comment_list_marks_row_security_stamp()",
			"comment_watermarks_row_security_stamp()",
		},
	}
}
