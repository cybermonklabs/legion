package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// A timer can carry an approval on a different process from the edit. Use the version's
// authors and any source decisions a copy applies, not the standing approval's author.
// With multiple limited contributors, use only projects all of them can see and no one
// contributor's own identity.
func deferredCarryViewer(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (context.Context, error) {
	authors, queued := docs.QueuedVersionAuthors(ctx, tx, document.ArtifactID, document.Version)
	if !queued {
		err := tx.QueryRow(ctx, `select authors from public.artifact_versions where artifact_id = $1 and number = $2`,
			document.ArtifactID, document.Version).Scan(&authors)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return ctx, fmt.Errorf("read the carried version's authors: %w", err)
		}
	}
	var logins []string
	for _, actors := range [][]model.Actor{authors, docs.CopiedCarryActors(ctx)} {
		for _, actor := range actors {
			if login, ok := actorPerson(actor); ok && login != "" {
				logins = append(logins, login)
			}
		}
	}
	if len(logins) == 0 {
		return ctx, nil
	}
	ids := []string{document.ArtifactID}
	if request != nil {
		for _, other := range request.Documents {
			if other.ArtifactID != document.ArtifactID {
				ids = append(ids, other.ArtifactID)
			}
		}
	}
	var limited, sees []string
	if err := tx.QueryRow(ctx, carryContributorsSQL, logins, ids).Scan(&limited, &sees); err != nil {
		return ctx, fmt.Errorf("read the carried version's limited authors and their projects: %w", err)
	}
	if len(limited) == 0 {
		return ctx, nil
	}
	viewer := model.Viewer{Restricted: true, Sees: sees}
	if len(limited) == 1 {
		viewer.Person = limited[0]
	}
	return withHeldViewer(ctx, viewer), nil
}

var carryContributorsSQL = `
with limited as (
	select email from public.people where email = any($1::text[]) and member_kind = 'restricted'
), target_projects as (
	select distinct project_key from public.artifacts where id = any($2::uuid[])
)
select array(select email from limited), array(
	select p.key from target_projects t join public.projects p on p.key = t.project_key
	where exists (select from limited)
	and not exists (select from limited person where not coalesce(` +
	accessrule.PersonSeesProjectSQLIn("public.", "person.email", "'restricted'", "p") + `, false))
	order by p.key collate "C"
)`
