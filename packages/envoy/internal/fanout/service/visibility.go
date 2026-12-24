package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// visibilityFor is how long privateProjects keeps a project's visibility before it reads it again.
const visibilityFor = 30 * time.Second

// visibilityReadTimeout bounds each read of the private projects bucket.
const visibilityReadTimeout = 5 * time.Second

// privateProjects is the core's reader of each project's visibility (scan.Config.Visibility): the
// private projects bucket (bus.PrivateProjectsBucket) holds a key of each private project, so a
// project with a key is private, one with none public, and a read that fails is its error, which the
// core takes as unknown, which the scope predicate permits only to a scope that names it. The bucket
// holds no revision of Dispatch's project record, so each answer names none. It keeps each answer, a
// failure among them, visibilityFor.
type privateProjects struct {
	js jetstream.JetStream

	mu     sync.Mutex
	bucket jetstream.KeyValue
	read   map[string]visibility
}

// visibility is one project's visibility, or the failure of its read, and when it was read.
type visibility struct {
	value native.ProjectVisibility
	err   error
	at    time.Time
}

func (p *privateProjects) Visibility(ctx context.Context, project string) (protocol.ProjectVisibility, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v, ok := p.read[project]; ok && time.Since(v.at) < visibilityFor {
		return protocol.ProjectVisibility{Visibility: v.value}, v.err
	}
	ctx, cancel := context.WithTimeout(ctx, visibilityReadTimeout)
	defer cancel()
	v := visibility{at: time.Now()}
	if p.bucket == nil {
		p.bucket, v.err = p.js.KeyValue(ctx, bus.PrivateProjectsBucket)
	}
	if p.bucket != nil {
		_, err := p.bucket.Get(ctx, project)
		switch {
		case err == nil:
			v.value = native.ProjectVisibilityPrivate
		case errors.Is(err, jetstream.ErrKeyNotFound):
			v.value = native.ProjectVisibilityPublic
		default:
			v.err = err
		}
	}
	if p.read == nil {
		p.read = map[string]visibility{}
	}
	p.read[project] = v
	return protocol.ProjectVisibility{Visibility: v.value}, v.err
}
