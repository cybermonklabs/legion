package store

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RepositoryIDRead is the production App client's fresh identity read. The
// callback avoids a store -> githubapp -> store import cycle.
type RepositoryIDRead func(context.Context, string, string) (int64, error)

func prepareRepoRenameIdentity(ctx context.Context, pool *Pool, r *repoRename, readID RepositoryIDRead) {
	var admitted bool
	if err := pool.QueryRow(ctx, `select exists(select 1 from project_repository_admissions where repository=$1)`, r.From).Scan(&admitted); err != nil {
		r.identityErr = err
		return
	}
	if !admitted {
		return
	}
	if readID == nil {
		r.identityErr = fmt.Errorf("no GitHub repository identity reader")
		return
	}
	owner, name, _ := strings.Cut(r.To, "/")
	r.verifiedID, r.identityErr = readID(ctx, owner, name)
}

// This is called before either membership source line writes, under the rename
// lock and before its row locks. Project locks are sorted, as for every writer.
func admitRepoRename(ctx context.Context, tx pgx.Tx, r repoRename) error {
	rows, err := tx.Query(ctx, `select distinct project_key collate "C" from project_repository_admissions where repository=$1 order by project_key collate "C"`, r.From)
	if err != nil {
		return err
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, project := range projects {
		if err := LockOwner(ctx, tx, ProjectOwner(project)); err != nil {
			return err
		}
		var present, matches bool
		if err := tx.QueryRow(ctx, `select
			exists(select 1 from project_repository_admissions where project_key=$1 and repository=$2),
			exists(select 1 from project_repository_admissions where project_key=$1 and repository=$2 and repository_id=$3)`, project, r.From, r.verifiedID).Scan(&present, &matches); err != nil {
			return err
		}
		if !present {
			continue
		}
		if r.identityErr != nil || r.verifiedID <= 0 || !matches {
			reason := "new name does not have a recorded id"
			if r.identityErr != nil {
				reason = "GitHub identity read did not verify the new name"
			}
			slog.Warn("dispatch: left a closed project's renamed repository unchanged", "project", project, "from", r.From, "to", r.To, "reason", reason)
			continue
		}
		if _, err := tx.Exec(ctx, `insert into project_repository_admissions(project_key,repository,repository_id,admitted_via)
			select $1,$2,$3,'rename' where exists(select 1 from project_repository_admissions where project_key=$1 and repository=$4 and repository_id=$3)
			on conflict do nothing`, project, r.To, r.verifiedID, r.From); err != nil {
			return err
		}
	}
	return nil
}

func repoRenameAdmissionClause(r repoRename, project string) string {
	id := fmt.Sprint(r.verifiedID)
	return ` and (not exists(select 1 from projects closed where closed.key=` + project + ` and (closed.closing_since is not null or closed.visibility='private'))
		or exists(select 1 from project_repository_admissions admitted
			join project_repository_admissions original using(project_key,repository_id)
			where admitted.project_key=` + project + ` and admitted.repository=` + r.to() + `
			and original.repository=` + r.from() + ` and admitted.repository_id=` + id + `))`
}
