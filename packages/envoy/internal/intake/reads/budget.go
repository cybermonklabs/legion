package reads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/github"
)

// Loop is one of the processor's two loops whose GitHub calls share each installation's budget:
// the reads, which answer the CI store's verify and read requests, and the reconcile.
type Loop string

// The two loops.
const (
	LoopReads     Loop = "reads"
	LoopReconcile Loop = "reconcile"
)

// The bounds of R10 on each installation's budget.
const (
	// ReadsPerSecond is the most GitHub requests the reads send in any second.
	ReadsPerSecond = 10
	// ReconcilePerSecond is the most GitHub requests the reconcile sends in any second, the value
	// of Dispatch's cireconcile.RequestPace (one each 500 milliseconds).
	ReconcilePerSecond = 2
	// Window is the span the half and the fifth of an installation's hourly limit are counted over.
	Window = time.Hour
	// KeepEvery is how often the holder of a loop's lease writes its own calls key and reads the
	// other loop's.
	KeepEvery = 10 * time.Second
	// stopShare is the share of an installation's limit at which no call of the processor starts
	// until the newest answer's reset: 80%, INFRA-8063's bound for an installation other callers
	// share.
	stopShare = 0.8
)

// Rate is the most GitHub requests loop sends in any second.
func (l Loop) Rate() int {
	if l == LoopReconcile {
		return ReconcilePerSecond
	}
	return ReadsPerSecond
}

// other is the loop whose calls share l's installations.
func (l Loop) other() Loop {
	if l == LoopReads {
		return LoopReconcile
	}
	return LoopReads
}

// BackoffKey is installation's backoff in envoy_intake_state, {"until": <RFC 3339 time>}, which the
// reads, the reconcile and the sweep share: no call on installation goes to GitHub before until.
func BackoffKey(installation string) string { return "backoff." + installation }

// CallsKey is loop's own calls on installation in envoy_intake_state, by minute, with the time
// they were written and the newest limit GitHub's answers gave (callsValue).
func CallsKey(installation string, loop Loop) string {
	return "calls." + installation + "." + string(loop)
}

// HeldError is a call held, or a read stopped, because installation's budget holds its calls until
// Until: GitHub named a limit (Retry-After, a secondary limit, a 403 or 429 that names a rate
// limit, or no request left before the reset), the newest answer shows 80% of the limit used, or
// the loop's share of the window is spent. Reason says which, and Sent says the call reached
// GitHub, whose answer named the limit. It is no failure of the head the call was for.
type HeldError struct {
	Installation string
	Until        time.Time
	Reason       string
	Sent         bool
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("installation %s's budget holds its calls until %s: %s", e.Installation, e.Until.UTC().Format(time.RFC3339), e.Reason)
}

// Held answers the HeldError err carries, and false where it carries none.
func Held(err error) (*HeldError, bool) {
	var held *HeldError
	return held, errors.As(err, &held)
}

// The reasons a HeldError names.
const (
	heldBackoff = "a rate limit GitHub named"
	heldStop    = "the newest answer shows 80% of the hourly limit used"
	heldHalf    = "the processor's half of the hourly limit is spent"
	heldFifth   = "the reconcile's fifth of the hourly limit is spent"
)

// BudgetConfig is one process's budget.
type BudgetConfig struct {
	// State is envoy_intake_state, which holds each installation's backoff and each loop's calls.
	State bus.KeyValue
	// Installations is the hook list's installations, by account; Keep writes and reads the calls
	// of each.
	Installations map[string]string
	Clock         clock.Clock
	Logger        *slog.Logger
}

// Budget is one process's share of each installation's GitHub budget (R10): over any Window, the
// processor's own calls on an installation are at most half of the hourly limit its answers give,
// the reconcile's at most a fifth, and the reads' the rest of the half; no call starts while the
// newest answer shows 80% of the limit used, until its reset; and none starts before the time a
// limit GitHub named for the installation, which every caller shares in BackoffKey.
//
// The holder of each loop's lease keeps that loop's calls by minute (Count), writes them to its
// CallsKey at least every KeepEvery, and reads the other loop's as often (Keep). Until its next
// read it counts the other loop at its Rate since that key's last write, never above its share. A
// process that takes a lease counts its loop, from the key's last write to the earlier holder's
// deadline, at the most calls the loop's Rate allows (Take), so its counts are never below the
// calls made, across a restart or a lease moved to another process.
type Budget struct {
	config BudgetConfig

	mu            sync.Mutex
	installations map[string]*installationBudget
	// holding is the loops this process holds the lease of, whose counts are its own.
	holding map[Loop]bool
}

