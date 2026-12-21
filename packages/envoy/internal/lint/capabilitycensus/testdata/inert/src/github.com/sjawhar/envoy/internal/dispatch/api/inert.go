package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantinert"
)

func (s *server) handleInertForms(w http.ResponseWriter, r *http.Request) {
	if err := checkInertForms(r.Context(), r, r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) judgeInertForms(input string) (*ruleAtCall, error) {
	if err := checkInertForms(context.Background(), stepPath{"state": input}, input); err != nil {
		return nil, err
	}
	return nil, nil
}

// checkInertForms runs, before the one rule the route decides, each call through a func value or
// an interface that runs nothing a rule reads: plantinert's forms, read from its summary, and the
// two of package api below (pathValues and stampedOnce).
func checkInertForms(ctx context.Context, path pathValues, state string) error {
	if err := plantinert.Bounded(ctx); err != nil {
		return err
	}
	if err := plantinert.Watched(ctx); err != nil {
		return err
	}
	if err := plantinert.NewClock().Stale(time.Time{}); err != nil {
		return err
	}
	if err := plantinert.Names([]string{state}); err != nil {
		return err
	}
	if plantinert.Count([]string{state}) == 0 || plantinert.Late(time.Time{}) || plantinert.Ordered(state, "") ||
		plantinert.Depth([]string{state}) == 0 || plantinert.Earliest([]string{state}) {
		return nil
	}
	if err := plantinert.Timed(ctx, plantinert.NewTimeouts()); err != nil {
		return err
	}
	if err := plantinert.TimedFrom(plantinert.WithTimeouts(ctx, plantinert.NewTimeouts())); err != nil {
		return err
	}
	if err := stampedOnce(state); err != nil {
		return err
	}
	if err := plantinert.Relayed(ctx); err != nil {
		return err
	}
	if err := plantinert.NewClient(plantinert.Options()).Run(); err != nil {
		return err
	}
	if err := new(plantinert.Gate).Pass(); err != nil {
		return err
	}
	return refuseClosedForm(path.PathValue("state"))
}

func refuseClosedForm(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// pathValues is a planned step's path or a request: each wildcard of the route's pattern by name.
// Its one type of the module, stepPath, runs nothing a rule reads, and its other values are
// requests, of a type outside the module.
type pathValues interface {
	PathValue(name string) string
}

type stepPath map[string]string

func (path stepPath) PathValue(name string) string { return path[name] }

// stamper reads the time through a field that only time.Now is written to.
type stamper struct{ now func() time.Time }

var defaultStamper = stamper{now: time.Now}

var errUnstamped = errors.New("no time to stamp the state with")

func stampedOnce(state string) error {
	if state == "" && defaultStamper.now().IsZero() {
		return errUnstamped
	}
	return nil
}
