// Package legionseed writes synthetic Legion histories, including repeated values and late rows.
package legionseed

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const Insert = `
	with written as (
		insert into legion_observations (project, issue_key, field, value, observed_at)
`

const Project = `
		returning project, issue_key, field, value, observed_at
	), ordered as (
		select w.*, lag(w.value, 1, c.value) over (
			partition by w.project, w.issue_key, w.field order by w.observed_at
		) as previous
		from written w left join legion_current c using (project, issue_key, field)
	)
	insert into legion_current as kept (project, issue_key, field, value, observed_at, changed_at)
	select distinct on (project, issue_key, field) project, issue_key, field, value, observed_at,
		max(observed_at) filter (where value is distinct from previous)
			over (partition by project, issue_key, field)
	from ordered
	order by project, issue_key, field, observed_at desc
	on conflict (project, issue_key, field) do update
	set value = excluded.value, observed_at = excluded.observed_at,
		changed_at = coalesce(excluded.changed_at, kept.changed_at)
	where excluded.observed_at > kept.observed_at`

const One = Insert + `values ($1, $2, $3, $4::jsonb, $5)` + Project

const Many = Insert + `
		select $1, issue, field, value::jsonb, at
		from unnest($2::text[], $3::text[], $4::text[], $5::timestamptz[])
			as seeded(issue, field, value, at)` + Project

type Observation struct {
	Issue, Field, Value string
	At                  time.Time
}

func Write(ctx context.Context, tx pgx.Tx, project string, rows []Observation) error {
	issues := make([]string, len(rows))
	fields := make([]string, len(rows))
	values := make([]string, len(rows))
	times := make([]time.Time, len(rows))
	for i, row := range rows {
		issues[i], fields[i], values[i], times[i] = row.Issue, row.Field, row.Value, row.At
	}
	_, err := tx.Exec(ctx, Many, project, issues, fields, values, times)
	return err
}
