package github

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// LiveEvery is the longest time between two reads of the live grants while the processor holds a
// grant (R13).
const LiveEvery = time.Minute

// dateResolution is how finely an answer's Date names the broker's clock: to the second, cut, so a
// grant whose stated end lies within it of the answer's Date may have ended by the broker's clock.
const dateResolution = time.Second

// LiveConfig is the processor's reader of its live grants.
type LiveConfig struct {
	// Cipher is the route to Cipher the grants are read through.
	Cipher *Cipher
	// Clock is the clock the reads are paced on; the wall clock where nil. No grant's end is
	// judged on it while the broker's answer names its own clock (Date).
	Clock clock.Clock
	// Logger takes the lines; slog.Default where nil.
	Logger *slog.Logger
}

// Live reads the processor's live grants (GET /v1/enrollments/self) right after each grant is
// served and at least once a minute while it holds one, one read at a time, each only after the
// one before it answered, and writes one live line for each read: the ids its answer lists for
// each target, and each held grant it no longer lists before its stated end, which is named ended
// early, and whose Keeper stops using it at once and asks for a new one. The listing names no
// target, so Live maps each grant this process was served to its request's target as the answer
// arrived; a listed grant it was not served, one an earlier process of the same enrollment asked
// for, is named under the target "unknown", since the broker's answer to GET /v1/requests/{id}
// names no target either.
type Live struct {
	config LiveConfig
	poke   chan struct{}

	mu      sync.Mutex
	keepers []*Keeper
	// asked retains labels until a successful listing omits a grant no Keeper still holds.
	// served orders these records against the start of a listing, not its later answer.
	asked  map[string]askedGrant
	served uint64
}

// askedGrant is a grant this process was served: its request's id, its entry and its target.
type askedGrant struct {
	requestID, entry string
	target           Target
	served           uint64
}

// NewLive is the reader config describes, not yet reading (Run).
func NewLive(config LiveConfig) *Live {
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Live{config: config, poke: make(chan struct{}, 1), asked: map[string]askedGrant{}}
}

// track has the reader judge k's held grant at each read.
func (l *Live) track(k *Keeper) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keepers = append(l.keepers, k)
}

// untrack stops judging k without forgetting labels of grants the broker may still list.
func (l *Live) untrack(k *Keeper) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keepers = slices.DeleteFunc(l.keepers, func(keeper *Keeper) bool { return keeper == k })
}

// servedGrant maps grantID to its request's target and has the next read come at once.
func (l *Live) servedGrant(grantID, requestID, entry string, target Target) {
	l.mu.Lock()
	l.served++
	l.asked[grantID] = askedGrant{requestID: requestID, entry: entry, target: target, served: l.served}
	l.mu.Unlock()
	select {
	case l.poke <- struct{}{}:
	default:
	}
}

// holding reports whether any tracked Keeper holds a grant.
func (l *Live) holding() bool {
	l.mu.Lock()
	keepers := slices.Clone(l.keepers)
	l.mu.Unlock()
	return slices.ContainsFunc(keepers, (*Keeper).Covered)
}

// Run reads the live grants until ctx ends: at once after each grant served, and LiveEvery after
// the read before while any grant is held.
func (l *Live) Run(ctx context.Context) {
	for {
		var due <-chan time.Time
		var timer clock.Timer
		if l.holding() {
			timer = l.config.Clock.NewTimer(LiveEvery)
			due = timer.C()
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-l.poke:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
		l.read(ctx)
	}
}

// liveGrant is one listed grant as a live line names it.
type liveGrant struct {
	GrantID   string `json:"grant_id"`
	RequestID string `json:"request_id"`
	ExpiresAt any    `json:"expires_at"`
}

// liveTarget is one target's listed grants as a live line names them.
type liveTarget struct {
	Profile string      `json:"profile,omitempty"`
	Target  any         `json:"target"`
	Grants  []liveGrant `json:"grants"`
}

// read is one read of the live grants and its live line, after which each held grant the read no
// longer lists before its stated end, by the broker's clock, is named ended early to its Keeper.
// A read that fails writes no line, and the next read comes at its time.
func (l *Live) read(ctx context.Context) {
	// Only grants already held before the call can be judged absent by its snapshot.
	l.mu.Lock()
	before := l.served
	observed := make(map[*Keeper]string, len(l.keepers))
	for _, k := range l.keepers {
		if held := k.current(); held != nil {
			observed[k] = held.grantID
		}
	}
	l.mu.Unlock()
	cipher := l.config.Cipher
	self, answered, err := cipher.Session.SelfAnswered(ctx, cipher.Signer)
	if err != nil {
		if ctx.Err() == nil {
			l.config.Logger.Warn("intake grant: the live grants could not be read; read again at the next read's time", "error", err.Error())
		}
		return
	}
	now := answered.Date
	if now.IsZero() {
		now = l.config.Clock.Now()
	}
	l.mu.Lock()
	var targets []liveTarget
	index := map[string]int{}
	listed := map[string]bool{}
	for _, grant := range self.Grants {
		listed[grant.GrantID] = true
		key, profile, target := Unknown, "", any(Unknown)
		if asked, ok := l.asked[grant.GrantID]; ok {
			key, profile, target = asked.entry+" "+asked.target.key(), asked.entry, asked.target.value()
		}
		at, ok := index[key]
		if !ok {
			at = len(targets)
			index[key] = at
			targets = append(targets, liveTarget{Profile: profile, Target: target, Grants: []liveGrant{}})
		}
		var expiresAt any
		if grant.ExpiresAt != nil {
			expiresAt = grant.ExpiresAt.UTC().Format(time.RFC3339Nano)
		}
		targets[at].Grants = append(targets[at].Grants, liveGrant{GrantID: grant.GrantID, RequestID: grant.RequestID, ExpiresAt: expiresAt})
	}
	heldIDs := map[string]bool{}
	endedEarly := []string{}
	for _, k := range l.keepers {
		held := k.current()
		if held == nil {
			continue
		}
		heldIDs[held.grantID] = true
		if observed[k] != held.grantID || listed[held.grantID] {
			continue
		}
		if !held.expiresAt.IsZero() && held.expiresAt.Sub(now) <= dateResolution {
			continue
		}
		if k.end(held.grantID, ReasonEndedEarly) {
			endedEarly = append(endedEarly, held.grantID)
		}
	}
	// Keep labels of grants served during this call even if they were replaced or stopped
	// before it answered. This older listing cannot establish that those grants are gone.
	for grantID, asked := range l.asked {
		if asked.served <= before && !listed[grantID] && !heldIDs[grantID] {
			delete(l.asked, grantID)
		}
	}
	l.mu.Unlock()
	if targets == nil {
		targets = []liveTarget{}
	}
	l.config.Logger.LogAttrs(ctx, slog.LevelInfo, GrantLine,
		slog.String("kind", KindLive),
		cipher.Instance.attr(),
		slog.String("enrollment", cipher.EnrollmentID()),
		slog.Group("correlation", slog.String("answer_id", answered.ID)),
		slog.Any("targets", targets),
		slog.Any("ended_early", endedEarly))
}
