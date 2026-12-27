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

// socketReads shares each read of one access epoch between the sockets that need it.
type socketReads[T any] struct {
	mu    sync.Mutex
	epoch <-chan struct{}
	reads map[string]*socketRead[T]
}

type socketRead[T any] struct {
	done  chan struct{}
	value T
	err   error
}

func (cache *socketReads[T]) of(
	ctx context.Context, epoch <-chan struct{}, key string, run func(context.Context) (T, error),
) (T, error) {
	cache.mu.Lock()
	if cache.epoch != epoch {
		cache.epoch, cache.reads = epoch, make(map[string]*socketRead[T])
	}
	read := cache.reads[key]
	if read == nil {
		read = &socketRead[T]{done: make(chan struct{})}
		cache.reads[key] = read
		go func() {
			read.value, read.err = run(poolguard.ForConcurrentWorker(context.WithoutCancel(ctx)))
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
		return read.value, read.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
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
	return s.liveSockets.viewers.of(ctx, epoch, key, func(ctx context.Context) (model.Viewer, error) {
		return s.resolveSocketViewer(ctx, caller)
	})
}

// socketSeesEveryProject is seesEveryProject for a live view. A freshness frame goes to every socket at
// once and each of them projects it, so the sockets of one viewer share the answer of an access epoch.
func (s *server) socketSeesEveryProject(ctx context.Context) (bool, error) {
	viewer, err := s.currentViewer(ctx)
	if err != nil {
		return false, err
	}
	if viewerSeesEveryRow(viewer) {
		return true, nil
	}
	return s.liveSockets.everyProject.of(ctx, s.socketAccess.Epoch(), socketViewerKey(viewer), func(ctx context.Context) (bool, error) {
		ctx, cancel := s.socketReadContext(ctx)
		defer cancel()
		return seesEveryProject(ctx, s.deps.System.Pool, viewer)
	})
}

func socketContextViewer(ctx context.Context) (model.Viewer, bool) {
	if reader, ok := model.SocketReader(ctx); ok && reader.Viewer != nil {
		return *reader.Viewer, true
	}
	return viewerFrom(ctx)
}

func (s *server) socketReadsSession(ctx context.Context, session string) (bool, error) {
	viewer, held := socketContextViewer(ctx)
	if !held {
		return false, errNoRequestViewer
	}
	if viewerSeesEveryRow(viewer) {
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
