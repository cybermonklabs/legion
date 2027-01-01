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

// RepositoryIdentitiesSQLForNobody is each stored owner/name, in lower case, with the id of the repository that
// GitHub last gave it to. A name can be used again after a rename, so two names are one repository only
// where their ids are equal.
const RepositoryIdentitiesSQLForNobody = `select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc`
