package workflowstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ImportedPullName is the pull request that one imported record names. Record is the caller's own key.
type ImportedPullName struct {
	Record string
	Pull   report.ResultPullRequest
}

// ReadImportedPullIdentities returns, by record, GitHub's ids of each named pull request that
// Dispatch can prove, and no entry for another one. issue is an issue that project imported. The
// repository is the one whose id the project had recorded under the name by the import, whatever
// name it has now. Dispatch's observations there hold one pull request with the number, attributed
// to issue, and each id that the name states is the same.
func ReadImportedPullIdentities(ctx context.Context, q store.Queryer, issue, project string, names []ImportedPullName) (map[string]ReportPullIdentity, error) {
	identities := make(map[string]ReportPullIdentity)
	for _, name := range names {
		var repositoryID int64
		err := q.QueryRow(ctx, `
			select p.repository_id from workflow_task_imports i
			join project_repository_ids p on p.project = $2 and p.repo = lower($3) and p.recorded_at <= i.imported_at
			where i.issue_key = $1 and p.repository_id is not null`, issue, project, name.Pull.Repository).Scan(&repositoryID)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		id, _, err := ReadReportPullIdentityInRepository(ctx, q, issue, name.Pull.Repository, name.Pull.Number, repositoryID, true)
		if errors.Is(err, ErrReportPullObservationsDisagree) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if id.Known() && id.Attributed && name.Pull.MatchesIdentity(id.RepositoryID, id.PullID) {
			identities[name.Record] = id
		}
	}
	return identities, nil
}
