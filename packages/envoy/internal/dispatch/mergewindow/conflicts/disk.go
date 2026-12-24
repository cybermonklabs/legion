package conflicts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

var errGitDiskPressure = errors.New("merge window git disk pressure")

const (
	comparisonDir  = ".comparisons"
	gitHomeDir     = ".home"
	workerCacheDir = ".merge-window-cache"
)

type gitDisk struct {
	usage func() (total, available uint64, err error)

	mu             sync.Mutex
	active         int
	idle           chan struct{}
	reserved       uint64
	evictionFailed bool
}

func filesystemUsage(dir string) (total, available uint64, err error) {
	var fs syscall.Statfs_t
	for {
		err = syscall.Statfs(dir, &fs)
		if err == nil {
			if fs.Files == 0 || fs.Ffree > 0 {
				available = uint64(fs.Bavail) * uint64(fs.Bsize)
			}
			return uint64(fs.Blocks) * uint64(fs.Bsize), available, nil
		}
		parent := filepath.Dir(dir)
		if !errors.Is(err, os.ErrNotExist) || parent == dir {
			return 0, 0, err
		}
		dir = parent
	}
}

func (d *gitDisk) measure() (total, available uint64, err error) {
	total, available, err = d.usage()
	if err != nil {
		return 0, 0, fmt.Errorf("%w: cannot measure the cache filesystem: %w", errGitDiskPressure, err)
	}
	if total == 0 {
		return 0, 0, fmt.Errorf("%w: no filesystem capacity reported", errGitDiskPressure)
	}
	return total, available, nil
}

func (h *handler) beginGit(ctx context.Context) error {
	d := h.disk
	if d == nil {
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		d.mu.Lock()
		total, available, err := d.measure()
		if err != nil {
			d.mu.Unlock()
			return err
		}
		if d.evictionFailed || available <= total/2 {
			if d.active != 0 {
				if available <= total/4 {
					d.mu.Unlock()
					return fmt.Errorf("%w: only %d of %d bytes available; reclaiming space must wait for active Git work", errGitDiskPressure, available, total)
				}
				if d.idle == nil {
					d.idle = make(chan struct{})
				}
				idle := d.idle
				d.mu.Unlock()
				select {
				case <-idle:
					continue
				case <-ctx.Done():
					return fmt.Errorf("%w: waiting for active Git work to finish before reclaiming space: %w", errGitDiskPressure, ctx.Err())
				}
			}
			if err := h.evictGitCache(); err != nil {
				d.evictionFailed = true
				d.mu.Unlock()
				return fmt.Errorf("%w: reclaim the local cache: %w", errGitDiskPressure, err)
			}
			d.evictionFailed = false
			afterTotal, afterAvailable, err := d.measure()
			if err != nil {
				d.mu.Unlock()
				return err
			}
			if afterAvailable <= afterTotal/2 {
				d.mu.Unlock()
				return fmt.Errorf("%w: only %d of %d bytes available after reclaiming the local cache; need more than half free to rebuild", errGitDiskPressure, afterAvailable, afterTotal)
			}
			slog.Info("merge window: reclaimed the local Git cache", "git_dir", h.gitDir, "available_before_bytes", available, "available_after_bytes", afterAvailable)
		}
		if err := ctx.Err(); err != nil {
			d.mu.Unlock()
			return err
		}
		d.active++
		d.mu.Unlock()
		return nil
	}
}

func (d *gitDisk) end() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active--
	if d.active == 0 && d.idle != nil {
		close(d.idle)
		d.idle = nil
	}
}

func (d *gitDisk) beginMaintenance() bool {
	if d == nil {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	total, available, err := d.measure()
	if err != nil || d.evictionFailed || available <= total/2 {
		return false
	}
	d.active++
	return true
}

func (d *gitDisk) check() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	total, available, err := d.measure()
	if err != nil {
		return err
	}
	if available <= total/4 || available-total/4 < d.reserved {
		return fmt.Errorf("%w: only %d of %d bytes available, including %d bytes reserved for roll-ups; refusing more Git writes", errGitDiskPressure, available, total, d.reserved)
	}
	return nil
}

func (d *gitDisk) reserveRollUp(bytes uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	total, available, err := d.measure()
	if err != nil || available <= total/2 || available-total/4 < d.reserved || available-total/4-d.reserved < bytes {
		return false
	}
	d.reserved += bytes
	return true
}

func (d *gitDisk) releaseRollUp(bytes uint64) {
	d.mu.Lock()
	d.reserved -= bytes
	d.mu.Unlock()
}

func (h *handler) evictGitCache() error {
	if err := os.RemoveAll(h.cacheDir()); err != nil {
		return err
	}
	h.reposMu.Lock()
	defer h.reposMu.Unlock()
	for _, r := range h.repos {
		r.compPool = nil
		r.format.Store(nil)
		r.resetObjectCache()
	}
	return nil
}

func (h *handler) cacheDir() string {
	if h.disk != nil {
		return filepath.Join(h.gitDir, workerCacheDir)
	}
	return h.gitDir
}
