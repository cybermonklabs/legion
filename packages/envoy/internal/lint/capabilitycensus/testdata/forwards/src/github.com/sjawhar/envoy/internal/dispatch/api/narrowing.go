package api

import (
	"context"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/indexer"
)

// The routes whose walk the census narrows to what each can hold: a Stepper, a step a capturing
// call runs, a step a Later stores, a closer of io.Closer, and a step only a walk stop's literal
// runs.

func (s *server) handleStepper(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.NewStepper().Step(r.Context()))
}

func (s *server) judgeStepper(input string) (*ruleAtCall, error) { return nil, nil }

// runCaptured calls, in a literal, the step its caller gives it.
func runCaptured(ctx context.Context, step func(context.Context) error) error {
	run := func() error { return step(ctx) }
	return run()
}

func (s *server) handleCapturedOwn(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, runCaptured(r.Context(), indexer.OwnStep))
}

func (s *server) judgeCapturedOwn(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleCapturedOther(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, runCaptured(r.Context(), indexer.OtherStep))
}

func (s *server) judgeCapturedOther(input string) (*ruleAtCall, error) { return nil, nil }

// handleCapturedLocal passes the step through a local, which no argument names as a function.
func (s *server) handleCapturedLocal(w http.ResponseWriter, r *http.Request) {
	step := indexer.OwnStep
	s.writeHandlerError(w, r, runCaptured(r.Context(), step))
}

func (s *server) judgeCapturedLocal(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleLaterOwn(w http.ResponseWriter, r *http.Request) {
	var later indexer.Later
	later.Add(indexer.LaterOwn)
	s.writeHandlerError(w, r, later.Run(r.Context()))
}

func (s *server) judgeLaterOwn(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleLaterOther(w http.ResponseWriter, r *http.Request) {
	var later indexer.Later
	later.Add(indexer.LaterOther)
	s.writeHandlerError(w, r, later.Run(r.Context()))
}

func (s *server) judgeLaterOther(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleLaterStartup(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.Startup.Run(r.Context()))
}

func (s *server) judgeLaterStartup(input string) (*ruleAtCall, error) { return nil, nil }

// closeEach closes each closer it is given.
func closeEach(closers ...io.Closer) error {
	for _, closer := range closers {
		if err := closer.Close(); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) handleClosersOwn(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, closeEach(indexer.AssignedCloser(), indexer.ArgumentCloser(), indexer.ReturnedCloser(), indexer.FieldCloser(),
		indexer.MappedCloser(), indexer.SlicedCloser(), indexer.SentCloser(), indexer.GenericCloser(), indexer.TypedCloser()))
}

func (s *server) judgeClosersOwn(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleClosersOther(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, closeEach(indexer.OtherCloser()))
}

func (s *server) judgeClosersOther(input string) (*ruleAtCall, error) { return nil, nil }

// stoppedStep is a walk stop that returns the literal the route runs.
func stoppedStep() func(context.Context) error {
	return func(ctx context.Context) error { return indexer.OtherStep(ctx) }
}

func (s *server) handleStoppedLiteral(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, stoppedStep()(r.Context()))
}

func (s *server) judgeStoppedLiteral(input string) (*ruleAtCall, error) { return nil, nil }

// handleGenericRead reads a node through a generic instantiation that leaves the read's
// not-found, and handleGenericCollect a node's children through a collector.
func (s *server) handleGenericRead(w http.ResponseWriter, r *http.Request) {
	if _, _, err := indexer.ReadNodeOf[int](r.Context(), rowPool, r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeGenericRead(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleGenericCollect(w http.ResponseWriter, r *http.Request) {
	if _, err := indexer.NodesOf(r.Context(), rowPool, r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeGenericCollect(input string) (*ruleAtCall, error) { return nil, nil }

// stepRow is a row of stepTable, whose step handleTableStep runs through a range over the table,
// the form judgeStep runs routeLayerTable's judges in. Its second row's step does nothing, so no
// summary keeps it, and the census follows it as calling nothing.
type stepRow struct{ step func(context.Context) error }

var stepTable = []stepRow{{step: indexer.TableStep}, {step: idleStep}}

func idleStep(ctx context.Context) error { return nil }

func (s *server) handleTableStep(w http.ResponseWriter, r *http.Request) {
	for _, row := range stepTable {
		if err := row.step(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeTableStep(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleSwitchedRead(w http.ResponseWriter, r *http.Request) {
	if _, err := indexer.ReadSwitchedTitle(r.Context(), rowPool, r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeSwitchedRead(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleDeployRead(w http.ResponseWriter, r *http.Request) {
	if _, err := indexer.RecordDeploy(r.Context(), rowPool, indexer.Deploy{}); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeDeployRead(input string) (*ruleAtCall, error) { return nil, nil }

// hookList is the steps the server keeps for all its requests: a step one route adds, every route
// that runs the list runs.
type hookList struct{ steps []func(context.Context) error }

func (h *hookList) add(step func(context.Context) error) { h.steps = append(h.steps, step) }

func (h *hookList) run(ctx context.Context) error {
	for _, step := range h.steps {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) handleHooksAdd(w http.ResponseWriter, r *http.Request) {
	s.hooks.add(indexer.HookB)
	s.writeHandlerError(w, r, nil)
}

func (s *server) judgeHooksAdd(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleHooksRun(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, s.hooks.run(r.Context()))
}

func (s *server) judgeHooksRun(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleLaterBoth(w http.ResponseWriter, r *http.Request) {
	var later indexer.Later
	indexer.AddBoth(&later)
	s.writeHandlerError(w, r, later.Run(r.Context()))
}

func (s *server) judgeLaterBoth(input string) (*ruleAtCall, error) { return nil, nil }

// getLater is a GET route's handler: a request starts there, so what it stores into its own Later
// runs on no other route.
func (s *server) getLater(w http.ResponseWriter, r *http.Request) {
	var later indexer.Later
	later.Add(indexer.LaterGet)
	s.writeHandlerError(w, r, later.Run(r.Context()))
}