// installationBudget is what the budget knows of one installation.
type installationBudget struct {
	// limit, used and reset are the newest answer's X-RateLimit-Limit, -Used and -Reset; limit is
	// zero until an answer or a calls key gave one.
	limit, used int
	reset       time.Time
	// counts is each loop's calls by Unix minute: this process's own for a loop it holds, and as
	// the loop's key last showed them for one it does not.
	counts map[Loop]map[int64]float64
	// written is when the key of a loop this process does not hold was last written, as last read.
	written map[Loop]time.Time
}

// callsValue is the value of CallsKey.
type callsValue struct {
	WrittenAt time.Time `json:"written_at"`
	Limit     int       `json:"limit,omitempty"`
	// Minutes is each minute's calls, by its Unix minute in decimal.
	Minutes map[string]float64 `json:"minutes"`
}

// backoffValue is the value of BackoffKey.
type backoffValue struct {
	Until time.Time `json:"until"`
}

// NewBudget is the budget config describes, holding no lease.
func NewBudget(config BudgetConfig) (*Budget, error) {
	if !config.State.Opened() {
		return nil, errors.New("intake reads: the budget needs envoy_intake_state")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Budget{config: config, installations: map[string]*installationBudget{}, holding: map[Loop]bool{}}, nil
}

// of is installation's budget, made empty at its first use. The caller holds b.mu.
func (b *Budget) of(installation string) *installationBudget {
	budget, ok := b.installations[installation]
	if !ok {
		budget = &installationBudget{counts: map[Loop]map[int64]float64{}, written: map[Loop]time.Time{}}
		b.installations[installation] = budget
	}
	return budget
}

// minute is at's Unix minute.
func minute(at time.Time) int64 { return at.Unix() / 60 }

// count is loop's calls on budget in the Window that ends at now. A loop this process does not hold
// adds its Rate since its key's last write, and its count is never above its share. The caller
// holds b.mu.
func (b *Budget) count(budget *installationBudget, loop Loop, now time.Time) float64 {
	first := minute(now.Add(-Window)) + 1
	var calls float64
	for at, n := range budget.counts[loop] {
		if at >= first {
			calls += n
		}
	}
	if written := budget.written[loop]; !b.holding[loop] && !written.IsZero() && now.After(written) {
		calls += float64(loop.Rate()) * now.Sub(written).Seconds()
	}
	if share := b.share(budget, loop); budget.limit > 0 && !b.holding[loop] && calls > share {
		calls = share
	}
	return calls
}

// share is loop's share of the Window on budget: a fifth of the limit for the reconcile, and for
// the reads the half less the reconcile's count. The caller holds b.mu.
func (b *Budget) share(budget *installationBudget, loop Loop) float64 {
	limit := float64(budget.limit)
	if loop == LoopReconcile {
		return limit / 5
	}
	return limit / 2
}

// prune drops each count older than the Window. The caller holds b.mu.
func prune(budget *installationBudget, now time.Time) {
	first := minute(now.Add(-Window)) + 1
	for _, counts := range budget.counts {
		for at := range counts {
			if at < first {
				delete(counts, at)
			}
		}
	}
}

// Reserve counts one call of loop on installation at now, or answers the HeldError of a budget
// that holds it: the backoff GitHub named, the 80% stop, or the loop's share of the Window spent.
func (b *Budget) Reserve(loop Loop, installation string) error {
	until, err := b.backoff(installation)
	if err != nil {
		return err
	}
	now := b.config.Clock.Now()
	if now.Before(until) {
		return &HeldError{Installation: installation, Until: until, Reason: heldBackoff}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	budget := b.of(installation)
	prune(budget, now)
	if budget.limit > 0 {
		if float64(budget.used) >= stopShare*float64(budget.limit) && now.Before(budget.reset) {
			return &HeldError{Installation: installation, Until: budget.reset, Reason: heldStop}
		}
		next := time.Unix((minute(now)+1)*60, 0)
		reconcile := b.count(budget, LoopReconcile, now)
		reads := b.count(budget, LoopReads, now)
		if loop == LoopReconcile && reconcile+1 > b.share(budget, LoopReconcile) {
			return &HeldError{Installation: installation, Until: next, Reason: heldFifth}
		}
		if reads+reconcile+1 > b.share(budget, LoopReads) {
			return &HeldError{Installation: installation, Until: next, Reason: heldHalf}
		}
	}
	counts := budget.counts[loop]
	if counts == nil {
		counts = map[int64]float64{}
		budget.counts[loop] = counts
	}
	counts[minute(now)]++
	return nil
}

// Answered takes what one answer from installation says of its budget: the newest limit, use and
// reset, and a limit GitHub named for it, which it holds every caller of the installation to
// (Hold). It answers the moment such a limit holds the installation until, zero for none, and
// whether the answer is itself a refusal for the limit.
func (b *Budget) Answered(installation string, status int, header http.Header, body []byte) (until time.Time, limited bool) {
	now := b.config.Clock.Now()
	limit, errLimit := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	used, errUsed := strconv.Atoi(header.Get("X-RateLimit-Used"))
	reset, errReset := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
	if errLimit == nil && errUsed == nil && errReset == nil && limit > 0 {
		b.mu.Lock()
		budget := b.of(installation)
		budget.limit, budget.used, budget.reset = limit, used, time.Unix(reset, 0)
		b.mu.Unlock()
	}
	until, limited = github.LimitOf(status, header, body, now)
	if !until.IsZero() {
		if err := b.Hold(installation, until); err != nil {
			b.config.Logger.Error("intake reads: an installation's backoff not written; another caller of it may call GitHub before it ends",
				"installation", installation, "until", until.UTC().Format(time.RFC3339), "error", err.Error())
		}
	}
	return until, limited
}

// backoff is the moment installation's backoff holds every call on it until, zero for none.
func (b *Budget) backoff(installation string) (time.Time, error) {
	entry, err := b.config.State.Get(BackoffKey(installation))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("intake reads: read %s: %w", BackoffKey(installation), err)
	}
	var held backoffValue
	if err := json.Unmarshal(entry.Value(), &held); err != nil {
		b.config.Logger.Warn("intake reads: an installation's backoff does not read; read as none", "key", BackoffKey(installation), "error", err.Error())
		return time.Time{}, nil
	}
	return held.Until, nil
}

// Hold holds installation's backoff until until, unless it holds until a later moment already, by
// compare-and-swap, so it never shortens a backoff another caller wrote.
func (b *Budget) Hold(installation string, until time.Time) error {
	key := BackoffKey(installation)
	data, err := json.Marshal(backoffValue{Until: until.UTC()})
	if err != nil {
		return err
	}
	for range 3 {
		var revision uint64
		entry, err := b.config.State.Get(key)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			return err
		default:
			var held backoffValue
			if json.Unmarshal(entry.Value(), &held) == nil && !held.Until.Before(until) {
				return nil
			}
			revision = entry.Revision()
		}
		if revision == 0 {
			_, err = b.config.State.Create(key, data)
		} else {
			_, err = b.config.State.Update(key, data, revision)
		}
		if !bus.IsCASConflict(err) {
			return err
		}
	}
	return fmt.Errorf("lost three compare-and-swaps of %s to other writers", key)
}

