// Package carriesversionfixture seeds old approval requests and reads their migration outcomes.
package carriesversionfixture

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	Version    = 20261210180602
	LimitBytes = 1 << 30

	At1 = "2026-12-01T00:00:00.123456Z"
	At2 = "2026-12-01T00:00:01.123456Z"
	At3 = "2026-12-01T00:00:03.123456Z"
)

type database interface {
	versions.Copier
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// SeedReviews writes the issue CVR-1, its spec with three versions, and Alice's reviews. The
// review of version 2 carries version 1. Two reviews of version 3 share the same identity.
func SeedReviews(ctx context.Context, db database) (string, error) {
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CVR', 'Approval copies', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('CVR-1', 'CVR', 1, 'Approval copies', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := db.Exec(ctx, statement); err != nil {
			return "", fmt.Errorf("seed the issue before the migration: %w", err)
		}
	}
	var artifactID string
	if err := db.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CVR-1', 'CVR', 'spec-md', 'spec.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		return "", fmt.Errorf("seed the document before the migration: %w", err)
	}
	// This fixture predates the version-form migration, so the accessor writes whole text.
	form := versions.BaseForm
	rows := make([][]any, 3)
	at := time.Now()
	for i := range rows {
		row, err := form.CopyRow(uuid.NewString(), artifactID, i+1, "The approved text.", "[]", false, at, 0)
		if err != nil {
			return "", fmt.Errorf("build version %d: %w", i+1, err)
		}
		rows[i] = row
	}
	if err := form.CopyVersions(ctx, db, rows); err != nil {
		return "", fmt.Errorf("seed the document versions: %w", err)
	}
	if _, err := db.Exec(ctx, `
		insert into artifact_reviews (artifact_id, version, state, kind, actor, created_at, carries_version)
		values ($1, 1, 'approved', 'person', '{"kind":"user","id":"alice"}', $2::timestamptz, null),
		       ($1, 2, 'approved', 'person', '{"kind":"user","id":"alice"}', $3::timestamptz, 1),
		       ($1, 3, 'approved', 'person', '{"kind":"user","id":"alice"}', $4::timestamptz, null),
		       ($1, 3, 'approved', 'person', '{"kind":"user","id":"alice"}', $4::timestamptz, null)
	`, artifactID, At1, At2, At3); err != nil {
		return "", fmt.Errorf("seed the carried, uncarried and twice-given reviews: %w", err)
	}
	return artifactID, nil
}

// InsertRequest stores an approval request that names a review but has no carries_version field.
func InsertRequest(ctx context.Context, db database, artifactID, question string, version int, at string) (string, error) {
	var id string
	if err := db.QueryRow(ctx, `
		insert into asks (issue_key, author, question, kind, approval)
		values ('CVR-1', '{"kind":"session","id":"session-cvr"}', $2, 'approval',
		    jsonb_build_object('artifact_id', $1::text, 'name', 'spec.md', 'version', 2, 'requested_version', 2,
		        'approved', jsonb_build_object('version', $3::integer, 'at', $4::text,
		            'by', jsonb_build_object('kind', 'user', 'id', 'alice'))))
		returning id::text
	`, artifactID, question, version, at).Scan(&id); err != nil {
		return "", fmt.Errorf("seed the %s approval request before the migration: %w", question, err)
	}
	return id, nil
}

// StoredVersion returns the stored carries_version as JSON text, or "absent" if there is no key.
func StoredVersion(ctx context.Context, db database, id string) (string, error) {
	var stored string
	if err := db.QueryRow(ctx, `
		select coalesce((approval -> 'approved' -> 'carries_version')::text, 'absent')
		from asks where id = $1
	`, id).Scan(&stored); err != nil {
		return "", fmt.Errorf("read the carries_version of request %s: %w", id, err)
	}
	return stored, nil
}

// StoredApprovals returns the stored approval JSON for every approval request, keyed by ask ID.
func StoredApprovals(ctx context.Context, db database) (map[string]string, error) {
	rows, err := db.Query(ctx, `select id::text, approval::text from asks where kind = 'approval'`)
	if err != nil {
		return nil, fmt.Errorf("read the stored approvals: %w", err)
	}
	defer rows.Close()
	approvals := make(map[string]string)
	for rows.Next() {
		var id, approval string
		if err := rows.Scan(&id, &approval); err != nil {
			return nil, fmt.Errorf("read a stored approval: %w", err)
		}
		approvals[id] = approval
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stored approvals: %w", err)
	}
	return approvals, nil
}

// RollbackFailures reports any triggers, functions, version record or approval changes left by
// a refused migration. A query error is separate from the observed changes.
func RollbackFailures(ctx context.Context, db database, before map[string]string) ([]error, error) {
	var triggers, functions, versions int
	if err := db.QueryRow(ctx, `
		select (select count(*) from pg_trigger where tgname = 'asks_normalize_approved_carries_version'),
		       (select count(*) from pg_proc
		        where proname in ('asks_normalize_approved_carries_version', 'asks_approved_review_identity_readable')),
		       (select count(*) from schema_migrations where version = $1)
	`, Version).Scan(&triggers, &functions, &versions); err != nil {
		return nil, fmt.Errorf("read what the refused migration left: %w", err)
	}
	var failures []error
	if triggers != 0 || functions != 0 || versions != 0 {
		failures = append(failures, fmt.Errorf("the refused migration left %d triggers, %d functions and %d recorded versions of its own, want none", triggers, functions, versions))
	}
	after, err := StoredApprovals(ctx, db)
	if err != nil {
		return failures, err
	}
	if !maps.Equal(after, before) {
		for id, approval := range before {
			if after[id] != approval {
				failures = append(failures, fmt.Errorf("the refused migration rewrote request %s's approval from %s to %s", id, approval, after[id]))
			}
		}
		if len(after) != len(before) {
			failures = append(failures, fmt.Errorf("the refused migration left %d approval requests, want the %d it found", len(after), len(before)))
		}
	}
	return failures, nil
}
