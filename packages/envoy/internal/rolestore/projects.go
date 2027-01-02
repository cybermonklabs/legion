package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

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
	p.keep(map[string]judged{project: answer}, asked)
	return answer.public
}

func (p *projects) private(ctx context.Context, project string) (bool, error) {
	synced, err := p.whole(ctx)
	if err != nil {
		return false, err
	}
	own, err := p.read(ctx, project)
	if err == nil && !own.Listed {
		own, err = p.read(ctx, project)
	}
	if err != nil || own.Listed && (!own.Marker || own.FromServer) {
		return true, err
	}
	return false, p.still(ctx, synced)
}

func (p *projects) Private(ctx context.Context) ([]string, error) {
	asked := time.Now()
	synced, err := p.whole(ctx)
	if err != nil {
		return nil, err
	}
	names, err := p.list.Keys(ctx, ">")
	if err != nil {
		return nil, err
	}
	if !slices.Contains(names, bus.PrivateProjectsSyncedKey) {
		return nil, errListNotWhole
	}
	names = slices.DeleteFunc(names, func(name string) bool { return name == bus.PrivateProjectsSyncedKey })
	p.mu.Lock()
	kept := maps.Clone(p.kept)
	p.mu.Unlock()
	answers := make([]judged, len(names))
	reads, reading := errgroup.WithContext(ctx)
	reads.SetLimit(readsAtOnce)
	for i, name := range names {
		if last, ok := kept[name]; ok && asked.Sub(last.asked) < projectAge {
			answers[i] = last
			continue
		}
		reads.Go(func() error {
			public, err := p.listedAs(reading, name)
			answers[i] = judged{public: public, asked: asked}
			return err
		})
	}
	err = reads.Wait()
	if err == nil {
		err = p.still(ctx, synced)
	}
	if err != nil {
		return nil, err
	}
	answered := make(map[string]judged, len(names))
	for i, name := range names {
		answered[name] = answers[i]
	}
	p.keep(answered, asked)
	return slices.DeleteFunc(names, func(name string) bool { return answered[name].public != rolelease.No }), nil
}

func (p *projects) listedAs(ctx context.Context, name string) (rolelease.Answer, error) {
	value, err := p.value(ctx, name)
	switch {
	case err != nil:
		return rolelease.Unknown, fmt.Errorf("read whether %s is private: %w", name, err)
	case value.Seq == 0:
		return rolelease.Unknown, errListNotWhole
	case value.Marker && !value.FromServer:
		return rolelease.Yes, nil
	}
	return rolelease.No, nil
}

func (p *projects) keep(answers map[string]judged, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.kept, func(_ string, old judged) bool { return now.Sub(old.asked) >= projectAge })
	for project, answer := range answers {
		if answer.asked.After(p.kept[project].asked) {
			p.kept[project] = answer
		}
	}
}

func (p *projects) whole(ctx context.Context) (synced uint64, err error) {
	mark, err := p.value(ctx, bus.PrivateProjectsSyncedKey)
	if err == nil && !bus.PrivateProjectsMarkerCounts(string(mark.Data), mark.FromServer) {
		err = errListNotWhole
	}
	return mark.Seq, err
}

func (p *projects) still(ctx context.Context, synced uint64) error {
	mark, err := p.value(ctx, bus.PrivateProjectsSyncedKey)
	if err == nil && mark.Seq != synced {
		err = errListNotWhole
	}
	return err
}

func (p *projects) value(ctx context.Context, key string) (bus.StreamValue, error) {
	return atLeader(ctx, func(ctx context.Context) (bus.StreamValue, error) {
		return bus.LastValue(ctx, bus.JetStreamAPI{Requests: onConn{p.list.conn}}, p.list.stream(), "$KV."+p.list.kv.Bucket()+"."+key, unreadableWriter)
	})
}

func (p *projects) read(ctx context.Context, key string) (bus.SubjectRead, error) {
	return atLeader(ctx, func(ctx context.Context) (bus.SubjectRead, error) { return p.list.listed(ctx, key) })
}
