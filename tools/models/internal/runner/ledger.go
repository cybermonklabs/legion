package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

const (
	ledgerBeat  = time.Minute
	ledgerSlice = 10 * time.Minute
	// Capture sends SIGKILL immediately, with no grace period (checker/capture.go).
	// Reserve 100ms for cancellation delivery and process termination, rather than
	// waiting until the prepaid runtime has already expired.
	ledgerKillAllowance = 100 * time.Millisecond
)

// Each epoch has its own directory. A late credit can change only that epoch.
// A closed record takes precedence even when an in-flight credit lands later.
type ledgerCreditRecord struct{ Credit time.Duration }
type ledgerClosedRecord struct{ Elapsed time.Duration }

type checkLedger struct {
	dir         string
	measured    time.Duration // Closed epochs and the unverified legacy measurement.
	charged     time.Duration // Closed measurements, legacy, and credits of unclosed epochs.
	inexact     bool
	legacy      bool
	initialized bool
	next        int
}

func readLedger(dir string, legacy, limit time.Duration) (checkLedger, error) {
	l := checkLedger{dir: filepath.Join(dir, "ledger"), next: 1}
	entries, err := os.ReadDir(l.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return l, err
	}
	var opening ledgerClosedRecord
	switch err := readJSON(filepath.Join(l.dir, "legacy.json"), &opening); {
	case err == nil:
		l.initialized = true
	case errors.Is(err, fs.ErrNotExist):
		opening.Elapsed = legacy
	case err != nil:
		return l, err
	}
	if opening.Elapsed < 0 {
		return l, fmt.Errorf("negative opening balance in ledger %s", l.dir)
	}
	l.measured, l.charged = opening.Elapsed, opening.Elapsed
	l.legacy, l.inexact = opening.Elapsed != 0, opening.Elapsed != 0
	for _, entry := range entries {
		n, err := strconv.Atoi(strings.TrimPrefix(entry.Name(), "e"))
		if err != nil || n < 1 || entry.Name() != "e"+strconv.Itoa(n) || !entry.IsDir() {
			continue
		}
		if !l.initialized {
			return l, fmt.Errorf("ledger %s has epochs but no opening balance", l.dir)
		}
		l.next = max(l.next, n+1)
		path := filepath.Join(l.dir, entry.Name())
		var closed ledgerClosedRecord
		switch err := readJSON(filepath.Join(path, "closed.json"), &closed); {
		case err == nil:
			if closed.Elapsed < 0 {
				return l, fmt.Errorf("negative measured time in ledger %s", path)
			}
			l.measured += closed.Elapsed
			l.charged += closed.Elapsed
			continue
		case !errors.Is(err, fs.ErrNotExist):
			return l, err
		}
		var credit ledgerCreditRecord
		if err := readJSON(filepath.Join(path, "credit.json"), &credit); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return l, err
		}
		if credit.Credit < 0 {
			return l, fmt.Errorf("negative credit in ledger %s", path)
		}
		l.charged += credit.Credit
		l.inexact = true
	}
	// An abandoned epoch's in-flight write may land after the next epoch opens.
	// Its raw credit can only overcharge. Absorb no more than the check's bound.
	l.charged = min(limit, l.charged)
	return l, nil
}

func (l checkLedger) detail(ck *Checkpoints, detail string) string {
	if !l.inexact {
		return detail
	}
	note := fmt.Sprintf("; measured %gs, charged %gs", l.measured.Seconds(), l.charged.Seconds())
	if l.legacy {
		note += "; unverified legacy balance"
	}
	// Keep the continuation at the end: leftToNextJob uses that suffix.
	tail := ck.tail()
	if strings.HasSuffix(detail, tail) {
		return strings.TrimSuffix(detail, tail) + note + tail
	}
	return detail + note
}

func (ck *Checkpoints) writeLedger(path string, value any) error {
	if ck.ledgerWrite != nil {
		return ck.ledgerWrite(path, value)
	}
	return writeJSON(path, value)
}

// ledgerState is protected only by the attempt's mutex, never by a checkpoint
// publisher's lock. No store write holds this mutex.
type ledgerState uint8

const (
	ledgerOpen ledgerState = iota
	ledgerCancelled
	ledgerClosed
)

type ledgerStop struct {
	detail  string
	timeout time.Duration
}

func (s *ledgerStop) Error() string { return s.detail }

type ledgerAttempt struct {
	mu        sync.Mutex
	state     ledgerState
	ck        *Checkpoints
	balance   checkLedger
	dir       string
	started   time.Time
	remaining time.Duration
	limit     time.Duration
	ack       time.Duration
	issued    time.Duration
	beat      time.Duration
	slice     time.Duration
	cancel    context.CancelCauseFunc
	cause     *ledgerStop
	stop      chan struct{}
	changed   chan struct{}
	stopOnce  sync.Once
}

