package conflicts

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// maxKeptPasses is how many finished maintenance passes, and how many base moves, a repository
// keeps for Stats: the latest.
const maxKeptPasses = 256

// GitCommandStats is how often a repository ran one git subcommand and the wall time it took.
type GitCommandStats struct {
	Calls   int64   `json:"calls"`
	Seconds float64 `json:"seconds"`
}

// MaintenancePass is one maintenance pass: when it started, how long it held the asks, how long
// it ran.
type MaintenancePass struct {
	Started      time.Time `json:"started"`
	HeldSeconds  float64   `json:"held_seconds"`
	TotalSeconds float64   `json:"total_seconds"`
	Error        string    `json:"error,omitempty"`
}

// BaseMove is one move of a repository's base (enterBase): when it started and how long it held
// the asks while it cleared the old base's kept results and moved their loose objects aside.
type BaseMove struct {
	Started     time.Time `json:"started"`
	HeldSeconds float64   `json:"held_seconds"`
	Error       string    `json:"error,omitempty"`
}

// RepositoryStats is what one repository of a handler did since the handler made it.
type RepositoryStats struct {
	Git         map[string]GitCommandStats `json:"git"`
	Maintenance []MaintenancePass          `json:"maintenance"`
	BaseMoves   []BaseMove                 `json:"base_moves"`
}

// Stats copies repo's stats from h, a handler NewHandler or NewUnchangedHandler made; false when
// h holds no such repository. A pass is in Maintenance once it has finished, and a base move in
// BaseMoves once it has released the store. Each holds at most maxKeptPasses (256), the latest,
// oldest first.
func Stats(h http.Handler, repo string) (RepositoryStats, bool) {
	r, err := heldRepository(h, repo)
	if err != nil {
		return RepositoryStats{}, false
	}
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	return RepositoryStats{
		Git:         maps.Clone(r.gitStats),
		Maintenance: append([]MaintenancePass{}, r.passes...),
		BaseMoves:   append([]BaseMove{}, r.baseMoves...),
	}, true
}

// MaintainAfter makes repo's next maintenance pass start after units more units of work (the
// units workedN counts), so a replay can place a pass inside a base. It refuses a handler of
// another kind, a repository h does not hold, and units < 1. No pass starts before the placed
// one, and maintainEvery schedules the passes after it. As at any count that makes a pass due, a
// pass still running then means none starts.
func MaintainAfter(h http.Handler, repo string, units int64) error {
	if units < 1 {
		return fmt.Errorf("a maintenance pass starts after at least 1 unit of work, not %d", units)
	}
	r, err := heldRepository(h, repo)
	if err != nil {
		return err
	}
	r.maintainAt.Store(r.work.Load() + units)
	return nil
}

// SetStallBound makes h, a handler NewHandler or NewUnchangedHandler made, give up a lazy promisor
// fetch that moves less than a byte a second for stall (defaultStall), for a caller that bounds a
// stall more tightly than the worker's own bound, such as a test of a stalling origin. It refuses a
// handler of another kind and a stall under one second, the unit git counts it in. Its caller calls
// it before h serves: each repository takes the bound when h makes it.
func SetStallBound(h http.Handler, stall time.Duration) error {
	wh, ok := h.(*handler)
	if !ok {
		return fmt.Errorf("%T is not a handler NewHandler or NewUnchangedHandler made", h)
	}
	if stall < time.Second {
		return fmt.Errorf("a stall bound is at least one second, not %s", stall)
	}
	wh.stall = stall
	return nil
}

// WaitMaintenance waits for every maintenance pass that runs in a repository of h, a handler
// NewHandler or NewUnchangedHandler made, to end, and returns at once for a handler of another
// kind. It waits for the passes that have started, so its caller calls it while h answers no
// request: a replay calls it once a base's questions are answered, so Stats then lists every pass
// the base started.
func WaitMaintenance(h http.Handler) {
	wh, ok := h.(*handler)
	if !ok {
		return
	}
	wh.reposMu.Lock()
	repos := slices.Collect(maps.Values(wh.repos))
	wh.reposMu.Unlock()
	for _, r := range repos {
		r.maintenance.Wait()
	}
}

// heldRepository answers the repository repo of h, a handler NewHandler or NewUnchangedHandler
// made, without making one.
func heldRepository(h http.Handler, repo string) (*repository, error) {
	wh, ok := h.(*handler)
	if !ok {
		return nil, fmt.Errorf("%T is not a handler NewHandler or NewUnchangedHandler made", h)
	}
	wh.reposMu.Lock()
	r := wh.repos[repo]
	wh.reposMu.Unlock()
	if r == nil {
		return nil, fmt.Errorf("the handler holds no repository %q", repo)
	}
	return r, nil
}

// recordGit counts one run of git subcommand that took took.
func (r *repository) recordGit(subcommand string, took time.Duration) {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	s := r.gitStats[subcommand]
	s.Calls++
	s.Seconds += took.Seconds()
	r.gitStats[subcommand] = s
}

// recordPass keeps a finished maintenance pass, dropping the oldest beyond maxKeptPasses.
func (r *repository) recordPass(pass MaintenancePass) {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	r.passes = keepLatest(r.passes, pass)
}

// recordBaseMove keeps a base move, dropping the oldest beyond maxKeptPasses.
func (r *repository) recordBaseMove(move BaseMove) {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	r.baseMoves = keepLatest(r.baseMoves, move)
}

// keepLatest appends item to kept, dropping the oldest once kept holds maxKeptPasses.
func keepLatest[T any](kept []T, item T) []T {
	if len(kept) == maxKeptPasses {
		copy(kept, kept[1:])
		kept[len(kept)-1] = item
		return kept
	}
	return append(kept, item)
}

// gitSubcommand answers the subcommand git's args name: their first element that is no option.
func gitSubcommand(args []string) string {
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			return arg
		}
	}
	return ""
}
