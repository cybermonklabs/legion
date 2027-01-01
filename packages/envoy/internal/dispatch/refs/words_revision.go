package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func itemRevisionSQL(tables itemTables, item string) string {
	return `coalesce((select s.revision from ` + tables.state + ` s where s.` + tables.item + ` = ` + item + `), 0)`
}

// WordsRevisionSQL is the SQL expression of the revision of the words of the comment or the ask
// whose uuid the expression item gives, as text: the count of its indexed revisions (IndexItem),
// which each write of its words raises in its own transaction, and 0 where no index has counted
// it. It is null for a message, which counts none.
func WordsRevisionSQL(kind ItemKind, item string) string {
	tables, err := kind.tables()
	if err != nil || !tables.revisions() {
		return `null::text`
	}
	return itemRevisionSQL(tables, item) + `::text`
}

// WordsRevision is the revision of the words of the comment or the ask itemID (WordsRevisionSQL).
func WordsRevision(ctx context.Context, q store.Queryer, kind ItemKind, itemID string) (string, error) {
	var revision string
	if err := q.QueryRow(ctx, `select `+WordsRevisionSQL(kind, "$1::uuid"), itemID).Scan(&revision); err != nil {
		return "", fmt.Errorf("read the revision of the words of %s %s: %w", kind, itemID, err)
	}
	return revision, nil
}

// QueueWordsRevision queues the read of WordsRevision into revision, which holds what the writes
// queued before it leave once the batch has run.
func QueueWordsRevision(b *store.WriteBatch, kind ItemKind, itemID string, revision *string) {
	b.Queue(fmt.Sprintf("read the revision of the words of %s %s", kind, itemID),
		`select `+WordsRevisionSQL(kind, "$1::uuid"), itemID).QueryRow(func(row pgx.Row) error { return row.Scan(revision) })
}

// WordsChanged is the refusal of an edit made over words that the comment or the ask no longer
// holds: its dispatch:// address, "" for one that has none, and the revision of its words now.
type WordsChanged struct {
	Node    string
	Current string
}

func (changed *WordsChanged) Error() string {
	return fmt.Sprintf("the words changed since the words_revision this edit names, and nothing was written: "+
		"they are at %s now; read them again and edit what they say", changed.Current)
}

// RefuseChangedWords answers a *WordsChanged where read, the revision of the words an edit was made
// over, is not the revision the comment or the ask itemID holds. The caller holds the lock of the
// item's owner, which every write of its words takes, so the answer stands until the caller's own
// write.
func RefuseChangedWords(ctx context.Context, q store.Queryer, kind ItemKind, itemID, read string) error {
	current, err := WordsRevision(ctx, q, kind, itemID)
	if err != nil || current == read {
		return err
	}
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	var issueKey *string
	var project, slug string
	if err := q.QueryRow(ctx, `
		select i.issue_key, coalesce(d.project_key, ''), coalesce(d.slug, '')
		from `+tables.items+` i left join artifacts d on d.id = i.artifact_id
		where i.id = $1::uuid
	`, itemID).Scan(&issueKey, &project, &slug); err != nil {
		return fmt.Errorf("read the address of %s %s: %w", kind, itemID, err)
	}
	return &WordsChanged{Node: itemRef(string(kind), issueKey, project, slug, itemID), Current: current}
}
