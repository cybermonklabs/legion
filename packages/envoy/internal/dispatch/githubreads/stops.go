package githubreads

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

// AppKey is the count key of every request the App's JWT signs: installation lookups, grant
// reads and token mints. An installation's key is its numeric id.
const AppKey int64 = 0

// PassKey is the key of a refusal that names no credential: the pass's own request budget, or a
// request the CI repair meter cannot tie to one.
const PassKey int64 = -1

// The reasons a request of the CI repair is refused (Refusal.Reason).
const (
	// ReasonRateLimited is GitHub's refusal: a 403 or 429 that names a rate limit, a 429 with no
	// limit headers, or a GraphQL RATE_LIMITED answer.
	ReasonRateLimited = "rate_limited"
	// ReasonHeld is a limit an earlier answer recorded for every process (githubapp's Limits).
	ReasonHeld = "held"
	// ReasonAllowance is the CI repair meter's count of the key's last 62 minute rows at its
	// allowance.
	ReasonAllowance = "allowance"
	// ReasonPassBudget is the pass's own request budget, spent (Spend).
	ReasonPassBudget = "pass_budget"
	// ReasonClock is a database clock more than 5 s outside the host's readings around it.
	ReasonClock = "clock"
	// ReasonClosed is the fence (ci_repair_open): closed, opened less than 62 minutes ago, or not
	// seen by this process.
	ReasonClosed = "closed"
	// ReasonCountUnavailable is a count the database did not answer or did not store.
	ReasonCountUnavailable = "count_unavailable"
	// ReasonLockTimeout is the key's count lock not taken within its lock_timeout.
	ReasonLockTimeout = "lock_timeout"
	// ReasonAmbiguousCommit is a count whose commit answered an error: the count may stand, and
	// the request is not sent.
	ReasonAmbiguousCommit = "ambiguous_commit"
	// ReasonUnknownCredential is a request whose credential names neither the App nor an
	// installation the client minted a token for.
	ReasonUnknownCredential = "unknown_credential"
	// ReasonOffOrigin is a request, a redirect's hop included, to another origin than the API's.
	ReasonOffOrigin = "off_origin"
	// ReasonHeldReadFailed is a read of the recorded limits that failed: the request is not sent.
	ReasonHeldReadFailed = "held_read_failed"
)

// Refusal is one refused request of a pass, recorded where the refusal is classified
// (NoteRefused): the key it is counted under, its reason, the wait GitHub or a hold named, whether
// the request reached GitHub, and the owner of the repository whose receipt the request read.
type Refusal struct {
	Key    int64
	Reason string
	Wait   time.Duration
	Sent   bool
	Owner  string
}

// Installation reports whether r stops one installation's reads for the rest of the pass: a
// rate-limited, held or allowance refusal under an installation's key. Every other refusal stops
// the pass.
func (r Refusal) Installation() bool {
	if r.Key <= 0 {
		return false
	}
	switch r.Reason {
	case ReasonRateLimited, ReasonHeld, ReasonAllowance:
		return true
	}
	return false
}

// Stops is a pass's register of refusals, admissions and the owners whose receipts used each key
// (WithStops). It is safe for concurrent use, and a nil *Stops records nothing and reads empty.
type Stops struct {
	mu         sync.Mutex
	refusals   []Refusal
	owners     map[int64]map[string]bool
	calls      map[int64]int
	holdFailed map[int64]int
}

type stopsKey struct{}

type ownerKey struct{}

// WithStops returns ctx carrying a new register, and the register. A register replaces any ctx
// carried.
func WithStops(ctx context.Context) (context.Context, *Stops) {
	s := &Stops{owners: map[int64]map[string]bool{}, calls: map[int64]int{}, holdFailed: map[int64]int{}}
	return context.WithValue(ctx, stopsKey{}, s), s
}

// StopsOf is the register ctx carries, or nil.
func StopsOf(ctx context.Context) *Stops {
	s, _ := ctx.Value(stopsKey{}).(*Stops)
	return s
}

// WithOwner returns ctx naming owner, the account of the repository whose receipt the requests
// under it read, for the register's owner map.
func WithOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

// OwnerOf is the owner ctx names (WithOwner), or "".
func OwnerOf(ctx context.Context) string {
	owner, _ := ctx.Value(ownerKey{}).(string)
	return owner
}

// NoteRefused records r in the register ctx carries, with ctx's owner where r names none. A ctx
// with no register records nothing.
func NoteRefused(ctx context.Context, r Refusal) {
	s := StopsOf(ctx)
	if s == nil {
		return
	}
	if r.Owner == "" {
		r.Owner = OwnerOf(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = append(s.refusals, r)
	s.addOwnerLocked(r.Key, r.Owner)
}

// NoteAdmitted records one request the CI repair meter admitted under key.
func NoteAdmitted(ctx context.Context, key int64) {
	s := StopsOf(ctx)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[key]++
	s.addOwnerLocked(key, OwnerOf(ctx))
}

// NoteHoldRecordFailed records a limit GitHub answered under key that was not written to the
// shared holds.
func NoteHoldRecordFailed(ctx context.Context, key int64) {
	s := StopsOf(ctx)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdFailed[key]++
}

func (s *Stops) addOwnerLocked(key int64, owner string) {
	if key <= 0 || owner == "" {
		return
	}
	if s.owners[key] == nil {
		s.owners[key] = map[string]bool{}
	}
	s.owners[key][owner] = true
}

// Len is how many refusals the register holds: a mark for Since.
func (s *Stops) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.refusals)
}

// Since is the refusals recorded after mark (Len), oldest first.
func (s *Stops) Since(mark int) []Refusal {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if mark >= len(s.refusals) {
		return nil
	}
	return slices.Clone(s.refusals[max(mark, 0):])
}

// Refusals is every refusal recorded, oldest first.
func (s *Stops) Refusals() []Refusal { return s.Since(0) }

// PassStop is the first refusal that stops the pass (not Installation), if any.
func (s *Stops) PassStop() (Refusal, bool) {
	for _, r := range s.Refusals() {
		if !r.Installation() {
			return r, true
		}
	}
	return Refusal{}, false
}

// OwnersOf is the owners whose receipts' requests were admitted or refused under key, sorted.
func (s *Stops) OwnersOf(key int64) []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var owners []string
	for owner := range s.owners[key] {
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	return owners
}

// OwnersPerInstallationMax is the most owners any one installation's key served this pass: more
// than 1 is the premise P-owner (one installation per account owner) violated.
func (s *Stops) OwnersPerInstallationMax() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	most := 0
	for _, owners := range s.owners {
		most = max(most, len(owners))
	}
	return most
}

// Calls is how many requests the meter admitted under each key.
func (s *Stops) Calls() map[int64]int {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.calls)
}

// HoldRecordFailed is how many limits under each key were not written to the shared holds.
func (s *Stops) HoldRecordFailed() map[int64]int {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.holdFailed)
}
