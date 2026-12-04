package conflicts

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// maxKeptPasses is how many finished maintenance passes a repository keeps for Stats, the latest.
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

// RepositoryStats is what one repository of a handler did since the handler made it.
type RepositoryStats struct {
	Git         map[string]GitCommandStats `json:"git"`
	Maintenance []MaintenancePass          `json:"maintenance"`
}

// Stats copies repo's stats from h, a handler NewHandler or NewUnchangedHandler made; false when
// h holds no such repository. A pass is in Maintenance once it has finished, and Maintenance holds
// at most maxKeptPasses (256) passes, the latest, oldest first.
func Stats(h http.Handler, repo string) (RepositoryStats, bool) {
	r, err := heldRepository(h, repo)
	if err != nil {
		return RepositoryStats{}, false
	}
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	return RepositoryStats{Git: maps.Clone(r.gitStats), Maintenance: append([]MaintenancePass{}, r.passes...)}, true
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
	if len(r.passes) == maxKeptPasses {
		copy(r.passes, r.passes[1:])
		r.passes[len(r.passes)-1] = pass
		return
	}
	r.passes = append(r.passes, pass)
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
