package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (l *Ledger) versionedDocuments() []string {
	if l == nil {
		return nil
	}
	return slices.AppendSeq(slices.Collect(maps.Keys(l.latest)), maps.Keys(l.reviews))
}

func (l *Ledger) NextVersion(ctx context.Context, artifactID string) (int, time.Time, error) {
	if l.writes == nil {
		return 0, time.Time{}, errUnjoined
	}
	number, numbered := l.numbers[artifactID]
	if !numbered {
		latest, now, err := latestStoredVersion(ctx, l.writes.Tx(), artifactID)
		if err != nil {
			return 0, time.Time{}, err
		}
		number = latest
		l.SeedNow(now)
	}
	number++
	if l.numbers == nil {
		l.numbers = make(map[string]int)
	}
	l.numbers[artifactID] = number
	now, err := l.Now(ctx)
	return number, now, err
}

func (l *Ledger) PendingVersionMarkdown(artifactID string, number int) (string, bool) {
	if l.writes.Sealed() {
		return "", false
	}
	pending, queued := l.latest[artifactID]
	if !queued || pending.Number != number {
		return "", false
	}
	return pending.markdown, true
}

func QueuedVersionMarkdown(ctx context.Context, tx pgx.Tx, artifactID string, number int) (string, bool) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return "", false
	}
	return ledger.PendingVersionMarkdown(artifactID, number)
}

// QueuedVersionAuthors returns the authors of a version that the carry gate can judge
// before the transaction's write phase inserts it. The caller must not modify the slice.
func QueuedVersionAuthors(ctx context.Context, tx pgx.Tx, artifactID string, number int) ([]model.Actor, bool) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if pending, ok := ledger.latest[artifactID]; ok && pending.Number == number {
			return pending.Authors, true
		}
	}
	return nil, false
}

func (l *Ledger) queuedVersion(artifactID string, pending latestVersionRow) {
	if l.latest == nil {
		l.latest = make(map[string]latestVersionRow)
	}
	l.latest[artifactID] = pending
}

func (l *Ledger) queuedAuthors(artifactID string, authors []pendingAuthor) {
	if l.owedAuthors == nil {
		l.owedAuthors = make(map[string]map[string]model.Actor, 1)
	}
	owed := l.owedAuthors[artifactID]
	if owed == nil {
		owed = make(map[string]model.Actor, len(authors))
		l.owedAuthors[artifactID] = owed
	}
	for _, author := range authors {
		mergeAuthor(owed, author.actor)
	}
}

func (l *Ledger) QueueVersion(ctx context.Context, artifactID string, stored Stored, authors []model.Actor, summary *string) (model.Version, error) {
	if err := l.writes.Refusal(); err != nil {
		return model.Version{}, err
	}
	prepared, held := l.wholeTexts[artifactID]
	if !held || prepared.markdown != stored.Markdown {
		return model.Version{}, fmt.Errorf("queue document %s version: no prepared metadata for the written text", artifactID)
	}
	return queueVersionInsert(withLedger(ctx, l), l.writes.Tx(), artifactID, stored.Markdown, authors, summary != nil, summary, nil, prepared.stamp, prepared.schemaVersion, prepared.taskRuns, prepared.layout)
}

type ledgerVersion struct {
	artifactID string
	version    model.Version
	capture    authorCapture
}

func (l *Ledger) recordVersion(artifactID string, version model.Version, capture authorCapture) {
	l.versions = append(l.versions, ledgerVersion{artifactID: artifactID, version: version, capture: capture})
	if write := l.liveWriteFor(artifactID); write != nil {
		for _, author := range version.Authors {
			delete(write.credits, actorKey(author))
			delete(write.creditedBy, actorKey(author))
		}
	}
}

func (l *Ledger) WroteVersion(artifactID string, version model.Version) {
	write := l.liveWriteFor(artifactID)
	if write == nil || len(write.updates) == 0 {
		return
	}
	l.recordVersion(artifactID, version, uploadCapture(write))
}
