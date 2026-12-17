package mergebot

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// ForeignDequeue is the bot's removal of one queue entry its journal did not write, as the journal
// keeps it: the pull request and head, the issue the window read names for it, and GitHub's
// answer. ConfirmedAt is zero until GitHub confirmed the removal or the entry was read gone.
type ForeignDequeue struct {
	ID          int64
	Repo        string
	Number      int
	Head        string
	IssueKey    string
	ConfirmedAt time.Time
}

// ForeignTeller tells a pull request's Dispatch issue that the bot removed its queue entry, and
// why, once for each removal.
type ForeignTeller interface {
	TellForeignDequeue(ctx context.Context, d ForeignDequeue) (told bool, err error)
}

// foreignRounds bounds how often one queue read removes foreign entries and reads the queue again,
// since an entry can be entered between a removal and the read after it.
const foreignRounds = 3

// errForeignEntriesRemain is a queue still holding an entry the journal did not write after
// foreignRounds removals: the caller enters nothing and reads again at the next step.
var errForeignEntriesRemain = errors.New("the merge queue still holds an entry the merge bot's journal did not write")

// queueSurfaces is the bot's queue journal, reads and writes, which land and drain mode use.
func (b *Bot) queueSurfaces() (QueueStore, QueueReads, QueueWrites, error) {
	store, ok := b.Stagings.(QueueStore)
	if !ok || b.QueueLease == nil {
		return nil, nil, nil, errors.New("merge bot queue store or window lease is unavailable")
	}
	reads, ok := b.StagingGitHub.(QueueReads)
	if !ok {
		return nil, nil, nil, errors.New("merge bot queue reads are unavailable")
	}
	writes, ok := b.Writes.(QueueWrites)
	if !ok {
		return nil, nil, nil, errors.New("merge bot queue writes are unavailable")
	}
	return store, reads, writes, nil
}

// sweepQueue reads repo's merge queue under the window's lease and removes each entry the bot's
// journal did not write, whether or not a landing is in flight, then tells each removed entry's
// issue. Land and drain call it at each staging step.
func (b *Bot) sweepQueue(ctx context.Context, repo string) {
	store, reads, writes, err := b.queueSurfaces()
	if err != nil {
		b.log().Warn("dispatch: merge bot: read the merge queue", "repo", repo, "error", err)
		return
	}
	if _, err := b.QueueLease(ctx, func(ctx context.Context) error {
		queue, err := reads.QueueSnapshot(ctx, repo)
		if err != nil {
			return err
		}
		_, err = b.removeForeignEntries(ctx, store, reads, writes, repo, queue)
		return err
	}); err != nil {
		b.log().Warn("dispatch: merge bot: remove queue entries its journal did not write", "repo", repo, "error", err)
	}
	b.tellForeignDequeues(ctx, store, repo)
}

// removeForeignEntries removes from queue, repo's queue as just read, each entry the journal did
// not write (R7: the bot is the queue's one writer, and with one App per deployment GitHub's
// timeline cannot show who entered an entry), and answers the queue as read again after the
// removals. It journals each removal before it sends it, settles an intent whose entry is already
// gone, and leaves a removal GitHub refused journalled and logged. A queue that still holds such an
// entry after foreignRounds reads is errForeignEntriesRemain.
func (b *Bot) removeForeignEntries(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, repo string, queue []QueueEntry) ([]QueueEntry, error) {
	for range foreignRounds {
		if err := settleForeignDequeues(ctx, store, repo, queue); err != nil {
			return nil, err
		}
		journalled, err := store.JournalledQueueEntries(ctx, repo, queue)
		if err != nil {
			return nil, err
		}
		removed, foreign := false, false
		for _, entry := range queue {
			if head, ours := journalled[entry.Number]; ours && head == entry.Head {
				continue
			}
			foreign = true
			gone, err := b.dequeueForeign(ctx, store, reads, writes, repo, entry)
			if err != nil {
				return nil, err
			}
			removed = removed || gone
		}
		if !foreign {
			return queue, nil
		}
		if !removed {
			return nil, errForeignEntriesRemain
		}
		if queue, err = reads.QueueSnapshot(ctx, repo); err != nil {
			return nil, err
		}
	}
	return nil, errForeignEntriesRemain
}

