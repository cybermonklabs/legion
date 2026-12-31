package rolestore

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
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

func (p *projects) private(ctx context.Context, project string) (bool, error) {
	whole, err := p.whole(ctx)
	if err != nil {
		return false, err
	}
	if !bus.PrivateProjectsMarkerCounts(whole.Value, whole.FromServer) {
		return false, errListNotWhole
	}
	own, err := p.read(ctx, project)
	if err != nil || own.Listed && (!own.Marker || own.FromServer) {
		return true, err
	}
	return false, p.still(ctx, whole)
}

func (p *projects) Named(ctx context.Context) ([]string, error) {
	whole, err := p.whole(ctx)
	if err != nil {
		return nil, err
	}
	prefix := "$KV." + p.list.kv.Bucket() + "."
	list, err := streamInfo(ctx, p.list.conn, p.list.stream(), prefix+">")
	if err == nil {
		err = p.still(ctx, whole)
	}
	if err != nil {
		return nil, err
	}
	listed := list.State.Subjects
	if _, marked := listed[prefix+bus.PrivateProjectsSyncedKey]; !marked || uint64(len(listed)) < list.State.NumSubjects {
		return nil, errListNotWhole
	}
	named := make([]string, 0, len(listed))
	for subject := range listed {
		if key := strings.TrimPrefix(subject, prefix); key != bus.PrivateProjectsSyncedKey {
			named = append(named, key)
		}
	}
	return named, nil
}

func (p *projects) whole(ctx context.Context) (bus.SubjectRead, error) {
	synced, err := p.read(ctx, bus.PrivateProjectsSyncedKey)
	if err == nil && (!synced.Listed || synced.Marker || synced.FromServer) {
		err = errListNotWhole
	}
	return synced, err
}

func (p *projects) still(ctx context.Context, whole bus.SubjectRead) error {
	again, err := p.read(ctx, bus.PrivateProjectsSyncedKey)
	if err == nil && again != whole {
		err = errListNotWhole
	}
	return err
}

func (p *projects) read(ctx context.Context, key string) (bus.SubjectRead, error) {
	return atLeader(ctx, func(ctx context.Context) (bus.SubjectRead, error) { return p.list.listed(ctx, key) })
}
