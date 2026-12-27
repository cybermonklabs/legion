package rolestore

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
)

// projectAge is how long an answer about a project counts.
const projectAge = 2 * time.Second

var errListNotWhole = errors.New("the list of private projects is not whole")

// projects reads the list of private projects that Dispatch keeps. The service may send only
// STREAM.INFO and STREAM.MSG.GET to its stream, which the leader alone answers.
type projects struct {
	list   *Bucket
	logger *slog.Logger

	mu   sync.Mutex
	kept map[string]judged
}

type judged struct {
	public rolelease.Answer
	asked  time.Time
}

func (p *projects) Public(ctx context.Context, project string) rolelease.Answer {
	asked := time.Now()
	p.mu.Lock()
	last, ok := p.kept[project]
	p.mu.Unlock()
	if ok && asked.Sub(last.asked) < projectAge {
		return last.public
	}
	private, err := p.private(ctx, project)
	if err != nil {
		p.logger.WarnContext(ctx, "nobody can say whether a project is public", "project", project, "error", err)
		return rolelease.Unknown
	}
	answer := judged{public: rolelease.Yes, asked: asked}
	if private {
		answer.public = rolelease.No
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.kept, func(_ string, old judged) bool { return asked.Sub(old.asked) >= projectAge })
	p.kept[project] = answer
	return answer.public
}

// private reads the marker of a whole list before the project. The other way round, a private project
// would read as public while Dispatch fills the list for the first time. A project that is not there
// counts only if the marker is still the same: the list can have been made again, empty, in between.
func (p *projects) private(ctx context.Context, project string) (bool, error) {
	synced, err := p.read(ctx, bus.PrivateProjectsSyncedKey)
	if err != nil {
		return false, err
	}
	if !synced.Listed || synced.Marker {
		return false, errListNotWhole
	}
	own, err := p.read(ctx, project)
	if err != nil || own.Listed && !own.Marker {
		return true, err
	}
	again, err := p.read(ctx, bus.PrivateProjectsSyncedKey)
	if err == nil && again != synced {
		err = errListNotWhole
	}
	return false, err
}

func (p *projects) read(ctx context.Context, key string) (bus.SubjectRead, error) {
	return atLeader(ctx, func(ctx context.Context) (bus.SubjectRead, error) { return p.list.listed(ctx, key) })
}