// settleForeignDequeues confirms each unsettled removal whose entry queue no longer holds at its
// head: GitHub removed it, or its answer was lost after the removal applied.
func settleForeignDequeues(ctx context.Context, store QueueStore, repo string, queue []QueueEntry) error {
	unsettled, err := store.UnsettledForeignDequeues(ctx, repo)
	if err != nil {
		return err
	}
	for _, d := range unsettled {
		if slices.ContainsFunc(queue, func(e QueueEntry) bool { return e.Number == d.Number && e.Head == d.Head }) {
			continue
		}
		if err := store.ConfirmForeignDequeue(ctx, d.ID, `{"observed":"gone"}`); err != nil {
			return err
		}
	}
	return nil
}

// dequeueForeign removes entry, which the journal did not write, from repo's queue, and answers
// whether GitHub confirmed the removal.
func (b *Bot) dequeueForeign(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, repo string, entry QueueEntry) (bool, error) {
	issue := b.issueKeyOf(repo, entry.Number)
	id, err := store.IntendForeignDequeue(ctx, repo, entry.Number, entry.Head, issue)
	if err != nil {
		return false, err
	}
	node, head, _, closed, merged, err := reads.QueuePull(ctx, repo, entry.Number)
	if err != nil {
		return false, err
	}
	if head != entry.Head || closed || merged {
		// GitHub takes such an entry out itself; the intent settles once a read shows it gone.
		return false, nil
	}
	position, err := writes.Dequeue(githubrate.WithCaller(ctx, GitHubCaller), repo, node, entry.Head, "foreign-"+strconv.FormatInt(id, 10))
	if err != nil {
		var refusal *QueueRefusal
		if !errors.As(err, &refusal) {
			return false, err
		}
		b.log().Warn("dispatch: merge bot: GitHub refused the removal of a queue entry its journal did not write",
			"repo", repo, "number", entry.Number, "head", entry.Head, "reason", refusal.Error())
		return false, store.RefuseForeignDequeue(ctx, id, refusal.Error())
	}
	if err := store.ConfirmForeignDequeue(ctx, id, queueReceipt(position)); err != nil {
		return false, err
	}
	b.log().Warn("dispatch: merge bot: removed a queue entry its journal did not write",
		"repo", repo, "number", entry.Number, "head", entry.Head, "issue", issue)
	return true, nil
}

// issueKeyOf is the Dispatch issue the latest window read names for pull request number of repo,
// empty where it names none.
func (b *Bot) issueKeyOf(repo string, number int) string {
	seen, found := b.latest[repo]
	if !found {
		return ""
	}
	if i := slices.IndexFunc(seen.snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == number }); i >= 0 {
		return seen.snapshot.PullRequests[i].Rank.IssueKey
	}
	return ""
}

// tellForeignDequeues tells the issue of each confirmed removal not yet told.
func (b *Bot) tellForeignDequeues(ctx context.Context, store QueueStore, repo string) {
	teller, ok := b.Teller.(ForeignTeller)
	if !ok {
		return
	}
	untold, err := store.UntoldForeignDequeues(ctx, repo, 20)
	if err != nil {
		b.log().Warn("dispatch: merge bot: read untold queue removals", "repo", repo, "error", err)
		return
	}
	for _, d := range untold {
		if _, err := teller.TellForeignDequeue(ctx, d); err != nil {
			b.log().Warn("dispatch: merge bot: tell a queue removal", "repo", repo, "number", d.Number, "error", err)
			return
		}
	}
}
