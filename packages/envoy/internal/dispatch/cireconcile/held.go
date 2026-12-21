package cireconcile

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

// heldHeads is the rate limits that stopped a read of a head, which every reader of a head in this
// process waits out: the pass (takeUpHead), the verify loop's verify requests (verify) and its read
// requests (read). A head is kept by its pull request and commit, and its repository's name
// compared without case (heldKeyOf), so a request that spells the repository otherwise than the
// row the pass read, or a reader that met no limit itself, does not read the head again inside a
// hold another reader met: each would restart the head's whole read, its first pages sent on a
// window GitHub has budget on and thrown away when the held window refuses the next. It keeps the
// limit's scope beside its end, so the end is checked once against that scope's row in the shared
// ledger when it comes (heldStop). It is apart from each reader's failures and backoff, which stay
// the reader's own; the pass and the verify loop run apart, so it keeps its own lock. It is this
// process's memory alone: another process that takes a reader over meets the limit at its own
// first read, which the transport's check of the shared ledger before each request holds or
// GitHub refuses.
type heldHeads struct {
	mu    sync.Mutex
	stops map[heldKey]stop
}

// heldKey is one head as heldHeads keeps it: the repository's owner/name lower-cased, the pull
// request's number as text, and the commit.
type heldKey struct {
	repo, number, sha string
}

// heldKeyOf is the heldKey of the head of pull request number of repository repo (owner/name, in
// any case) at sha.
func heldKeyOf(repo, number, sha string) heldKey {
	return heldKey{repo: strings.ToLower(repo), number: number, sha: sha}
}

// heldKey is the key heldHeads keeps the head under.
func (h unreadHead) heldKey() heldKey {
	return heldKeyOf(h.repo, strconv.Itoa(h.number), h.sha)
}

// heldForget is how long past its end heldHeads keeps a stop no reader has asked about since
// (forgetHeld): the head closed, moved to another commit, or was stamped, so no reader reads it.
const heldForget = UnrecordedRetryMax

// noteHeld remembers that the limit at stopped a read of the head key names, where it holds the
// head (holdUntil): a limit on the head's installation or on one of its windows. A limit on the
// App's ends the pass or the verify loop's pass, and the check before every read sees it, so it
// is not kept here. Of two limits of one head, the one that ends later is kept, with its scope.
func (r *Reconciler) noteHeld(key heldKey, at *stop) {
	until := holdUntil(at)
	if until.IsZero() {
		return
	}
	r.held.mu.Lock()
	defer r.held.mu.Unlock()
	if known, kept := r.held.stops[key]; kept && !until.After(known.until) {
		return
	}
	remember(&r.held.stops, key, stop{scope: at.scope, until: until})
}

// heldStop answers the limit that holds the head key names at the Reconciler's clock, nil where
// none does. A limit whose end has come is read once from its scope's row in the shared ledger
// (limited): another process may have met the same limit since with a longer wait, and GitHub's
// answer to it moved the row's end on. Where the row still holds, the head is held to the row's
// end, and no page of its read is sent; where the row has ended, or the ledger cannot be read, the
// head is forgotten here, and its reader reads it, the transport's own check before each request
// standing as ever.
func (r *Reconciler) heldStop(ctx context.Context, key heldKey) *stop {
	now := r.clock()
	r.held.mu.Lock()
	known, kept := r.held.stops[key]
	r.held.mu.Unlock()
	if !kept {
		return nil
	}
	if now.Before(known.until) {
		return &known
	}
	if known.scope != "" {
		if row := r.limited(ctx, known.scope); row != nil && now.Before(row.until) {
			r.noteHeld(key, row)
			return row
		}
	}
	r.held.mu.Lock()
	defer r.held.mu.Unlock()
	if current, still := r.held.stops[key]; still && current == known {
		delete(r.held.stops, key)
	}
	return nil
}

// heldHeadsAt answers the heads a limit holds at now, for the pass to leave out of its read of the
// heads (waitingHeads), and forgets each stop heldForget past its end that no reader has asked
// about.
func (r *Reconciler) heldHeadsAt(now time.Time) []heldKey {
	r.held.mu.Lock()
	defer r.held.mu.Unlock()
	var keys []heldKey
	for key, at := range r.held.stops {
		switch {
		case now.Before(at.until):
			keys = append(keys, key)
		case now.Sub(at.until) > heldForget:
			delete(r.held.stops, key)
		}
	}
	return keys
}
