package api

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func socketReaderContext(ctx context.Context, reader model.Actor) context.Context {
	ctx = model.WithSocketReader(ctx, reader)
	if reader.Viewer == nil {
		return ctx
	}
	viewer := *reader.Viewer
	ctx = withReadViewer(ctx, &lazyViewer{caller: reader, viewer: viewer})
	return store.WithViewer(ctx, store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
}

func (s *server) socketReadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	bound := s.socketCheckBound
	if bound <= 0 {
		bound = defaultSocketCheckBound
	}
	return context.WithTimeoutCause(ctx, bound, errCheckPastBound)
}

func (s *server) resolveSocketViewer(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	ctx, cancel := s.socketReadContext(ctx)
	defer cancel()
	return s.viewerOf(ctx, caller)
}

type socketViewerReads struct {
	mu    sync.Mutex
	epoch <-chan struct{}
	reads map[string]*socketViewerRead
}

type socketViewerRead struct {
	done   chan struct{}
	viewer model.Viewer
	err    error
}

func (s *server) socketViewer(ctx context.Context, caller model.Actor, epoch <-chan struct{}) (model.Viewer, error) {
	argument, err := access.CredentialArgument(caller)
	if err != nil {
		return model.Viewer{}, err
	}
	key := string(argument)
	if caller.Project != nil {
		key += "\x00" + *caller.Project
	}
	cache := &s.liveSockets.viewers
	cache.mu.Lock()
	if cache.epoch != epoch {
		cache.epoch, cache.reads = epoch, make(map[string]*socketViewerRead)
	}
	read := cache.reads[key]
	if read == nil {
		read = &socketViewerRead{done: make(chan struct{})}
		cache.reads[key] = read
		go func() {
			read.viewer, read.err = s.resolveSocketViewer(poolguard.ForConcurrentWorker(context.WithoutCancel(ctx)), caller)
			close(read.done)
		}()
	}
	cache.mu.Unlock()
	select {
	case <-read.done:
		if read.err != nil {
			cache.mu.Lock()
			if cache.epoch == epoch && cache.reads[key] == read {
				delete(cache.reads, key)
			}
			cache.mu.Unlock()
		}
		return read.viewer, read.err
	case <-ctx.Done():
		return model.Viewer{}, ctx.Err()
	}
}

func socketContextViewer(ctx context.Context) (model.Viewer, bool) {
	if reader, ok := model.SocketReader(ctx); ok && reader.Viewer != nil {
		return *reader.Viewer, true
	}
	return viewerFrom(ctx)
}

func (s *server) socketReadsSession(ctx context.Context, session string) (bool, error) {
	viewer, held := socketContextViewer(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return true, nil
	}
	ctx, cancel := s.socketReadContext(ctx)
	defer cancel()
	var allowed bool
	err := s.deps.Store.Pool.QueryRow(ctx, `select `+access.SessionContentClause("$1::text", "$2"),
		session, access.VisibilityArgument(viewer)).Scan(&allowed)
	return allowed, err
}

func epochEnded(epoch <-chan struct{}) bool {
	select {
	case <-epoch:
		return true
	default:
		return false
	}
}

func systemLogRead(ctx context.Context) context.Context {
	return store.WithSystemWork(ctx)
}

func socketReaderActor(ctx context.Context) model.Actor {
	reader, _ := model.SocketReader(ctx)
	return reader
}
