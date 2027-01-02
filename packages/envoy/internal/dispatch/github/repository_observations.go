package github

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	RepositoryObservationDelivery = "github_delivery"
	RepositoryObservationREST     = "repository_authority_rest"
)

type RepositoryObservation struct {
	Source, SourceKey                                 string
	RepositoryID                                      int64
	Repository, PreviousRepository, QueriedRepository string
	Action, Visibility                                string
	ObservedAt                                        time.Time
}

// RecordRepositoryObservation keeps delivery evidence immutable and only extends the read
// times of an identical REST fact; neither source writes grants or current-name state.
func RecordRepositoryObservation(ctx context.Context, tx pgx.Tx, observation RepositoryObservation) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into github_repository_observations as o
		(source,source_key,repository_id,repository,previous_repository,queried_repository,action,visibility,observed_at,last_observed_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$9)
		on conflict (source,source_key) do update
		set observed_at = least(o.observed_at,excluded.observed_at),
		    last_observed_at = greatest(o.last_observed_at,excluded.last_observed_at)
		where o.source = 'repository_authority_rest'
			and o.repository_id = excluded.repository_id
			and o.queried_repository = excluded.queried_repository
			and o.visibility = excluded.visibility`,
		observation.Source, observation.SourceKey, observation.RepositoryID, observation.Repository,
		observation.PreviousRepository, observation.QueriedRepository, observation.Action, observation.Visibility, observation.ObservedAt)
	if err != nil {
		return false, fmt.Errorf("record repository identity observation: %w", err)
	}
	return tag.RowsAffected() != 0, nil
}

// RepositoryNamesSQLForNobody makes the function pull_request_repository_names, which gives each name that GitHub gave the
// repository of an asked owner/name, in lower case. A name can be used again after a rename, so it goes with the repository
// that GitHub last gave it to, and a row that is stored under a name other than the asked one can be of a repository that
// had the name before: it may hide, and never show. present says that the name is the asked one or the repository's last one.
// Where GitHub answered under a name that no stored rename holds, it says so of the asked one alone: a rename is missing then,
// and only GitHub knows the last name.
const RepositoryNamesSQLForNobody = `create or replace function public.pull_request_repository_names(p_repos text[])
returns table (asked text, name text, present boolean)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with asked as materialized (
	select a.repo, case when a.repo <> '' then ` + lastRepositoryOfNameBegin + `a.repo` + lastRepositoryOfNameEnd + ` end as repository_id
	from (select distinct repo from unnest(p_repos) given(repo)) a
)
select a.repo, a.repo, true from asked a
union all
select a.repo, other.name, coalesce(other.name = (select lower(last.repository) from (select last.repository from (
		select repository from public.github_repository_observations
		where source = 'github_delivery' and repository_id = a.repository_id
		order by observed_at desc, source_key desc limit 1
	) last
	where not exists (
		select from public.github_repository_observations answered
		where answered.source = 'repository_authority_rest' and answered.repository_id = a.repository_id and not exists (
			select from public.github_repository_observations known
			where known.source = 'github_delivery' and known.repository_id = a.repository_id
				and lower(answered.queried_repository) in (lower(known.repository), lower(known.previous_repository))))) last), false)
from asked a cross join lateral (
	select distinct lower(stored.name) as name from public.github_repository_observations o
	cross join lateral (values (o.repository), (o.previous_repository), (o.queried_repository)) stored(name)
	where o.repository_id = a.repository_id and stored.name <> ''
) other
where other.name <> a.repo and a.repository_id = ` + lastRepositoryOfNameBegin + `other.name` + lastRepositoryOfNameEnd + `
$$;
`

const (
	lastRepositoryOfNameBegin = `(select o.repository_id from public.github_repository_observations o
		where array[lower(o.repository), lower(o.previous_repository), lower(o.queried_repository)] @> array[`
	lastRepositoryOfNameEnd = `]
		order by o.last_observed_at desc, o.repository_id desc limit 1)`
)
