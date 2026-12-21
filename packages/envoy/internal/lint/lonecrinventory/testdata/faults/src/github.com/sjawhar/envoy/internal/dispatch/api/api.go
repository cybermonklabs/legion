package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func bearerSessionActor(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	if err := loneCRActorIDRefusal(supplied); err != nil {
		return model.Actor{}, err
	}
	return authenticated, nil
}

func (s *server) actingPerson(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	return model.Actor{}, loneCRActSessionRefusal(r.URL.Query().Get("session")) == nil
}

func actSessionFromBody(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) (model.Actor, bool) {
	return actor, loneCRActSessionRefusal(supplied.ID) == nil
}

func loneCRActorIDRefusal(supplied *model.Actor) error { return nil }

func loneCRActSessionRefusal(value string) error { return nil }

func loneCRInterruptTurnIDRefusal(turnID string) error { return nil }

// loneCRUnmappedRefusal is a refusal helper of no row the rule maps.
func loneCRUnmappedRefusal(value string) error { return nil }

type baseInput struct {
	Actor  *model.Actor `json:"actor"`
	TurnID string       `json:"turn_id"`
}

// postBase reaches each boundary, the label filter and a refusal helper, so the walk is not blind.
func (s *server) postBase(w http.ResponseWriter, r *http.Request) {
	var in baseInput
	bearerSessionActor(r, model.Actor{}, in.Actor)
	s.actingPerson(w, r)
	actSessionFromBody(w, r, model.Actor{}, in.Actor)
	query := r.URL.Query()
	_ = query["label"]
	_ = loneCRInterruptTurnIDRefusal(in.TurnID)
}

func (s *server) postUnmapped(w http.ResponseWriter, r *http.Request) {
	_ = loneCRUnmappedRefusal("")
}

// unresolved holds a handler the route reader cannot read as a method of the package.
var unresolved = (*server).postBase

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/base", Handler: (*server).postBase})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/unmapped", Handler: (*server).postUnmapped})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/unresolved", Handler: unresolved})