// leaseValue is a lease's value as internal/intake/lease writes it, read here for its deadline.
type leaseValue struct {
	Holder   string    `json:"holder"`
	Deadline time.Time `json:"deadline"`
}

// LeaseDeadline is the deadline the lease key name holds before a take, past which no earlier
// holder of it calls GitHub; zero where no lease was ever taken.
func (b *Budget) LeaseDeadline(key string) (time.Time, error) {
	entry, err := b.config.State.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	var held leaseValue
	if err := json.Unmarshal(entry.Value(), &held); err != nil {
		return time.Time{}, fmt.Errorf("intake reads: decode %s: %w", key, err)
	}
	return held.Deadline, nil
}

// Take makes this process the holder of loop's counts, before its first call under the lease it
// has just taken: for each installation it reads both loops' keys, and counts its own loop, from
// its key's last write to before, the deadline of the lease's earlier holder, at loop's Rate, never
// above its share.
func (b *Budget) Take(loop Loop, before time.Time) error {
	now := b.config.Clock.Now()
	for _, installation := range b.installationIDs() {
		own, err := b.readCalls(installation, loop)
		if err != nil {
			return err
		}
		other, err := b.readCalls(installation, loop.other())
		if err != nil {
			return err
		}
		b.mu.Lock()
		budget := b.of(installation)
		for _, value := range []callsValue{own, other} {
			if value.Limit > budget.limit {
				budget.limit = value.Limit
			}
		}
		budget.counts[loop] = minutesOf(own)
		if !own.WrittenAt.IsZero() && before.After(own.WrittenAt) {
			b.spread(budget, loop, own.WrittenAt, before, now)
		}
		if !b.holding[loop.other()] {
			budget.counts[loop.other()] = minutesOf(other)
			budget.written[loop.other()] = other.WrittenAt
		}
		delete(budget.written, loop)
		b.mu.Unlock()
	}
	b.mu.Lock()
	b.holding[loop] = true
	b.mu.Unlock()
	return nil
}

