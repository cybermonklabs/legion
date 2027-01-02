package records

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Handovers finds the handovers of the log that no record names. Session records that came back from a backup lack
// the name of each session that was replaced since, and the comparison of the lists gives the names back only once
// every slice has come far enough in the log. So a slice that starts before that looks for the handovers in the log.
// One value serves all slices of a process, which share one pass over the log, and the limit of their own passes.
type Handovers struct {
	reads chan struct{}
	turn  chan struct{}
	of    string
	leads map[string][]string
}

// NewHandovers reads nothing.
func NewHandovers() *Handovers {
	return &Handovers{reads: make(chan struct{}, processReads), turn: make(chan struct{}, 1)}
}

// leading gives, for each session, the names whose handover leads to it and that its record can lack. A comparison whose
// record cannot be read counts as one that is not done. One that is done gives a name back by the newest list of that
// session alone, so a session that came back leads nowhere, although mail from before its return still goes by its
// handover. So the log counts too until every slice has passed the end up to which the lists were compared.
func (h *Handovers) leading(ctx context.Context, r *Reader) (map[string][]string, error) {
	store, err := r.cfg.Records()
	if err != nil {
		return nil, err
	}
	at, duty, err := store.ReadDuty(ctx, stores.DutyLists)
	var done *stores.Compared
	if err == nil {
		done, err = stores.DecodeCompared(duty.DoneFor)
	}
	if err != nil && !unreadable(at, err) {
		return nil, fmt.Errorf("records: the comparison of the lists: %w", err)
	}
	isDone := done != nil && done.RecordsID == at.StoreID
	log, unnamed := r.Ancestry(ctx)
	if unnamed != nil {
		return nil, unnamed
	}
	of := log.Now.String() + " " + at.StoreID
	switch {
	case err != nil:
		of += " unreadable"
	case isDone:
		of += fmt.Sprintf(" %d %s", done.LogLast, strings.Join(duty.Open, " "))
	}
	select {
	case h.turn <- struct{}{}:
		defer func() { <-h.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if h.of == of {
		return h.leads, nil
	}
	began := time.Now()
	floor, err := r.lowestRead(ctx, log.Now)
	if err != nil {
		return nil, err
	}
	sessions := duty.Open
	if !isDone || floor < done.LogLast {
		index, err := r.cfg.LogLists()
		if err != nil {
			return nil, err
		}
		if sessions, err = index.ListedSessions(ctx); err != nil {
			return nil, err
		}
	}
	leads, err := r.handovers(ctx, sessions, floor)
	if err == nil {
		h.of, h.leads = of, leads
		slog.InfoContext(ctx, "fanout: the handovers that the log holds are read for every slice of this process", "sessions", len(sessions), "down_to", floor, "took_ms", time.Since(began).Milliseconds())
	}
	return leads, err
}

func (r *Reader) handovers(ctx context.Context, sessions []string, floor uint64) (map[string][]string, error) {
	var mu sync.Mutex
	leads := map[string][]string{}
	gets, at := errgroup.WithContext(ctx)
	gets.SetLimit(sessionReads)
	for _, session := range sessions {
		gets.Go(func() error {
			to, err := r.ledTo(at, session, floor)
			mu.Lock()
			defer mu.Unlock()
			for _, name := range to {
				leads[name] = append(leads[name], session)
			}
			return err
		})
	}
	return leads, gets.Wait()
}

// ledTo gives the sessions to which the handovers of session lead: that of its newest entry, and those above floor,
// since mail above it still goes by them. An entry that is not readable ends the search.
func (r *Reader) ledTo(ctx context.Context, session string, floor uint64) (to []string, err error) {
	newest, err := r.cfg.Log.Newest(ctx, native.SessionListPrefix+session)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, nil
	}
	list, err := decoded(newest, err)
	entry, stands := stored{StoredList: list}, err == nil
	for stands {
		if name := entry.Entry.Successor; name != "" && !slices.Contains(to, name) {
			to = append(to, name)
		}
		if entry.Entry.Seq <= floor {
			break
		}
		entry, stands, err = r.before(ctx, entry)
	}
	if errors.Is(err, oldlog.ErrListUnreadable) {
		slog.WarnContext(ctx, "fanout: a list entry cannot be read, so the mail that a handover before it leads on can reach nobody", "session", session, "error", err)
		err = nil
	}
	return to, err
}

// lowestRead is the number of the log down to which a list still counts for mail that a slice has yet to route: the
// lowest place at which one starts, or the number below the lowest mark of a session that is behind. It is 0 where a
// slice has no place, and where a place or a mark cannot be read or is not one of the log's present identity: a slice
// that has yet to start after a recovery can go back further than its place says, and all slices share the answer. A
// mark that is written later lies above the places of now.
func (r *Reader) lowestRead(ctx context.Context, log look.Identity) (uint64, error) {
	var mu sync.Mutex
	lowest := uint64(math.MaxUint64)
	take := func(logID string, seq uint64) {
		if logID != log.String() {
			seq = 0
		}
		mu.Lock()
		defer mu.Unlock()
		lowest = min(lowest, seq)
	}
	gets, at := errgroup.WithContext(ctx)
	gets.SetLimit(sessionReads)
	for slice := range native.FanoutSlices {
		place, revision, err := r.cfg.State.ReadPlace(ctx, slice)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), damaged(revision, err):
			take("", 0)
		case err != nil:
			return 0, errors.Join(err, gets.Wait())
		default:
			take(place.LogID, look.StartOf(place).Seq)
		}
		marked, err := r.cfg.State.Behind(ctx, slice)
		if err != nil {
			return 0, errors.Join(err, gets.Wait())
		}
		for _, session := range marked {
			gets.Go(func() error {
				mark, revision, err := r.cfg.State.ReadBehind(at, slice, session)
				switch {
				case errors.Is(err, nats.ErrKeyNotFound):
				case damaged(revision, err):
					take("", 0)
				case err != nil:
					return err
				default:
					take(mark.LogID, max(mark.LogSeq, 1)-1)
				}
				return nil
			})
		}
	}
	err := gets.Wait()
	return lowest, err
}
