package api

import (
	"context"
	"sync"
	"time"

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

// nothingRestricted reports that every reader may see every row. A caller asks it after a wait and not before, since a
// first restriction can begin during the wait.
func (s *server) nothingRestricted() bool {
	answer := s.deps.PrivacyAnswer
	return answer != nil && answer.HeldOpen()
}

// keptViewer answers the viewer that caller carries, for a caller that could not read it again. While nothing is
// restricted it sees every row, whatever was hidden from it when it was read, but its list of projects can lack a new one.
func (s *server) keptViewer(caller model.Actor) (model.Viewer, bool) {
	if caller.Viewer == nil || !s.nothingRestricted() {
		return model.Viewer{}, false
	}
	viewer := *caller.Viewer
	viewer.Open, viewer.Restricted, viewer.AnyPrivate = true, false, false
	return viewer, true
}

// viewerReadsFailFor outlasts the time from one retry of the delivery hub to the end of the next, so that a slow
// database keeps one frame waiting for the bound of a read and not each frame in turn.
const viewerReadsFailFor = deliveryLiveRetry + 2*defaultSocketCheckBound

func (s *server) viewerReadsFail() bool {
	failed := s.liveSockets.viewerReadFailed.Load()
	return failed != nil && time.Since(*failed) < viewerReadsFailFor
}

// followAccess answers the function that runs each pass of a stream which stays open for caller. A pass reads its
// rows with what caller sees in the present access epoch, and again where that epoch ended meanwhile, so the stream
// sends no row that its reader has lost. While nothing is restricted a pass reads as the request did, and no more.
func (s *server) followAccess(caller model.Actor) func(ctx context.Context, read func(context.Context) error) error {
	var known liveSocketRead
	return func(ctx context.Context, read func(context.Context) error) error {
		for {
			if s.nothingRestricted() {
				if err := read(ctx); err != nil || s.nothingRestricted() {
					return err
				}
				continue
			}
			epoch := s.socketAccess.Epoch()
			if known.epoch != epoch {
				viewer, _, err := s.socketViewer(ctx, caller, epoch)
				if err != nil {
					return err
				}
				known = liveSocketRead{epoch, &viewer}
			}
			reader := withReadViewer(ctx, &lazyViewer{caller: caller, viewer: *known.viewer, held: true})
			if err := read(s.requestContext(reader)); err != nil || !epochEnded(epoch) {
				return err
			}
		}
	}
}

func (s *server) readSocketViewer(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	bounded, cancel := s.socketReadContext(ctx)
	defer cancel()
	viewer, err := s.viewerOf(bounded, caller)
	switch {
	case err == nil:
		s.liveSockets.viewerReadFailed.Store(nil)
	case ctx.Err() == nil:
		s.liveSockets.viewerReadFailed.Store(new(time.Now()))
	}
	return viewer, err
}

func (s *server) resolveSocketViewer(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	if s.viewerReadsFail() {
		if kept, ok := s.keptViewer(caller); ok {
			return kept, nil
		}
	}
	viewer, err := s.readSocketViewer(ctx, caller)
	if err != nil {
		if kept, ok := s.keptViewer(caller); ok {
			return kept, nil
		}
	}
	return viewer, err
}

// socketReads shares each read of one access epoch between the sockets that need it.
type socketReads[T any] struct {
	mu      sync.Mutex
	epoch   <-chan struct{}
	reads   map[string]*socketRead[T]
	running map[string]int
}

type socketRead[T any] struct {
	done  chan struct{}
	value T
	err   error
}

func (cache *socketReads[T]) start(
	ctx context.Context, epoch <-chan struct{}, key string, run func(context.Context) (T, error),
) *socketRead[T] {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.epoch != epoch {
		cache.epoch, cache.reads = epoch, make(map[string]*socketRead[T])
	}
	reads := cache.reads
	if read := reads[key]; read != nil {
		return read
	}
	read := &socketRead[T]{done: make(chan struct{})}
	reads[key] = read
	if cache.running == nil {
		cache.running = make(map[string]int)
	}
	cache.running[key]++
	go func() {
		read.value, read.err = run(poolguard.ForConcurrentWorker(context.WithoutCancel(ctx)))
		cache.mu.Lock()
		if cache.running[key]--; cache.running[key] == 0 {
			delete(cache.running, key)
		}
		if read.err != nil {
			delete(reads, key)
		}
		cache.mu.Unlock()
		close(read.done)
	}()
	return read
}

func (cache *socketReads[T]) runs(key string) bool {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.running[key] > 0
}

func (read *socketRead[T]) answered() bool {
	select {
	case <-read.done:
		return true
	default:
		return false
	}
}

func (read *socketRead[T]) wait(ctx context.Context) (T, error) {
	select {
	case <-read.done:
		return read.value, read.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

func (s *server) socketViewer(ctx context.Context, caller model.Actor, epoch <-chan struct{}) (viewer model.Viewer, kept bool, err error) {
	argument, err := access.CredentialArgument(caller)
	if err != nil {
		return model.Viewer{}, false, err
	}
	key := string(argument)
	if caller.Project != nil {
		key += "\x00" + *caller.Project
	}
	viewers := &s.liveSockets.viewers
	run := func(ctx context.Context) (model.Viewer, error) { return s.readSocketViewer(ctx, caller) }
	if s.viewerReadsFail() {
		// Each notice asks for one more read, which a slow database must not get beside one that it still owes.
		viewer, ok := s.keptViewer(caller)
		if ok && (viewers.runs(key) || !viewers.start(ctx, epoch, key, run).answered()) {
			return viewer, true, nil
		}
	}
	viewer, err = viewers.start(ctx, epoch, key, run).wait(ctx)
	if err != nil {
		if viewer, ok := s.keptViewer(caller); ok {
			return viewer, true, nil
		}
	}
	return viewer, false, err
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
	return s.liveSockets.everyProject.start(ctx, s.socketAccess.Epoch(), socketViewerKey(viewer), func(ctx context.Context) (bool, error) {
		ctx, cancel := s.socketReadContext(ctx)
		defer cancel()
		return seesEveryProject(ctx, s.deps.System.Pool, viewer)
	}).wait(ctx)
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

var endedEpoch = func() <-chan struct{} {
	ended := make(chan struct{})
	close(ended)
	return ended
}()

func systemLogRead(ctx context.Context) context.Context {
	return store.WithSystemWork(ctx)
}

func socketReaderActor(ctx context.Context) model.Actor {
	reader, _ := model.SocketReader(ctx)
	return reader
}