func (l checkLedger) open(ctx context.Context, ck *Checkpoints, limit time.Duration) (*ledgerAttempt, context.Context, error) {
	if !l.initialized {
		if err := ck.writeLedger(filepath.Join(l.dir, "legacy.json"), ledgerClosedRecord{Elapsed: l.measured}); err != nil {
			return nil, nil, err
		}
	}
	dir := filepath.Join(l.dir, "e"+strconv.Itoa(l.next))
	// Mkdir, not MkdirAll: even an epoch whose first write failed is never reused.
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, nil, err
	}
	beat, slice := ck.Beat, ck.Slice
	if beat <= 0 {
		beat = ledgerBeat
	}
	if slice <= 0 {
		slice = ledgerSlice
	}
	child, cancel := context.WithCancelCause(ctx)
	a := &ledgerAttempt{ck: ck, balance: l, dir: dir, remaining: limit - l.charged, limit: limit,
		beat: beat, slice: slice, cancel: cancel, stop: make(chan struct{}), changed: make(chan struct{}, 1)}
	a.issued = min(slice, a.remaining)
	a.started = time.Now() // The monotonic origin includes the first credit write.
	if err := ck.writeLedger(filepath.Join(dir, "credit.json"), ledgerCreditRecord{Credit: a.issued}); err != nil {
		cancel(nil)
		return nil, nil, err // No checker and no renewal starts without an acknowledgement.
	}
	a.ack = a.issued
	a.mu.Lock()
	a.expireLocked()
	a.mu.Unlock()
	go a.guard(child)
	go a.renew(child)
	return a, child, nil
}

func (a *ledgerAttempt) deadline() time.Time {
	return a.started.Add(a.ack - ledgerKillAllowance)
}

// expireLocked also runs when an acknowledgement returns. A late ack cannot
// revive an expired entitlement just because the guard has not been scheduled.
func (a *ledgerAttempt) expireLocked() {
	if a.state != ledgerOpen || time.Now().Before(a.deadline()) {
		return
	}
	a.cause = &ledgerStop{detail: "ledger could not record the time in " + a.balance.dir + a.ck.tail()}
	if a.ack == a.remaining {
		a.cause = &ledgerStop{detail: checker.TimedOutAfter(a.limit), timeout: a.limit}
	}
	a.state = ledgerCancelled
	a.stopOnce.Do(func() { close(a.stop) })
	a.cancel(a.cause)
}

func (a *ledgerAttempt) guard(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		a.mu.Lock()
		a.expireLocked()
		if a.state != ledgerOpen {
			a.mu.Unlock()
			return
		}
		at := a.deadline()
		a.mu.Unlock()
		timer.Reset(time.Until(at))
		select {
		case <-ctx.Done():
			a.abandon()
			return
		case <-a.stop:
			return
		case <-a.changed:
		case <-timer.C:
		}
	}
}

func (a *ledgerAttempt) renew(ctx context.Context) {
	ticker := time.NewTicker(a.beat)
	defer ticker.Stop()
	path := filepath.Join(a.dir, "credit.json")
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.stop:
			return
		case <-ticker.C:
		}
		a.mu.Lock()
		a.expireLocked()
		if a.state != ledgerOpen || ctx.Err() != nil || a.ack == a.remaining {
			a.mu.Unlock()
			return
		}
		credit := min(time.Since(a.started)+a.slice, a.remaining)
		a.issued = credit
		a.mu.Unlock()
		// One writer per epoch. A stalled write never stops the guard or close.
		err := a.ck.writeLedger(path, ledgerCreditRecord{Credit: credit})
		a.mu.Lock()
		a.expireLocked()
		if err == nil && a.state == ledgerOpen && ctx.Err() == nil {
			a.ack = credit
			select {
			case a.changed <- struct{}{}:
			default:
			}
		}
		stopped := a.state != ledgerOpen
		a.mu.Unlock()
		if stopped {
			return
		}
	}
}

// abandon stops local goroutines on a panic, without a closed record. Tests use
// this boundary to model a process loss while retaining its landed credits.
func (a *ledgerAttempt) abandon() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == ledgerOpen {
		a.state = ledgerCancelled
	}
	a.stopOnce.Do(func() { close(a.stop) })
	a.cancel(nil)
}

func (a *ledgerAttempt) close(out checker.Output) (checker.Output, error) {
	a.mu.Lock()
	a.state = ledgerClosed
	a.stopOnce.Do(func() { close(a.stop) })
	cause, issued := a.cause, a.issued
	a.mu.Unlock()
	a.cancel(nil)
	elapsed := time.Duration(0)
	if out.Elapsed != nil {
		elapsed = *out.Elapsed
		total := a.balance.measured + elapsed
		out.Elapsed = &total
	}
	err := a.ck.writeLedger(filepath.Join(a.dir, "closed.json"), ledgerClosedRecord{Elapsed: elapsed})
	balance := a.balance
	balance.measured += elapsed
	if err == nil {
		balance.charged += elapsed
	} else {
		balance.charged += issued
		balance.inexact = true
	}
	if cause != nil {
		out.Code, out.Problem, out.Timeout = -1, cause.detail, cause.timeout
	} else if out.TimedOut() {
		out.Problem, out.Timeout = checker.TimedOutAfter(a.limit), a.limit
	}
	if out.Problem != "" {
		out.Problem = balance.detail(a.ck, out.Problem)
	}
	return out, err
}
