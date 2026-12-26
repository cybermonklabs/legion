package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type windowQueue struct {
	branch, base  string
	nameWithOwner string
	private       bool
	started       time.Time
}

const windowQueueEntryUnnamed = "GitHub answered an entry of the merge queue with no pull request"

func (r *WindowReconcile) readQueue(ctx context.Context, repo windowRepo, cost *windowPassCost) (windowQueue, error) {
	return r.readWindowQueue(ctx, repo, cost, true)
}

func (r *WindowReconcile) readQueueForCoverage(ctx context.Context, repo windowRepo, cost *windowPassCost) (windowQueue, error) {
	return r.readWindowQueue(ctx, repo, cost, false)
}

func (r *WindowReconcile) readWindowQueue(ctx context.Context, repo windowRepo, cost *windowPassCost, record bool) (read windowQueue, err error) {
	defer func() {
		if err == nil || !record {
			return
		}
		delay := WindowReconcileInterval
		if limit, limited := githubapp.AsRateLimit(err); limited {
			delay = max(delay, limit.Wait)
		}
		cause := fmt.Sprintf("the read of the merge queue failed: %v", err)
		writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		marked, writeErr := deliverystore.WindowQueueFailure(writeCtx, r.pool,
			repo.full, windowNames(mergewindow.UnreadQueue), windowNames(), delay.Milliseconds(), windowCauses(cause, mergewindow.UnreadQueue))
		if writeErr == nil {
			for _, number := range marked {
				cost.leftUnread(repo.full, number, cause, mergewindow.UnreadQueue)
			}
		}
		err = errors.Join(err, writeErr)
	}()
	var queued map[int]string
	groups := []string{}
	recorded := []deliverydata.WindowQueueEntry{}
	everyPull, everyHead := true, true
	var answered int64
	if record {
		queued = make(map[int]string)
		if answered, err = deliverystore.WindowQueueSequence(ctx, r.pool); err != nil {
			return read, err
		}
	}
	var cursor *string
	for {
		var data struct {
			Repository *struct {
				NameWithOwner string `json:"nameWithOwner"`
				IsPrivate     bool   `json:"isPrivate"`
				Default       *struct {
					Name   string `json:"name"`
					Target *struct {
						OID string `json:"oid"`
					} `json:"target"`
				} `json:"defaultBranchRef"`
				Queue *struct {
					Entries struct {
						PageInfo windowPage `json:"pageInfo"`
						Nodes    []struct {
							Head *struct {
								OID string `json:"oid"`
							} `json:"headCommit"`
							Position int    `json:"position"`
							State    string `json:"state"`
							Pull     *struct {
								Number int    `json:"number"`
								Head   string `json:"headRefOid"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"entries"`
				} `json:"mergeQueue"`
			} `json:"repository"`
		}
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner isPrivate defaultBranchRef{name target{oid}} mergeQueue{entries(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{headCommit{oid} position state pullRequest{number headRefOid}}}}}rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "cursor": cursor}, &data, cost)
		if err != nil {
			return read, err
		}
		if read.started.IsZero() {
			read.started = started
		}
		if data.Repository == nil || data.Repository.Default == nil || data.Repository.Default.Target == nil {
			return read, errors.New("the default branch could not be read")
		}
		if _, _, splitErr := refs.SplitGitHubRepo(data.Repository.NameWithOwner); splitErr != nil {
			return read, errors.New("the repository's name could not be read")
		}
		read.branch, read.base = data.Repository.Default.Name, data.Repository.Default.Target.OID
		read.nameWithOwner, read.private = data.Repository.NameWithOwner, data.Repository.IsPrivate
		if data.Repository.Queue == nil {
			break
		}
		entries := data.Repository.Queue.Entries
		for _, entry := range entries.Nodes {
			item := deliverydata.WindowQueueEntry{Position: entry.Position, State: entry.State}
			if entry.Pull != nil && entry.Pull.Head != "" {
				item.Number, item.Head = entry.Pull.Number, entry.Pull.Head
				if record {
					queued[item.Number] = item.Head
				}
			} else {
				everyPull = false
				cost.queueEntriesUnread++
			}
			if entry.Head != nil {
				item.Group = entry.Head.OID
				if record {
					groups = append(groups, item.Group)
				}
			} else if (entry.State != mergewindow.QueuedState && entry.State != "UNMERGEABLE") || item.Number == 0 {
				everyHead = false
			}
			if record {
				recorded = append(recorded, item)
			}
		}
		if !entries.PageInfo.HasNextPage {
			break
		}
		if cursor, err = nextWindowCursor(cursor, entries.PageInfo); err != nil {
			return read, err
		}
	}
	if !record {
		if !everyPull || !everyHead || read.branch == "" || read.base == "" {
			return read, errors.New("the readiness sweep did not read the complete merge queue and its base")
		}
		return read, nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return read, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	numbers := make([]int, 0, len(queued))
	for number, head := range queued {
		numbers = append(numbers, number)
		if err := deliverystore.WindowQueueMember(ctx, tx,
			repo.full, number, head, windowNames(), windowNames(mergewindow.UnreadQueue), answered); err != nil {
			return read, err
		}
	}
	if err := deliverystore.WindowQueueNewer(ctx, tx,
		repo.full, windowNames(mergewindow.UnreadQueue), answered); err != nil {
		return read, err
	}
	if everyPull {
		err = deliverystore.WindowQueueAbsent(ctx, tx, repo.full, numbers, windowNames(mergewindow.UnreadQueue), answered)
	} else {
		err = deliverystore.WindowQueueUnnamed(ctx, tx, repo.full, numbers, windowNames(mergewindow.UnreadQueue),
			windowCauses(windowQueueEntryUnnamed, mergewindow.UnreadQueue), mergewindow.UnreadQueue, windowQueueEntryUnnamed, answered)
	}
	if err != nil {
		return read, err
	}
	if everyPull {
		if err := deliverystore.WindowQueueClearRetry(ctx, tx, repo.full); err != nil {
			return read, err
		}
	} else {
		unnamed, err := deliverystore.WindowQueueUnnamedNumbers(ctx, tx, repo.full, numbers, answered)
		if err != nil {
			return read, err
		}
		for _, number := range unnamed {
			cost.leftUnread(repo.full, number, windowQueueEntryUnnamed, mergewindow.UnreadQueue)
		}
	}
	for _, head := range groups {
		if err := deliverystore.WindowQueueGroup(ctx, tx, repo.full, head, read.base); err != nil {
			return read, err
		}
	}
	if everyHead {
		if err := deliverystore.WindowQueueDestroyGroups(ctx, tx,
			repo.full, groups, read.started); err != nil {
			return read, err
		}
	}
	if err := deliverystore.WindowQueuePruneGroups(ctx, tx,
		repo.full, read.started, windowReplayHorizon); err != nil {
		return read, err
	}
	if err := deliverystore.RecordWindowQueue(ctx, tx, repo.full, read.started, recorded); err != nil {
		return read, err
	}
	if err := deliverystore.RecordQueueRead(ctx, tx, repo.full, read.started, recorded); err != nil {
		return read, err
	}
	return read, tx.Commit(ctx)
}
