package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type ZZTaskCount struct {
	Key                  string
	Version, Done, Total int
	Bytes                int
	Unread               error
	StoredVersion        *int
	StoredDone           *int
	StoredTotal          *int
	Drift                bool
}

var zzTaskCounts = `
	select i.key, ` + latestPrimaryVersion + `,
	       coalesce((
	         select ` + versions.TextOf("v") + ` from artifacts a join artifact_versions v on v.artifact_id = a.id
	         where a.issue_key = i.key and a.is_primary and ` + versions.IsDocument("v") + `
	         order by v.number desc limit 1
	       ), ''),
	       i.tasks_version, i.tasks_done, i.tasks_total, ` + TaskProgressDrift + `
	from issues i
	order by i.key`

func ZZTaskCounts(ctx context.Context, tx pgx.Tx, each func(ZZTaskCount) error) error {
	rows, err := tx.Query(ctx, zzTaskCounts)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var one ZZTaskCount
		var markdown string
		if err := rows.Scan(&one.Key, &one.Version, &markdown, &one.StoredVersion, &one.StoredDone, &one.StoredTotal, &one.Drift); err != nil {
			return err
		}
		one.Bytes = len(markdown)
		if markdown != "" {
			progress, err := pmdoc.CountTasksMarkdown(markdown)
			if err != nil {
				one.Unread = err
			} else {
				one.Done, one.Total = progress.Done, progress.Total
			}
		}
		if err := each(one); err != nil {
			return err
		}
	}
	return rows.Err()
}
