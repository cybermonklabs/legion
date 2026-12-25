package cireconcile

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

type heldHeads struct {
	mu    sync.Mutex
	stops map[heldKey]stop
}

type heldKey struct {
	repo, number, sha string
}

func heldKeyOf(repo, number, sha string) heldKey {
	return heldKey{repo: strings.ToLower(repo), number: number, sha: sha}
}

func (h unreadHead) heldKey() heldKey {
	return heldKeyOf(h.repo, strconv.Itoa(h.number), h.sha)
}

const heldForget = UnrecordedRetryMax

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
