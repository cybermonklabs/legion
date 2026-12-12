package refs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// readWindowOwner reads what the context of one owner's windows is built from at every text
// version (itemblocks.PassageContext). kind is the owner's window kind: DocumentWindowKind, where
// id is the document's artifact id, or an item kind's (ItemKind.WindowKind), where id is the
// comment's, the message's or the ask's own.
//
// For a document it reads the document's name, and its owner issue's key and title where it has
// one. For a comment, a message or an ask it reads the key and the title of the issue it is
// written on, and for a comment or an ask on a project document that document's name and its
// project's key; for an ask it reads the question too. found is false when the owner is gone.
//
// It is one read that takes no lock and writes nothing, so it gives the transaction no id: a
// window writer sends it in its read step, before the one statement that writes the windows, and
// the transaction still takes its id at that statement and holds it only to the commit
// (windowWrite.write; docs' TestXidWindowBlockIndexWindowArm).
func readWindowOwner(ctx context.Context, q store.Queryer, kind, id string) (itemblocks.WindowOwner, bool, error) {
	var owner itemblocks.WindowOwner
	var query string
	switch kind {
	case DocumentWindowKind:
		owner.Kind, query = itemblocks.DocumentOwner, `
			select coalesce(a.issue_key, ''), coalesce(i.title, ''), a.name, '', ''
			from artifacts a
			left join issues i on i.key = a.issue_key
			where a.id = $1::uuid`
	case ItemComment.WindowKind():
		owner.Kind, query = itemblocks.CommentOwner, `
			select coalesce(c.issue_key, ''), coalesce(i.title, ''), coalesce(d.name, ''), coalesce(d.project_key, ''), ''
			from comments c
			left join issues i on i.key = c.issue_key
			left join artifacts d on d.id = c.artifact_id
			where c.id = $1::uuid`
	case ItemMessage.WindowKind():
		owner.Kind, query = itemblocks.MessageOwner, `
			select coalesce(m.issue_key, ''), coalesce(i.title, ''), '', '', ''
			from messages m
			left join issues i on i.key = m.issue_key
			where m.id = $1::uuid`
	case ItemAsk.WindowKind():
		owner.Kind, query = itemblocks.AskOwner, `
			select coalesce(a.issue_key, ''), coalesce(i.title, ''), coalesce(d.name, ''), coalesce(d.project_key, ''), a.question
			from asks a
			left join issues i on i.key = a.issue_key
			left join artifacts d on d.id = a.artifact_id
			where a.id = $1::uuid`
	default:
		return itemblocks.WindowOwner{}, false, fmt.Errorf("read the owner of the %s windows of %s: not a window kind", kind, id)
	}
	switch err := q.QueryRow(ctx, query, id).Scan(&owner.IssueKey, &owner.IssueTitle, &owner.DocumentName, &owner.ProjectKey, &owner.Question); {
	case errors.Is(err, pgx.ErrNoRows):
		return itemblocks.WindowOwner{}, false, nil
	case err != nil:
		return itemblocks.WindowOwner{}, false, fmt.Errorf("read the owner of the %s windows of %s: %w", kind, id, err)
	}
	return owner, true, nil
}