// spread adds to loop's counts on budget the most calls loop's Rate allows between from and to,
// minute by minute, never past loop's share of the Window that ends at now. The caller holds b.mu.
func (b *Budget) spread(budget *installationBudget, loop Loop, from, to, now time.Time) {
	counts := budget.counts[loop]
	if counts == nil {
		counts = map[int64]float64{}
		budget.counts[loop] = counts
	}
	room := b.share(budget, loop)
	for _, n := range counts {
		room -= n
	}
	for at := from; at.Before(to) && (budget.limit == 0 || room > 0); {
		end := time.Unix((minute(at)+1)*60, 0)
		if end.After(to) {
			end = to
		}
		add := float64(loop.Rate()) * end.Sub(at).Seconds()
		if budget.limit > 0 && add > room {
			add = room
		}
		counts[minute(at)] += add
		room -= add
		at = end
	}
}

// Release ends this process's holding of loop's counts, once it no longer holds loop's lease: it
// writes them once more, and from then on counts the loop as its key shows it.
func (b *Budget) Release(loop Loop) {
	b.write(loop)
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.holding, loop)
	now := b.config.Clock.Now()
	for _, budget := range b.installations {
		budget.written[loop] = now
	}
}

// Keep writes loop's calls key of each installation and reads the other loop's, each KeepEvery,
// until ctx ends.
func (b *Budget) Keep(ctx context.Context, loop Loop) {
	for {
		b.write(loop)
		b.readOther(loop)
		if b.config.Clock.Sleep(ctx, KeepEvery) != nil {
			return
		}
	}
}

// write writes loop's calls on each installation to its key.
func (b *Budget) write(loop Loop) {
	now := b.config.Clock.Now()
	for _, installation := range b.installationIDs() {
		b.mu.Lock()
		budget := b.of(installation)
		prune(budget, now)
		value := callsValue{WrittenAt: now.UTC(), Limit: budget.limit, Minutes: map[string]float64{}}
		for at, n := range budget.counts[loop] {
			value.Minutes[strconv.FormatInt(at, 10)] = n
		}
		b.mu.Unlock()
		data, err := json.Marshal(value)
		if err == nil {
			_, err = b.config.State.Put(CallsKey(installation, loop), data)
		}
		if err != nil {
			b.config.Logger.Warn("intake reads: a loop's calls not written; the next write carries them", "key", CallsKey(installation, loop), "error", err.Error())
		}
	}
}

// readOther reads the calls key of the loop other than loop on each installation, unless this
// process holds that loop too.
func (b *Budget) readOther(loop Loop) {
	other := loop.other()
	for _, installation := range b.installationIDs() {
		b.mu.Lock()
		held := b.holding[other]
		b.mu.Unlock()
		if held {
			continue
		}
		value, err := b.readCalls(installation, other)
		if err != nil {
			b.config.Logger.Warn("intake reads: the other loop's calls not read; they count at its rate since their last read", "key", CallsKey(installation, other), "error", err.Error())
			continue
		}
		b.mu.Lock()
		budget := b.of(installation)
		if !b.holding[other] {
			budget.counts[other] = minutesOf(value)
			budget.written[other] = value.WrittenAt
			if value.Limit > budget.limit {
				budget.limit = value.Limit
			}
		}
		b.mu.Unlock()
	}
}

// readCalls reads loop's calls key of installation: the zero value where it holds none.
func (b *Budget) readCalls(installation string, loop Loop) (callsValue, error) {
	entry, err := b.config.State.Get(CallsKey(installation, loop))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return callsValue{}, nil
	}
	if err != nil {
		return callsValue{}, fmt.Errorf("intake reads: read %s: %w", CallsKey(installation, loop), err)
	}
	var value callsValue
	if err := json.Unmarshal(entry.Value(), &value); err != nil {
		return callsValue{}, fmt.Errorf("intake reads: decode %s: %w", CallsKey(installation, loop), err)
	}
	return value, nil
}

// minutesOf is a calls value's counts by Unix minute.
func minutesOf(value callsValue) map[int64]float64 {
	counts := make(map[int64]float64, len(value.Minutes))
	for at, n := range value.Minutes {
		if parsed, err := strconv.ParseInt(at, 10, 64); err == nil {
			counts[parsed] = n
		}
	}
	return counts
}

// installationIDs is each installation the budget keeps: the hook list's, and any a call met.
func (b *Budget) installationIDs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	ids := map[string]bool{}
	for _, installation := range b.config.Installations {
		ids[installation] = true
	}
	for installation := range b.installations {
		ids[installation] = true
	}
	return slices.Sorted(maps.Keys(ids))
}

// Counts is loop's calls on installation in the Window that ends now, as the budget counts them.
func (b *Budget) Counts(loop Loop, installation string) float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.count(b.of(installation), loop, b.config.Clock.Now())
}
