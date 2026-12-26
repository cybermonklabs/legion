package conflicts

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

const maxKeptPasses = 256

type GitCommandStats struct {
	Calls   int64   `json:"calls"`
	Seconds float64 `json:"seconds"`
}

type MaintenancePass struct {
	Started      time.Time `json:"started"`
	HeldSeconds  float64   `json:"held_seconds"`
	TotalSeconds float64   `json:"total_seconds"`
	DroppedStore bool      `json:"dropped_store,omitempty"`
	Error        string    `json:"error,omitempty"`
}

type BaseMove struct {
	Started     time.Time `json:"started"`
	HeldSeconds float64   `json:"held_seconds"`
	Error       string    `json:"error,omitempty"`
}

type RepositoryStats struct {
	Git         map[string]GitCommandStats `json:"git"`
	Maintenance []MaintenancePass          `json:"maintenance"`
	BaseMoves   []BaseMove                 `json:"base_moves"`
}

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

// PauseConflictWork makes a handler NewHandler made call pause with each conflicts request that has
// answers still to work out, and how many, once it has fetched the request's commits and before it
// enters the request's base or works out an answer. The request holds no lock of the repository
// while pause runs, so a base move can land then; its work goes on when pause returns.
func PauseConflictWork(h http.Handler, pause func(req Request, pending int)) error {
	wh, ok := h.(*handler)
	if !ok || wh.unchanged {
		return fmt.Errorf("%T is not a handler NewHandler made", h)
	}
	wh.pause = pause
	return nil
}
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

func (r *repository) recordGit(subcommand string, took time.Duration) {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	s := r.gitStats[subcommand]
	s.Calls++
	s.Seconds += took.Seconds()
	r.gitStats[subcommand] = s
}

func (r *repository) recordPass(pass MaintenancePass) {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	r.passes = keepLatest(r.passes, pass)
}

func (r *repository) settlePass(held, total time.Duration, err error) {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	pass := &r.passes[len(r.passes)-1]
	pass.HeldSeconds += held.Seconds()
	pass.TotalSeconds += total.Seconds()
	if err != nil {
		if !strings.Contains(pass.Error, err.Error()) {
			pass.Error = strings.TrimPrefix(pass.Error+"\n"+err.Error(), "\n")
		}
		slog.Warn("merge window: deleting the packs a maintenance pass left failed", "repository", r.dir, "error", err, "held_seconds", held.Seconds())
		return
	}
	slog.Info("merge window: deleted the packs a maintenance pass left", "repository", r.dir, "held_seconds", held.Seconds())
}

func (r *repository) recordBaseMove(move BaseMove) {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	r.baseMoves = keepLatest(r.baseMoves, move)
}

func (r *repository) settleBaseMove(held time.Duration, err error) {
	r.statsMu.Lock()
	move := &r.baseMoves[len(r.baseMoves)-1]
	move.HeldSeconds += held.Seconds()
	if err != nil {
		move.Error = err.Error()
	}
	heldSeconds := move.HeldSeconds
	r.statsMu.Unlock()
	if err != nil {
		slog.Warn("merge window: a base move failed", "repository", r.dir, "error", err, "held_seconds", heldSeconds)
		return
	}
	slog.Info("merge window: base move", "repository", r.dir, "held_seconds", heldSeconds)
}

func keepLatest[T any](kept []T, item T) []T {
	if len(kept) == maxKeptPasses {
		copy(kept, kept[1:])
		kept[len(kept)-1] = item
		return kept
	}
	return append(kept, item)
}

func gitSubcommand(args []string) string {
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			return arg
		}
	}
	return ""
}
