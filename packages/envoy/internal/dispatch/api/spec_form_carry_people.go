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

func deferredCarryViewer(ctx context.Context, tx pgx.Tx, document model.AskApprovalDocument) (context.Context, error) {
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
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
		return withHeldViewer(ctx, *model.ServerViewer), nil
=======
		return asServer(ctx), nil
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
	}
	var limited, sees []string
	if err := tx.QueryRow(ctx, carryContributorsSQL, logins).Scan(&limited, &sees); err != nil {
		return ctx, fmt.Errorf("read the carried version's limited authors and their projects: %w", err)
	}
	if len(limited) == 0 {
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
		return withHeldViewer(ctx, *model.ServerViewer), nil
=======
		return asServer(ctx), nil
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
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
)
select array(select email from limited), array(
	select p.key from public.projects p
	where exists (select from limited)
	and not exists (select from limited person where not coalesce(` +
	accessrule.PersonSeesProjectSQLIn("public.", "person.email", "'restricted'", "p") + `, false))
	order by p.key collate "C"
)`
