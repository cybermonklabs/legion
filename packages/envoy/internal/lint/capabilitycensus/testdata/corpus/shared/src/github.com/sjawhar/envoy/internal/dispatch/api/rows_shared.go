package api

import (
	"context"
	"net/http"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/discovery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

// installOnRequest installs the request-write step on the request's context, as
// withControllerAdmission does: the tree's one installer, which every route of the tree reaches.
func installOnRequest(r *http.Request) *http.Request {
	return r.WithContext(store.WithBeforeRequestWriteCommit(r.Context(), recheckInstalled))
}

// recheckInstalled is the step installOnRequest installs.
func recheckInstalled(ctx context.Context) error { return nil }

// handleSharedInstalled serves POST /api/v2/shared/installed: it installs the request-write step
// by calling installOnRequest, so the census holds its walk to the go and handed-value rule, and
// runs each row's work on the installed context.
func (s *server) handleSharedInstalled(w http.ResponseWriter, r *http.Request) {
	installed := installOnRequest(r)
	ctx := installed.Context()
	shareTupleGo(ctx)
	shareSplitGo(ctx)
	shareTupleFlight(ctx)
	shareSplitFlight(ctx)
	shareEmbeddedLiteral(ctx)
	shareEmbeddedMethod(ctx)
	shareInterfaceMethod(ctx)
	shareConcreteMethod(ctx)
	shareOnceExpression(ctx)
	shareOnceCall(ctx)
	shareGoMethodExpression(ctx)
	shareGoMethodValue(ctx)
	shareGoLiteralExpression(ctx)
	shareGoLiteralMethod(ctx)
	_ = shareLabel{ctx: ctx}.String()
	_ = shareLabel{ctx: ctx}.label()
	oidc.Discover(ctx)
	discovery.Discover(ctx)
	WriteJSON(w, http.StatusOK, nil)
}

// commitAndCancel commits under the context it is handed, then ends it.
func commitAndCancel(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	_ = store.Commit(ctx)
}

// A go statement hands its function the request's context as the first of the two results of
// context.WithCancel, a tuple, whose context the census does not read.
// corpus: shared/go-hands-a-tuple
func shareTupleGo(ctx context.Context) {
	go commitAndCancel(context.WithCancel(ctx))
}

// The same two values handed one by one.
// corpus: shared/go-hands-a-context-and-its-cancel
func shareSplitGo(ctx context.Context) {
	derived, cancel := context.WithCancel(ctx)
	go commitAndCancel(derived, cancel)
}

var shareFlights singleflight.Group

// keyedCommit answers a runner's key and a literal that commits under the context it is handed.
func keyedCommit(ctx context.Context) (string, func() (any, error)) {
	return "commit", func() (any, error) {
		return nil, store.Commit(ctx)
	}
}

// singleflight.Group.Do is fed keyedCommit's two results as a tuple, whose function the census
// does not read.
// corpus: shared/runner-fed-a-tuple
func shareTupleFlight(ctx context.Context) {
	shareFlights.Do(keyedCommit(ctx))
}

// The same two results handed one by one.
// corpus: shared/runner-fed-its-key-and-function
func shareSplitFlight(ctx context.Context) {
	key, commit := keyedCommit(ctx)
	shareFlights.Do(key, commit)
}

// embeddedJob embeds the request's context, so it is a context itself.
type embeddedJob struct{ context.Context }

// commit commits under the context its receiver is.
func (j embeddedJob) commit() { _ = store.Commit(j) }

// A go statement's literal captures a value that embeds the request's context and calls its
// method, which hands that value on as a context; a method of a context whose result holds no
// context counts as handing nothing on.
// corpus: shared/go-literal-calls-a-method-of-a-context-embedding-value
func shareEmbeddedLiteral(ctx context.Context) {
	j := embeddedJob{Context: ctx}
	go func() {
		j.commit()
	}()
}

// The go statement starts the same method itself.
// corpus: shared/go-starts-a-method-of-a-context-embedding-value
func shareEmbeddedMethod(ctx context.Context) {
	j := embeddedJob{Context: ctx}
	go j.commit()
}

// committer is an interface whose method holds no context in its signature.
type committer interface{ commit() }

// heldJob holds the request's context in a field.
type heldJob struct{ ctx context.Context }

// commit commits under the context its receiver holds.
func (j heldJob) commit() { _ = store.Commit(j.ctx) }

// A go statement starts a method value of an interface whose value holds the request's context;
// the interface's type holds no context, so its receiver is not read.
// corpus: shared/go-starts-an-interface-method-value
func shareInterfaceMethod(ctx context.Context) {
	var c committer = heldJob{ctx: ctx}
	go c.commit()
}

// The go statement starts the method value of the concrete type.
// corpus: shared/go-starts-a-concrete-method-value
func shareConcreteMethod(ctx context.Context) {
	j := heldJob{ctx: ctx}
	go j.commit()
}

var shareOnce sync.Once

// sync.Once.Do is called as a method expression, with the Once as its first argument and the
// literal as its second.
// corpus: shared/once-method-expression
func shareOnceExpression(ctx context.Context) {
	(*sync.Once).Do(&shareOnce, func() {
		_ = store.Commit(ctx)
	})
}

// The same call on the Once's method.
// corpus: shared/once-method-call
func shareOnceCall(ctx context.Context) {
	shareOnce.Do(func() {
		_ = store.Commit(ctx)
	})
}

// noteJob holds the request's context in a field.
type noteJob struct{ ctx context.Context }

// commitNoted commits under the context its receiver holds where note is not empty.
func (j noteJob) commitNoted(note string) {
	if note == "" {
		return
	}
	_ = store.Commit(j.ctx)
}

// A go statement starts a method expression, whose first argument is the receiver: the census
// binds it to the method's first parameter, note.
// corpus: shared/go-starts-a-method-expression
func shareGoMethodExpression(ctx context.Context) {
	j := noteJob{ctx: ctx}
	go noteJob.commitNoted(j, "noted")
}

// The go statement starts the method value with the same argument.
// corpus: shared/go-starts-a-method-value-with-its-argument
func shareGoMethodValue(ctx context.Context) {
	j := noteJob{ctx: ctx}
	go j.commitNoted("noted")
}

// A go statement's literal calls the method expression, with the value it captures as the first
// argument, the receiver.
// corpus: shared/go-literal-calls-a-method-expression
func shareGoLiteralExpression(ctx context.Context) {
	j := noteJob{ctx: ctx}
	go func() {
		noteJob.commitNoted(j, "noted")
	}()
}

// The literal calls the same method on the value it captures.
// corpus: shared/go-literal-calls-a-method-of-a-context-holding-value
func shareGoLiteralMethod(ctx context.Context) {
	j := noteJob{ctx: ctx}
	go func() {
		j.commitNoted("noted")
	}()
}

// shareLabel holds the request's context in a field.
type shareLabel struct{ ctx context.Context }

// String starts a go statement whose literal commits under the context the label holds; the walk
// leaves out a call of a rendering method, so String is on no walk the census scopes.
// corpus: shared/go-inside-a-called-string-method
func (l shareLabel) String() string {
	go func() {
		_ = store.Commit(l.ctx)
	}()
	return "label"
}

// label is String under a name the walk does not leave out.
// corpus: shared/go-inside-a-called-method
func (l shareLabel) label() string {
	go func() {
		_ = store.Commit(l.ctx)
	}()
	return "label"
}

// applyInstall calls the installer it is handed on the request.
func applyInstall(r *http.Request, install func(*http.Request) *http.Request) *http.Request {
	return install(r)
}

// handleSharedInstalledThroughAHelper serves POST /api/v2/shared/installed-through-a-helper: it
// installs the request-write step through applyInstall, which calls the installer it is handed.
// corpus+: shared/installed-through-a-helper-that-calls-its-parameter
func (s *server) handleSharedInstalledThroughAHelper(w http.ResponseWriter, r *http.Request) {
	installed := applyInstall(r, installOnRequest)
	shareThroughAHelper(installed.Context())
	WriteJSON(w, http.StatusOK, nil)
}

// A go statement on the walk of a route that installs the request-write step through a helper
// that calls its function parameter.
// corpus: shared/installed-through-a-helper-that-calls-its-parameter
func shareThroughAHelper(ctx context.Context) {
	go func() {
		_ = store.Commit(ctx)
	}()
}

// handleSharedInstalledDirectly serves POST /api/v2/shared/installed-directly: it installs the
// request-write step by calling installOnRequest.
// corpus+: shared/installed-by-a-direct-call
func (s *server) handleSharedInstalledDirectly(w http.ResponseWriter, r *http.Request) {
	installed := installOnRequest(r)
	shareInstalledDirectly(installed.Context())
	WriteJSON(w, http.StatusOK, nil)
}

// The same go statement on the walk of a route that installs the step by calling the installer.
// corpus: shared/installed-by-a-direct-call
func shareInstalledDirectly(ctx context.Context) {
	go func() {
		_ = store.Commit(ctx)
	}()
}

// corpus+: shared/installed-and-started-by-wait-group-go
// corpus+: shared/go-captures-a-parameter-stripped-after-it
// corpus+: shared/go-captures-a-parameter-stripped-in-a-branch
// corpus+: shared/admitted-go-captures-a-context-defined-stripped
func (s *server) handleSharedInstalledWaitGroup(w http.ResponseWriter, r *http.Request) {
	installed := installOnRequest(r)
	shareWaitGroup(installed.Context())
	shareStrippedAfter(installed.Context())
	shareStrippedInABranch(installed.Context(), r.URL.Query().Has("detach"))
	shareDefinedStripped(installed.Context())
	WriteJSON(w, http.StatusOK, nil)
}

// corpus: shared/installed-and-started-by-wait-group-go
func shareWaitGroup(ctx context.Context) {
	var group sync.WaitGroup
	group.Go(func() {
		_ = store.Commit(ctx)
	})
	group.Wait()
}

// corpus: shared/go-captures-a-parameter-stripped-after-it
func shareStrippedAfter(ctx context.Context) {
	go func() {
		_ = store.Commit(ctx)
	}()
	ctx = store.WithoutRequestWriteCommit(ctx)
	_ = ctx
}

// corpus: shared/go-captures-a-parameter-stripped-in-a-branch
func shareStrippedInABranch(ctx context.Context, detach bool) {
	if detach {
		ctx = store.WithoutRequestWriteCommit(ctx)
	}
	go func() {
		_ = store.Commit(ctx)
	}()
}

// corpus: shared/admitted-go-captures-a-context-defined-stripped
func shareDefinedStripped(installed context.Context) {
	ctx := store.WithoutRequestWriteCommit(installed)
	go func() {
		_ = store.Commit(ctx)
	}()
}

// handleSharedSetterDirectly serves POST /api/v2/shared/setter-directly: it installs the
// request-write step by calling the store's setter.
// corpus+: shared/installed-by-a-direct-setter-call
func (s *server) handleSharedSetterDirectly(w http.ResponseWriter, r *http.Request) {
	ctx := store.WithBeforeRequestWriteCommit(r.Context(), recheckInstalled)
	shareSetterDirectly(ctx)
	WriteJSON(w, http.StatusOK, nil)
}

// The same go statement on the walk of a route that installs the step by calling the setter.
// corpus: shared/installed-by-a-direct-setter-call
func shareSetterDirectly(ctx context.Context) {
	go func() {
		_ = store.Commit(ctx)
	}()
}
