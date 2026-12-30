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

const projectAge = 2 * time.Second

var errListNotWhole = errors.New("the list of private projects is not whole")

type projects struct {
	list   *Bucket
	logger *slog.Logger

	mu   sync.Mutex
	kept map[question]judged
}

type question struct {
	project string
	every   bool
}

type judged struct {
	public rolelease.Answer
	asked  time.Time
}

func (p *projects) Public(ctx context.Context, project string) rolelease.Answer {
	return p.judge(ctx, question{project: project}, func(ctx context.Context) (bool, error) { return p.holds(ctx, project) })
}

func (p *projects) AllPublic(ctx context.Context) rolelease.Answer {
	return p.judge(ctx, question{every: true}, p.holdsAny)
}

func (p *projects) judge(ctx context.Context, about question, private func(context.Context) (bool, error)) rolelease.Answer {
	asked := time.Now()
	p.mu.Lock()
	last, ok := p.kept[about]
	p.mu.Unlock()
	if ok && asked.Sub(last.asked) < projectAge {
		return last.public
	}
	found, err := p.whileWhole(ctx, private)
	if err != nil {
		p.logger.WarnContext(ctx, "nobody can say whether a project is public", "project", about.project, "every_project", about.every, "error", err)
		return rolelease.Unknown
	}
	answer := judged{public: rolelease.Yes, asked: asked}
	if found {
		answer.public = rolelease.No
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.kept, func(_ question, old judged) bool { return asked.Sub(old.asked) >= projectAge })
	p.kept[about] = answer
	return answer.public
}

func (p *projects) whileWhole(ctx context.Context, private func(context.Context) (bool, error)) (bool, error) {
	synced, err := p.read(ctx, bus.PrivateProjectsSyncedKey)
	if err != nil {
		return false, err
	}
	if !synced.Listed || synced.Marker || synced.FromServer {
		return false, errListNotWhole
	}
	found, err := private(ctx)
	if err != nil || found {
		return true, err
	}
	again, err := p.read(ctx, bus.PrivateProjectsSyncedKey)
	if err == nil && again != synced {
		err = errListNotWhole
	}
	return false, err
}

func (p *projects) holds(ctx context.Context, project string) (bool, error) {
	own, err := p.read(ctx, project)
	return !own.Absent(), err
}

func (p *projects) holdsAny(ctx context.Context) (bool, error) {
	listed, err := p.list.Keys(ctx, ">")
	if err != nil {
		return false, err
	}
	for _, project := range listed {
		if project == bus.PrivateProjectsSyncedKey {
			continue
		}
		if found, err := p.holds(ctx, project); err != nil || found {
			return found, err
		}
	}
	return false, nil
}

func (p *projects) read(ctx context.Context, key string) (bus.SubjectRead, error) {
	return atLeader(ctx, func(ctx context.Context) (bus.SubjectRead, error) { return p.list.listed(ctx, key) })
}
