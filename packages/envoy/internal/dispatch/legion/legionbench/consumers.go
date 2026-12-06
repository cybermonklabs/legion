package legionbench

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The wait both benches make for a server's consumers before they measure (AwaitConsumers). Which
// consumers a server runs, what each owes and how often a bench polls are the bench's own.

// LagPolls is how many polls old the heads a consumer's cursor is held to are: each cursor must
// stand at or past where its feed stood LagPolls polls before. The rows the Legion facts consumer
// writes log changes after its own cursor, so its change cursor reaches a head only on its next
// pass, which the drain of those changes wakes as soon as the pass that wrote them ends; and a feed
// the server's own passes keep writing is never still, so a cursor is held to a head it has had
// whole passes to reach.
const LagPolls = 3

// Heads is where each feed a server's consumers read stands: its newest event, Legion observation
// and delivery change.
type Heads struct {
	Events, Observations, Changes int64
}

// ReadHeads reads the feeds' heads. A poll reads them before any cursor, so a cursor at or past a
// head it read stands at or past every row committed before that read.
func ReadHeads(ctx context.Context, pool *store.Pool) (Heads, error) {
	var heads Heads
	if err := pool.QueryRow(ctx, `
		select coalesce((select max(id) from events), 0), coalesce((select max(id) from legion_observations), 0),
		       coalesce((select max(seq) from delivery_changes), 0)
	`).Scan(&heads.Events, &heads.Observations, &heads.Changes); err != nil {
		return Heads{}, fmt.Errorf("read the feeds' heads: %w", err)
	}
	return heads, nil
}

// ConsumerWait is one bench's policy for AwaitConsumers. Every is how long the wait sleeps after
// each poll that does not end it, and Timeout how long after the wait began a poll may end without
// failing it. With OwedOnly a poll past Timeout fails the wait only where it still owes something,
// so a good poll past it waits for the next poll to confirm it; without, every poll past Timeout
// that does not end the wait fails it, a good poll that awaits its confirmation among them.
type ConsumerWait struct {
	Every, Timeout time.Duration
	OwedOnly       bool
}

// Poll is what one poll of a server's consumers read: the feeds' heads (ReadHeads), which the poll
// LagPolls polls later holds the cursors to; what the consumers still owe, none once they have
// caught up; and the one line of its state that the poll's WAIT line prints.
type Poll struct {
	Heads   Heads
	Owed    []string
	Summary string
}

// LateError is the end of a wait at a poll past its timeout that did not end it: Owed is what that
// poll found still owed, none where it found nothing owed and awaited a poll to confirm it.
type LateError struct {
	Owed    []string
	Timeout time.Duration
}

func (e *LateError) Error() string {
	return fmt.Sprintf("after %s the consumers had not caught up: %s", e.Timeout, strings.Join(e.Owed, "; "))
}

// AwaitConsumers polls a server's consumers (poll) until two polls in a row owe nothing, and
// answers how long it waited. Each poll is handed the heads the poll LagPolls polls before it read
// (lagged), nil for each of the first LagPolls polls, and the moment the wait began (began). The
// wait prints a WAIT line of each poll with its summary, and a WAIT still owed line of each poll
// that owes something. It checks the two good polls before the timeout, so a wait confirmed past its
// timeout passes; past w.Timeout a poll that does not end the wait fails it with a *LateError, by
// w.OwedOnly. The timeout is read only between polls: a poll's reads run under ctx alone, however
// long they take. A poll's error ends the wait, and so does ctx's end while it sleeps (w.Every).
func AwaitConsumers(ctx context.Context, w ConsumerWait, poll func(ctx context.Context, lagged *Heads, began time.Time) (Poll, error)) (time.Duration, error) {
	began := time.Now()
	// seen holds the heads of the last LagPolls polls, the poll numbered n at n % LagPolls.
	var seen [LagPolls]Heads
	held := false
	// sleep is the one timer the wait sleeps on after each poll that does not end it, made at the
	// first such sleep, reset before each later one, and stopped when the wait ends.
	var sleep *time.Timer
	defer func() {
		if sleep != nil {
			sleep.Stop()
		}
	}()
	for polls := 0; ; polls++ {
		var lagged *Heads
		if polls >= LagPolls {
			previous := seen[polls%LagPolls]
			lagged = &previous
		}
		read, err := poll(ctx, lagged, began)
		if err != nil {
			return time.Since(began), err
		}
		fmt.Printf("WAIT %s after %s: %s\n", time.Now().UTC().Format(time.RFC3339), time.Since(began).Round(time.Second), read.Summary)
		owes := len(read.Owed) > 0
		if !owes && held {
			return time.Since(began), nil
		}
		held = !owes
		if owes {
			fmt.Printf("WAIT still owed: %s\n", strings.Join(read.Owed, "; "))
		}
		if (owes || !w.OwedOnly) && time.Since(began) > w.Timeout {
			return time.Since(began), &LateError{Owed: read.Owed, Timeout: w.Timeout}
		}
		seen[polls%LagPolls] = read.Heads
		if sleep == nil {
			sleep = time.NewTimer(w.Every)
		} else {
			sleep.Reset(w.Every)
		}
		select {
		case <-ctx.Done():
			return time.Since(began), ctx.Err()
		case <-sleep.C:
		}
	}
}
